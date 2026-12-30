package eth

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/beatoz/beatoz-go/cmd/config"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	gethrpc "github.com/ethereum/go-ethereum/rpc"
	"github.com/gorilla/websocket"
	"github.com/stretchr/testify/require"
	abci "github.com/tendermint/tendermint/abci/types"
	"github.com/tendermint/tendermint/libs/log"
	"github.com/tendermint/tendermint/libs/pubsub"
	"github.com/tendermint/tendermint/proxy"
	tmtypes "github.com/tendermint/tendermint/types"
)

type wsTestBus struct {
	*tmtypes.EventBus
	registered chan tmtypes.Subscription
	failures   atomic.Int32
}

func (b *wsTestBus) Subscribe(ctx context.Context, id string, q pubsub.Query, capacity ...int) (tmtypes.Subscription, error) {
	if len(capacity) != 1 || capacity[0] <= 0 {
		return nil, errors.New("expected buffered subscription")
	}
	if n := b.failures.Load(); n > 0 {
		b.failures.Add(-1)
		return nil, errors.New("event bus unavailable")
	}
	s, err := b.EventBus.Subscribe(ctx, id, q, capacity...)
	if err == nil {
		b.registered <- s
	}
	return s, err
}

type wsTestServer struct {
	*WSServer
	bus    *wsTestBus
	height atomic.Int64
	url    string
}

func startWSTest(t *testing.T, settings config.EthRPCConfig) *wsTestServer {
	t.Helper()
	b := &wsTestBus{EventBus: tmtypes.NewEventBus(), registered: make(chan tmtypes.Subscription, 4)}
	require.NoError(t, b.Start())
	t.Cleanup(func() { require.NoError(t, b.Stop()) })
	settings.WSListenAddress = "127.0.0.1:0"
	server, err := BindWSServer(settings, b, log.NewNopLogger())
	require.NoError(t, err)
	s := &wsTestServer{WSServer: server, bus: b, url: "ws://" + server.listener.Addr().String()}
	s.height.Store(9)
	server.hub.latest = func() (int64, error) { return s.height.Load(), nil }
	done := make(chan error, 1)
	go func() { done <- server.Serve() }()
	t.Cleanup(func() {
		require.NoError(t, server.Shutdown())
		require.NoError(t, <-done)
		require.Zero(t, b.NumClients())
	})
	return s
}

func (s *wsTestServer) raw(t *testing.T) *websocket.Conn {
	t.Helper()
	c, _, err := websocket.DefaultDialer.Dial(s.url, nil)
	require.NoError(t, err)
	t.Cleanup(func() { c.Close() })
	return c
}
func (s *wsTestServer) dial(t *testing.T) *gethrpc.Client {
	t.Helper()
	c, err := gethrpc.DialWebsocket(context.Background(), s.url, "")
	require.NoError(t, err)
	t.Cleanup(c.Close)
	return c
}
func (s *wsTestServer) wake(t *testing.T) {
	t.Helper()
	require.NoError(t, s.bus.PublishEventNewBlock(tmtypes.EventDataNewBlock{}))
}

func wsExchange(t *testing.T, c *websocket.Conn, request string) []byte {
	t.Helper()
	require.NoError(t, c.WriteMessage(websocket.TextMessage, []byte(request)))
	require.NoError(t, c.SetReadDeadline(time.Now().Add(10*time.Second)))
	_, data, err := c.ReadMessage()
	require.NoError(t, err)
	return data
}

