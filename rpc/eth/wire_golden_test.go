package eth

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math/big"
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
	tmtypes "github.com/tendermint/tendermint/types"
)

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

func TestWireGolden(t *testing.T) {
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

	f.txResults[12] = []*abci.ResponseDeliverTx{{GasUsed: 25000}}
	f.govValues = map[int64][]byte{
		11: []byte(`{"blockGasLimit":"200000","gasPrice":"48000000000","minTrxGas":"5000"}`),
		12: []byte(`{"blockGasLimit":"200000","gasPrice":"48000000000","minTrxGas":"5000"}`),
	}

	byHash := func(h common.Hash) string { return fmt.Sprintf(`[%q]`, h.Hex()) }
	used := make(map[string]bool)
	for _, tc := range []struct{ name, method, params, resultKeys string }{
		{"block_by_number_full", "eth_getBlockByNumber", `["0xb",true]`, wireBlockKeys},
		{"receipt_creation", "eth_getTransactionReceipt", byHash(creation.Hash()), wireReceiptKeys},
		{"receipt_call", "eth_getTransactionReceipt", byHash(call.Hash()), wireReceiptKeys},
		{"fee_history_rewards", "eth_feeHistory", `["0x3","0xc",[0,50,100]]`, "oldestBlock baseFeePerGas gasUsedRatio reward"},
	} {
		used[tc.name] = true
		t.Run(tc.name, func(t *testing.T) {
			want, ok := wireGolden[tc.name]
			require.True(t, ok, "missing wire golden for %s", tc.name)
			body := ethServerPost(t, handler, fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":%q,"params":%s}`, tc.method, tc.params))
			if string(body) != want {
				t.Errorf("%s (%s) wire response mismatch\nwant: %q\n got: %q", tc.name, tc.method, want, body)
			}
			var response ethServerTestResponse
			require.NoError(t, json.Unmarshal(body, &response))
			require.Nil(t, response.Error)
			requireWireKeys(t, body, "jsonrpc id result")
			requireWireKeys(t, response.Result, tc.resultKeys)
			if tc.resultKeys == wireBlockKeys {
				var block struct{ Transactions []json.RawMessage }
				require.NoError(t, json.Unmarshal(response.Result, &block))
				for _, tx := range block.Transactions {
					requireWireKeys(t, tx, wireTxKeys)
				}
			}
		})
	}
	for name := range wireGolden {
		if !used[name] {
			t.Errorf("unused wire golden for %s", name)
		}
	}
}

var wireGolden = map[string]string{
	"block_by_number_full": "{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"number\":\"0xb\",\"hash\":\"0x0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b\",\"parentHash\":\"0x0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a\",\"nonce\":\"0x0000000000000000\",\"sha3Uncles\":\"0x1dcc4de8dec75d7aab85b567b6ccd41ad312451b948a7413f0a142fd40d49347\",\"logsBloom\":\"0x00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000004000000000008000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000060000000000004010000000000000000000000000000000000000000000000010000000000000000000000000000000000000200000000010000000000000000000000000000000000000000000000000000000000000000000000200000000000000000000000000000000000000000000000000000000000000000000000000004000000000400000\",\"transactionsRoot\":\"0x66d1450daf5d9f0f556e8c9196670a3029186746341ced2a082163ab2fe0582e\",\"stateRoot\":\"0x0000000000000000000000000000000000000000000000000000000000001234\",\"receiptsRoot\":\"0x0000000000000000000000000000000000000000000000000000000000000000\",\"miner\":\"0xabababababababababababababababababababab\",\"difficulty\":\"0x0\",\"totalDifficulty\":\"0x0\",\"extraData\":\"0x\",\"size\":\"0x307\",\"gasLimit\":\"0x30d40\",\"gasUsed\":\"0x1c520\",\"timestamp\":\"0x10\",\"transactions\":[{\"hash\":\"0x1bd3f324e9a8fc3c402dfa629bee47430eb3620708df6cfd822175884cc14571\",\"nonce\":\"0x0\",\"blockHash\":\"0x0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b\",\"blockNumber\":\"0xb\",\"blockTimestamp\":\"0x10\",\"transactionIndex\":\"0x0\",\"from\":\"0x1a642f0e3c3af545e7acbd38b07251b3990914f1\",\"to\":\"0x0000000000000000000000000000000000abcdef\",\"value\":\"0x100000000000000000000\",\"gas\":\"0x5208\",\"gasPrice\":\"0xb2d05e000\",\"input\":\"0x\",\"type\":\"0x0\",\"chainId\":\"0xbea701\",\"v\":\"0x17d4e25\",\"r\":\"0xb8a04a118e3a9f609b9b3459dd431a8005de952ad6c371705bcec5be491058\",\"s\":\"0x59587733c41fd353ce01a46c6af4847b78bdc734d314498b1241f72ed042984\"},{\"hash\":\"0xb343a057981d748cbf6c4f480ecd70522e8f2d6bb205f48f46f1d0e3f717fbbc\",\"nonce\":\"0x1\",\"blockHash\":\"0x0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b\",\"blockNumber\":\"0xb\",\"blockTimestamp\":\"0x10\",\"transactionIndex\":\"0x1\",\"from\":\"0x1a642f0e3c3af545e7acbd38b07251b3990914f1\",\"to\":null,\"value\":\"0x0\",\"gas\":\"0x15f90\",\"gasPrice\":\"0xb2d05e000\",\"input\":\"0x600000\",\"type\":\"0x0\",\"chainId\":\"0xbea701\",\"v\":\"0x17d4e26\",\"r\":\"0x5ae360b389878025a896c5a85933487a25eac08a85eb2e6c8b491fd343ee10e\",\"s\":\"0x168de644deb2a814a5bc6f5d5c51716d1faeac2711ac327f9cddf5e38302631e\"},{\"hash\":\"0x23f6fd450ab5cdaa51e3fef8824fc42e15d628b56b2d1aef1029cc4c30968f32\",\"nonce\":\"0x2\",\"blockHash\":\"0x0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b\",\"blockNumber\":\"0xb\",\"blockTimestamp\":\"0x10\",\"transactionIndex\":\"0x2\",\"from\":\"0x1a642f0e3c3af545e7acbd38b07251b3990914f1\",\"to\":\"0x248e85939e48ca12a20cdf80e60d9e3d380ca7f9\",\"value\":\"0x0\",\"gas\":\"0x124f8\",\"gasPrice\":\"0xb2d05e000\",\"input\":\"0x00abff\",\"type\":\"0x0\",\"chainId\":\"0xbea701\",\"v\":\"0x17d4e26\",\"r\":\"0x6ecbe863d72e0f28af75340b42941a33c3ac8c452cc5c1dd3f3b748d4dfb8a80\",\"s\":\"0x2b6bca59e9292be0a14d7c23abb5b0456d35e89d67cdc931e159928729afc043\"},{\"hash\":\"0x24da7c7533ae4be3f93d5e980fafa7214cba3c4c3be5ad7f34eae187868ded9e\",\"nonce\":\"0x0\",\"blockHash\":\"0x0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b\",\"blockNumber\":\"0xb\",\"blockTimestamp\":\"0x10\",\"transactionIndex\":\"0x3\",\"from\":\"0x5050a4f4b3f9338c3472dcc01a87c76a144b3c9c\",\"to\":\"0xcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd\",\"value\":\"0x100\",\"gas\":\"0x1388\",\"gasPrice\":\"0xb2d05e000\",\"input\":\"0x\",\"type\":\"0x0\",\"chainId\":\"0xbea701\",\"v\":\"0x1\",\"r\":\"0x9cfc53f6ea470b397cdc55d1b4a2fa7d47cb47783a668b066945a31096c48e41\",\"s\":\"0x228bc40816aac23dd810c983c6bc2babfbb46604234f117bac6865261424567b\"},{\"hash\":\"0x6ed4917d6609b664900e3d161dada7162794d83918fa3787dbb2775a5e8ad4c4\",\"nonce\":\"0x1\",\"blockHash\":\"0x0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b\",\"blockNumber\":\"0xb\",\"blockTimestamp\":\"0x10\",\"transactionIndex\":\"0x4\",\"from\":\"0x5050a4f4b3f9338c3472dcc01a87c76a144b3c9c\",\"to\":\"0xcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcdcd\",\"value\":\"0x100\",\"gas\":\"0x1388\",\"gasPrice\":\"0xb2d05e000\",\"input\":\"0x\",\"type\":\"0x0\",\"chainId\":\"0xbea701\",\"v\":\"0x1c\",\"r\":\"0x14fb9c63e7b6c8b1c54c285748b3094d1d9cba2004e78c58e2829d8ae8e13012\",\"s\":\"0x39ad06b57a135f20e74cd9a2a33ec80784f5bb7514a9941fe0a49d1b77168910\"},{\"hash\":\"0xa8100ae6aa1940d0b663bb31cd466142ebbdbd5187131b92d93818987832eb89\",\"nonce\":\"0x0\",\"blockHash\":\"0x0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b\",\"blockNumber\":\"0xb\",\"blockTimestamp\":\"0x10\",\"transactionIndex\":\"0x5\",\"from\":\"0x0000000000000000000000000000000000000000\",\"to\":null,\"value\":\"0x0\",\"gas\":\"0x0\",\"gasPrice\":\"0x0\",\"input\":\"0xff\",\"type\":\"0x0\",\"chainId\":\"0xbea701\",\"v\":\"0x0\",\"r\":\"0x0\",\"s\":\"0x0\"}],\"uncles\":[],\"mixHash\":\"0x0000000000000000000000000000000000000000000000000000000000000000\"}}\n",
	"fee_history_rewards":  "{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"oldestBlock\":\"0xa\",\"baseFeePerGas\":[\"0x0\",\"0x0\",\"0x0\",\"0x0\"],\"gasUsedRatio\":[0,0.58,0.125],\"reward\":[[\"0x0\",\"0x0\",\"0x0\"],[\"0x0\",\"0x0\",\"0x0\"],[\"0x0\",\"0x0\",\"0x0\"]]}}\n",
	"receipt_call":         "{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"transactionHash\":\"0x23f6fd450ab5cdaa51e3fef8824fc42e15d628b56b2d1aef1029cc4c30968f32\",\"transactionIndex\":\"0x2\",\"blockHash\":\"0x0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b\",\"blockNumber\":\"0xb\",\"from\":\"0x1a642f0e3c3af545e7acbd38b07251b3990914f1\",\"to\":\"0x248e85939e48ca12a20cdf80e60d9e3d380ca7f9\",\"status\":\"0x1\",\"gasUsed\":\"0x7d00\",\"cumulativeGasUsed\":\"0x19e10\",\"effectiveGasPrice\":\"0xb2d05e000\",\"contractAddress\":null,\"logs\":[{\"address\":\"0x248e85939e48ca12a20cdf80e60d9e3d380ca7f9\",\"topics\":[\"0x000000000000000000000000000000000000000000000000000000000000cafe\",\"0x000000000000000000000000000000000000000000000000000000000000babe\"],\"data\":\"0x0001ff\",\"blockNumber\":\"0xb\",\"transactionHash\":\"0x23f6fd450ab5cdaa51e3fef8824fc42e15d628b56b2d1aef1029cc4c30968f32\",\"transactionIndex\":\"0x2\",\"blockHash\":\"0x0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b\",\"logIndex\":\"0x1\",\"removed\":false},{\"address\":\"0x0000000000000000000000000000000000abcdef\",\"topics\":[\"0x000000000000000000000000000000000000000000000000000000000000babe\"],\"data\":\"0xab\",\"blockNumber\":\"0xb\",\"transactionHash\":\"0x23f6fd450ab5cdaa51e3fef8824fc42e15d628b56b2d1aef1029cc4c30968f32\",\"transactionIndex\":\"0x2\",\"blockHash\":\"0x0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b\",\"logIndex\":\"0x2\",\"removed\":false}],\"logsBloom\":\"0x00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000004000000000008000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000060000000000004010000000000000000000000000000000000000000000000010000000000000000000000000000000000000200000000010000000000000000000000000000000000000000000000000000000000000000000000200000000000000000000000000000000000000000000000000000000000000000000000000004000000000400000\",\"type\":\"0x0\"}}\n",
	"receipt_creation":     "{\"jsonrpc\":\"2.0\",\"id\":1,\"result\":{\"transactionHash\":\"0xb343a057981d748cbf6c4f480ecd70522e8f2d6bb205f48f46f1d0e3f717fbbc\",\"transactionIndex\":\"0x1\",\"blockHash\":\"0x0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b\",\"blockNumber\":\"0xb\",\"from\":\"0x1a642f0e3c3af545e7acbd38b07251b3990914f1\",\"to\":null,\"status\":\"0x1\",\"gasUsed\":\"0xcf08\",\"cumulativeGasUsed\":\"0x12110\",\"effectiveGasPrice\":\"0xb2d05e000\",\"contractAddress\":\"0x248e85939e48ca12a20cdf80e60d9e3d380ca7f9\",\"logs\":[{\"address\":\"0x248e85939e48ca12a20cdf80e60d9e3d380ca7f9\",\"topics\":[\"0x000000000000000000000000000000000000000000000000000000000000cafe\"],\"data\":\"0x\",\"blockNumber\":\"0xb\",\"transactionHash\":\"0xb343a057981d748cbf6c4f480ecd70522e8f2d6bb205f48f46f1d0e3f717fbbc\",\"transactionIndex\":\"0x1\",\"blockHash\":\"0x0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b\",\"logIndex\":\"0x0\",\"removed\":false}],\"logsBloom\":\"0x00000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000004000000000008000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000040000000000000010000000000000000000000000000000000000000000000010000000000000000000000000000000000000200000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000000\",\"type\":\"0x0\"}}\n",
}
