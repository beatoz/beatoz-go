package eth

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/types/crypto"
	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	ethcrypto "github.com/ethereum/go-ethereum/crypto"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
	abci "github.com/tendermint/tendermint/abci/types"
	"github.com/tendermint/tendermint/consensus"
	tmtypes "github.com/tendermint/tendermint/types"
)

var updateWire = flag.Bool("update-wire", false, "rewrite the Ethereum JSON-RPC wire golden files")

const (
	wireBlockKeys = "number hash parentHash nonce sha3Uncles logsBloom transactionsRoot stateRoot receiptsRoot " +
		"miner difficulty totalDifficulty extraData size gasLimit gasUsed timestamp transactions uncles mixHash"
	wireTxKeys      = "hash nonce blockHash blockNumber blockTimestamp transactionIndex from to value gas gasPrice input type chainId v r s"
	wireReceiptKeys = "transactionHash transactionIndex blockHash blockNumber from to status gasUsed cumulativeGasUsed " +
		"effectiveGasPrice contractAddress logs logsBloom type"
)

func requireWireKeys(t *testing.T, object []byte, want string) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(object))
	token, err := dec.Token()
	require.NoError(t, err)
	require.Equal(t, json.Delim('{'), token)
	var keys []string
	for dec.More() {
		key, err := dec.Token()
		require.NoError(t, err)
		keys = append(keys, key.(string))
		var value json.RawMessage
		require.NoError(t, dec.Decode(&value))
	}
	require.Equal(t, strings.Fields(want), keys, "JSON object keys in wire order")
}

type wireGoldenCase struct {
	name, method, params, resultKeys string
}

func (tc wireGoldenCase) run(t *testing.T, handler http.Handler) {
	t.Helper()
	t.Run(tc.name, func(t *testing.T) {
		body := ethServerPost(t, handler, fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":%s}`, tc.method, tc.params))
		var response ethServerTestResponse
		require.NoError(t, json.Unmarshal(body, &response))
		if tc.resultKeys == "revert" {
			requireWireKeys(t, body, "jsonrpc id error")
			require.NotNil(t, response.Error)
			require.Equal(t, 3, response.Error.Code)
			require.NotEmpty(t, response.Error.Data)
		} else {
			require.Nil(t, response.Error)
			requireWireKeys(t, body, "jsonrpc id result")
			switch tc.resultKeys {
			case "null":
				require.Equal(t, "null", string(response.Result))
			case "":
				// Scalar and array results have no object keys.
			default:
				requireWireKeys(t, response.Result, tc.resultKeys)
			}
		}
		if tc.resultKeys == wireBlockKeys {
			var block struct{ Transactions []json.RawMessage }
			require.NoError(t, json.Unmarshal(response.Result, &block))
			for _, tx := range block.Transactions {
				if tx[0] == '{' {
					requireWireKeys(t, tx, wireTxKeys)
				}
			}
		}

		path := filepath.Join("testdata", "wire", tc.name+".json")
		if *updateWire {
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0755))
			require.NoError(t, os.WriteFile(path, body, 0644))
			return
		}
		want, err := os.ReadFile(path)
		require.NoError(t, err)
		require.Equal(t, string(want), string(body), "%s wire response", tc.method)
	})
}

func wireNativeTx(t *testing.T, version int32, signer ctrlertypes.ISigner) tmtypes.Tx {
	t.Helper()
	key := bytes.Repeat([]byte{2}, 32)
	priv, err := ethcrypto.ToECDSA(key)
	require.NoError(t, err)
	tx := ethTestTrx()
	tx.Version, tx.Nonce, tx.From = version, int64(version), crypto.Pub2Addr(&priv.PublicKey)
	_, err = signer.SignSender(tx, key)
	require.NoError(t, err)
	_, _, err = signer.VerifySender(tx)
	require.NoError(t, err)
	return ethEncodeTrx(t, tx)
}