func TestEthWSMethodsAndLimits(t *testing.T) {
	httpHandler, f, _ := ethReceiptHandler(t)
	s := startWSTest(t, config.DefaultEthRPCConfig())
	c := s.raw(t)
	const accounts = `{"jsonrpc":"2.0","id":1,"method":"eth_accounts"}`
	for _, body := range []string{
		accounts,
		`{"jsonrpc":"2.0","id":7,"method":"eth_getBlockByNumber","params":["0xc",true]}`,
		`{"jsonrpc":"2.0","id":0,"method":"eth_getLogs","params":[{}]}`,
		`{"jsonrpc":"2.0","id":8,"method":"web3_sha3","params":["0x1234"]}`,
		`{"jsonrpc":"2.0","id":9,"method":"eth_sendRawTransaction","params":["0x00"]}`,
		"[" + accounts + `,{"jsonrpc":"2.0","id":2,"method":"net_version"}]`,
		`{"jsonrpc":"2.0","id":"` + strings.Repeat("x", requestIDLimit) + `","method":"eth_accounts"}`,
		`{"jsonrpc":"2.0","id":3,"method":"` + strings.Repeat("m", requestMethodLimit+1) + `"}`,
		"[" + strings.Repeat(accounts+",", batchItemLimit) + accounts + "]",
	} {
		want := ethServerPost(t, httpHandler, body)
		require.Equal(t, bytes.TrimSpace(want), wsExchange(t, c, body))
	}
	// Compare the remaining registered methods in a mixed batch against the HTTP handler.
	address, hash := common.Address{}, common.Hash{}
	calls := []map[string]any{}
	for _, call := range []struct {
		method string
		args   []any
	}{
		{"eth_chainId", nil}, {"eth_blockNumber", nil}, {"eth_syncing", nil}, {"eth_accounts", nil},
		{"eth_getBlockByHash", []any{hash, false}}, {"eth_getTransactionByHash", []any{hash}},
		{"eth_getTransactionReceipt", []any{hash}}, {"eth_getBalance", []any{address, "latest"}},
		{"eth_getCode", []any{address}}, {"eth_getStorageAt", []any{address, "0x0"}},
		{"eth_getTransactionCount", []any{address}}, {"eth_call", []any{map[string]string{"input": "0x00"}}},
		{"eth_estimateGas", []any{map[string]string{"to": address.Hex()}}},
		{"eth_getBlockTransactionCountByNumber", []any{"latest"}}, {"eth_getBlockTransactionCountByHash", []any{hash}},
		{"eth_getTransactionByBlockNumberAndIndex", []any{"latest", "0x0"}}, {"eth_getTransactionByBlockHashAndIndex", []any{hash, "0x0"}},
		{"eth_gasPrice", nil}, {"eth_maxPriorityFeePerGas", nil}, {"eth_feeHistory", []any{"0x2", "latest"}},
		{"net_version", nil}, {"net_listening", nil}, {"net_peerCount", nil}, {"web3_clientVersion", nil}, {"rpc_modules", nil},
	} {
		calls = append(calls, map[string]any{"jsonrpc": "2.0", "id": len(calls) + 1, "method": call.method, "params": call.args})
	}
	batch, err := json.Marshal(calls)
	require.NoError(t, err)
	want := ethServerPost(t, httpHandler, string(batch))
	require.Equal(t, bytes.TrimSpace(want), wsExchange(t, c, string(batch)))
	// Fire-and-forget messages must run without leaking replies or blocking the next call.
	for _, body := range []string{`{"jsonrpc":"2.0","method":"net_version"}`, `[{"jsonrpc":"2.0","method":"eth_accounts"},{"jsonrpc":"2.0","id":1,"result":true}]`, `{"jsonrpc":"2.0","id":1,"result":true}`} {
		require.NoError(t, c.WriteMessage(websocket.TextMessage, []byte(body)))
	}
	require.Equal(t, bytes.TrimSpace(ethServerPost(t, httpHandler, accounts)), wsExchange(t, c, accounts))
	// The item crossing the response limit is returned, then geth fails the remaining calls.
	a := common.Address{}
	f.accounts[string(a[:])] = []byte(`{"nonce":"0","balance":"0","code":"` + strings.Repeat("ab", 1<<19) + `"}`)
	call := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"eth_getCode","params":[%q]}`, a.Hex())
	body := "[" + strings.Repeat(call+",", 10) + accounts + "]"
	var replies []ethServerTestResponse
	require.NoError(t, json.Unmarshal(wsExchange(t, c, body), &replies))
	require.Len(t, replies, 11)
	require.NotNil(t, replies[10].Error)
	require.Equal(t, -32003, replies[10].Error.Code)
	big := s.raw(t)
	_ = big.WriteMessage(websocket.TextMessage, bytes.Repeat([]byte{' '}, httpBodyLimit+1))
	big.SetReadDeadline(time.Now().Add(3 * time.Second))
	_, _, err = big.ReadMessage()
	require.True(t, websocket.IsCloseError(err, websocket.CloseMessageTooBig), "%v", err)
}

func TestEthWSConnectionAfterHandshakeTimeout(t *testing.T) {
	const timeout = 100 * time.Millisecond
	original := wsHandshakeTimeout
	wsHandshakeTimeout = timeout
	t.Cleanup(func() { wsHandshakeTimeout = original })
	s := startWSTest(t, config.DefaultEthRPCConfig())
	require.Equal(t, timeout, s.server.ReadTimeout)
	require.Equal(t, timeout, s.server.WriteTimeout)
	c := s.raw(t)
	time.Sleep(2 * timeout)
	reply := wsExchange(t, c, `{"jsonrpc":"2.0","id":1,"method":"eth_accounts"}`)
	require.JSONEq(t, `{"jsonrpc":"2.0","id":1,"result":[]}`, string(reply))
}

func TestEthWSOrigins(t *testing.T) {
	for _, tc := range []struct {
		allowed []string
		origin  string
		accept  bool
	}{
		{nil, "", true}, {nil, "http://localhost", false}, {[]string{"https://app"}, "https://app", true},
		{[]string{"https://app"}, "https://elsewhere", false}, {[]string{"*"}, "https://elsewhere", true},
	} {
		t.Run(fmt.Sprint(tc.allowed, tc.origin), func(t *testing.T) {
			settings := config.DefaultEthRPCConfig()
			settings.WSAllowedOrigins = tc.allowed
			s := startWSTest(t, settings)
			header := http.Header{}
			if tc.origin != "" {
				header.Set("Origin", tc.origin)
			}
			c, resp, err := websocket.DefaultDialer.Dial(s.url, header)
			if tc.accept {
				require.NoError(t, err)
				c.Close()
			} else {
				require.Error(t, err)
				require.Equal(t, http.StatusForbidden, resp.StatusCode)
				resp.Body.Close()
			}
		})
	}
}

func TestEthWSConnectionAndSubscriptionLimits(t *testing.T) {
	settings := config.DefaultEthRPCConfig()
	settings.WSMaxOpenConnections, settings.WSMaxSubscriptionsPerConnection = 1, 1
	s := startWSTest(t, settings)
	plain, err := net.Dial("tcp", s.Addr().String())
	require.NoError(t, err)
	defer plain.Close()
	require.NoError(t, plain.SetDeadline(time.Now().Add(3*time.Second)))
	_, err = io.WriteString(plain, "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n")
	require.NoError(t, err)
	reader := bufio.NewReader(plain)
	response, err := http.ReadResponse(reader, nil)
	require.NoError(t, err)
	require.Equal(t, http.StatusBadRequest, response.StatusCode)
	_, err = io.Copy(io.Discard, response.Body)
	require.NoError(t, err)
	require.NoError(t, response.Body.Close())
	_, err = reader.ReadByte()
	require.ErrorIs(t, err, io.EOF)
	c := s.dial(t)
	dialer := websocket.Dialer{HandshakeTimeout: 3 * time.Second}
	_, response, err = dialer.Dial(s.url, nil)
	require.Error(t, err)
	require.NotNil(t, response)
	require.Equal(t, http.StatusServiceUnavailable, response.StatusCode)
	response.Body.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	heads := make(chan json.RawMessage)
	sub, err := c.EthSubscribe(ctx, heads, "newHeads")
	require.NoError(t, err)
	_, err = c.EthSubscribe(ctx, heads, "logs")
	require.ErrorContains(t, err, "subscription limit")
	var limitErr gethrpc.Error
	require.ErrorAs(t, err, &limitErr)
	require.Equal(t, -32005, limitErr.ErrorCode())
	for _, name := range []string{"syncing", "newPendingTransactions"} {
		_, err = c.EthSubscribe(ctx, heads, name)
		require.EqualError(t, err, fmt.Sprintf("no %q subscription in eth namespace", name))
	}
	sub.Unsubscribe()
	sub, err = c.EthSubscribe(ctx, heads, "logs")
	require.NoError(t, err)
	sub.Unsubscribe()
	for _, filter := range []map[string]any{{"topics": []any{nil, nil, nil, nil, nil}}, {"address": "bad"}} {
		_, err = c.EthSubscribe(ctx, heads, "logs", filter)
		var rpcErr gethrpc.Error
		require.ErrorAs(t, err, &rpcErr)
		require.Equal(t, -32602, rpcErr.ErrorCode())
	}
	c.Close()
	require.Eventually(t, func() bool { s.hub.mtx.Lock(); defer s.hub.mtx.Unlock(); return len(s.hub.clients) == 0 }, time.Second, time.Millisecond)
	s.dial(t)
}

func readWSValue[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for WebSocket event")
		var zero T
		return zero
	}
}

func TestEthWSNotificationsAndRecovery(t *testing.T) {
	httpHandler, f := ethTestRPCHandler(t)
	addr, topic := common.HexToAddress("0xab"), common.HexToHash("0xcd")
	filter := map[string]any{"address": []common.Address{addr}, "topics": []any{nil, []common.Hash{topic}}}
	f.blockHeight, f.appHeight = 13, 13
	f.blocks[13] = ethTestBlock(13)
	f.blocks[13].Block.Txs = f.blocks[12].Block.Txs
	f.govValues = map[int64][]byte{13: []byte(`{"blockGasLimit":"400","gasPrice":"1"}`)}
	f.txResults = make(map[int64][]*abci.ResponseDeliverTx)
	var blocks []map[string]json.RawMessage
	var wantLogs []json.RawMessage
	for h := int64(10); h <= 13; h++ {
		events := []abci.Event{
			ethReceiptLogEvent(&ethtypes.Log{Address: addr, Topics: []common.Hash{topic}}),
			ethReceiptLogEvent(&ethtypes.Log{Address: addr, Topics: []common.Hash{{}, topic}, Data: []byte{byte(h)}}),
			ethReceiptLogEvent(&ethtypes.Log{Topics: []common.Hash{{}, topic}}),
			ethReceiptLogEvent(&ethtypes.Log{Address: addr, Topics: []common.Hash{topic, topic}}),
		}
		f.txResults[h] = []*abci.ResponseDeliverTx{{Events: events}}
		tag := fmt.Sprintf("0x%x", h)
		filter["fromBlock"], filter["toBlock"] = tag, tag
		wantLogs = append(wantLogs, ethRequestLogs(t, httpHandler, filter)...)
		result := ethServerRequest(t, httpHandler, "eth_getBlockByNumber", fmt.Sprintf(`[%q,false]`, tag))
		var head map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(result.Result, &head))
		for _, key := range []string{"size", "transactions", "uncles", "totalDifficulty"} {
			delete(head, key)
		}
		for _, key := range []string{"baseFeePerGas", "withdrawalsRoot", "blobGasUsed", "excessBlobGas", "parentBeaconBlockRoot"} {
			head[key] = json.RawMessage("null")
		}
		gethHeader, err := json.Marshal(ethtypes.Header{})
		require.NoError(t, err)
		var keys map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(gethHeader, &keys))
		require.Len(t, head, len(keys))
		for key := range keys {
			require.Contains(t, head, key)
		}
		blocks = append(blocks, head)
	}
	require.Len(t, wantLogs, 8)
	s := startWSTest(t, config.DefaultEthRPCConfig())
	registration := readWSValue(t, s.bus.registered)
	var output bytes.Buffer
	s.hub.logger = log.NewTMJSONLoggerNoTS(&output)
	c := s.dial(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	heads, late := make(chan map[string]json.RawMessage, 8), make(chan map[string]json.RawMessage, 8)
	logs := make(chan json.RawMessage, 16)
	_, err := c.EthSubscribe(ctx, heads, "newHeads")
	require.NoError(t, err)
	filter["blockHash"], filter["toBlock"], filter["fromBlock"] = "ignored", false, 42
	_, err = c.EthSubscribe(ctx, logs, "logs", filter)
	require.NoError(t, err)
	s.height.Store(10)
	s.wake(t)
	require.Equal(t, blocks[0], readWSValue(t, heads))
	s.height.Store(11)
	_, err = c.EthSubscribe(ctx, late, "newHeads")
	require.NoError(t, err)
	// Hold the dispatcher's snapshot while the real one-item bus buffer overflows.
	func() {
		s.hub.mtx.Lock()
		defer s.hub.mtx.Unlock()
		s.height.Store(12)
		s.bus.failures.Store(2)
		for i := 0; i < 5; i++ {
			s.wake(t)
		}
		readWSValue(t, registration.Cancelled())
		require.ErrorIs(t, registration.Err(), pubsub.ErrOutOfCapacity)
	}()
	readWSValue(t, s.bus.registered)
	for _, want := range blocks[1:3] {
		require.Equal(t, want, readWSValue(t, heads))
	}
	require.Equal(t, blocks[2], readWSValue(t, late))
	for _, want := range wantLogs[:6] {
		require.Equal(t, want, readWSValue(t, logs))
	}
	// A later height on each stream exposes trailing duplicates from recovery.
	s.height.Store(13)
	s.wake(t)
	require.Equal(t, blocks[3], readWSValue(t, heads))
	require.Equal(t, blocks[3], readWSValue(t, late))
	for _, want := range wantLogs[6:] {
		require.Equal(t, want, readWSValue(t, logs))
	}
	require.Equal(t, 1, s.bus.NumClients())
	require.NoError(t, s.Shutdown())
	require.Equal(t, 1, strings.Count(output.String(), "resubscribe failed"))
	require.Equal(t, 1, strings.Count(output.String(), "subscription recovered"))
}

func TestEthWSUnreadableBlock(t *testing.T) {
	for _, failure := range []string{"missing block", "results error", "mismatch", "malformed log"} {
		t.Run(failure, func(t *testing.T) {
			_, f := ethTestRPCHandler(t)
			switch failure {
			case "missing block":
				delete(f.blocks, 10)
			case "results error":
				f.resultsError = errors.New("store unavailable")
			case "mismatch":
				f.txResults = map[int64][]*abci.ResponseDeliverTx{10: {}}
			case "malformed log":
				bad := ethReceiptLogEvent(&ethtypes.Log{})
				bad.Attributes[0].Value = []byte("bad")
				f.txResults = map[int64][]*abci.ResponseDeliverTx{10: {{Events: []abci.Event{ethReceiptLogEvent(&ethtypes.Log{}), bad}}}}
			}
			s := startWSTest(t, config.DefaultEthRPCConfig())
			var output bytes.Buffer
			s.hub.logger = log.NewTMJSONLoggerNoTS(&output)
			a, b := s.raw(t), s.raw(t)
			for i, c := range []*websocket.Conn{a, b} {
				name := []string{"newHeads", "logs"}[i]
				require.Contains(t, string(wsExchange(t, c, fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"eth_subscribe","params":[%q]}`, name))), `"result":"0x`)
			}
			s.height.Store(10)
			s.wake(t)
			for _, c := range []*websocket.Conn{a, b} {
				_, _, err := c.ReadMessage()
				require.True(t, websocket.IsCloseError(err, websocket.CloseAbnormalClosure), "%v", err)
			}
			s.wake(t)
			require.NoError(t, s.Shutdown())
			require.Equal(t, 1, strings.Count(output.String(), "WebSocket block unavailable"))
		})
	}
}

