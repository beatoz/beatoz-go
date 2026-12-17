package eth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/require"
	abci "github.com/tendermint/tendermint/abci/types"
	tmstate "github.com/tendermint/tendermint/proto/tendermint/state"
	tmrpccore "github.com/tendermint/tendermint/rpc/core"
	tmtypes "github.com/tendermint/tendermint/types"
)

func ethRequestLogs(t *testing.T, handler http.Handler, filter map[string]any) []json.RawMessage {
	t.Helper()
	params, err := json.Marshal([]any{filter})
	require.NoError(t, err)
	resp := ethServerRequest(t, handler, "eth_getLogs", string(params))
	require.Nil(t, resp.Error)
	var logs []json.RawMessage
	require.NoError(t, json.Unmarshal(resp.Result, &logs))
	require.NotNil(t, logs)
	return logs
}

func TestEthGetLogsMatchesReceipts(t *testing.T) {
	handler, f, idx := ethReceiptHandler(t)
	a, b := common.HexToAddress("0xab"), common.HexToAddress("0xcd")
	x, y, z := common.HexToHash("0xab"), common.HexToHash("0xcd"), common.HexToHash("0xef")
	logs := []ethtypes.Log{
		{Address: a, Topics: []common.Hash{x, y}, Data: []byte{0xfe}},
		{Address: b, Topics: []common.Hash{}},
		{Address: b, Topics: []common.Hash{z, y}},
		{Address: a, Topics: []common.Hash{x}},
		{Address: a, Topics: []common.Hash{common.HexToHash("0xbabe"), x}},
	}
	native := func(nonce int64, creation bool) tmtypes.Tx {
		tx := ethTestTrx()
		tx.Nonce, tx.Type = nonce, ctrlertypes.TRX_CONTRACT
		tx.Payload = &ctrlertypes.TrxPayloadContract{Data: []byte{0x60}}
		if creation {
			tx.To = nil
		}
		return ethEncodeTrx(t, tx)
	}
	before, beforeRaw := ethReceiptSigned(t, handler, f, func(tx *ethtypes.LegacyTx) { tx.Data = []byte{0xab} })
	after, afterRaw := ethReceiptSigned(t, handler, f, func(tx *ethtypes.LegacyTx) { tx.Data = []byte{0xcd} })
	creation, failed, call := native(10, true), native(11, false), native(12, false)
	// The tx event follows execution events before BTIP35 and precedes them afterwards.
	ethReceiptSetBlock(t, f, idx, 10, tmtypes.Txs{beforeRaw}, []*abci.ResponseDeliverTx{
		{Events: []abci.Event{ethReceiptLogEvent(&logs[0]), ethReceiptLogEvent(&logs[1]), ethReceiptHashEvent(before.Hash())}},
	})
	ethReceiptSetBlock(t, f, idx, 12, tmtypes.Txs{creation, failed, call, afterRaw}, []*abci.ResponseDeliverTx{
		{Events: []abci.Event{ethReceiptCreationEvent(a)}},
		{Code: 7, Events: []abci.Event{ethReceiptLogEvent(&ethtypes.Log{Address: common.HexToAddress("0xdead")}), {Type: "tx"}}},
		{Events: []abci.Event{ethReceiptLogEvent(&logs[2]), ethReceiptLogEvent(&logs[3])}},
		{Events: []abci.Event{ethReceiptHashEvent(after.Hash()), ethReceiptLogEvent(&logs[4])}},
	})

	f.queries = nil
	all := ethRequestLogs(t, handler, map[string]any{"fromBlock": "earliest"})
	require.Equal(t, []int64{10, 11, 12}, f.resultReads)
	require.Equal(t, []int64{10, 12}, f.blockReads)
	require.Equal(t, []abci.RequestQuery{{Path: "block_height"}}, f.queries)
	require.Empty(t, idx.searches)
	require.Zero(t, idx.gets)
	require.Len(t, all, len(logs))
	f.blockReads = nil
	require.Empty(t, ethRequestLogs(t, handler, map[string]any{"fromBlock": "earliest", "address": common.HexToAddress("0xdead")}))
	require.Empty(t, f.blockReads)

	var receiptLogs []json.RawMessage
	for _, block := range []struct {
		height int64
		hashes []common.Hash
		counts []int
	}{
		{10, []common.Hash{before.Hash()}, []int{2}},
		{12, []common.Hash{common.BytesToHash(creation.Hash()), common.BytesToHash(failed.Hash()), common.BytesToHash(call.Hash()), after.Hash()}, []int{0, 0, 2, 1}},
	} {
		blockHash := common.BytesToHash(f.blocks[block.height].BlockID.Hash)
		var union ethtypes.Bloom
		var logIndex uint
		for txIndex, hash := range block.hashes {
			var receipt struct {
				Logs      []json.RawMessage
				LogsBloom ethtypes.Bloom
			}
			require.NoError(t, json.Unmarshal(ethReceiptRequest(t, handler, "eth_getTransactionReceipt", hash), &receipt))
			require.Len(t, receipt.Logs, block.counts[txIndex])
			for _, raw := range receipt.Logs {
				want := logs[len(receiptLogs)]
				want.BlockNumber, want.BlockHash = uint64(block.height), blockHash
				want.TxHash, want.TxIndex, want.Index = hash, uint(txIndex), logIndex
				wantJSON, err := json.Marshal(want)
				require.NoError(t, err)
				require.JSONEq(t, string(wantJSON), string(raw))
				receiptLogs = append(receiptLogs, raw)
				logIndex++
			}
			for i, value := range receipt.LogsBloom {
				union[i] |= value
			}
		}
		for method, id := range map[string]string{
			"eth_getBlockByNumber": hexutil.EncodeUint64(uint64(block.height)), "eth_getBlockByHash": blockHash.Hex(),
		} {
			for _, full := range []bool{false, true} {
				response := ethServerRequest(t, handler, method, fmt.Sprintf(`[%q,%t]`, id, full))
				require.Nil(t, response.Error)
				var result struct{ LogsBloom string }
				require.NoError(t, json.Unmarshal(response.Result, &result))
				require.Equal(t, hexutil.Encode(union[:]), result.LogsBloom)
			}
		}
	}
	require.Equal(t, receiptLogs, all)

	for _, tc := range []struct {
		name   string
		filter map[string]any
		want   []int
	}{
		{"default range", map[string]any{}, []int{2, 3, 4}},
		{"latest to latest", map[string]any{"fromBlock": "latest", "toBlock": "latest"}, []int{2, 3, 4}},
		{"latest to pending", map[string]any{"fromBlock": "latest", "toBlock": "pending"}, []int{2, 3, 4}},
		{"pending only", map[string]any{"fromBlock": "pending", "toBlock": "pending"}, nil},
		{"single address", map[string]any{"fromBlock": "earliest", "address": a}, []int{0, 3, 4}},
		{"address array", map[string]any{"address": []common.Address{a, b, a}}, []int{2, 3, 4}},
		{"address array subset", map[string]any{"address": []common.Address{{}, b}}, []int{2}},
		{"empty address", map[string]any{"address": []string{}}, []int{2, 3, 4}},
		{"empty topics", map[string]any{"topics": []string{}}, []int{2, 3, 4}},
		{"null filters", map[string]any{"topics": nil, "address": nil}, []int{2, 3, 4}},
		{"exact", map[string]any{"fromBlock": "earliest", "topics": []any{x}}, []int{0, 3}},
		{"wildcard and OR", map[string]any{"fromBlock": "earliest", "topics": []any{nil, []common.Hash{x, y}}}, []int{0, 2, 4}},
		{"empty OR", map[string]any{"fromBlock": "earliest", "topics": []any{[]string{}}}, []int{0, 2, 3, 4}},
		{"null in OR", map[string]any{"fromBlock": "earliest", "topics": []any{[]any{z, nil}}}, []int{0, 2, 3, 4}},
		{"address and topics", map[string]any{"address": b, "topics": []any{[]common.Hash{x, z}, y}}, []int{2}},
		{"absent topic position", map[string]any{"topics": []any{nil, nil, nil}}, nil},
		{"wrong topic order", map[string]any{"topics": []any{y, z}}, nil},
		{"block hash", map[string]any{"blockHash": hexutil.Encode(f.blocks[10].BlockID.Hash), "topics": []any{x}}, []int{0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := make([]json.RawMessage, 0, len(tc.want))
			for _, i := range tc.want {
				want = append(want, all[i])
			}
			require.Equal(t, want, ethRequestLogs(t, handler, tc.filter))
		})
	}
}

