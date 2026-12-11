package eth

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"strings"
	"testing"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	ethcrypto "github.com/ethereum/go-ethereum/crypto"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
	abci "github.com/tendermint/tendermint/abci/types"
	"github.com/tendermint/tendermint/libs/pubsub/query"
	tmrpctypes "github.com/tendermint/tendermint/rpc/jsonrpc/types"
	"github.com/tendermint/tendermint/state/txindex"
	"github.com/tendermint/tendermint/state/txindex/kv"
	"github.com/tendermint/tendermint/state/txindex/null"
	tmtypes "github.com/tendermint/tendermint/types"
	dbm "github.com/tendermint/tm-db"
)

type ethReceiptDB struct {
	dbm.DB
	readError error
}

func (db *ethReceiptDB) Get(key []byte) ([]byte, error) {
	if db.readError != nil {
		return nil, db.readError
	}
	return db.DB.Get(key)
}

type ethReceiptIndex struct {
	txindex.TxIndexer
	store       *ethReceiptDB
	searchError error
	getError    error
	searches    []string
	gets        int
}

func (idx *ethReceiptIndex) Search(ctx context.Context, q *query.Query) ([]*abci.TxResult, error) {
	idx.searches = append(idx.searches, q.String())
	if idx.searchError != nil {
		return nil, idx.searchError
	}
	return idx.TxIndexer.Search(ctx, q)
}

func (idx *ethReceiptIndex) Get(hash []byte) (*abci.TxResult, error) {
	idx.gets++
	if idx.getError != nil {
		return nil, idx.getError
	}
	return idx.TxIndexer.Get(hash)
}

func ethReceiptHandler(t *testing.T) (http.Handler, *ethRPCFixture, *ethReceiptIndex) {
	t.Helper()
	handler, fixture := ethTestRPCHandler(t)
	store := &ethReceiptDB{DB: dbm.NewMemDB()}
	t.Cleanup(func() { require.NoError(t, store.Close()) })
	idx := &ethReceiptIndex{TxIndexer: kv.NewTxIndex(store), store: store}
	fixture.env.TxIndexer = idx
	fixture.txResults = make(map[int64][]*abci.ResponseDeliverTx)
	return handler, fixture, idx
}

func ethReceiptSigned(t *testing.T, handler http.Handler, f *ethRPCFixture, modify func(*ethtypes.LegacyTx)) (*ethtypes.Transaction, tmtypes.Tx) {
	t.Helper()
	data := ethRawTestLegacyTx()
	if modify != nil {
		modify(data)
	}
	chainID := new(big.Int).SetBytes(f.chainIDValue)
	ctrlertypes.InitSigner(new(uint256.Int).SetBytes(f.chainIDValue))
	signed := ethSignRawTestTx(t, data, ethtypes.NewEIP155Signer(chainID))
	ethRequireRawAccepted(t, handler, f, signed)
	return signed, f.broadcasts[0]
}

func ethReceiptHashEvent(hash common.Hash) abci.Event {
	return abci.Event{Type: "tx", Attributes: []abci.EventAttribute{
		{Key: []byte("ethhash"), Value: []byte(strings.ToUpper(hex.EncodeToString(hash[:]))), Index: true},
	}}
}

func ethReceiptCreationEvent(address common.Address) abci.Event {
	return abci.Event{Type: "evm", Attributes: []abci.EventAttribute{
		{Key: []byte("contractAddress"), Value: []byte(hex.EncodeToString(address[:]))},
	}}
}

func ethReceiptLogEvent(log *ethtypes.Log) abci.Event {
	event := abci.Event{Type: "evm", Attributes: []abci.EventAttribute{
		{Key: []byte("contractAddress"), Value: []byte(hex.EncodeToString(log.Address[:]))},
	}}
	// Reversed attributes ensure the decoder uses topic indices, not attribute order.
	for i := len(log.Topics) - 1; i >= 0; i-- {
		event.Attributes = append(event.Attributes, abci.EventAttribute{
			Key: []byte(fmt.Sprintf("topic.%d", i)), Value: []byte(strings.ToUpper(hex.EncodeToString(log.Topics[i][:]))), Index: true,
		})
	}
	if len(log.Data) != 0 {
		event.Attributes = append(event.Attributes, abci.EventAttribute{Key: []byte("data"), Value: []byte(hex.EncodeToString(log.Data))})
	}
	return appendEventMetadata(event)
}

func appendEventMetadata(event abci.Event) abci.Event {
	event.Attributes = append(event.Attributes,
		abci.EventAttribute{Key: []byte("blockNumber"), Value: []byte("0")},
		abci.EventAttribute{Key: []byte("removed"), Value: []byte("false")})
	return event
}

func ethReceiptSetBlock(t *testing.T, f *ethRPCFixture, idx *ethReceiptIndex, height int64, txs tmtypes.Txs, results []*abci.ResponseDeliverTx) {
	t.Helper()
	f.blocks[height].Block.Txs, f.txResults[height] = txs, results
	for i, result := range results {
		if result != nil {
			require.NoError(t, idx.Index(&abci.TxResult{Height: height, Index: uint32(i), Tx: txs[i], Result: *result}))
		}
	}
}