func TestEthWSFilterAddressLimit(t *testing.T) {
	httpHandler, _ := ethTestRPCHandler(t)
	s := startWSTest(t, config.DefaultEthRPCConfig())
	c := s.dial(t)
	addresses := make([]common.Address, 1001)
	for i := range addresses {
		addresses[i][18], addresses[i][19] = byte(i>>8), byte(i)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ch := make(chan json.RawMessage)
	filter := map[string]any{"address": addresses[:1000]}
	sub, err := c.EthSubscribe(ctx, ch, "logs", filter)
	require.NoError(t, err)
	sub.Unsubscribe()
	filter["address"] = addresses
	_, err = c.EthSubscribe(ctx, ch, "logs", filter)
	var rpcErr gethrpc.Error
	require.ErrorAs(t, err, &rpcErr)
	require.Equal(t, -32602, rpcErr.ErrorCode())
	require.Empty(t, ethRequestLogs(t, httpHandler, filter))
}

func TestEthWSFilterEntryBudget(t *testing.T) {
	_, f := ethTestRPCHandler(t)
	addresses := make([]common.Address, 1000)
	topics := make([]common.Hash, 500)
	for i := range addresses {
		addresses[i][18], addresses[i][19] = byte(i>>8), byte(i)
	}
	for i := range topics {
		topics[i][30], topics[i][31] = byte(i>>8), byte(i)
	}
	event := ethReceiptLogEvent(&ethtypes.Log{Address: addresses[0], Topics: []common.Hash{topics[0], topics[1]}})
	f.txResults = map[int64][]*abci.ResponseDeliverTx{10: {{Events: []abci.Event{event}}}}
	s := startWSTest(t, config.DefaultEthRPCConfig())
	c := s.dial(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	addressLogs, topicLogs := make(chan ethtypes.Log, 1), make(chan ethtypes.Log, 1)
	addressFilter := map[string]any{"address": addresses}
	addrSub, err := c.EthSubscribe(ctx, addressLogs, "logs", addressFilter)
	require.NoError(t, err)
	_, err = c.EthSubscribe(ctx, topicLogs, "logs", map[string]any{"topics": [][]common.Hash{topics, topics}})
	require.NoError(t, err)
	_, err = c.EthSubscribe(ctx, addressLogs, "logs", map[string]any{"address": addresses[0]})
	var limitErr gethrpc.Error
	require.ErrorAs(t, err, &limitErr)
	require.Equal(t, -32005, limitErr.ErrorCode())
	s.height.Store(10)
	s.wake(t)
	require.EqualValues(t, 10, readWSValue(t, addressLogs).BlockNumber)
	require.EqualValues(t, 10, readWSValue(t, topicLogs).BlockNumber)
	addrSub.Unsubscribe()
	_, err = c.EthSubscribe(ctx, addressLogs, "logs", addressFilter)
	require.NoError(t, err)
}

type wsUnsubscribeStore struct {
	*ethRPCFixture
	sub *gethrpc.ClientSubscription
}

func (s *wsUnsubscribeStore) LoadBlock(height int64) *tmtypes.Block {
	s.sub.Unsubscribe()
	return s.ethRPCFixture.LoadBlock(height)
}

func TestEthWSCatchUpStopsAfterUnsubscribe(t *testing.T) {
	_, f := ethTestRPCHandler(t)
	s := startWSTest(t, config.DefaultEthRPCConfig())
	sub, err := s.dial(t).EthSubscribe(context.Background(), make(chan json.RawMessage), "logs")
	require.NoError(t, err)
	f.env.BlockStore = &wsUnsubscribeStore{f, sub}
	// An empty catch-up loop over this gap would outlive the deadline.
	s.height.Store(1 << 40)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	s.hub.publish(ctx, 9)
	require.NoError(t, ctx.Err())
	require.Equal(t, []int64{10}, f.blockReads)
}

type wsPausedQuery struct {
	proxy.AppConnQuery
	started, resume chan struct{}
}

func (q *wsPausedQuery) QuerySync(req abci.RequestQuery) (*abci.ResponseQuery, error) {
	if req.Path == "account" {
		close(q.started)
		<-q.resume
	}
	return q.AppConnQuery.QuerySync(req)
}

func TestEthWSBatchSubscribeReplyBeforeLog(t *testing.T) {
	_, f := ethTestRPCHandler(t)
	f.txResults = map[int64][]*abci.ResponseDeliverTx{10: {{Events: []abci.Event{ethReceiptLogEvent(&ethtypes.Log{})}}}}
	gate := &wsPausedQuery{f, make(chan struct{}), make(chan struct{})}
	f.env.ProxyAppQuery = gate
	s := startWSTest(t, config.DefaultEthRPCConfig())
	c := s.raw(t)
	release := sync.OnceFunc(func() { close(gate.resume) })
	defer release()
	batch := fmt.Sprintf(`[{"jsonrpc":"2.0","id":1,"method":"eth_subscribe","params":["logs"]},{"jsonrpc":"2.0","id":2,"method":"eth_getCode","params":[%q]}]`, common.Address{}.Hex())
	require.NoError(t, c.WriteMessage(websocket.TextMessage, []byte(batch)))
	readWSValue(t, gate.started)
	s.height.Store(10)
	require.Equal(t, int64(10), s.hub.publish(context.Background(), 9))
	release()
	require.NoError(t, c.SetReadDeadline(time.Now().Add(3*time.Second)))
	var replies []ethServerTestResponse
	require.NoError(t, c.ReadJSON(&replies))
	require.Len(t, replies, 2)
	require.Nil(t, replies[0].Error)
	var event struct {
		Params struct {
			Subscription json.RawMessage
			Result       ethtypes.Log
		}
	}
	require.NoError(t, c.ReadJSON(&event))
	require.Equal(t, replies[0].Result, event.Params.Subscription)
	require.EqualValues(t, 10, event.Params.Result.BlockNumber)
}

func TestEthWSOversizedBatchSubscription(t *testing.T) {
	accepted := make(chan *websocket.Conn, 1)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var upgrade websocket.Upgrader
		socket, err := upgrade.Upgrade(w, r, nil)
		if err == nil {
			accepted <- socket
		}
	}))
	defer listener.Close()
	raw, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(listener.URL, "http"), nil)
	require.NoError(t, err)
	defer raw.Close()
	hub := newWSHub(nil, log.NewNopLogger())
	hub.latest = func() (int64, error) { return 9, nil }
	client := newWSClient(context.Background(), readWSValue(t, accepted), hub, 1)
	defer client.close()
	server, err := newEthRPCServer()
	require.NoError(t, err)
	server.SetBatchLimits(batchItemLimit, 1) // The subscription ID itself crosses the limit.
	require.NoError(t, server.RegisterName("eth", &wsAPI{client}))
	gateClosedEarly := make(chan bool, 1)
	encode := func(v any, isError bool) error {
		err := client.encode(v, isError)
		if isError {
			// geth cannot register the subscription until this write returns.
			client.mtx.Lock()
			select {
			case <-client.frame.done:
				gateClosedEarly <- true
			default:
				gateClosedEarly <- false
			}
			client.mtx.Unlock()
		}
		return err
	}
	done := make(chan struct{})
	go func() {
		server.ServeCodec(gethrpc.NewFuncCodec(wsCodecConn{client}, encode, client.decode), 0)
		close(done)
	}()
	defer func() { server.Stop(); readWSValue(t, done) }()
	const batch = `[{"jsonrpc":"2.0","id":1,"method":"eth_subscribe","params":["newHeads"]},{"jsonrpc":"2.0","id":2,"method":"eth_accounts"}]`
	var replies []ethServerTestResponse
	require.NoError(t, json.Unmarshal(wsExchange(t, raw, batch), &replies))
	require.Len(t, replies, 2)
	require.Nil(t, replies[0].Error)
	require.NotNil(t, replies[1].Error)
	require.Equal(t, -32003, replies[1].Error.Code)
	require.False(t, readWSValue(t, gateClosedEarly))
	unsubscribe := fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"eth_unsubscribe","params":[%s]}`, replies[0].Result)
	require.JSONEq(t, `{"jsonrpc":"2.0","id":3,"result":true}`, string(wsExchange(t, raw, unsubscribe)))
}

func TestEthWSSilentSubscribeAndUnsubscribe(t *testing.T) {
	ethTestRPCHandler(t)
	s := startWSTest(t, config.DefaultEthRPCConfig())
	c := s.raw(t)
	require.NoError(t, c.WriteMessage(websocket.TextMessage, []byte(`{"jsonrpc":"2.0","method":"eth_subscribe","params":["newHeads"]}`)))
	const accounts = `{"jsonrpc":"2.0","id":7,"method":"eth_accounts"}`
	require.JSONEq(t, `{"jsonrpc":"2.0","id":7,"result":[]}`, string(wsExchange(t, c, accounts)))
	var event struct {
		Params struct {
			Subscription string
			Result       struct{ Number hexutil.Uint64 }
		}
	}
	s.height.Store(10)
	s.wake(t)
	require.NoError(t, c.ReadJSON(&event))
	require.NotEmpty(t, event.Params.Subscription)
	require.EqualValues(t, 10, event.Params.Result.Number)
	unsubscribe := fmt.Sprintf(`{"jsonrpc":"2.0","id":8,"method":"eth_unsubscribe","params":[%q]}`, event.Params.Subscription)
	require.JSONEq(t, `{"jsonrpc":"2.0","id":8,"result":true}`, string(wsExchange(t, c, unsubscribe)))
	var next struct{ Result string }
	require.NoError(t, json.Unmarshal(wsExchange(t, c, `{"jsonrpc":"2.0","id":9,"method":"eth_subscribe","params":["newHeads"]}`), &next))
	require.NotEmpty(t, next.Result)
	require.NotEqual(t, event.Params.Subscription, next.Result)
	s.height.Store(12)
	s.wake(t)
	for _, height := range []int{11, 12} {
		require.NoError(t, c.ReadJSON(&event))
		require.Equal(t, next.Result, event.Params.Subscription)
		require.EqualValues(t, height, event.Params.Result.Number)
	}
}

func TestEthWSHeaderFailure(t *testing.T) {
	_, f := ethTestRPCHandler(t)
	f.govValues = map[int64][]byte{10: []byte("{}")}
	event := ethReceiptLogEvent(&ethtypes.Log{})
	f.txResults = map[int64][]*abci.ResponseDeliverTx{10: {{Events: []abci.Event{event}}}, 11: {{Events: []abci.Event{event}}}}
	s := startWSTest(t, config.DefaultEthRPCConfig())
	heads, logs := s.raw(t), s.dial(t)
	require.Contains(t, string(wsExchange(t, heads, `{"jsonrpc":"2.0","id":1,"method":"eth_subscribe","params":["newHeads"]}`)), `"result":"0x`)
	ch := make(chan ethtypes.Log, 2)
	_, err := logs.EthSubscribe(context.Background(), ch, "logs")
	require.NoError(t, err)
	s.height.Store(11)
	s.wake(t)
	_, _, err = heads.ReadMessage()
	require.True(t, websocket.IsCloseError(err, websocket.CloseAbnormalClosure), "%v", err)
	for _, height := range []int{10, 11} {
		require.EqualValues(t, height, readWSValue(t, ch).BlockNumber)
	}
}

