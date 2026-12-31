package eth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	gethrpc "github.com/ethereum/go-ethereum/rpc"
	tmlog "github.com/tendermint/tendermint/libs/log"
	"github.com/tendermint/tendermint/libs/pubsub"
	tmrpccore "github.com/tendermint/tendermint/rpc/core"
	tmrpctypes "github.com/tendermint/tendermint/rpc/jsonrpc/types"
	tmtypes "github.com/tendermint/tendermint/types"
)

type wsHub struct {
	serving    atomic.Bool
	mtx        sync.Mutex
	height     int64 // Last height covered by the dispatcher, -1 until initialized.
	clients    map[*wsClient]struct{}
	bus        tmtypes.EventBusSubscriber
	subscriber string
	logger     tmlog.Logger
	latest     func() (int64, error)
}

func newWSHub(bus tmtypes.EventBusSubscriber, logger tmlog.Logger) *wsHub {
	return &wsHub{
		height:     -1,
		bus:        bus,
		subscriber: "eth-ws-" + string(gethrpc.NewID()),
		logger:     logger,
		clients:    make(map[*wsClient]struct{}),
		latest:     wsLatestHeight,
	}
}

func wsLatestHeight() (height int64, err error) {
	defer recoverError(&err, "read committed state")
	return ethLatestHeight(ethTMContext())
}

func wsGenesisStartHeight() (first int64, err error) {
	defer recoverError(&err, "confirm genesis start height")
	ctx := ethTMContext()
	initial, err := ethLogInitialHeight(ctx)
	if err != nil {
		return 0, err
	}
	first = max(1, initial)
	latest, err := tmrpccore.Block(ctx, nil)
	if err != nil {
		return 0, err
	}
	// The first block can reach the store before the application commits it.
	if latest.Block != nil && latest.Block.Height > first {
		return 0, errors.New("committed height unavailable")
	}
	return first, nil
}

func (h *wsHub) subscribe(ctx context.Context) (tmtypes.Subscription, error) {
	return h.bus.Subscribe(ctx, h.subscriber, tmtypes.EventQueryNewBlock, 1)
}

func (h *wsHub) unsubscribe(ctx context.Context) {
	err := h.bus.Unsubscribe(ctx, h.subscriber, tmtypes.EventQueryNewBlock)
	if err != nil && !errors.Is(err, pubsub.ErrSubscriptionNotFound) && ctx.Err() == nil {
		h.logger.Error("WebSocket event bus unsubscribe failed", "error", err)
	}
}

func (h *wsHub) run(ctx context.Context, sub tmtypes.Subscription) {
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		h.unsubscribe(cleanup)
	}()
	var retry <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case msg := <-sub.Out():
			event, ok := msg.Data().(tmtypes.EventDataNewBlock)
			if ok && event.Block != nil && h.publish(ctx, event.Block.Height) {
				retry = nil
			}
			continue
		case <-sub.Cancelled():
			sub = h.resubscribe(ctx)
			if sub == nil {
				return
			}
		case <-retry:
		}
		h.mtx.Lock()
		known := h.height
		h.mtx.Unlock()
		// Subscribers can miss blocks only after Serve starts and a height is established.
		if !h.serving.Load() || known < 0 {
			continue
		}
		height, err := h.latest()
		if err == nil && height < known {
			err = fmt.Errorf("committed height %d below dispatcher height %d", height, known)
		}
		if err != nil {
			if retry == nil {
				h.logger.Error("WebSocket committed height unavailable", "error", err)
			}
			retry = time.After(100 * time.Millisecond)
			continue
		}
		retry = nil
		h.publish(ctx, height)
	}
}

