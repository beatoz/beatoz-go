package eth

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/beatoz/beatoz-go/cmd/config"
	"github.com/stretchr/testify/require"
	abci "github.com/tendermint/tendermint/abci/types"
	"github.com/tendermint/tendermint/proxy"
)

const blockNumberRequest = `{"jsonrpc":"2.0","id":1,"method":"eth_blockNumber","params":[]}`

func TestEthHTTPGate(t *testing.T) {
	_, fixture := ethTestRPCHandler(t)
	handler, err := newEthRPCHandler([]string{"https://wallet.example"})
	require.NoError(t, err)
	for _, tt := range []struct {
		name, method, path, mime, body string
		status                         int
	}{
		{"health", "GET", "/", "", "", 200},
		{"GET query", "GET", "/?q=1", "", "", 405},
		{"GET body", "GET", "/", "application/json", blockNumberRequest, 405},
		{"HEAD", "HEAD", "/", "", "", 405},
		{"PUT", "PUT", "/", "application/json", blockNumberRequest, 405},
		{"DELETE", "DELETE", "/", "application/json", blockNumberRequest, 405},
		{"PATCH", "PATCH", "/", "application/json", blockNumberRequest, 405},
		{"ordinary OPTIONS", "OPTIONS", "/", "application/json", blockNumberRequest, 405},
		{"other path", "POST", "/other", "application/json", blockNumberRequest, 404},
		{"missing MIME", "POST", "/", "", blockNumberRequest, 415},
		{"text", "POST", "/", "text/plain", blockNumberRequest, 415},
		{"JSON", "POST", "/", "application/json; charset=utf-8", blockNumberRequest, 200},
		{"JSON-RPC", "POST", "/", "application/json-rpc", blockNumberRequest, 200},
		{"JSON request", "POST", "/", "application/jsonrequest", blockNumberRequest, 200},
	} {
		t.Run(tt.name, func(t *testing.T) {
			before := len(fixture.queries)
			req := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
			req.Header.Set("Content-Type", tt.mime)
			req.Header.Set("Origin", "https://wallet.example")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			require.Equal(t, tt.status, w.Code)
			if tt.status == http.StatusMethodNotAllowed {
				require.Equal(t, "GET, POST", w.Header().Get("Allow"))
			}
			if tt.method == "POST" && tt.status == http.StatusOK {
				require.Equal(t, "https://wallet.example", w.Header().Get("Access-Control-Allow-Origin"))
				require.Len(t, fixture.queries, before+1)
			} else {
				require.Len(t, fixture.queries, before)
			}
		})
	}

	req := httptest.NewRequest("OPTIONS", "/other", nil)
	req.Header.Set("Origin", "https://wallet.example")
	req.Header.Set("Access-Control-Request-Method", "POST")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	require.Equal(t, http.StatusNotFound, w.Code)
	require.Empty(t, w.Header().Get("Access-Control-Allow-Origin"))
}

func bindTestHTTPServer(t *testing.T, cap int) *HTTPServer {
	t.Helper()
	settings := config.DefaultEthRPCConfig()
	settings.ListenAddress = "tcp://127.0.0.1:0"
	settings.MaxOpenConnections = cap
	s, err := BindHTTPServer(settings)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, s.Shutdown()) })
	return s
}

func serveTestHTTP(t *testing.T, s *HTTPServer) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		if err := s.Serve(); err != nil {
			t.Errorf("Serve: %v", err)
		}
		close(done)
	}()
	t.Cleanup(func() {
		require.NoError(t, s.Shutdown())
		awaitHTTP(t, done)
	})
	return done
}

func awaitHTTP(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for HTTP server")
	}
}

type countedQueries struct {
	proxy.AppConnQuery
	count atomic.Int32
}

func (q *countedQueries) QuerySync(req abci.RequestQuery) (*abci.ResponseQuery, error) {
	q.count.Add(1)
	return q.AppConnQuery.QuerySync(req)
}

func TestEthHTTPBodyLimit(t *testing.T) {
	_, fixture := ethTestRPCHandler(t)
	queries := &countedQueries{AppConnQuery: fixture}
	fixture.env.ProxyAppQuery = queries
	s := bindTestHTTPServer(t, 4)
	serveTestHTTP(t, s)
	client := &http.Client{Timeout: 10 * time.Second}
	t.Cleanup(client.CloseIdleConnections)

	const limit = 5 << 20
	for _, chunked := range []bool{false, true} {
		for _, size := range []int{limit, limit + 1} {
			t.Run(fmt.Sprintf("chunked=%t/bytes=%d", chunked, size), func(t *testing.T) {
				payload := blockNumberRequest + strings.Repeat(" ", size-len(blockNumberRequest))
				req, err := http.NewRequest("POST", "http://"+s.Addr().String(), strings.NewReader(payload))
				require.NoError(t, err)
				req.Header.Set("Content-Type", "application/json")
				if chunked {
					req.ContentLength = -1
				}
				before := queries.count.Load()
				resp, err := client.Do(req)
				require.NoError(t, err)
				defer resp.Body.Close()
				if size > limit {
					require.Equal(t, http.StatusRequestEntityTooLarge, resp.StatusCode)
					require.Equal(t, before, queries.count.Load())
					return
				}
				require.Equal(t, http.StatusOK, resp.StatusCode)
				var reply ethServerTestResponse
				require.NoError(t, json.NewDecoder(resp.Body).Decode(&reply))
				require.Equal(t, `"0xc"`, string(reply.Result))
				require.Equal(t, before+1, queries.count.Load())
			})
		}
	}
}