func TestEthWSManyLogs(t *testing.T) {
	_, f := ethTestRPCHandler(t)
	event := ethReceiptLogEvent(&ethtypes.Log{})
	events := make([]abci.Event, ethMaxQueryLogs)
	for i := range events {
		events[i] = event
	}
	f.txResults = map[int64][]*abci.ResponseDeliverTx{10: {{Events: events}}}
	s := startWSTest(t, config.DefaultEthRPCConfig())
	c := s.dial(t)
	ch := make(chan ethtypes.Log, 32)
	_, err := c.EthSubscribe(context.Background(), ch, "logs")
	require.NoError(t, err)
	s.height.Store(10)
	s.wake(t)
	for i := range events {
		event := readWSValue(t, ch)
		require.EqualValues(t, 10, event.BlockNumber)
		require.EqualValues(t, i, event.Index)
	}
}

func TestEthWSQueueByteBudget(t *testing.T) {
	s := startWSTest(t, config.DefaultEthRPCConfig())
	client := newWSClient(context.Background(), s.raw(t), s.hub, 1)
	defer client.close()
	sub := &wsSubscription{sub: &gethrpc.Subscription{}, client: client}
	first := json.RawMessage("0")
	second := make([]byte, wsQueueBytes-2*wsQueueItemOverhead-len(first))
	require.True(t, client.enqueue(sub, first))
	require.True(t, client.enqueue(sub, second))
	require.Equal(t, wsQueueBytes, client.queuedBytes)
	require.NoError(t, client.ctx.Err())

	require.False(t, client.enqueue(sub, first))
	require.ErrorIs(t, client.ctx.Err(), context.Canceled)
	require.ErrorIs(t, client.socket.SetReadDeadline(time.Now()), net.ErrClosed)
}