func (h *wsHub) resubscribe(ctx context.Context) tmtypes.Subscription {
	// The bus retains the client/query registration after an overflow.
	h.unsubscribe(ctx)
	failing := false
	for ctx.Err() == nil {
		sub, err := h.subscribe(ctx)
		if err == nil {
			if failing {
				h.logger.Info("WebSocket event bus subscription recovered")
			}
			return sub
		}
		if !failing && ctx.Err() == nil {
			h.logger.Error("WebSocket event bus resubscribe failed", "error", err)
			failing = true
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(100 * time.Millisecond):
		}
	}
	return nil
}

type wsSubscription struct {
	sub    *gethrpc.Subscription
	client *wsClient
	filter *ethLogFilter
	first  uint64
	ready  <-chan struct{}
}

func (s *wsSubscription) active() bool {
	select {
	case <-s.sub.Err():
		return false
	case <-s.client.ctx.Done():
		return false
	default:
		return true
	}
}

func (h *wsHub) snapshot(height int64) ([]*wsSubscription, int64, bool) {
	h.mtx.Lock()
	defer h.mtx.Unlock()
	last := h.height
	if height <= last || height <= 0 {
		return nil, last, false
	}
	// Subscribers added after this snapshot start with the next range.
	h.height = height
	var subs []*wsSubscription
	for c := range h.clients {
		c.mtx.Lock()
		for _, s := range c.subscriptions {
			if s.active() {
				subs = append(subs, s)
			}
		}
		c.mtx.Unlock()
	}
	return subs, last, true
}

func (h *wsHub) publish(ctx context.Context, latest int64) bool {
	subs, height, advanced := h.snapshot(latest)
	for height < latest && ctx.Err() == nil {
		height++
		skipTo := latest
		var heads, logs []*wsSubscription
		for _, s := range subs {
			if !s.active() {
				continue
			}
			if uint64(height) < s.first {
				skipTo = min(skipTo, int64(s.first-1))
				continue
			}
			if s.filter == nil {
				heads = append(heads, s)
			} else {
				logs = append(logs, s)
			}
		}
		if len(heads)+len(logs) == 0 {
			// Skip through the last unwanted height, or the end of the range.
			height = skipTo
			continue
		}
		if err := h.publishWSBlock(ctx, height, heads, logs); err != nil && ctx.Err() == nil {
			h.logger.Error("WebSocket block unavailable", "height", height, "error", err)
			closeWSSubscriptions(heads)
			closeWSSubscriptions(logs)
		}
	}
	return advanced
}

// Shadow the body-only fields while retaining the HTTP header's exact encodings.
type wsHeader struct {
	*ethBlock
	Transactions    *struct{} `json:"transactions,omitempty"`
	Uncles          *struct{} `json:"uncles,omitempty"`
	Size            *struct{} `json:"size,omitempty"`
	TotalDifficulty *struct{} `json:"totalDifficulty,omitempty"`
	// geth encodes unused fork-specific header fields as null.
	BaseFee               *hexutil.Big    `json:"baseFeePerGas"`
	WithdrawalsRoot       *common.Hash    `json:"withdrawalsRoot"`
	BlobGasUsed           *hexutil.Uint64 `json:"blobGasUsed"`
	ExcessBlobGas         *hexutil.Uint64 `json:"excessBlobGas"`
	ParentBeaconBlockRoot *common.Hash    `json:"parentBeaconBlockRoot"`
}

func closeWSSubscriptions(subs []*wsSubscription) {
	for _, s := range subs {
		if s.active() {
			s.client.close()
		}
	}
}

func wsHeaderPayload(ctx *tmrpctypes.Context, height int64, block *ethBlock) (payload []byte, err error) {
	defer recoverError(&err, "publish block %d", height)
	params, err := ethGovParams(ctx, height)
	if err != nil {
		return nil, err
	}
	block.GasLimit = hexutil.Uint64(params.blockGasLimit)
	return json.Marshal(wsHeader{ethBlock: block})
}

