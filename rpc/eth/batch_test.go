package eth

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/stretchr/testify/require"
)

func TestEthHTTPBatchCompatibility(t *testing.T) {
	handler, err := newEthRPCHandler(nil)
	require.NoError(t, err)
	geth, err := newEthRPCServer()
	require.NoError(t, err)
	defer geth.Stop()

	const call = `{"jsonrpc":"2.0","id":1,"method":"eth_maxPriorityFeePerGas"}`
	const notification = `{"jsonrpc":"2.0","method":"eth_accounts"}`
	const tricky = `{"jsonrpc":"2.0","id":"a\",]}{\\","method":"eth_accounts","extra":[{"a":[1,2]},","]}`
	prefix := "[" + strings.Repeat(notification+",", batchItemLimit)
	for _, tt := range []struct{ name, body string }{
		{"at limit", "[" + strings.Repeat(tricky+",", batchItemLimit-1) + call + "]"},
		{"over limit", "[" + strings.Repeat(call+",", batchItemLimit) + tricky + "]"},
		{"late call", " \r\n\t" + prefix + tricky + "]"},
		{"nested only", "[" + strings.Repeat("[1,2,3],", batchItemLimit-1) + tricky + "]"},
		{"no calls", prefix + "null]"},
		{"invalid IDs", "[" + strings.Repeat(notification+",", batchItemLimit-2) + `{"jsonrpc":"2.0","id":[],"method":"x"},{"method":"x","id":{},"jsonrpc":"2.0"},` + tricky + "]"},
		{"folded and escaped keys", prefix + `{"J\u017fONRPC":"2\u002e0","i\u0064":"<&>","me\u0054hod":"x"}]`},
		{"duplicate keys", prefix + `{"ID":4,"id":false,"method":"x","method":null,"jsonrpc":"2.0","jsonrpc":5}]`},
		{"explicit null ID", prefix + `{"id":null,"method":"x","jsonrpc":"2.0"},` + call + "]"},
		{"HTML-escaped ID", prefix + `{"id":"` + strings.Repeat("&", requestIDLimit-8) + "\u2028\u2029" + `","method":"x","jsonrpc":"2.0"}]`},
		{"invalid UTF-8 in ID", prefix + `{"id":"` + strings.Repeat("a", requestIDLimit-6) + "\u2028\x80" + `","method":"x","jsonrpc":"2.0"}]`},
		{"trailing JSON", prefix + tricky + "] {}"},
		{"trailing garbage", prefix + tricky + "]?"},
		{"empty", " \n[\t ]"},
		{"single object", " \t" + tricky},
		{"truncated", "[" + tricky + ","},
		{"truncated element at cutoff", prefix + `{"id":1`},
		{"invalid element at cutoff", prefix + `{"id":01}]`},
		{"missing comma before cutoff", "[" + strings.Repeat("1,", batchItemLimit-1) + "01]"},
		{"trailing comma", prefix + "]"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			response := func(h http.Handler) *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(tt.body))
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				return w
			}
			want, got := response(geth), response(handler)
			require.Equal(t, want.Code, got.Code)
			require.Equal(t, want.Header(), got.Header())
			require.Equal(t, want.Body.String(), got.Body.String())
		})
	}
}

func TestEthHTTPBatchCutoff(t *testing.T) {
	handler, err := newEthRPCHandler(nil)
	require.NoError(t, err)
	const call = `{"jsonrpc":"2.0","id":7,"method":"eth_accounts"}`
	prefix := "[" + strings.Repeat("1,", batchItemLimit)
	for _, tt := range []struct{ name, body, id string }{
		{"missing closing bracket", prefix + call, "7"},
		{"malformed later element", prefix + call + ",{?]", "7"},
		{"missing comma after cutoff", prefix + "01]", "null"},
		{"first call after cutoff", prefix + "1," + call + "]", "null"},
		{"oversized first call ID", prefix + `{"jsonrpc":"2.0","id":"` + strings.Repeat("<", requestIDLimit) + `","method":"x"}]`, "null"},
		{"oversized method", prefix + `{"jsonrpc":"2.0","id":7,"method":"` + strings.Repeat("<", requestMethodLimit+1) + `"}]`, "7"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body := ethServerPost(t, handler, tt.body)
			require.Equal(t, `[{"jsonrpc":"2.0","id":`+tt.id+`,"error":{"code":-32600,"message":"batch too large"}}]`, string(body))
		})
	}
}