func TestEthGetLogsRanges(t *testing.T) {
	handler, f := ethTestRPCHandler(t)
	f.appHeight = 11
	for _, tc := range []struct {
		filter  string
		reads   []int64
		message string
	}{
		{`{}`, []int64{11}, ""},
		{`null`, []int64{11}, ""},
		{`{"fromBlock":"earliest","toBlock":"0xff"}`, []int64{10, 11}, ""},
		{`{"fromBlock":"0xc","toBlock":"latest"}`, nil, ""},
		{`{"fromBlock":"0xc","toBlock":"0xd"}`, nil, ""},
		{`{"fromBlock":"latest","toBlock":"0xa"}`, nil, ""},
		{`{"fromBlock":"pending","toBlock":"safe"}`, nil, "invalid block range params"},
		{`{"fromBlock":"pending","toBlock":"latest"}`, nil, "invalid block range params"},
		{`{"fromBlock":"pending","toBlock":"0xb"}`, nil, "invalid block range params"},
		{`{"fromBlock":"pending"}`, nil, "invalid block range params"},
		{`{"fromBlock":"pending","toBlock":"pending"}`, nil, ""},
		{`{"fromBlock":"finalized","toBlock":"pending"}`, []int64{11}, ""},
		{`{"fromBlock":"0xb","toBlock":"0xa"}`, nil, "invalid block range params"},
		{`{"fromBlock":"0x9"}`, nil, "log query precedes earliest retained block 10"},
		{`{"toBlock":"0x9"}`, nil, "log query precedes earliest retained block 10"},
		{`{"fromBlock":"0x0","toBlock":"0xc"}`, nil, "log query precedes earliest retained block 10"},
		{`{"fromBlock":"0x0"}`, nil, "log query precedes earliest retained block 10"},
		{fmt.Sprintf(`{"blockHash":%q}`, hexutil.Encode(f.blocks[12].BlockID.Hash)), nil, "unknown block"},
		{fmt.Sprintf(`{"blockHash":%q}`, (common.Hash{}).Hex()), nil, "unknown block"},
	} {
		t.Run(tc.filter, func(t *testing.T) {
			f.resultReads = nil
			response := ethServerRequest(t, handler, "eth_getLogs", "["+tc.filter+"]")
			if tc.message == "" {
				require.Nil(t, response.Error)
				require.Equal(t, "[]", string(response.Result))
			} else {
				require.NotNil(t, response.Error)
				require.Equal(t, -32000, response.Error.Code)
				require.Equal(t, tc.message, response.Error.Message)
				require.Empty(t, response.Result)
			}
			require.Equal(t, tc.reads, f.resultReads)
		})
	}
	require.Empty(t, f.blockReads)
	f.baseHeight, f.blockHeight, f.appHeight = 0, 0, 0
	require.Empty(t, ethRequestLogs(t, handler, map[string]any{}))
}