func TestEthWSSlowClient(t *testing.T) {
	_, f := ethTestRPCHandler(t)
	event := ethReceiptLogEvent(&ethtypes.Log{Data: make([]byte, 64<<10)})
	// Each block fits comfortably in the queue. Advance only after the reader drains it.
	f.blockHeight, f.appHeight = 73, 73
	f.txResults = make(map[int64][]*abci.ResponseDeliverTx)
	tx := ethEncodeTrx(t, ethTestTrx())
	for h := int64(10); h <= f.blockHeight; h++ {
		f.blocks[h] = ethTestBlock(h)
		f.blocks[h].Block.Txs = tmtypes.Txs{tx}
		f.txResults[h] = []*abci.ResponseDeliverTx{{Events: []abci.Event{event, event, event, event}}}
	}
	s := startWSTest(t, config.DefaultEthRPCConfig())
	slow := s.raw(t)
	require.NoError(t, slow.UnderlyingConn().(*net.TCPConn).SetReadBuffer(4096))
	const subscribe = `{"jsonrpc":"2.0","id":1,"method":"eth_subscribe","params":["logs"]}`
	require.Contains(t, string(wsExchange(t, slow, subscribe)), `"result":"0x`)
	s.hub.mtx.Lock()
	var disconnected <-chan struct{}
	for c := range s.hub.clients {
		disconnected = c.ctx.Done()
	}
	s.hub.mtx.Unlock()
	fast := s.raw(t)
	require.Contains(t, string(wsExchange(t, fast, subscribe)), `"result":"0x`)
	advance := func(h int64) {
		s.height.Store(h)
		s.wake(t)
		require.NoError(t, fast.SetReadDeadline(time.Now().Add(3*time.Second)))
		for range f.txResults[h][0].Events {
			_, body, err := fast.ReadMessage()
			require.NoError(t, err)
			require.True(t, bytes.Contains(body, []byte(fmt.Sprintf(`"blockNumber":"0x%x"`, h))))
		}
	}
	for h := int64(10); h < f.blockHeight; h++ {
		advance(h)
		select {
		case <-disconnected:
			advance(h + 1)
			return
		default:
		}
	}
	t.Fatal("non-reading subscriber remained connected")
}