func TestWireGoldenBlocksTransactionsReceipts(t *testing.T) {
	handler, f, idx := ethReceiptHandler(t)
	recipient := common.HexToAddress("0xabcdef")
	transfer, rawTransfer := ethReceiptSigned(t, handler, f, func(tx *ethtypes.LegacyTx) {
		tx.To, tx.Nonce, tx.Value = &recipient, 0, new(big.Int).Lsh(big.NewInt(1), 80)
	})
	creation, rawCreation := ethReceiptSigned(t, handler, f, func(tx *ethtypes.LegacyTx) {
		tx.To, tx.Nonce, tx.Value = nil, 1, new(big.Int)
		tx.Gas, tx.Data = 90000, []byte{0x60, 0x00, 0x00}
	})
	from, err := ethtypes.Sender(ethtypes.NewEIP155Signer(creation.ChainId()), creation)
	require.NoError(t, err)
	contract := ethcrypto.CreateAddress(from, creation.Nonce())
	call, rawCall := ethReceiptSigned(t, handler, f, func(tx *ethtypes.LegacyTx) {
		tx.To, tx.Nonce, tx.Value = &contract, 2, new(big.Int)
		tx.Gas, tx.Data = 75000, []byte{0x00, 0xab, 0xff}
	})
	chainID := new(uint256.Int).SetBytes(f.chainIDValue)
	v0 := wireNativeTx(t, 0, ctrlertypes.NewSignerV0(chainID))
	v1 := wireNativeTx(t, 1, ctrlertypes.NewSignerV1(chainID))

	topicA, topicB := common.HexToHash("0xcafe"), common.HexToHash("0xbabe")
	ethReceiptSetBlock(t, f, idx, 10, nil, nil)
	txs := tmtypes.Txs{rawTransfer, rawCreation, rawCall, v0, v1, {0xff}}
	ethReceiptSetBlock(t, f, idx, 11, txs, []*abci.ResponseDeliverTx{
		{GasUsed: 21000, Events: []abci.Event{ethReceiptHashEvent(transfer.Hash())}},
		{GasUsed: 53000, Events: []abci.Event{ethReceiptHashEvent(creation.Hash()),
			ethReceiptLogEvent(&ethtypes.Log{Address: contract, Topics: []common.Hash{topicA}})}},
		{GasUsed: 32000, Events: []abci.Event{ethReceiptHashEvent(call.Hash()),
			ethReceiptLogEvent(&ethtypes.Log{Address: contract, Topics: []common.Hash{topicA, topicB}, Data: []byte{0x00, 0x01, 0xff}}),
			ethReceiptLogEvent(&ethtypes.Log{Address: recipient, Topics: []common.Hash{topicB}, Data: []byte{0xab}})}},
		{GasUsed: 5000}, {GasUsed: 5000}, {Code: 1},
	})
	block := f.blocks[11]
	block.Block.LastBlockID = f.blocks[10].BlockID
	block.Block.DataHash = txs.Hash()

	reverted, rawReverted := ethReceiptSigned(t, handler, f, func(tx *ethtypes.LegacyTx) {
		tx.To, tx.Nonce, tx.Gas, tx.Data = &contract, 3, 60000, []byte{0xfd}
	})
	ethReceiptSetBlock(t, f, idx, 12, tmtypes.Txs{rawReverted}, []*abci.ResponseDeliverTx{
		{Code: 7, Log: "execution reverted", GasUsed: 25000, Events: []abci.Event{ethReceiptHashEvent(reverted.Hash())}},
	})
	f.govValues = map[int64][]byte{
		11: []byte(`{"blockGasLimit":"200000","gasPrice":"48000000000","minTrxGas":"5000"}`),
		12: []byte(`{"blockGasLimit":"200000","gasPrice":"48000000000","minTrxGas":"5000"}`),
	}

	hash := common.BytesToHash(block.BlockID.Hash).Hex()
	byHash := func(h common.Hash) string { return fmt.Sprintf(`[%q]`, h.Hex()) }
	native := common.BytesToHash(v1.Hash())
	unknown := common.Hash{}
	for _, tc := range []wireGoldenCase{
		{"block_by_number_hashes", "eth_getBlockByNumber", `["0xb",false]`, wireBlockKeys},
		{"block_by_number_full", "eth_getBlockByNumber", `["0xb",true]`, wireBlockKeys},
		{"block_by_number_empty", "eth_getBlockByNumber", `["0xa",true]`, wireBlockKeys},
		{"block_by_number_missing", "eth_getBlockByNumber", `["0xd",true]`, "null"},
		{"block_by_hash_hashes", "eth_getBlockByHash", fmt.Sprintf(`[%q,false]`, hash), wireBlockKeys},
		{"block_by_hash_full", "eth_getBlockByHash", fmt.Sprintf(`[%q,true]`, hash), wireBlockKeys},
		{"tx_by_hash_transfer", "eth_getTransactionByHash", byHash(transfer.Hash()), wireTxKeys},
		{"tx_by_hash_creation", "eth_getTransactionByHash", byHash(creation.Hash()), wireTxKeys},
		{"tx_by_hash_native", "eth_getTransactionByHash", byHash(native), wireTxKeys},
		{"tx_by_hash_missing", "eth_getTransactionByHash", byHash(unknown), "null"},
		{"tx_by_number_index", "eth_getTransactionByBlockNumberAndIndex", `["0xb","0x2"]`, wireTxKeys},
		{"tx_by_number_index_missing", "eth_getTransactionByBlockNumberAndIndex", `["0xb","0x6"]`, "null"},
		{"tx_by_hash_index", "eth_getTransactionByBlockHashAndIndex", fmt.Sprintf(`[%q,"0x3"]`, hash), wireTxKeys},
		{"tx_by_hash_index_missing", "eth_getTransactionByBlockHashAndIndex", fmt.Sprintf(`[%q,"0x6"]`, hash), "null"},
		{"receipt_transfer", "eth_getTransactionReceipt", byHash(transfer.Hash()), wireReceiptKeys},
		{"receipt_creation", "eth_getTransactionReceipt", byHash(creation.Hash()), wireReceiptKeys},
		{"receipt_call", "eth_getTransactionReceipt", byHash(call.Hash()), wireReceiptKeys},
		{"receipt_reverted", "eth_getTransactionReceipt", byHash(reverted.Hash()), wireReceiptKeys},
		{"receipt_native", "eth_getTransactionReceipt", byHash(native), wireReceiptKeys},
		{"receipt_undecodable", "eth_getTransactionReceipt", byHash(common.BytesToHash(txs[5].Hash())), wireReceiptKeys},
		{"receipt_missing", "eth_getTransactionReceipt", byHash(unknown), "null"},
		{"logs_range", "eth_getLogs", `[{"fromBlock":"0xa","toBlock":"0xc"}]`, ""},
		{"logs_empty", "eth_getLogs", `[{"fromBlock":"0xa","toBlock":"0xa"}]`, ""},
		{"fee_history_rewards", "eth_feeHistory", `["0x3","0xc",[0,50,100]]`, "oldestBlock baseFeePerGas gasUsedRatio reward"},
		{"fee_history_no_rewards", "eth_feeHistory", `["0x3","0xc"]`, "oldestBlock baseFeePerGas gasUsedRatio"},
		{"block_tx_count_by_number", "eth_getBlockTransactionCountByNumber", `["0xb"]`, ""},
		{"block_tx_count_by_hash", "eth_getBlockTransactionCountByHash", fmt.Sprintf(`[%q]`, hash), ""},
	} {
		tc.run(t, handler)
	}
}