func ethReceiptRequest(t *testing.T, handler http.Handler, method string, hash common.Hash) json.RawMessage {
	t.Helper()
	response := ethServerRequest(t, handler, method, fmt.Sprintf(`[%q]`, hash.Hex()))
	require.Nil(t, response.Error)
	return response.Result
}

type ethTestReceiptJSON struct {
	TransactionHash, TransactionIndex, BlockHash, BlockNumber   string
	From, Status, GasUsed, CumulativeGasUsed, EffectiveGasPrice string
	To, ContractAddress                                         *string
	Logs                                                        []*ethtypes.Log
	LogsBloom, Type                                             string
}

func TestEthTransactionHashIndexQuery(t *testing.T) {
	handler, _, idx := ethReceiptHandler(t)
	hash := common.HexToHash("fedcba98765432100123456789abcdef00112233445566778899aabbccddeeff")
	ethReceiptRequest(t, handler, "eth_getTransactionByHash", hash)
	require.Equal(t, []string{"tx.ethhash='FEDCBA98765432100123456789ABCDEF00112233445566778899AABBCCDDEEFF'"}, idx.searches)
}

func TestEthReceiptAndTransactionSuccess(t *testing.T) {
	for _, chainID := range []*big.Int{big.NewInt(0xbea701), new(big.Int).Lsh(big.NewInt(1), 255)} {
		for _, kind := range []string{"transfer", "zero recipient transfer", "call", "creation", "creation with logs", "failed call", "failed creation"} {
			t.Run(chainID.Text(16)+"/"+kind, func(t *testing.T) {
				handler, f, idx := ethReceiptHandler(t)
				f.chainIDValue = chainID.Bytes()
				signed, raw := ethReceiptSigned(t, handler, f, func(tx *ethtypes.LegacyTx) {
					if kind == "zero recipient transfer" {
						tx.To = &common.Address{}
					} else if kind != "transfer" {
						tx.Data, tx.Gas = []byte{0x60, 0x00}, 90000
					}
					if strings.Contains(kind, "creation") {
						tx.To = nil
					}
				})
				var createdAddress common.Address
				if strings.Contains(kind, "creation") {
					from, err := ethtypes.Sender(ethtypes.NewEIP155Signer(chainID), signed)
					require.NoError(t, err)
					createdAddress = ethcrypto.CreateAddress(from, signed.Nonce())
				}
				result := &abci.ResponseDeliverTx{GasUsed: 21000, Events: []abci.Event{ethReceiptHashEvent(signed.Hash())}}
				logs := []*ethtypes.Log{}
				if kind == "creation" {
					result.Events = append(result.Events, ethReceiptCreationEvent(createdAddress))
				}
				if kind == "call" || kind == "creation with logs" {
					address := createdAddress
					if signed.To() != nil {
						address = *signed.To()
					}
					logs = []*ethtypes.Log{
						{Address: address, Topics: []common.Hash{common.HexToHash("0x12"), common.HexToHash("0x34")}, Data: []byte{0xab, 0xcd}},
						{Address: common.HexToAddress("0x5678"), Topics: []common.Hash{}},
					}
					for _, log := range logs {
						result.Events = append(result.Events, ethReceiptLogEvent(log))
					}
				}
				if strings.HasPrefix(kind, "failed") {
					result.Code = 7
				}
				ethReceiptSetBlock(t, f, idx, 12, tmtypes.Txs{raw}, []*abci.ResponseDeliverTx{result})
				txJSON := ethReceiptRequest(t, handler, "eth_getTransactionByHash", signed.Hash())
				var tx ethTestTransactionJSON
				require.NoError(t, json.Unmarshal(txJSON, &tx))
				require.Equal(t, signed.Hash().Hex(), tx.Hash)
				v, _, _ := signed.RawSignatureValues()
				require.Equal(t, hexutil.EncodeBig(v), tx.V)
				require.Equal(t, "0x0", tx.Type)
				require.Equal(t, "0x10", tx.BlockTimestamp)
				require.Equal(t, "0xc", tx.BlockNumber)
				require.Equal(t, hexutil.Encode(f.blocks[12].BlockID.Hash), tx.BlockHash)
				require.Equal(t, "0x0", tx.TransactionIndex)

				receiptJSON := ethReceiptRequest(t, handler, "eth_getTransactionReceipt", signed.Hash())
				var receipt ethTestReceiptJSON
				require.NoError(t, json.Unmarshal(receiptJSON, &receipt))
				require.Equal(t, tx.Hash, receipt.TransactionHash)
				require.Equal(t, tx.TransactionIndex, receipt.TransactionIndex)
				require.Equal(t, tx.BlockHash, receipt.BlockHash)
				require.Equal(t, tx.BlockNumber, receipt.BlockNumber)
				require.Equal(t, tx.From, receipt.From)
				require.Equal(t, tx.To, receipt.To)
				require.Equal(t, tx.GasPrice, receipt.EffectiveGasPrice)
				require.Equal(t, "0x5208", receipt.GasUsed)
				require.Equal(t, receipt.GasUsed, receipt.CumulativeGasUsed)
				require.Equal(t, "0x0", receipt.Type)
				wantStatus := "0x1"
				if result.Code != 0 {
					wantStatus = "0x0"
				}
				require.Equal(t, wantStatus, receipt.Status)
				if kind == "creation" || kind == "creation with logs" {
					want := hexutil.Encode(ethcrypto.CreateAddress(common.HexToAddress(tx.From), signed.Nonce()).Bytes())
					require.Equal(t, &want, receipt.ContractAddress)
				} else {
					require.Nil(t, receipt.ContractAddress)
				}
				for i, log := range logs {
					log.BlockNumber, log.BlockHash = 12, common.BytesToHash(f.blocks[12].BlockID.Hash)
					log.TxHash, log.Index = signed.Hash(), uint(i)
				}
				wantLogs, err := json.Marshal(logs)
				require.NoError(t, err)
				var fields map[string]json.RawMessage
				require.NoError(t, json.Unmarshal(receiptJSON, &fields))
				if kind == "zero recipient transfer" {
					zero := (common.Address{}).Hex()
					require.Equal(t, &zero, tx.To)
					require.Equal(t, "null", string(fields["contractAddress"]))
				}
				t.Run("logs", func(t *testing.T) {
					require.JSONEq(t, string(wantLogs), string(fields["logs"]))
				})
				t.Run("logs bloom", func(t *testing.T) {
					if len(logs) == 0 {
						require.Equal(t, "0x"+strings.Repeat("00", 256), receipt.LogsBloom)
					} else {
						bloom := ethtypes.CreateBloom(ethtypes.Receipts{&ethtypes.Receipt{Logs: logs}})
						require.Equal(t, hexutil.Encode(bloom[:]), receipt.LogsBloom)
					}
				})

				for _, method := range []string{"eth_getBlockByNumber", "eth_getBlockByHash"} {
					blockID := "latest"
					if method == "eth_getBlockByHash" {
						blockID = tx.BlockHash
					}
					for _, full := range []bool{false, true} {
						response := ethServerRequest(t, handler, method, fmt.Sprintf(`[%q,%t]`, blockID, full))
						require.Nil(t, response.Error)
						var block struct {
							Transactions []json.RawMessage `json:"transactions"`
							LogsBloom    string            `json:"logsBloom"`
						}
						require.NoError(t, json.Unmarshal(response.Result, &block))
						require.Equal(t, receipt.LogsBloom, block.LogsBloom)
						if full {
							require.Equal(t, string(txJSON), string(block.Transactions[0]))
						} else {
							require.Equal(t, fmt.Sprintf(`%q`, tx.Hash), string(block.Transactions[0]))
						}
					}
				}
				for method, blockID := range map[string]string{
					"eth_getTransactionByBlockNumberAndIndex": "latest", "eth_getTransactionByBlockHashAndIndex": tx.BlockHash,
				} {
					response := ethServerRequest(t, handler, method, fmt.Sprintf(`[%q,"0x0"]`, blockID))
					require.Nil(t, response.Error)
					require.Equal(t, string(txJSON), string(response.Result))
				}
				require.Zero(t, idx.gets)
				require.Equal(t, []string{fmt.Sprintf("tx.ethhash='%X'", signed.Hash().Bytes()), fmt.Sprintf("tx.ethhash='%X'", signed.Hash().Bytes())}, idx.searches)
				for _, method := range []string{"eth_getTransactionByHash", "eth_getTransactionReceipt"} {
					require.Equal(t, "null", string(ethReceiptRequest(t, handler, method, common.BytesToHash(raw.Hash()))))
				}
			})
		}
	}
}

