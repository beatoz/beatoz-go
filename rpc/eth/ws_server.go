package eth

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/beatoz/beatoz-go/cmd/config"
	"github.com/gorilla/websocket"
	tmlog "github.com/tendermint/tendermint/libs/log"
	tmrpccore "github.com/tendermint/tendermint/rpc/core"
	tmtypes "github.com/tendermint/tendermint/types"
	"golang.org/x/net/netutil"
)

var wsHandshakeTimeout = 10 * time.Second

// Servers owns both listeners from bind through shutdown.
type Servers struct {
	HTTP *HTTPServer
	WS   *WSServer
}

func (s *Servers) ListenAddresses() (httpAddr, wsAddr net.Addr) {
	if s.HTTP != nil {
		httpAddr = s.HTTP.Addr()
	}
	if s.WS != nil {
		wsAddr = s.WS.Addr()
	}
	return
}

func (s *Servers) Serve() error {
	done := make(chan error, 2)
	var listeners int
	if s.HTTP != nil {
		listeners++
		go func() { done <- s.HTTP.Serve() }()
	}
	if s.WS != nil {
		listeners++
		go func() { done <- s.WS.Serve() }()
	}
	var err error
	for range listeners {
		if serveErr := <-done; serveErr != nil {
			if err == nil {
				err = errors.Join(serveErr, s.Shutdown())
			} else {
				err = errors.Join(err, serveErr)
			}
		}
	}
	return err
}

func (s *Servers) Shutdown() error {
	if s.HTTP == nil {
		return s.WS.Shutdown()
	}
	if s.WS == nil {
		return s.HTTP.Shutdown()
	}
	done := make(chan error, 1)
	go func() { done <- s.HTTP.Shutdown() }()
	return errors.Join(s.WS.Shutdown(), <-done)
}

// WSServer owns the bound WebSocket listener and its event bus subscription.
type WSServer struct {
	server       *http.Server
	listener     net.Listener
	hub          *wsHub
	cancel       context.CancelFunc
	admissionMtx sync.Mutex
	wg           sync.WaitGroup
}

// BindWSServer reserves the socket and subscribes before any client can connect.
func BindWSServer(settings config.EthRPCConfig, bus tmtypes.EventBusSubscriber, logger tmlog.Logger) (*WSServer, error) {
	if settings.WSListenAddress == "" {
		return nil, nil
	}
	if err := settings.NormalizeAndValidate(); err != nil {
		return nil, err
	}
	ln, err := net.Listen("tcp", strings.TrimPrefix(settings.WSListenAddress, "tcp://"))
	if err != nil {
		return nil, fmt.Errorf("eth_rpc.ws_laddr: listen on %q: %w", settings.WSListenAddress, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	limit := settings.WSMaxOpenConnections
	s := &WSServer{
		cancel:   cancel,
		listener: netutil.LimitListener(ln, limit+min(limit, math.MaxInt-limit)),
		hub:      newWSHub(bus, logger),
	}
	subCtx, cancelSubscribe := context.WithTimeout(ctx, tmrpccore.SubscribeTimeout)
	sub, err := s.hub.subscribe(subCtx)
	cancelSubscribe()
	if err != nil {
		cancel()
		ln.Close()
		return nil, fmt.Errorf("subscribe to committed blocks: %w", err)
	}
	s.server = &http.Server{
		ReadHeaderTimeout: wsHandshakeTimeout,
		ReadTimeout:       wsHandshakeTimeout,
		WriteTimeout:      wsHandshakeTimeout,
		MaxHeaderBytes:    httpHeaderLimit,
		Handler:           s.handler(ctx, settings),
	}
	s.server.SetKeepAlivesEnabled(false)
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.hub.run(ctx, sub)
	}()
	return s, nil
}

func (s *WSServer) handler(ctx context.Context, settings config.EthRPCConfig) http.Handler {
	upgrade := websocket.Upgrader{HandshakeTimeout: wsHandshakeTimeout, CheckOrigin: func(r *http.Request) bool {
		origins := r.Header.Values("Origin")
		return len(origins) == 0 || len(origins) == 1 && (slices.Contains(settings.WSAllowedOrigins, "*") || slices.Contains(settings.WSAllowedOrigins, origins[0]))
	}}
	// A closed socket releases its listener slot before its last call has unwound.
	slots := make(chan struct{}, settings.WSMaxOpenConnections)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		s.admissionMtx.Lock()
		if ctx.Err() != nil {
			s.admissionMtx.Unlock()
			return
		}
		select {
		case slots <- struct{}{}:
			s.wg.Add(1)
		default:
			s.admissionMtx.Unlock()
			http.Error(w, "WebSocket connection limit reached", http.StatusServiceUnavailable)
			return
		}
		s.admissionMtx.Unlock()
		defer func() {
			<-slots
			s.wg.Done()
		}()
		conn, err := upgrade.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		c := newWSClient(ctx, conn, s.hub, settings.WSMaxSubscriptionsPerConnection)
		closed := make(chan struct{})
		stop := context.AfterFunc(ctx, func() {
			c.close()
			close(closed)
		})
		defer func() {
			if !stop() {
				<-closed
			}
		}()
		s.hub.mtx.Lock()
		s.hub.clients[c] = struct{}{}
		s.hub.mtx.Unlock()
		defer func() {
			s.hub.mtx.Lock()
			delete(s.hub.clients, c)
			s.hub.mtx.Unlock()
		}()
		c.serve()
	})
}

func (s *WSServer) Addr() net.Addr { return s.listener.Addr() }

// Serve returns the listener error and leaves shutdown to Servers.Serve.
func (s *WSServer) Serve() error {
	s.hub.serving.Store(true)
	err := s.server.Serve(s.listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

func (s *WSServer) Shutdown() error {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	s.admissionMtx.Lock()
	s.cancel()
	s.admissionMtx.Unlock()
	err := s.server.Close()
	if e := s.listener.Close(); e != nil && !errors.Is(e, net.ErrClosed) {
		err = errors.Join(err, e)
	}
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return err
	case <-ctx.Done():
		return errors.Join(err, ctx.Err())
	}
}