func TestEthWSShutdownWithPendingBroadcast(t *testing.T) {
	_, fixture := ethTestRPCHandler(t)
	pool := &pendingBroadcast{callback: make(chan func(*abci.Response), 1)}
	fixture.env.Mempool = pool
	tx := ethSignRawTestTx(t, ethRawTestLegacyTx(), ethtypes.NewEIP155Signer(new(big.Int).SetBytes(fixture.chainIDValue)))
	s := startWSTest(t, config.DefaultEthRPCConfig())
	c := s.raw(t)
	body := `{"jsonrpc":"2.0","id":1,"method":"eth_sendRawTransaction","params":` + ethRawTestParams(t, tx) + `}`
	require.NoError(t, c.WriteMessage(websocket.TextMessage, []byte(body)))
	callback := readWSValue(t, pool.callback)
	defer callback(abci.ToResponseCheckTx(abci.ResponseCheckTx{}))
	require.NoError(t, c.Close())
	require.NoError(t, s.Shutdown())
}

func TestEthWSBindSubscribeTimeout(t *testing.T) {
	settings := config.DefaultEthRPCConfig()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	settings.WSListenAddress = ln.Addr().String()
	require.NoError(t, ln.Close())

	// The unstarted bus cannot accept a subscription until the attempt times out.
	bus := tmtypes.NewEventBus()
	done := make(chan error, 1)
	go func() {
		server, err := BindWSServer(settings, bus, log.NewNopLogger())
		if server != nil {
			server.Shutdown()
		}
		done <- err
	}()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(8 * time.Second):
		require.NoError(t, bus.Start())
		defer bus.Stop()
		<-done
		t.Fatal("bind did not time out")
	}
	require.Zero(t, bus.NumClients())
	ln, err = net.Listen("tcp", settings.WSListenAddress)
	require.NoError(t, err)
	require.NoError(t, ln.Close())
}