func TestEthReceiptLegacyAndValidationFailure(t *testing.T) {
	handler, f, idx := ethReceiptHandler(t)
	signed, raw := ethReceiptSigned(t, handler, f, nil)
	legacy := ethTestTrx()
	key := bytes.Repeat([]byte{1}, 32)
	_, err := ctrlertypes.NewSignerV1(new(uint256.Int).SetBytes(f.chainIDValue)).SignSender(legacy, key)
	require.NoError(t, err)
	legacyRaw := ethEncodeTrx(t, legacy)
	// An unknown protobuf field preserves the signed transaction but changes its native hash.
	failedRaw := append(append(tmtypes.Tx(nil), raw...), 0xa0, 0x06, 0x01)
	ethReceiptSetBlock(t, f, idx, 12, tmtypes.Txs{failedRaw, raw, legacyRaw}, []*abci.ResponseDeliverTx{
		{Code: 7}, {GasUsed: 21000, Events: []abci.Event{ethReceiptHashEvent(signed.Hash())}}, {GasUsed: 5000},
	})
	response := ethServerRequest(t, handler, "eth_getBlockByNumber", `["latest",true]`)
	require.Nil(t, response.Error)
	var block struct{ Transactions []json.RawMessage }
	require.NoError(t, json.Unmarshal(response.Result, &block))
	for i, hash := range []common.Hash{common.BytesToHash(failedRaw.Hash()), signed.Hash(), common.BytesToHash(tmtypes.Tx(legacyRaw).Hash())} {
		transaction := ethReceiptRequest(t, handler, "eth_getTransactionByHash", hash)
		require.Equal(t, string(block.Transactions[i]), string(transaction))
		var receipt ethTestReceiptJSON
		require.NoError(t, json.Unmarshal(ethReceiptRequest(t, handler, "eth_getTransactionReceipt", hash), &receipt))
		require.Equal(t, hash.Hex(), receipt.TransactionHash)
		require.Equal(t, hexutil.EncodeUint64(uint64(i)), receipt.TransactionIndex)
		if i == 0 {
			require.Equal(t, "0x0", receipt.Status)
			var tx ethTestTransactionJSON
			require.NoError(t, json.Unmarshal(transaction, &tx))
			var original ctrlertypes.Trx
			require.NoError(t, original.Decode(raw))
			require.Equal(t, hexutil.EncodeUint64(uint64(original.Sig[64])), tx.V)
		} else {
			require.Equal(t, "0x1", receipt.Status)
		}
		if i == 2 {
			header := ethBlockHeader{hash: common.BytesToHash(f.blocks[12].BlockID.Hash), number: 12, timestamp: 0x10}
			want := ethTestNativeTransaction(t, legacyRaw, header, 2, big.NewInt(0xbea701))
			encoded, err := json.Marshal(want)
			require.NoError(t, err)
			require.Equal(t, string(encoded), string(transaction))
		}
	}
	response = ethServerRequest(t, handler, "eth_getBlockByNumber", `["latest",false]`)
	require.Nil(t, response.Error)
	require.Contains(t, string(response.Result), fmt.Sprintf(`"transactions":[%q,%q,%q]`, hexutil.Encode(failedRaw.Hash()), signed.Hash().Hex(), hexutil.Encode(tmtypes.Tx(legacyRaw).Hash())))
}