func TestEthGetLogsInitialHeight(t *testing.T) {
	for _, first := range []int64{1, 10} {
		t.Run(fmt.Sprint(first), func(t *testing.T) {
			handler, f := ethTestRPCHandler(t)
			f.env.GenDoc.InitialHeight, f.baseHeight = first, first
			for height := first; height < 10; height++ {
				f.blocks[height] = ethTestBlock(height)
			}
			f.blocks[first].Block.Txs = tmtypes.Txs{ethEncodeTrx(t, ethTestTrx())}
			f.txResults = map[int64][]*abci.ResponseDeliverTx{
				first: {{Events: []abci.Event{ethReceiptLogEvent(&ethtypes.Log{})}}},
			}
			query := func(from int64) []json.RawMessage {
				return ethRequestLogs(t, handler, map[string]any{"fromBlock": hexutil.EncodeUint64(uint64(from)), "toBlock": "0xc"})
			}
			want := query(first)
			require.Len(t, want, 1)
			require.Equal(t, want, query(0))
			if first > 1 {
				require.Equal(t, want, query(first-1))
				end := hexutil.EncodeUint64(uint64(first + ethMaxLogBlocks - 1))
				require.Equal(t, want, ethRequestLogs(t, handler, map[string]any{"fromBlock": "0x0", "toBlock": end}))
			}
		})
	}
}

func TestEthGetLogsChunkedGenesis(t *testing.T) {
	handler, f := ethTestRPCHandler(t)
	f.env.GenDoc.InitialHeight = f.baseHeight
	f.env.GenDoc.AppState = json.RawMessage(`"` + strings.Repeat("a", 16<<20) + `"`)
	require.NoError(t, tmrpccore.InitGenesisChunks())
	require.Empty(t, ethRequestLogs(t, handler, map[string]any{"fromBlock": "0x0", "toBlock": "0xc"}))
	require.Equal(t, []int64{10, 11, 12}, f.resultReads)
}