func TestWireGoldenQueries(t *testing.T) {
	handler, f := ethTestRPCHandler(t)
	address := common.HexToAddress("0xabcdef")
	f.accounts[string(address[:])] = []byte(`{"nonce":"42","balance":"18446744073709551617","code":"0060AB"}`)
	f.storageValue = common.HexToHash("0xabcdef").Bytes()
	f.callResult = ctrlertypes.VMCallResult{UsedGas: 21001, ReturnData: []byte{0x00, 0xde, 0xad}}
	accountParams := fmt.Sprintf(`[%q,"latest"]`, address.Hex())
	callParams := fmt.Sprintf(`[{"to":%q,"input":"0x00abff"},"latest"]`, address.Hex())
	for _, tc := range []wireGoldenCase{
		{"block_number", "eth_blockNumber", `[]`, ""},
		{"chain_id", "eth_chainId", `[]`, ""},
		{"gas_price", "eth_gasPrice", `[]`, ""},
		{"max_priority_fee_per_gas", "eth_maxPriorityFeePerGas", `[]`, ""},
		{"balance", "eth_getBalance", accountParams, ""},
		{"transaction_count", "eth_getTransactionCount", accountParams, ""},
		{"code", "eth_getCode", accountParams, ""},
		{"storage_at", "eth_getStorageAt", fmt.Sprintf(`[%q,"0x1","latest"]`, address.Hex()), ""},
		{"call_success", "eth_call", callParams, ""},
		{"estimate_gas", "eth_estimateGas", callParams, ""},
		{"syncing_idle", "eth_syncing", `[]`, ""},
	} {
		tc.run(t, handler)
	}
	f.callResult = ctrlertypes.VMCallResult{Err: "execution reverted", ReturnData: []byte{0xde, 0xad, 0xbe, 0xef}}
	wireGoldenCase{"call_revert", "eth_call", callParams, "revert"}.run(t, handler)
	f.env.ConsensusReactor = consensus.NewReactor(&consensus.State{}, true)
	wireGoldenCase{"syncing_active", "eth_syncing", `[]`, "startingBlock currentBlock highestBlock"}.run(t, handler)
}