func TestEthReceiptCumulativeGasAndLogIndices(t *testing.T) {
	handler, f, idx := ethReceiptHandler(t)
	var txs tmtypes.Txs
	var results []*abci.ResponseDeliverTx
	for i := 0; i < 2; i++ {
		signed, raw := ethReceiptSigned(t, handler, f, func(tx *ethtypes.LegacyTx) {
			tx.Nonce += uint64(i)
			tx.Data = []byte{0xab}
		})
		txs = append(txs, raw)
		result := &abci.ResponseDeliverTx{GasUsed: int64(100 + i*100), Events: []abci.Event{ethReceiptHashEvent(signed.Hash())}}
		for j := 0; j < 2; j++ {
			result.Events = append(result.Events, ethReceiptLogEvent(&ethtypes.Log{
				Address: common.BytesToAddress([]byte{byte(i + 1)}), Topics: []common.Hash{common.BytesToHash([]byte{byte(j + 1)})},
			}))
		}
		results = append(results, result)
	}
	ethReceiptSetBlock(t, f, idx, 12, txs, results)
	for i, result := range results {
		hash := common.HexToHash(string(result.Events[0].Attributes[0].Value))
		var receipt ethTestReceiptJSON
		require.NoError(t, json.Unmarshal(ethReceiptRequest(t, handler, "eth_getTransactionReceipt", hash), &receipt))
		require.Equal(t, []string{"0x64", "0x12c"}[i], receipt.CumulativeGasUsed)
		require.Equal(t, hexutil.EncodeUint64(uint64(result.GasUsed)), receipt.GasUsed)
		require.Len(t, receipt.Logs, 2)
		wantLogs := make([]*ethtypes.Log, 2)
		for j := range receipt.Logs {
			wantLogs[j] = &ethtypes.Log{Address: common.BytesToAddress([]byte{byte(i + 1)}), Topics: []common.Hash{common.BytesToHash([]byte{byte(j + 1)})}}
			require.Equal(t, uint(i*2+j), receipt.Logs[j].Index)
			require.Equal(t, uint(i), receipt.Logs[j].TxIndex)
			require.Equal(t, hash, receipt.Logs[j].TxHash)
		}
		bloom := ethtypes.CreateBloom(ethtypes.Receipts{&ethtypes.Receipt{Logs: wantLogs}})
		require.Equal(t, hexutil.Encode(bloom[:]), receipt.LogsBloom)
	}
}

func TestEthReceiptLogIndexAfterCreationMarker(t *testing.T) {
	handler, f, idx := ethReceiptHandler(t)
	creation, creationRaw := ethReceiptSigned(t, handler, f, func(tx *ethtypes.LegacyTx) {
		tx.To, tx.Data, tx.Gas = nil, []byte{0x60, 0x00}, 90000
	})
	from, err := ethtypes.Sender(ethtypes.NewEIP155Signer(creation.ChainId()), creation)
	require.NoError(t, err)
	address := ethcrypto.CreateAddress(from, creation.Nonce())
	call, callRaw := ethReceiptSigned(t, handler, f, func(tx *ethtypes.LegacyTx) {
		tx.Nonce++
		tx.To, tx.Data = &address, []byte{0xab}
	})
	ethReceiptSetBlock(t, f, idx, 12, tmtypes.Txs{creationRaw, callRaw}, []*abci.ResponseDeliverTx{
		{GasUsed: 21000, Events: []abci.Event{ethReceiptHashEvent(creation.Hash()), ethReceiptCreationEvent(address)}},
		{GasUsed: 100, Events: []abci.Event{ethReceiptHashEvent(call.Hash()), ethReceiptLogEvent(&ethtypes.Log{Address: address})}},
	})
	var receipt struct {
		Logs []struct {
			LogIndex string `json:"logIndex"`
		} `json:"logs"`
	}
	require.NoError(t, json.Unmarshal(ethReceiptRequest(t, handler, "eth_getTransactionReceipt", call.Hash()), &receipt))
	require.Len(t, receipt.Logs, 1)
	require.Equal(t, "0x0", receipt.Logs[0].LogIndex)
}

