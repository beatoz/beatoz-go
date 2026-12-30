package eth

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	gethrpc "github.com/ethereum/go-ethereum/rpc"
	"github.com/gorilla/websocket"
)

const (
	wsWriteTimeout       = 5 * time.Second
	wsPingInterval       = 30 * time.Second
	wsPongTimeout        = 2 * wsPingInterval
	wsQueueBytes         = 4 << 20
	wsQueueItemOverhead  = 64 // Queue entry and slice allocation overhead.
	wsMaxFilterAddresses = 1000
	wsMaxFilterEntries   = 2000
)

type wsFrame struct {
	done             chan struct{}
	silent           bool
	hasSubscriptions bool
}

type wsClient struct {
	socket   *websocket.Conn
	hub      *wsHub
	limit    int
	ctx      context.Context
	cancel   context.CancelFunc
	writeMtx sync.Mutex
	// mtx protects the current request, its subscriptions and the notification queue.
	mtx           sync.Mutex
	frame         *wsFrame
	subscriptions map[gethrpc.ID]*wsSubscription
	filterEntries int
	queue         []wsNotification
	queuedBytes   int
	wake          chan struct{}
}

func newWSClient(parent context.Context, conn *websocket.Conn, hub *wsHub, limit int) *wsClient {
	ctx, cancel := context.WithCancel(parent)
	return &wsClient{
		socket:        conn,
		hub:           hub,
		limit:         limit,
		ctx:           ctx,
		cancel:        cancel,
		subscriptions: make(map[gethrpc.ID]*wsSubscription),
		wake:          make(chan struct{}, 1),
	}
}

func (c *wsClient) close() {
	c.cancel()
	c.socket.Close()
}

func (c *wsClient) serve() {
	defer c.close()
	server, err := newEthRPCServer()
	if err != nil {
		c.hub.logger.Error("WebSocket RPC setup failed", "error", err)
		return
	}
	defer server.Stop()
	if err := server.RegisterName("eth", &wsAPI{c}); err != nil {
		c.hub.logger.Error("WebSocket subscription setup failed", "error", err)
		return
	}
	c.socket.SetReadLimit(httpBodyLimit)
	c.socket.SetReadDeadline(time.Now().Add(wsPongTimeout))
	c.socket.SetPongHandler(func(string) error { return c.socket.SetReadDeadline(time.Now().Add(wsPongTimeout)) })
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		c.deliver()
	}()
	go func() {
		defer wg.Done()
		c.ping()
	}()
	server.ServeCodec(gethrpc.NewFuncCodec(wsCodecConn{c}, c.encode, c.decode), 0)
	c.close()
	wg.Wait()
	// A dispatcher snapshot can still reference this disconnected client.
	c.mtx.Lock()
	c.queue = nil
	c.subscriptions = nil
	c.filterEntries = 0
	c.queuedBytes = 0
	c.mtx.Unlock()
}

func (c *wsClient) ping() {
	timer := time.NewTicker(wsPingInterval)
	defer timer.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-timer.C:
			if err := c.socket.WriteControl(websocket.PingMessage, nil, time.Now().Add(wsWriteTimeout)); err != nil {
				c.close()
				return
			}
		}
	}
}

type wsCodecConn struct{ client *wsClient }

func (conn wsCodecConn) Close() error { conn.client.close(); return nil }

// All data writes install their deadline while holding writeMtx.
func (wsCodecConn) SetWriteDeadline(time.Time) error { return nil }

func (c *wsClient) write(parts ...[]byte) error {
	c.socket.SetWriteDeadline(time.Now().Add(wsWriteTimeout))
	writer, err := c.socket.NextWriter(websocket.TextMessage)
	if err == nil {
		for _, part := range parts {
			if _, err = writer.Write(part); err != nil {
				break
			}
		}
		if err == nil {
			err = writer.Close()
		}
	}
	if err != nil {
		c.close()
	}
	return err
}

func (c *wsClient) encode(v any, _ bool) error {
	c.writeMtx.Lock()
	defer c.writeMtx.Unlock()
	c.mtx.Lock()
	frame := c.frame
	c.prune()
	c.mtx.Unlock()
	if frame != nil && !frame.hasSubscriptions {
		defer close(frame.done)
	}
	if frame != nil && frame.silent {
		return nil
	}
	data, err := json.Marshal(v)
	if err != nil {
		c.close()
		return err
	}
	return c.write(data)
}

func (c *wsClient) decode(v any) error {
	// One running frame plus one read-ahead frame bounds pipelined request memory.
	for {
		_, data, err := c.socket.ReadMessage()
		if err != nil {
			c.cancel()
			return err
		}
		c.mtx.Lock()
		previous := c.frame
		c.mtx.Unlock()
		if previous != nil {
			select {
			case <-previous.done:
			case <-c.ctx.Done():
				return io.EOF
			}
		}
		c.mtx.Lock()
		c.frame = nil
		c.mtx.Unlock()
		if id, msg := requestLimits(data); msg != "" {
			reply, err := requestLimitResponse(id, msg)
			if err != nil {
				return err
			}
			c.writeMtx.Lock()
			err = c.write(reply)
			c.writeMtx.Unlock()
			if err != nil {
				return err
			}
			continue
		}
		var raw json.RawMessage
		if err := json.NewDecoder(bytes.NewReader(data)).Decode(&raw); err != nil {
			return err
		}
		raw, silent := wsRequestFrame(raw)
		if raw == nil {
			continue
		}
		c.mtx.Lock()
		c.frame = &wsFrame{done: make(chan struct{}), silent: silent}
		c.mtx.Unlock()
		*(v.(*json.RawMessage)) = raw
		return nil
	}
}