func TestEthBlockBloomRejectsMalformedLog(t *testing.T) {
	handler, f := ethTestRPCHandler(t)
	f.txResults = map[int64][]*abci.ResponseDeliverTx{
		12: {{Events: []abci.Event{ethReceiptLogEvent(&ethtypes.Log{}), {Type: "evm"}}}},
	}
	response := ethServerRequest(t, handler, "eth_getBlockByNumber", `["0xc",false]`)
	require.NotNil(t, response.Error)
	require.Equal(t, -32000, response.Error.Code)
	require.Contains(t, response.Error.Message, "invalid evm event")
	require.Empty(t, response.Result)
}

func TestEthGetLogsInvalidParams(t *testing.T) {
	handler, f := ethTestRPCHandler(t)
	hash := (common.Hash{}).Hex()
	for _, params := range []string{
		`[]`, `[true]`, `[[]]`, `[{"address":23}]`, `[{"address":"0x1234"}]`,
		`[{"address":[null]}]`, `[{"topics":"bad"}]`, `[{"topics":["0xab"]}]`, `[{"topics":[[0]]}]`,
		`[{"topics":[null,null,null,null,null]}]`, `[{"topics":[[` + strings.Repeat("null,", 1000) + `null]]}]`,
		`[{"blockHash":"0xab"}]`, `[{"fromBlock":"0x00"}]`, `[{"toBlock":"unsupported"}]`,
		fmt.Sprintf(`[{"blockHash":%q,"fromBlock":"earliest"}]`, hash),
		fmt.Sprintf(`[{"blockHash":%q,"toBlock":"latest"}]`, hash),
	} {
		response := ethServerRequest(t, handler, "eth_getLogs", params)
		require.NotNil(t, response.Error, params)
		require.Equal(t, -32602, response.Error.Code)
		require.Empty(t, response.Result)
	}
	require.Empty(t, f.queries)
	require.Empty(t, f.resultReads)
}

func TestEthGetLogsBlockLimit(t *testing.T) {
	handler, f := ethTestRPCHandler(t)
	f.baseHeight, f.appHeight, f.blockHeight = 1, 1025, 1025
	for h := f.baseHeight; h <= f.blockHeight; h++ {
		f.blocks[h] = ethTestBlock(h)
	}
	for _, from := range []string{"0x0", "0x1"} {
		f.resultReads = nil
		require.Empty(t, ethRequestLogs(t, handler, map[string]any{"fromBlock": from, "toBlock": "0x400"}))
		require.Len(t, f.resultReads, 1024)
		require.Equal(t, int64(1), f.resultReads[0])
		require.Equal(t, int64(1024), f.resultReads[1023])
	}
	require.Empty(t, f.blockReads)
	f.resultReads = nil
	f.queries = nil
	response := ethServerRequest(t, handler, "eth_getLogs", `[{"fromBlock":"earliest"}]`)
	require.NotNil(t, response.Error)
	require.Equal(t, -32005, response.Error.Code)
	require.Equal(t, "log query exceeds the limit of 1024 blocks", response.Error.Message)
	require.Empty(t, response.Result)
	require.Empty(t, f.resultReads)
	require.Equal(t, []abci.RequestQuery{{Path: "block_height"}}, f.queries)
	f.blockHeight, f.appHeight = math.MaxInt64, math.MaxInt64
	f.blocks[math.MaxInt64] = ethTestBlock(math.MaxInt64)
	require.Empty(t, ethRequestLogs(t, handler, map[string]any{}))
	require.Equal(t, []int64{math.MaxInt64}, f.resultReads)
}

func TestEthGetLogsNumericBlockLimitBeforeBackend(t *testing.T) {
	handler, f := ethTestRPCHandler(t)
	f.env.BlockStore = nil // Status would panic on its first store read.
	f.queryError = errors.New("head unavailable")
	for _, tc := range []struct {
		first int64
		from  string
		to    string
	}{
		{1, "0x0", "0x401"},
		{1, "0x2", "0x402"},
		{10, "0x0", "0x40a"},
	} {
		f.env.GenDoc.InitialHeight = tc.first
		response := ethServerRequest(t, handler, "eth_getLogs", fmt.Sprintf(`[{"fromBlock":%q,"toBlock":%q}]`, tc.from, tc.to))
		require.NotNil(t, response.Error)
		require.Equal(t, -32005, response.Error.Code)
		require.Equal(t, "log query exceeds the limit of 1024 blocks", response.Error.Message)
		require.Empty(t, response.Result)
	}
	require.Empty(t, f.queries)
	require.Empty(t, f.resultReads)
	require.Empty(t, f.blockReads)
}