func TestEthReceiptUnknownPendingAndInvalidHash(t *testing.T) {
	handler, f, _ := ethReceiptHandler(t)
	signed, raw := ethReceiptSigned(t, handler, f, nil)
	for _, method := range []string{"eth_getTransactionByHash", "eth_getTransactionReceipt"} {
		for _, hash := range []common.Hash{{}, common.HexToHash("0xffff"), signed.Hash(), common.BytesToHash(raw.Hash())} {
			require.Equal(t, "null", string(ethReceiptRequest(t, handler, method, hash)))
		}
		for _, params := range []string{`[]`, `[null]`, `["0x01"]`, `["0x` + strings.Repeat("ab", 33) + `"]`, `["0x` + strings.Repeat("zz", 32) + `"]`, `[12]`} {
			response := ethServerRequest(t, handler, method, params)
			require.NotNil(t, response.Error)
			require.Equal(t, -32602, response.Error.Code)
		}
	}
	require.Empty(t, f.blockReads)
	require.Empty(t, f.resultReads)
}

func TestEthReceiptEarliestIndexedMatch(t *testing.T) {
	handler, f, idx := ethReceiptHandler(t)
	signed, raw := ethReceiptSigned(t, handler, f, nil)
	for _, height := range []int64{12, 10, 11} {
		var txs tmtypes.Txs
		var results []*abci.ResponseDeliverTx
		for i := 0; i < 2; i++ {
			txs = append(txs, append(append(tmtypes.Tx(nil), raw...), 0xa0, 0x06, byte(height*2+int64(i))))
			results = append(results, &abci.ResponseDeliverTx{GasUsed: 1, Events: []abci.Event{ethReceiptHashEvent(signed.Hash())}})
		}
		ethReceiptSetBlock(t, f, idx, height, txs, results)
	}
	for _, method := range []string{"eth_getTransactionByHash", "eth_getTransactionReceipt"} {
		var result map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(ethReceiptRequest(t, handler, method, signed.Hash()), &result))
		require.Equal(t, `"0xa"`, string(result["blockNumber"]))
		require.Equal(t, `"0x0"`, string(result["transactionIndex"]))
	}
}

func TestEthReceiptLookupFailures(t *testing.T) {
	for _, tc := range []struct {
		name, message string
		modify        func(*ethRPCFixture, *ethReceiptIndex)
	}{
		{"disabled index", "transaction indexing is disabled", func(f *ethRPCFixture, _ *ethReceiptIndex) { f.env.TxIndexer = &null.TxIndex{} }},
		{"search failure", "search unavailable", func(_ *ethRPCFixture, idx *ethReceiptIndex) { idx.searchError = fmt.Errorf("search unavailable") }},
		{"get failure", "index record not found: store unavailable", func(_ *ethRPCFixture, idx *ethReceiptIndex) {
			idx.getError = fmt.Errorf("index record not found: store unavailable")
		}},
		{"store panic", "database read failed", func(_ *ethRPCFixture, idx *ethReceiptIndex) { idx.store.readError = fmt.Errorf("database read failed") }},
		{"store panic resembling not found", "not found", func(f *ethRPCFixture, idx *ethReceiptIndex) {
			idx.store.readError = fmt.Errorf("tx (%X) not found", f.blocks[12].Block.Txs[0].Hash())
		}},
		{"results failure", "results unavailable", func(f *ethRPCFixture, _ *ethReceiptIndex) { f.resultsError = fmt.Errorf("results unavailable") }},
		{"missing block", "missing block 12", func(f *ethRPCFixture, _ *ethReceiptIndex) { delete(f.blocks, 12) }},
		{"pruned block", "height 12 is not available", func(f *ethRPCFixture, _ *ethReceiptIndex) { f.baseHeight = 13 }},
		{"missing results", "block results do not match", func(f *ethRPCFixture, _ *ethReceiptIndex) { f.txResults[12] = nil }},
		{"nil result", "missing transaction result", func(f *ethRPCFixture, _ *ethReceiptIndex) { f.txResults[12][0] = nil }},
		{"wrong transaction", "indexed transaction does not match", func(f *ethRPCFixture, _ *ethReceiptIndex) { f.blocks[12].Block.Txs[0] = tmtypes.Tx{0xff} }},
		{"missing block hash", "indexed transaction does not match", func(f *ethRPCFixture, _ *ethReceiptIndex) { f.blocks[12].BlockID.Hash = nil }},
		{"chain query failure", "chain query unavailable", func(f *ethRPCFixture, _ *ethReceiptIndex) { f.queryError = fmt.Errorf("chain query unavailable") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, f, idx := ethReceiptHandler(t)
			raw := tmtypes.Tx(ethEncodeTrx(t, ethTestTrx()))
			ethReceiptSetBlock(t, f, idx, 12, tmtypes.Txs{raw}, []*abci.ResponseDeliverTx{{GasUsed: 1}})
			tc.modify(f, idx)
			for _, method := range []string{"eth_getTransactionByHash", "eth_getTransactionReceipt"} {
				response := ethServerRequest(t, handler, method, fmt.Sprintf(`[%q]`, hexutil.Encode(raw.Hash())))
				require.NotNil(t, response.Error)
				require.Equal(t, -32000, response.Error.Code)
				require.Contains(t, response.Error.Message, tc.message)
				require.Empty(t, response.Result)
			}
		})
	}
}