func TestEthWSServeFailure(t *testing.T) {
	for _, withHTTP := range []bool{false, true} {
		t.Run(fmt.Sprintf("http=%t", withHTTP), func(t *testing.T) {
			bus := tmtypes.NewEventBus()
			require.NoError(t, bus.Start())
			t.Cleanup(func() { require.NoError(t, bus.Stop()) })
			settings := config.DefaultEthRPCConfig()
			settings.WSListenAddress = "127.0.0.1:0"
			ws, err := BindWSServer(settings, bus, log.NewNopLogger())
			require.NoError(t, err)
			servers := &Servers{WS: ws}
			t.Cleanup(func() { require.NoError(t, servers.Shutdown()) })
			if withHTTP {
				settings.ListenAddress = "127.0.0.1:0"
				servers.HTTP, err = BindHTTPServer(settings)
				require.NoError(t, err)
			}
			require.Equal(t, 1, bus.NumClients())
			done := make(chan error, 1)
			go func() { done <- servers.Serve() }()
			require.NoError(t, ws.listener.Close())
			require.ErrorIs(t, readWSValue(t, done), net.ErrClosed)
			require.Zero(t, bus.NumClients())
		})
	}
}

func TestEthWSShutdown(t *testing.T) {
	s := startWSTest(t, config.DefaultEthRPCConfig())
	raw := s.raw(t)
	c := s.dial(t)
	sub, err := c.EthSubscribe(context.Background(), make(chan json.RawMessage), "newHeads")
	require.NoError(t, err)
	require.NoError(t, s.Shutdown())
	require.Zero(t, s.bus.NumClients())
	require.Error(t, readWSValue(t, sub.Err()))
	_, _, err = raw.ReadMessage()
	require.Error(t, err)
	c.Close()
	stacks := make([]byte, 1<<20)
	n := runtime.Stack(stacks, true)
	for _, worker := range []string{"eth.(*wsClient).", "eth.(*wsHub).run(", "rpc.(*Server).ServeCodec("} {
		require.NotContains(t, string(stacks[:n]), worker)
	}
	disabled, err := BindWSServer(config.DefaultEthRPCConfig(), nil, nil)
	require.NoError(t, err)
	require.Nil(t, disabled)
}