func TestEthHTTPEnvelopeLimits(t *testing.T) {
	handler, err := newEthRPCHandler(nil)
	require.NoError(t, err)
	geth, err := newEthRPCServer()
	require.NoError(t, err)
	defer geth.Stop()
	const idError = `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"request id too large"}}`
	const methodError = `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"request method too large"}}`
	const method = `"method":"eth_accounts"`
	const call = `{"jsonrpc":"2.0","id":1,"method":"eth_accounts"}`
	id := strings.Repeat("<", requestIDLimit-2)
	name := strings.Repeat("<", requestMethodLimit)
	for _, tt := range []struct{ name, fields, rejection string }{
		{"id at limit", `"id":"` + id + `",` + method, ""},
		{"id over limit", `"id":"` + id + `<",` + method, idError},
		{"numeric id at limit", `"id":` + strings.Repeat("9", requestIDLimit) + "," + method, ""},
		{"numeric id over limit", `"id":` + strings.Repeat("9", requestIDLimit+1) + "," + method, idError},
		{"escaped id value", `"id":"` + strings.Repeat(`\u0061`, requestIDLimit/6+1) + `",` + method, idError},
		{"folded id", `"ID":"` + id + `<",` + method, idError},
		{"escaped id key", `"i\u0064":"` + id + `<",` + method, idError},
		{"large id first", `"id":"` + id + `<","id":2,` + method, ""},
		{"large id last", `"id":2,"id":"` + id + `<",` + method, idError},
		{"method at limit", `"id":2,"method":"` + name + `"`, ""},
		{"method over limit", `"id":2,"method":"` + name + `<"`, methodError},
		{"escaped method at limit", `"id":2,"method":"` + strings.Repeat(`\u003c`, requestMethodLimit) + `"`, ""},
		{"escaped method over limit", `"id":2,"method":"` + strings.Repeat(`\u003c`, requestMethodLimit) + `<"`, methodError},
		{"multibyte method", `"id":2,"method":"` + strings.Repeat("é", requestMethodLimit/2) + `a"`, methodError},
		{"folded method", `"id":2,"METHOD":"` + name + `<"`, methodError},
		{"large method first", `"id":2,"METHOD":"` + name + `<",` + method, ""},
		{"large method last", `"id":2,` + method + `,"me\u0054hod":"` + name + `<"`, methodError},
		{"null after large method", `"id":2,"method":"` + name + `<","method":null`, methodError},
		{"nonstring after large method", `"id":2,"method":"` + name + `<","method":[]`, methodError},
		{"notification", method, ""},
		{"oversized notification", `"method":"` + name + `<"`, methodError},
		{"null id", `"id":null,` + method, ""},
		{"nested fields", `"id":1,` + method + `,"params":{"id":"` + id + `<","method":"` + name + `<"}`, ""},
	} {
		object := `{"jsonrpc":"2.0",` + tt.fields + "}"
		for _, batch := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/batch=%t", tt.name, batch), func(t *testing.T) {
				body := object
				if batch {
					body = "[" + call + ",false," + object + "]"
				}
				req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, req)
				require.Equal(t, http.StatusOK, w.Code)
				if tt.rejection == "" {
					require.Equal(t, string(ethServerPost(t, geth, body)), w.Body.String())
					return
				}
				require.Equal(t, "application/json", w.Header().Get("Content-Type"))
				require.Equal(t, tt.rejection, w.Body.String())
			})
		}
	}
}

func TestEthHTTPEnvelopeCompatibility(t *testing.T) {
	handler, err := newEthRPCHandler(nil)
	require.NoError(t, err)
	geth, err := newEthRPCServer()
	require.NoError(t, err)
	defer geth.Stop()
	object := `{"id":"` + strings.Repeat("<", requestIDLimit) + `","method":"x"}`
	for _, body := range []string{
		"null", "42", `"non-object"`, "[]", "[null,42]",
		strings.TrimSuffix(object, "}"), "[" + object, "[" + object + ",?]",
		"[" + object + "," + strings.Repeat("[", 10000) + strings.Repeat("]", 10000) + "]",
	} {
		require.Equal(t, string(ethServerPost(t, geth, body)), string(ethServerPost(t, handler, body)))
	}
	for _, body := range []string{object, object + " {}", "[" + object + "] trailing"} {
		for _, mime := range []string{"application/json; charset=utf-8", "application/json-rpc", "application/jsonrequest", "text/plain"} {
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
			req.Header.Set("Content-Type", mime)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if mime == "text/plain" {
				require.Equal(t, http.StatusUnsupportedMediaType, w.Code)
				continue
			}
			require.Equal(t, http.StatusOK, w.Code)
			require.Equal(t, `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"request id too large"}}`, w.Body.String())
		}
	}
}