type ethReceiptPanicBlockStore struct {
	*ethRPCFixture
}

func (*ethReceiptPanicBlockStore) LoadBlock(int64) *tmtypes.Block {
	panic("unexpected block store panic")
}

func TestEthReceiptLookupDoesNotRecoverBlockPanic(t *testing.T) {
	_, f, idx := ethReceiptHandler(t)
	raw := tmtypes.Tx(ethEncodeTrx(t, ethTestTrx()))
	ethReceiptSetBlock(t, f, idx, 12, tmtypes.Txs{raw}, []*abci.ResponseDeliverTx{{GasUsed: 1}})
	f.env.BlockStore = &ethReceiptPanicBlockStore{ethRPCFixture: f}
	require.PanicsWithValue(t, "unexpected block store panic", func() {
		_, _ = ethLookupTransaction(&tmrpctypes.Context{}, common.BytesToHash(raw.Hash()))
	})
}

func TestEthReceiptMalformedCanonicalHash(t *testing.T) {
	for _, value := range []string{"", "FF", strings.Repeat("ff", 31), strings.Repeat("ff", 33), strings.Repeat("zz", 32), "0x" + strings.Repeat("ff", 32)} {
		t.Run(value, func(t *testing.T) {
			handler, f, idx := ethReceiptHandler(t)
			signed, raw := ethReceiptSigned(t, handler, f, nil)
			event := ethReceiptHashEvent(signed.Hash())
			event.Attributes[0].Value = []byte(value)
			ethReceiptSetBlock(t, f, idx, 12, tmtypes.Txs{raw}, []*abci.ResponseDeliverTx{{Events: []abci.Event{event}}})
			requests := []struct{ method, params string }{
				{"eth_getTransactionByHash", fmt.Sprintf(`[%q]`, hexutil.Encode(raw.Hash()))},
				{"eth_getTransactionReceipt", fmt.Sprintf(`[%q]`, hexutil.Encode(raw.Hash()))},
				{"eth_getBlockByNumber", `["latest",true]`},
				{"eth_getBlockByNumber", `["latest",false]`},
				{"eth_getBlockByHash", fmt.Sprintf(`[%q,true]`, hexutil.Encode(f.blocks[12].BlockID.Hash))},
				{"eth_getBlockByHash", fmt.Sprintf(`[%q,false]`, hexutil.Encode(f.blocks[12].BlockID.Hash))},
				{"eth_getTransactionByBlockNumberAndIndex", `["latest","0x0"]`},
				{"eth_getTransactionByBlockHashAndIndex", fmt.Sprintf(`[%q,"0x0"]`, hexutil.Encode(f.blocks[12].BlockID.Hash))},
			}
			for _, request := range requests {
				response := ethServerRequest(t, handler, request.method, request.params)
				require.NotNil(t, response.Error, request.method)
				require.Equal(t, -32000, response.Error.Code)
				require.Contains(t, response.Error.Message, "invalid ethhash")
			}
		})
	}
}

func TestEthReceiptMalformedLogs(t *testing.T) {
	for _, tc := range []struct {
		name   string
		modify func(*abci.Event)
	}{
		{"missing address", func(e *abci.Event) { e.Attributes = e.Attributes[1:] }},
		{"short address", func(e *abci.Event) { e.Attributes[0].Value = []byte("abcd") }},
		{"long address", func(e *abci.Event) { e.Attributes[0].Value = []byte(strings.Repeat("ab", 21)) }},
		{"bad address hex", func(e *abci.Event) { e.Attributes[0].Value = []byte(strings.Repeat("gg", 20)) }},
		{"short topic", func(e *abci.Event) { e.Attributes[1].Value = []byte("aa") }},
		{"long topic", func(e *abci.Event) { e.Attributes[1].Value = []byte(strings.Repeat("ab", 33)) }},
		{"bad topic hex", func(e *abci.Event) { e.Attributes[1].Value = []byte(strings.Repeat("gg", 32)) }},
		{"topic gap", func(e *abci.Event) { e.Attributes[1].Key = []byte("topic.1") }},
		{"invalid topic index", func(e *abci.Event) { e.Attributes[1].Key = []byte("topic.bad") }},
		{"negative topic index", func(e *abci.Event) { e.Attributes[1].Key = []byte("topic.-1") }},
		{"noncanonical topic index", func(e *abci.Event) { e.Attributes[1].Key = []byte("topic.00") }},
		{"duplicate address", func(e *abci.Event) { e.Attributes = append(e.Attributes, e.Attributes[0]) }},
		{"duplicate topic", func(e *abci.Event) { e.Attributes = append(e.Attributes, e.Attributes[1]) }},
		{"duplicate data", func(e *abci.Event) { e.Attributes = append(e.Attributes, e.Attributes[2]) }},
		{"bad data hex", func(e *abci.Event) { e.Attributes[2].Value = []byte("zz") }},
		{"odd data hex", func(e *abci.Event) { e.Attributes[2].Value = []byte("a") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, f, idx := ethReceiptHandler(t)
			raw := tmtypes.Tx(ethEncodeTrx(t, ethTestTrx()))
			event := ethReceiptLogEvent(&ethtypes.Log{Address: common.HexToAddress("0x1234"), Topics: []common.Hash{{}}, Data: []byte{0xab}})
			tc.modify(&event)
			ethReceiptSetBlock(t, f, idx, 12, tmtypes.Txs{raw}, []*abci.ResponseDeliverTx{{Events: []abci.Event{event}}})
			response := ethServerRequest(t, handler, "eth_getTransactionReceipt", fmt.Sprintf(`[%q]`, hexutil.Encode(raw.Hash())))
			require.NotNil(t, response.Error)
			require.Equal(t, -32000, response.Error.Code)
			require.Contains(t, response.Error.Message, "invalid evm event")
			require.Empty(t, response.Result)
		})
	}
}