func TestEthHTTPHeaderLimit(t *testing.T) {
	s := bindTestHTTPServer(t, 1)
	require.Equal(t, 32<<10, s.server.MaxHeaderBytes)
	require.Equal(t, 10*time.Second, s.server.ReadHeaderTimeout)
	require.Equal(t, 30*time.Second, s.server.ReadTimeout)
	require.Equal(t, 30*time.Second, s.server.WriteTimeout)
	require.Equal(t, 30*time.Second, s.server.IdleTimeout)
	serveTestHTTP(t, s)
	req, err := http.NewRequest("GET", "http://"+s.Addr().String(), nil)
	require.NoError(t, err)
	// Leave room for the HTTP parser's read buffer beyond MaxHeaderBytes.
	req.Header.Set("X-Large", strings.Repeat("x", 64<<10))
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusRequestHeaderFieldsTooLarge, resp.StatusCode)
}

func TestEthHTTPServerWideOptions(t *testing.T) {
	s := bindTestHTTPServer(t, 1)
	serveTestHTTP(t, s)
	conn, err := net.DialTimeout("tcp", s.Addr().String(), 5*time.Second)
	require.NoError(t, err)
	defer conn.Close()
	require.NoError(t, conn.SetDeadline(time.Now().Add(5*time.Second)))
	_, err = io.WriteString(conn, "OPTIONS * HTTP/1.1\r\nHost: localhost\r\n\r\n")
	require.NoError(t, err)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusNotFound, resp.StatusCode)
}

func TestEthHTTPConnectionLimit(t *testing.T) {
	s := bindTestHTTPServer(t, 1)
	serveTestHTTP(t, s)
	open := func() net.Conn {
		t.Helper()
		c, err := net.DialTimeout("tcp", s.Addr().String(), 5*time.Second)
		require.NoError(t, err)
		t.Cleanup(func() { c.Close() })
		require.NoError(t, c.SetDeadline(time.Now().Add(5*time.Second)))
		_, err = io.WriteString(c, "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n")
		require.NoError(t, err)
		return c
	}
	first := open()
	resp, err := http.ReadResponse(bufio.NewReader(first), nil)
	require.NoError(t, err)
	require.NoError(t, resp.Body.Close())
	require.Equal(t, http.StatusOK, resp.StatusCode)

	second := open()
	reader := bufio.NewReader(second)
	require.NoError(t, second.SetReadDeadline(time.Now().Add(150*time.Millisecond)))
	_, err = reader.Peek(1)
	var timeout net.Error
	require.ErrorAs(t, err, &timeout)
	require.True(t, timeout.Timeout())

	require.NoError(t, first.Close())
	require.NoError(t, second.SetReadDeadline(time.Now().Add(5*time.Second)))
	resp, err = http.ReadResponse(reader, nil)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestEthHTTPShutdownBeforeServe(t *testing.T) {
	s := bindTestHTTPServer(t, 1)
	require.NoError(t, s.Shutdown())
	listener, err := net.Listen("tcp", s.Addr().String())
	require.NoError(t, err)
	defer listener.Close()
	require.NoError(t, s.Serve())
	require.NoError(t, s.Shutdown())
}

func TestEthHTTPShutdownDrains(t *testing.T) {
	s := bindTestHTTPServer(t, 1)
	entered, release := make(chan struct{}), make(chan struct{})
	s.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		select {
		case <-release:
			io.WriteString(w, "finished")
		case <-r.Context().Done():
		}
	})
	serveDone := serveTestHTTP(t, s)
	client := &http.Client{Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	result := make(chan string, 1)
	go func() {
		resp, err := client.Get("http://" + s.Addr().String())
		if err != nil {
			result <- err.Error()
			return
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			result <- err.Error()
			return
		}
		result <- string(body)
	}()
	awaitHTTP(t, entered)
	stopped := make(chan error, 1)
	go func() { stopped <- s.Shutdown() }()
	awaitHTTP(t, serveDone)
	c, err := net.DialTimeout("tcp", s.Addr().String(), time.Second)
	if c != nil {
		c.Close()
	}
	close(release)
	require.Error(t, err)
	require.Equal(t, "finished", <-result)
	require.NoError(t, <-stopped)
}

func TestEthHTTPShutdownDeadline(t *testing.T) {
	s := bindTestHTTPServer(t, 1)
	entered, cancelled := make(chan struct{}), make(chan struct{})
	s.server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		close(cancelled)
	})
	serveTestHTTP(t, s)
	c, err := net.DialTimeout("tcp", s.Addr().String(), 5*time.Second)
	require.NoError(t, err)
	defer c.Close()
	require.NoError(t, c.SetDeadline(time.Now().Add(10*time.Second)))
	_, err = io.WriteString(c, "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n")
	require.NoError(t, err)
	awaitHTTP(t, entered)
	start := time.Now()
	require.ErrorIs(t, s.Shutdown(), context.DeadlineExceeded)
	require.GreaterOrEqual(t, time.Since(start), 5*time.Second)
	awaitHTTP(t, cancelled)
	_, err = io.Copy(io.Discard, c)
	require.True(t, err == nil || errors.Is(err, net.ErrClosed), "expected closed connection, got %v", err)
}
