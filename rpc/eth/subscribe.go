package eth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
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
	mtx        sync.Mutex
	clients    map[*wsClient]struct{}
	bus        tmtypes.EventBusSubscriber
	subscriber string
	logger     tmlog.Logger
	latest     func() (int64, error)
}

func newWSHub(bus tmtypes.EventBusSubscriber, logger tmlog.Logger) *wsHub {
	return &wsHub{
		bus:        bus,
		subscriber: "eth-ws-" + string(gethrpc.NewID()),
		logger:     logger,
		clients:    make(map[*wsClient]struct{}),
		latest:     wsLatestHeight,
	}
}

func wsLatestHeight() (height int64, err error) {
	defer wsStoreError(&err)
	return ethLatestHeight(ethTMContext())
}

// Store reads may panic on corrupt records. The dispatcher must survive the failed height.
func wsStoreError(err *error) {
	if failure := recover(); failure != nil {
		*err = fmt.Errorf("read committed state: %v", failure)
	}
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
	var last int64
	for {
		select {
		case <-ctx.Done():
			return
		case <-sub.Out():
		case <-sub.Cancelled():
			// The bus retains the client/query registration after an overflow.
			h.unsubscribe(ctx)
			failing := false
			for ctx.Err() == nil {
				var err error
				sub, err = h.subscribe(ctx)
				if err == nil {
					if failing {
						h.logger.Info("WebSocket event bus subscription recovered")
					}
					break
				}
				if !failing && ctx.Err() == nil {
					h.logger.Error("WebSocket event bus resubscribe failed", "error", err)
					failing = true
				}
				select {
				case <-ctx.Done():
					return
				case <-time.After(100 * time.Millisecond):
				}
			}
		}
		if ctx.Err() != nil {
			return
		}
		last = h.publish(ctx, last)
	}
}

type wsSubscription struct {
	sub    *gethrpc.Subscription
	client *wsClient
	filter *ethLogFilter
	first  int64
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

func (h *wsHub) snapshot() ([]*wsSubscription, int64, error) {
	h.mtx.Lock()
	defer h.mtx.Unlock()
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
	if len(subs) == 0 {
		return nil, 0, nil
	}
	latest, err := h.latest()
	return subs, latest, err
}

func (h *wsHub) publish(ctx context.Context, last int64) int64 {
	subs, latest, err := h.snapshot()
	if err != nil {
		h.logger.Error("WebSocket committed height unavailable", "error", err)
		closeWSSubscriptions(subs)
		return last
	}
	if len(subs) == 0 {
		return last
	}
	first := subs[0].first
	for _, s := range subs {
		first = min(first, s.first)
	}
	for height := max(last+1, first); height <= latest && ctx.Err() == nil; height++ {
		var heads, logs []*wsSubscription
		var future bool
		for _, s := range subs {
			if !s.active() {
				continue
			}
			if s.first > height {
				future = true
				continue
			}
			if s.filter == nil {
				heads = append(heads, s)
			} else {
				logs = append(logs, s)
			}
		}
		if len(heads)+len(logs) == 0 {
			if !future {
				break
			}
			continue
		}
		if err := h.publishWSBlock(ctx, height, heads, logs); err != nil && ctx.Err() == nil {
			h.logger.Error("WebSocket block unavailable", "height", height, "error", err)
			closeWSSubscriptions(heads)
			closeWSSubscriptions(logs)
		}
	}
	return max(last, latest)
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

func recoverWSPublish(height int64, err *error) {
	if failure := recover(); failure != nil {
		*err = fmt.Errorf("publish block %d: %v", height, failure)
	}
}

func wsHeaderPayload(ctx *tmrpctypes.Context, height int64, block *ethBlock) (payload []byte, err error) {
	defer recoverWSPublish(height, &err)
	params, err := ethGovParams(ctx, height)
	if err != nil {
		return nil, err
	}
	block.GasLimit = hexutil.Uint64(params.blockGasLimit)
	return json.Marshal(wsHeader{ethBlock: block})
}

func (h *wsHub) publishWSBlock(ctx context.Context, height int64, heads, logs []*wsSubscription) (err error) {
	defer recoverWSPublish(height, &err)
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

func (c *wsClient) enqueue(s *wsSubscription, payload json.RawMessage) bool {
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if !s.active() {
		return false
	}
	n := wsNotification{s, payload}
	if n.size() > wsQueueBytes-c.queuedBytes {
		c.close()
		return false
	}
	c.queue = append(c.queue, n)
	c.queuedBytes += n.size()
	select {
	case c.wake <- struct{}{}:
	default:
	}
	return true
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