func TestEthReceiptFallbackAndGasErrors(t *testing.T) {
	for _, status := range []uint32{0, 7} {
		t.Run(fmt.Sprintf("fallback status %d", status), func(t *testing.T) {
			handler, f, idx := ethReceiptHandler(t)
			raw := tmtypes.Tx{0xff}
			ethReceiptSetBlock(t, f, idx, 12, tmtypes.Txs{raw}, []*abci.ResponseDeliverTx{{Code: status, GasUsed: 123}})
			var receipt ethTestReceiptJSON
			require.NoError(t, json.Unmarshal(ethReceiptRequest(t, handler, "eth_getTransactionReceipt", common.BytesToHash(raw.Hash())), &receipt))
			require.Equal(t, "0x"+strings.Repeat("00", 20), receipt.From)
			require.Nil(t, receipt.To)
			require.Nil(t, receipt.ContractAddress)
			require.Equal(t, "0x0", receipt.EffectiveGasPrice)
			require.Equal(t, "0x7b", receipt.GasUsed)
			require.Equal(t, receipt.GasUsed, receipt.CumulativeGasUsed)
			if status == 0 {
				require.Equal(t, "0x1", receipt.Status)
			} else {
				require.Equal(t, "0x0", receipt.Status)
			}
			transaction := ethReceiptRequest(t, handler, "eth_getTransactionByHash", common.BytesToHash(raw.Hash()))
			response := ethServerRequest(t, handler, "eth_getTransactionByBlockNumberAndIndex", `["latest","0x0"]`)
			require.Nil(t, response.Error)
			require.Equal(t, string(response.Result), string(transaction))
		})
	}
	for _, tc := range []struct {
		name    string
		results []*abci.ResponseDeliverTx
		message string
	}{
		{"overflow", []*abci.ResponseDeliverTx{{GasUsed: math.MaxInt64}, {GasUsed: math.MaxInt64}, {GasUsed: 2}}, "overflows uint64"},
		{"negative gas", []*abci.ResponseDeliverTx{{GasUsed: -1}, {}, {}}, "invalid gas used"},
		{"nil earlier result", []*abci.ResponseDeliverTx{nil, {}, {}}, "invalid gas used"},
		{"negative own gas", []*abci.ResponseDeliverTx{{}, {}, {GasUsed: -1}}, "negative"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, f, idx := ethReceiptHandler(t)
			txs := tmtypes.Txs{{0xff}, {0xfe}, {0xfd}}
			ethReceiptSetBlock(t, f, idx, 12, txs, tc.results)
			response := ethServerRequest(t, handler, "eth_getTransactionReceipt", fmt.Sprintf(`[%q]`, hexutil.Encode(txs[2].Hash())))
			require.NotNil(t, response.Error)
			require.Equal(t, -32000, response.Error.Code)
			require.Contains(t, response.Error.Message, tc.message)
		})
	}
}

func TestEthReceiptCanonicalEventScopeAndConsistency(t *testing.T) {
	for _, kind := range []string{"other event", "duplicate attribute", "index mismatch", "malformed block result", "invalid signature marker", "search store failure"} {
		t.Run(kind, func(t *testing.T) {
			handler, f, idx := ethReceiptHandler(t)
			signed, raw := ethReceiptSigned(t, handler, f, nil)
			event := ethReceiptHashEvent(signed.Hash())
			hash, want := signed.Hash(), ""
			switch kind {
			case "other event":
				event.Type = "other"
				hash = common.BytesToHash(raw.Hash())
			case "duplicate attribute":
				event.Attributes = append(event.Attributes, event.Attributes[0])
				want = "duplicate ethhash"
			case "index mismatch":
				want = "indexed transaction hash does not match block result"
			case "malformed block result":
				want = "invalid ethhash"
			case "invalid signature marker":
				var tx ctrlertypes.Trx
				require.NoError(t, tx.Decode(raw))
				tx.Sig[64] = 27
				raw = ethEncodeTrx(t, &tx)
				want = "invalid Ethereum signature marker"
			case "search store failure":
				want = "database read failed during search"
			}
			ethReceiptSetBlock(t, f, idx, 12, tmtypes.Txs{raw}, []*abci.ResponseDeliverTx{{GasUsed: 1, Events: []abci.Event{event}}})
			switch kind {
			case "index mismatch":
				f.txResults[12][0].Events = nil
			case "malformed block result":
				f.txResults[12][0].Events[0].Attributes[0].Value = []byte("not hex")
			case "search store failure":
				idx.store.readError = fmt.Errorf("database read failed during search")
			}
			for _, method := range []string{"eth_getTransactionByHash", "eth_getTransactionReceipt"} {
				response := ethServerRequest(t, handler, method, fmt.Sprintf(`[%q]`, hash.Hex()))
				if want == "" {
					require.Nil(t, response.Error)
					require.NotEqual(t, "null", string(response.Result))
					require.Equal(t, "null", string(ethReceiptRequest(t, handler, method, signed.Hash())))
				} else {
					require.NotNil(t, response.Error)
					require.Equal(t, -32000, response.Error.Code)
					require.Contains(t, response.Error.Message, want)
				}
			}
		})
	}
}