func ethAllocatedBytes(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

func TestEthHTTPEnvelopeAllocation(t *testing.T) {
	handler, err := newEthRPCHandler(nil)
	require.NoError(t, err)
	const prefix = `{"jsonrpc":"2.0","method":"x","id":"`
	const suffix = `"}`
	body := prefix + strings.Repeat("<", httpBodyLimit-len(prefix)-len(suffix)) + suffix
	request := func() *http.Request {
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		return req
	}
	w := httptest.NewRecorder()
	req := request()
	readBytes := ethAllocatedBytes(func() { _, err = readEthHTTPBody(w, req) })
	require.NoError(t, err)
	req = request()
	totalBytes := ethAllocatedBytes(func() { handler.ServeHTTP(w, req) })
	t.Logf("5 MiB request: %d bytes for reading, %d total, %d response bytes", readBytes, totalBytes, w.Body.Len())
	require.Less(t, totalBytes, readBytes+(256<<10))
	require.Less(t, totalBytes, uint64(40<<20))
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, `{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"request id too large"}}`, w.Body.String())
}

func TestEthBoundedParamDiagnostics(t *testing.T) {
	handler, _ := ethTestRPCHandler(t)
	number := strings.Repeat("9", 400)
	for _, tt := range []struct{ method, params, message string }{
		{"eth_feeHistory", `["` + strings.Repeat("<", 400) + `","latest"]`, "invalid argument 0: invalid hex or decimal integer"},
		{"eth_feeHistory", `[1,"latest",[` + number + `]]`, "invalid argument 2: json: cannot unmarshal number into Go value of type float64"},
		{"eth_getLogs", `[{"address":[` + number + `]}]`, "invalid argument 0: json: cannot unmarshal number into Go struct field ethLogFilter.address of type float64"},
		{"eth_getLogs", `[{"topics":` + number + `}]`, "invalid argument 0: json: cannot unmarshal number into Go struct field ethLogFilter.topics of type float64"},
	} {
		response := ethServerRequest(t, handler, tt.method, tt.params)
		require.NotNil(t, response.Error)
		require.Equal(t, -32602, response.Error.Code)
		require.Equal(t, tt.message, response.Error.Message)
	}
	// Long counts with leading zeroes still have a valid uint64 value.
	for _, prefix := range []string{"", "0x"} {
		response := ethServerRequest(t, handler, "eth_feeHistory", `["`+prefix+strings.Repeat("0", 400)+`1","latest"]`)
		require.Nil(t, response.Error)
	}
}

func BenchmarkEthEnvelopeLargeParams(b *testing.B) {
	const prefix = `{"jsonrpc":"2.0","id":1,"method":"web3_sha3","params": ["0x`
	const suffix = `"]}`
	body := []byte(prefix + strings.Repeat("0", httpBodyLimit-len(prefix)-len(suffix)) + suffix)
	b.ReportAllocs()
	b.SetBytes(int64(len(body)))
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if id, message := requestLimits(body); id != nil || message != "" {
			b.Fatal(message)
		}
	}
}