func (h *wsHub) publishWSBlock(ctx context.Context, height int64, heads, logs []*wsSubscription) (err error) {
	defer recoverError(&err, "publish block %d", height)
	tmctx := &tmrpctypes.Context{HTTPReq: (&http.Request{}).WithContext(ctx)}
	block, err := tmrpccore.Block(tmctx, &height)
	if err != nil {
		return err
	}
	results, err := readEthBlockResults(tmctx, height)
	if err != nil {
		return err
	}
	if results == nil || results.Height != height {
		return fmt.Errorf(ethBlockResultsMismatch, height)
	}
	if err := validateEthLogBlock(height, block, results); err != nil {
		return err
	}
	// Validate every event and transaction hash before publishing any part of this height.
	formatted, err := formatEthBlock(block, results, 0, nil, false)
	if err != nil {
		return err
	}
	if len(heads) > 0 {
		payload, err := wsHeaderPayload(tmctx, height, formatted)
		if err != nil {
			h.logger.Error("WebSocket header unavailable", "height", height, "error", err)
			closeWSSubscriptions(heads)
		} else {
			for _, s := range heads {
				s.client.enqueue(s, payload)
			}
		}
	}
	if len(logs) == 0 {
		return nil
	}
	hashes := formatted.Transactions.([]common.Hash)
	// Stream the validated results from the same read, retaining only one encoded log.
	return ethVisitBlockLogs(ctx, height, results.TxsResults, 0, func(event *ethtypes.Log) error {
		event.BlockHash, event.TxHash = formatted.Hash, hashes[event.TxIndex]
		var payload []byte
		for _, s := range logs {
			if !s.active() || !s.filter.matches(event) {
				continue
			}
			if payload == nil {
				encoded, err := event.MarshalJSON()
				if err != nil {
					return err
				}
				payload = encoded
			}
			s.client.enqueue(s, payload)
		}
		return nil
	})
}

type wsNotification struct {
	sub     *wsSubscription
	payload json.RawMessage
}

func (n wsNotification) size() int { return len(n.payload) + wsQueueItemOverhead }

func (c *wsClient) prune() {
	removed := false
	for id, s := range c.subscriptions {
		if !s.active() {
			delete(c.subscriptions, id)
			c.filterEntries -= wsFilterEntries(s.filter)
			removed = true
		}
	}
	if !removed {
		return
	}
	kept := c.queue[:0]
	c.queuedBytes = 0
	for _, n := range c.queue {
		if n.sub.active() {
			kept = append(kept, n)
			c.queuedBytes += n.size()
		}
	}
	clear(c.queue[len(kept):])
	c.queue = kept
}

func (c *wsClient) enqueue(s *wsSubscription, payload json.RawMessage) {
	c.mtx.Lock()
	if !s.active() {
		c.mtx.Unlock()
		return
	}
	n := wsNotification{
		sub:     s,
		payload: payload,
	}
	if n.size() > wsQueueBytes-c.queuedBytes {
		c.mtx.Unlock()
		c.close()
		return
	}
	c.queue = append(c.queue, n)
	c.queuedBytes += n.size()
	c.mtx.Unlock()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

func (c *wsClient) deliver() {
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-c.wake:
		}
		for {
			c.mtx.Lock()
			if len(c.queue) == 0 {
				c.mtx.Unlock()
				break
			}
			n := c.queue[0]
			c.queue[0] = wsNotification{}
			c.queue = c.queue[1:]
			c.queuedBytes -= n.size()
			c.mtx.Unlock()
			// A batch may create subscriptions well before its reply reaches the wire.
			select {
			case <-c.ctx.Done():
				return
			case <-n.sub.sub.Err():
				continue
			case <-n.sub.ready:
			}
			c.writeMtx.Lock()
			if n.sub.active() {
				// Subscription IDs are hex quantities and the payload is already validated JSON.
				prefix := []byte(`{"jsonrpc":"2.0","method":"eth_subscription","params":{"subscription":"` + string(n.sub.sub.ID) + `","result":`)
				_ = c.write(prefix, n.payload, []byte("}}"))
			}
			c.writeMtx.Unlock()
		}
	}
}
