package eth

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/beatoz/beatoz-go/cmd/config"
	"golang.org/x/net/netutil"
)

const (
	// batchItemLimit caps requests per batch (go-ethereum defaults to 1000).
	// Queries share the ABCI lock with block execution.
	batchItemLimit     = 100
	requestIDLimit     = 256 // bytes of raw JSON, including string quotes
	requestMethodLimit = 256 // bytes of decoded UTF-8
	errorValueLimit    = 256 // bytes of input to include in parameter diagnostics
	// batchResponseSizeLimit caps batch response bytes (go-ethereum defaults to 25 * 1000 * 1000 bytes).
	batchResponseSizeLimit = 10 << 20
	// httpBodyLimit caps request body bytes, matching go-ethereum's 5 * 1024 * 1024 bytes.
	httpBodyLimit = 5 << 20
	// httpHeaderLimit caps HTTP request header bytes.
	httpHeaderLimit = 32 << 10
	// ethMaxLogBlocks caps the inclusive block span of a log query.
	ethMaxLogBlocks = 1024
	// ethMaxQueryLogs caps the number of matching logs in one response.
	ethMaxQueryLogs = 10000
	// shutdownTimeout bounds how long active requests can drain during shutdown.
	shutdownTimeout = 5 * time.Second
)

// HTTPServer owns the bound listener, including the interval before Serve.
type HTTPServer struct {
	server   *http.Server
	listener net.Listener
	cancel   context.CancelFunc
}

// BindHTTPServer reserves the configured address without accepting requests.
// An empty listen address returns a nil server.
func BindHTTPServer(settings config.EthRPCConfig) (*HTTPServer, error) {
	if settings.ListenAddress == "" {
		return nil, nil
	}
	if err := settings.NormalizeAndValidate(); err != nil {
		return nil, err
	}
	handler, err := newEthRPCHandler(settings.CORSAllowedOrigins)
	if err != nil {
		return nil, err
	}

	listener, err := net.Listen("tcp", strings.TrimPrefix(settings.ListenAddress, "tcp://"))
	if err != nil {
		return nil, fmt.Errorf("eth_rpc.laddr: listen on %q: %w", settings.ListenAddress, err)
	}
	base, cancel := context.WithCancel(context.Background())
	return &HTTPServer{
		server: &http.Server{
			Handler:                      handler,
			ReadHeaderTimeout:            10 * time.Second,
			ReadTimeout:                  30 * time.Second,
			WriteTimeout:                 30 * time.Second,
			IdleTimeout:                  30 * time.Second, // Idle keep-alive connections count against max_open_connections.
			MaxHeaderBytes:               httpHeaderLimit,
			DisableGeneralOptionsHandler: true,
			BaseContext:                  func(net.Listener) context.Context { return base },
		},
		listener: netutil.LimitListener(listener, settings.MaxOpenConnections),
		cancel:   cancel,
	}, nil
}

func (s *HTTPServer) Addr() net.Addr { return s.listener.Addr() }

func (s *HTTPServer) Serve() error {
	err := s.server.Serve(s.listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown drains requests before cancelling their contexts and closing any
// remaining connections. It also releases a listener that never entered Serve.
func (s *HTTPServer) Shutdown() error {
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()

	err := s.server.Shutdown(ctx)
	s.cancel()
	if err != nil {
		err = errors.Join(err, s.server.Close())
	}
	if closeErr := s.listener.Close(); closeErr != nil && !errors.Is(closeErr, net.ErrClosed) {
		err = errors.Join(err, closeErr)
	}
	return err
}