// geth has no completion callback for a notification-only frame. Give its last
// call a private ID and consume the reply locally before admitting another frame.
func wsRequestFrame(raw json.RawMessage) (json.RawMessage, bool) {
	batch := raw[0] == '['
	var items []json.RawMessage
	if batch {
		_ = json.Unmarshal(raw, &items)
	} else {
		items = []json.RawMessage{raw}
	}
	if len(items) == 0 {
		return raw, false
	}
	last := -1
	for i, item := range items {
		var msg struct {
			Version            string `json:"jsonrpc"`
			Method             string
			ID, Params, Result json.RawMessage
			Error              *struct{}
		}
		_ = json.Unmarshal(item, &msg)
		if msg.Version == "2.0" {
			if msg.Method != "" && msg.ID == nil {
				if !strings.HasSuffix(msg.Method, "_subscription") {
					last = i
				}
				continue
			}
			if msg.Method == "" && len(msg.ID) > 0 && msg.ID[0] != '{' && msg.ID[0] != '[' && msg.Params == nil && (msg.Result != nil || msg.Error != nil) {
				continue
			}
		}
		return raw, false
	}
	if last < 0 {
		return nil, false
	}
	item := items[last]
	items[last] = append(append(json.RawMessage(nil), item[:len(item)-1]...), `, "id":0}`...)
	if !batch {
		return items[last], true
	}
	raw, _ = json.Marshal(items)
	return raw, true
}

type wsAPI struct{ c *wsClient }

// Log scans and pending broadcasts use the connection context so they stop on
// disconnect. Geth waits for active calls before cancelling their call contexts.
func (api *wsAPI) GetLogs(_ context.Context, filter ethLogFilter) ([]*ethtypes.Log, error) {
	return (&ethAPI{}).GetLogs(api.c.ctx, filter)
}

func (api *wsAPI) SendRawTransaction(_ context.Context, data hexutil.Bytes) (common.Hash, error) {
	return (&ethAPI{}).SendRawTransaction(api.c.ctx, data)
}

func (api *wsAPI) NewHeads(ctx context.Context) (*gethrpc.Subscription, error) {
	return api.add(ctx, nil)
}

type wsLogFilter struct {
	Addresses wsLogAddresses `json:"address"`
	Topics    ethLogTopics   `json:"topics"`
}

type wsLogAddresses ethLogAddresses

func (addresses *wsLogAddresses) UnmarshalJSON(data []byte) error {
	return (*ethLogAddresses)(addresses).decode(data, wsMaxFilterAddresses)
}

func (api *wsAPI) Logs(ctx context.Context, filter *wsLogFilter) (*gethrpc.Subscription, error) {
	var f ethLogFilter
	if filter != nil {
		f.Addresses, f.Topics = ethLogAddresses(filter.Addresses), filter.Topics
	}
	return api.add(ctx, &f)
}

func wsFilterEntries(filter *ethLogFilter) int {
	if filter == nil {
		return 0
	}
	entries := len(filter.Addresses)
	for _, topics := range filter.Topics {
		entries += len(topics)
	}
	return entries
}

func (api *wsAPI) add(ctx context.Context, filter *ethLogFilter) (*gethrpc.Subscription, error) {
	c := api.c
	// Serialize the start-height sample with the dispatcher's subscriber snapshot.
	c.hub.mtx.Lock()
	defer c.hub.mtx.Unlock()
	c.mtx.Lock()
	c.prune()
	atLimit := len(c.subscriptions) >= c.limit
	entries := wsFilterEntries(filter)
	overBudget := entries > wsMaxFilterEntries-c.filterEntries
	c.mtx.Unlock()
	if err := c.ctx.Err(); err != nil {
		return nil, err
	}
	if atLimit {
		return nil, ethLimitExceeded("subscription limit reached")
	}
	if overBudget {
		return nil, ethLimitExceeded("subscription filters exceed the limit of %d entries per connection", wsMaxFilterEntries)
	}
	latest, err := c.hub.latest()
	if err != nil {
		return nil, err
	}
	first := latest + 1
	if latest == 0 {
		initial, err := ethLogInitialHeight(ethTMContext())
		if err != nil {
			return nil, err
		}
		first = max(first, initial)
	}
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if err := c.ctx.Err(); err != nil {
		return nil, err
	}
	frame := c.frame
	if !frame.hasSubscriptions {
		// An oversized batch writes its reply before registering subscriptions.
		// Its call context ends after registration and the final write.
		frame.hasSubscriptions = true
		context.AfterFunc(ctx, func() { close(frame.done) })
	}
	n, _ := gethrpc.NotifierFromContext(ctx)
	sub := n.CreateSubscription()
	c.subscriptions[sub.ID] = &wsSubscription{sub: sub, first: first, client: c, filter: filter, ready: frame.done}
	c.filterEntries += entries
	return sub, nil
}