func TestEthGetLogsResultLimit(t *testing.T) {
	handler, f := ethTestRPCHandler(t)
	a, b := common.HexToAddress("0xa"), common.HexToAddress("0xb")
	event := ethReceiptLogEvent(&ethtypes.Log{Address: a})
	events := make([]abci.Event, 9999)
	for i := range events {
		events[i] = event
	}
	f.txResults = map[int64][]*abci.ResponseDeliverTx{
		10: {{Events: events}},
		11: {{Events: []abci.Event{event, ethReceiptLogEvent(&ethtypes.Log{Address: b})}}},
	}
	logs := ethRequestLogs(t, handler, map[string]any{"fromBlock": "earliest", "address": a})
	require.Len(t, logs, 10000)
	var last ethtypes.Log
	require.NoError(t, json.Unmarshal(logs[len(logs)-1], &last))
	require.Equal(t, uint64(11), last.BlockNumber)
	f.resultReads = nil
	response := ethServerRequest(t, handler, "eth_getLogs", `[{"fromBlock":"earliest"}]`)
	require.NotNil(t, response.Error)
	require.Equal(t, -32005, response.Error.Code)
	require.Equal(t, "log query exceeds the limit of 10000 matching logs", response.Error.Message)
	require.Empty(t, response.Result)
	require.Equal(t, []int64{10, 11}, f.resultReads)
}

type ethCancellingLogStore struct {
	*ethRPCFixture
	cancel context.CancelFunc
}

func (s ethCancellingLogStore) LoadABCIResponses(height int64) (*tmstate.ABCIResponses, error) {
	results, err := s.ethRPCFixture.LoadABCIResponses(height)
	s.cancel()
	return results, err
}

func TestEthGetLogsCancellation(t *testing.T) {
	_, f := ethTestRPCHandler(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.env.StateStore = ethCancellingLogStore{f, cancel}
	f.txResults = map[int64][]*abci.ResponseDeliverTx{10: {{Events: []abci.Event{{Type: "evm"}}}}}
	filter := ethLogFilter{FromBlock: &ethBlockNumberParam{earliest: true}}
	logs, err := (&ethAPI{}).GetLogs(ctx, filter)
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, logs)
	require.Equal(t, []int64{10}, f.resultReads)
	require.Empty(t, f.blockReads)

	f.queries, f.resultReads = nil, nil
	_, err = (&ethAPI{}).GetLogs(ctx, filter)
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, f.queries)
	require.Empty(t, f.resultReads)
}

func TestEthGetLogsBackendErrors(t *testing.T) {
	handler, f := ethTestRPCHandler(t)
	event := ethReceiptLogEvent(&ethtypes.Log{})
	for _, tc := range []struct {
		name    string
		setup   func()
		message string
	}{
		{"missing history", func() { f.resultsError = errors.New("results unavailable") }, "results unavailable"},
		{"missing transaction result", func() { f.txResults[12] = []*abci.ResponseDeliverTx{nil} }, "missing result"},
		{"invalid log", func() { f.txResults[12] = []*abci.ResponseDeliverTx{{Events: []abci.Event{{Type: "evm"}}}} }, "invalid evm event"},
		{"inconsistent block", func() { f.blocks[12].Block.Txs = nil }, "block results do not match"},
		{"malformed hash", func() {
			bad := ethReceiptHashEvent(common.Hash{})
			bad.Attributes[0].Value = []byte("ff")
			f.txResults[12][0].Events = append(f.txResults[12][0].Events, bad)
		}, "invalid ethhash"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.resultsError = nil
			f.blocks[12].Block.Txs = tmtypes.Txs{{0xff}}
			f.txResults = map[int64][]*abci.ResponseDeliverTx{10: {{Events: []abci.Event{event}}}, 12: {{Events: []abci.Event{event}}}}
			tc.setup()
			response := ethServerRequest(t, handler, "eth_getLogs", `[{"fromBlock":"earliest"}]`)
			require.NotNil(t, response.Error)
			require.Equal(t, -32000, response.Error.Code)
			require.Contains(t, response.Error.Message, tc.message)
			require.Empty(t, response.Result)
		})
	}
}