func TestEthReceiptLegacyCreationRecipients(t *testing.T) {
	for _, to := range [][]byte{nil, make([]byte, 20)} {
		t.Run(fmt.Sprintf("recipient length %d", len(to)), func(t *testing.T) {
			handler, f, idx := ethReceiptHandler(t)
			tx := ethTestTrx()
			tx.Type, tx.To = ctrlertypes.TRX_CONTRACT, to
			tx.Payload = &ctrlertypes.TrxPayloadContract{Data: []byte{0x60, 0x00}}
			raw := tmtypes.Tx(ethEncodeTrx(t, tx))
			address := ethcrypto.CreateAddress(common.BytesToAddress(tx.From), uint64(tx.Nonce))
			ethReceiptSetBlock(t, f, idx, 12, tmtypes.Txs{raw}, []*abci.ResponseDeliverTx{{
				GasUsed: 1, Events: []abci.Event{ethReceiptCreationEvent(address)},
			}})
			var receipt ethTestReceiptJSON
			require.NoError(t, json.Unmarshal(ethReceiptRequest(t, handler, "eth_getTransactionReceipt", common.BytesToHash(raw.Hash())), &receipt))
			want := hexutil.Encode(ethcrypto.CreateAddress(common.BytesToAddress(tx.From), uint64(tx.Nonce)).Bytes())
			require.Equal(t, &want, receipt.ContractAddress)
			require.Nil(t, receipt.To)
			t.Run("logs", func(t *testing.T) {
				require.Empty(t, receipt.Logs)
			})
			t.Run("logs bloom", func(t *testing.T) {
				require.Equal(t, "0x"+strings.Repeat("00", 256), receipt.LogsBloom)
			})
		})
	}
}

func TestEthPayerContractProjection(t *testing.T) {
	sender, err := ethcrypto.GenerateKey()
	require.NoError(t, err)
	payer, err := ethcrypto.GenerateKey()
	require.NoError(t, err)
	for _, tc := range []struct {
		name string
		to   []byte
	}{
		{"call", common.HexToAddress("0x1234").Bytes()},
		{"deployment", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler, f, idx := ethReceiptHandler(t)
			tx := ethTestTrx()
			tx.Type = ctrlertypes.TRX_CONTRACT | ctrlertypes.TRX_PAYER_FLAG
			tx.From = ethcrypto.PubkeyToAddress(sender.PublicKey).Bytes()
			tx.Payer = ethcrypto.PubkeyToAddress(payer.PublicKey).Bytes()
			tx.To = tc.to
			tx.Gas = 100_000
			tx.Payload = &ctrlertypes.TrxPayloadContract{Data: []byte{0x60, 0x00}}
			signer := ctrlertypes.NewSignerV1(new(uint256.Int).SetBytes(f.chainIDValue))
			_, err := signer.SignSender(tx, ethcrypto.FromECDSA(sender))
			require.NoError(t, err)
			_, err = signer.SignPayer(tx, ethcrypto.FromECDSA(payer))
			require.NoError(t, err)
			raw := tmtypes.Tx(ethEncodeTrx(t, tx))
			ethReceiptSetBlock(t, f, idx, 12, tmtypes.Txs{raw}, []*abci.ResponseDeliverTx{{GasUsed: 60_000}})
			hash := common.BytesToHash(raw.Hash())
			var projected ethTestTransactionJSON
			require.NoError(t, json.Unmarshal(ethReceiptRequest(t, handler, "eth_getTransactionByHash", hash), &projected))
			require.Equal(t, "0x6000", projected.Input)
			require.Equal(t, hexutil.Encode(tx.From), projected.From)
			require.Equal(t, "0x186a0", projected.Gas)
			var receipt ethTestReceiptJSON
			require.NoError(t, json.Unmarshal(ethReceiptRequest(t, handler, "eth_getTransactionReceipt", hash), &receipt))
			require.Equal(t, projected.From, receipt.From)
			require.Equal(t, projected.To, receipt.To)
			if tc.to == nil {
				require.Nil(t, projected.To)
				want := hexutil.Encode(ethcrypto.CreateAddress(common.BytesToAddress(tx.From), uint64(tx.Nonce)).Bytes())
				require.Equal(t, &want, receipt.ContractAddress)
			} else {
				want := hexutil.Encode(tc.to)
				require.Equal(t, &want, projected.To)
				require.Nil(t, receipt.ContractAddress)
			}
		})
	}
}