func TestEthHTTPBatchReadError(t *testing.T) {
	handler, err := newEthRPCHandler(nil)
	require.NoError(t, err)
	geth, err := newEthRPCServer()
	require.NoError(t, err)
	defer geth.Stop()
	batch := "[" + strings.Repeat("1,", batchItemLimit) + "1]"
	for _, prefix := range []string{"", "[", strings.TrimSuffix(batch, "1]"), batch} {
		for _, mime := range []string{"application/json", "text/plain"} {
			post := func(h http.Handler) *httptest.ResponseRecorder {
				source := io.MultiReader(strings.NewReader(prefix), iotest.ErrReader(io.ErrUnexpectedEOF))
				req := httptest.NewRequest(http.MethodPost, "/", source)
				req.ContentLength = int64(len(prefix) + 1)
				req.Header.Set("Content-Type", mime)
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				return w
			}
			want, got := post(geth), post(handler)
			require.Equal(t, want.Code, got.Code)
			require.Equal(t, want.Body.String(), got.Body.String())
		}
		source := io.MultiReader(strings.NewReader(prefix), iotest.ErrReader(io.ErrUnexpectedEOF))
		req := httptest.NewRequest(http.MethodPost, "/", source)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		require.Equal(t, http.StatusBadRequest, w.Code)
		require.Equal(t, "unable to read request body\n", w.Body.String())
	}
}

func TestEthHTTPBatchAllocation(t *testing.T) {
	handler, err := newEthRPCHandler(nil)
	require.NoError(t, err)
	body := "[" + strings.Repeat("1,", (httpBodyLimit-4)/2) + "1] "
	require.Equal(t, httpBodyLimit, len(body))
	for _, chunked := range []bool{false, true} {
		request := func() *http.Request {
			req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			if chunked {
				req.ContentLength = -1
			}
			return req
		}
		// Measure buffer growth separately so the allowance covers only batch processing.
		req := request()
		w := httptest.NewRecorder()
		readBytes := ethAllocatedBytes(func() { _, err = readEthHTTPBody(w, req) })
		require.NoError(t, err)
		req = request()
		totalBytes := ethAllocatedBytes(func() { handler.ServeHTTP(w, req) })
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, `[{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"batch too large"}}]`, w.Body.String())
		t.Logf("chunked=%t: %d bytes allocated for reading, %d for the whole request", chunked, readBytes, totalBytes)
		require.Less(t, totalBytes, readBytes+(256<<10))
	}
}

func TestEthBatchNotificationAllocation(t *testing.T) {
	allocations := func(count int) float64 {
		body := []byte("[" + strings.Repeat(`{"j\u0073onrpc":"2.0","method":"eth_accounts"},`, count) + "null]")
		id, message := requestLimits(body)
		require.Equal(t, "null", string(id))
		require.Equal(t, "batch too large", message)
		return testing.AllocsPerRun(5, func() { requestLimits(body) })
	}
	short := allocations(batchItemLimit + 1)
	require.LessOrEqual(t, allocations(1000), short+1)
}

func TestEthHTTPStalledBodyHeap(t *testing.T) {
	handler, err := newEthRPCHandler(nil)
	require.NoError(t, err)
	const connections = 100
	chunk := strings.Repeat(" ", 8192)
	for _, tt := range []struct{ name, header, prefix, last string }{
		{"fixed", fmt.Sprintf("Content-Length: %d", httpBodyLimit), "ab", "c"},
		{"chunked", "Transfer-Encoding: chunked", fmt.Sprintf("%x\r\n%s\r\n", len(chunk), chunk), "1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var handlers sync.WaitGroup
			t.Cleanup(handlers.Wait)
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			for range connections {
				client, server := net.Pipe()
				t.Cleanup(func() { client.Close() })
				handlers.Add(1)
				go func() {
					defer handlers.Done()
					defer server.Close()
					req, err := http.ReadRequest(bufio.NewReader(server))
					if err != nil {
						t.Error(err)
						return
					}
					defer req.Body.Close()
					handler.ServeHTTP(httptest.NewRecorder(), req)
				}()
				require.NoError(t, client.SetWriteDeadline(time.Now().Add(10*time.Second)))
				_, err := io.WriteString(client, "POST / HTTP/1.1\r\nHost: localhost\r\nContent-Type: application/json\r\n"+tt.header+"\r\n\r\n"+tt.prefix)
				require.NoError(t, err)
				// This separate write waits until the handler reads past the prefix.
				_, err = io.WriteString(client, tt.last)
				require.NoError(t, err)
			}
			runtime.GC()
			runtime.ReadMemStats(&after)
			growth := int64(after.HeapAlloc) - int64(before.HeapAlloc)
			t.Logf("%d bytes of live heap growth for %d stalled connections", growth, connections)
			require.Less(t, growth, int64(32<<20))
		})
	}
}
