package eth

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"math/big"
	"strings"
	"testing"
	"time"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/ethclient"
	gethrpc "github.com/ethereum/go-ethereum/rpc"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
	abci "github.com/tendermint/tendermint/abci/types"
	tmjson "github.com/tendermint/tendermint/libs/json"
	coretypes "github.com/tendermint/tendermint/rpc/core/types"
	tmtypes "github.com/tendermint/tendermint/types"
)

func ethTestBlock(height int64) *coretypes.ResultBlock {
	return &coretypes.ResultBlock{
		BlockID: tmtypes.BlockID{Hash: bytes.Repeat([]byte{0xaa}, 32)},
		Block: &tmtypes.Block{Header: tmtypes.Header{
			Height: height, Time: time.Unix(16, 123).UTC(),
			AppHash: []byte{0x12, 0x34}, ProposerAddress: bytes.Repeat([]byte{0xab}, 20),
		}},
	}
}

func ethTestTrx() *ctrlertypes.Trx {
	sig := make([]byte, 65)
	sig[31], sig[63], sig[64] = 1, 2, 27
	return &ctrlertypes.Trx{
		Version: 1, Time: 16, Nonce: 15, From: bytes.Repeat([]byte{0xab}, 20), To: bytes.Repeat([]byte{0xcd}, 20),
		Amount: uint256.NewInt(256), Gas: 5000, GasPrice: uint256.NewInt(48000000000), Type: ctrlertypes.TRX_TRANSFER, Sig: sig,
	}
}

func ethEncodeTrx(t *testing.T, tx *ctrlertypes.Trx) []byte {
	t.Helper()
	bz, err := tx.Encode()
	require.NoError(t, err)
	return bz
}

func ethTestBlockFields(t *testing.T, raw json.RawMessage) map[string]json.RawMessage {
	t.Helper()
	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(raw, &fields))
	for _, name := range []string{
		"number", "hash", "parentHash", "nonce", "sha3Uncles", "logsBloom", "transactionsRoot",
		"stateRoot", "receiptsRoot", "miner", "difficulty", "totalDifficulty", "extraData",
		"size", "gasLimit", "gasUsed", "timestamp", "mixHash",
	} {
		require.True(t, bytes.HasPrefix(fields[name], []byte{'"'}), "%s must be a JSON string, got %s", name, fields[name])
	}
	var uncles []string
	require.NoError(t, json.Unmarshal(fields["uncles"], &uncles))
	return fields
}

type ethTestTransactionJSON struct {
	Hash, Nonce, BlockHash, BlockNumber, BlockTimestamp, TransactionIndex string
	From                                                                  string
	To                                                                    *string
	Value, Gas, GasPrice, Input, Type, ChainID, V, R, S                   string
}

func ethTestNativeTransaction(t *testing.T, raw tmtypes.Tx, header ethBlockHeader, index uint64, chainID *big.Int) *ethTransaction {
	t.Helper()
	decoded, err := decodeEthTransaction(raw)
	require.NoError(t, err)
	included := ethIncludedTransaction{block: header, index: index, hash: common.BytesToHash(raw.Hash()), decoded: decoded, chainID: chainID}
	return included.transaction()
}

func TestFormatEthBlockEmpty(t *testing.T) {
	block := ethTestBlock(1)
	pb, err := block.Block.ToProto()
	require.NoError(t, err)
	bz, err := pb.Marshal()
	require.NoError(t, err)
	zeroHash := "0x" + strings.Repeat("00", 32)
	for _, details := range []bool{false, true} {
		result, err := formatEthBlock(block, &coretypes.ResultBlockResults{Height: 1}, 120000000, big.NewInt(0xbea701), details)
		require.NoError(t, err)
		encoded, err := json.Marshal(result)
		require.NoError(t, err)
		want := map[string]interface{}{
			"number": "0x1", "hash": "0x" + strings.Repeat("aa", 32), "parentHash": zeroHash,
			"nonce": "0x0000000000000000", "sha3Uncles": "0x1dcc4de8dec75d7aab85b567b6ccd41ad312451b948a7413f0a142fd40d49347",
			"logsBloom": "0x" + strings.Repeat("00", 256), "transactionsRoot": ethtypes.EmptyTxsHash.Hex(),
			"stateRoot": "0x" + strings.Repeat("00", 30) + "1234", "receiptsRoot": zeroHash,
			"miner": "0x" + strings.Repeat("ab", 20), "difficulty": "0x0", "totalDifficulty": "0x0",
			"extraData": "0x", "size": hexutil.EncodeUint64(uint64(len(bz))), "gasLimit": "0x7270e00",
			"gasUsed": "0x0", "timestamp": "0x10", "transactions": []string{}, "uncles": []string{}, "mixHash": zeroHash,
		}
		wantJSON, err := json.Marshal(want)
		require.NoError(t, err)
		require.JSONEq(t, string(wantJSON), string(encoded))
		require.NotContains(t, string(encoded), "baseFeePerGas")
		// The actual route returns RawMessage, including its interface-valued transactions.
		raw := json.RawMessage(encoded)
		tmEncoded, err := tmjson.Marshal(&raw)
		require.NoError(t, err)
		require.JSONEq(t, string(wantJSON), string(tmEncoded))
	}
}

func TestEthClientBlockTransactionsRoot(t *testing.T) {
	_, fixture := ethTestRPCHandler(t)
	server, err := newEthRPCServer()
	require.NoError(t, err)
	defer server.Stop()
	client := ethclient.NewClient(gethrpc.DialInProc(server))
	defer client.Close()

	fixture.blocks[10].Block.Txs = nil
	for _, height := range []int64{10, 11} {
		block := fixture.blocks[height].Block
		block.DataHash = block.Txs.Hash()
		got, err := client.BlockByNumber(context.Background(), big.NewInt(height))
		require.NoError(t, err)
		require.Len(t, got.Transactions(), len(block.Txs))
		want := common.BytesToHash(block.DataHash)
		if len(block.Txs) == 0 {
			want = ethtypes.EmptyTxsHash
		}
		require.Equal(t, want, got.TxHash())
	}
}

func TestFormatEthBlockTransactions(t *testing.T) {
	transfer, contract := ethTestTrx(), ethTestTrx()
	contract.Nonce = 16
	contract.Type = ctrlertypes.TRX_CONTRACT
	contract.Payload = &ctrlertypes.TrxPayloadContract{Data: []byte{0x60, 0x00, 0xab, 0xff}}
	block := ethTestBlock(42)
	block.Block.Txs = tmtypes.Txs{ethEncodeTrx(t, transfer), ethEncodeTrx(t, contract)}
	block.Block.LastBlockID.Hash = bytes.Repeat([]byte{0xbb}, 32)
	block.Block.DataHash = bytes.Repeat([]byte{0xcc}, 32)
	block.Block.LastResultsHash = bytes.Repeat([]byte{0xdd}, 32)
	block.Block.AppHash = append([]byte{0xff, 0xee}, bytes.Repeat([]byte{0x11}, 32)...)
	results := &coretypes.ResultBlockResults{Height: 42, TxsResults: []*abci.ResponseDeliverTx{{GasUsed: 1000}, {GasUsed: 2000}}}
	hashes := make([]string, 0, 2)
	for _, bz := range block.Block.Txs {
		hash := sha256.Sum256(bz)
		hashes = append(hashes, "0x"+hex.EncodeToString(hash[:]))
	}
	result, err := formatEthBlock(block, results, 120000000, big.NewInt(0xbea701), false)
	require.NoError(t, err)
	requireEthJSON(t, hashes, result.Transactions)
	requireEthJSON(t, "0xbb8", result.GasUsed)
	requireEthJSON(t, "0x"+strings.Repeat("bb", 32), result.ParentHash)
	requireEthJSON(t, "0x"+strings.Repeat("cc", 32), result.TransactionsRoot)
	requireEthJSON(t, "0x"+strings.Repeat("dd", 32), result.ReceiptsRoot)
	requireEthJSON(t, "0x"+strings.Repeat("11", 32), result.StateRoot)

	result, err = formatEthBlock(block, results, 120000000, big.NewInt(0xbea701), true)
	require.NoError(t, err)
	txs := result.Transactions.([]*ethTransaction)
	require.Len(t, txs, 2)
	to := "0x" + strings.Repeat("cd", 20)
	requireEthJSON(t, map[string]any{
		"hash": hashes[0], "nonce": "0xf", "blockHash": "0x" + strings.Repeat("aa", 32), "blockNumber": "0x2a", "blockTimestamp": result.Timestamp, "transactionIndex": "0x0",
		"from": "0x" + strings.Repeat("ab", 20), "to": &to, "value": "0x100", "gas": "0x1388", "gasPrice": "0xb2d05e000",
		"input": "0x", "type": "0x0", "chainId": "0xbea701", "v": "0x1b", "r": "0x1", "s": "0x2",
	}, txs[0])
	requireEthJSON(t, result.Timestamp, txs[1].BlockTimestamp)
	requireEthJSON(t, hashes[1], txs[1].Hash)
	requireEthJSON(t, "0x1", txs[1].TransactionIndex)
	requireEthJSON(t, "0x10", txs[1].Nonce)
	requireEthJSON(t, "0x6000abff", txs[1].Input)
	requireEthJSON(t, &to, txs[1].To)
	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	require.Contains(t, string(encoded), `"transactions":[{"hash":`)
	require.Contains(t, string(encoded), `"blockNumber":"0x2a","blockTimestamp":"0x10"`)
	require.NotContains(t, string(encoded), "baseFeePerGas")
}

func TestFormatEthTransactionCreationAndSignature(t *testing.T) {
	header := ethBlockHeader{number: 1, timestamp: 0x10}
	for _, to := range [][]byte{nil, make([]byte, 20)} {
		for _, v := range []byte{0, 1, 27, 28} {
			tx := ethTestTrx()
			tx.To, tx.Type, tx.Payload, tx.Sig[64] = to, ctrlertypes.TRX_CONTRACT, &ctrlertypes.TrxPayloadContract{}, v
			result := ethTestNativeTransaction(t, ethEncodeTrx(t, tx), header, 0, big.NewInt(1))
			require.Nil(t, result.To)
			requireEthJSON(t, hexutil.EncodeUint64(uint64(v)), result.V)
			requireEthJSON(t, "0x", result.Input)
			encoded, err := json.Marshal(result)
			require.NoError(t, err)
			require.Contains(t, string(encoded), `"to":null`)
		}
	}
	// A transfer to the zero address is still a transfer.
	tx := ethTestTrx()
	tx.To = make([]byte, 20)
	tx.Amount = new(uint256.Int).SetAllOne()
	result := ethTestNativeTransaction(t, ethEncodeTrx(t, tx), header, 0, big.NewInt(1))
	requireEthJSON(t, "0x"+strings.Repeat("00", 20), *result.To)
	requireEthJSON(t, "0x"+strings.Repeat("ff", 32), result.Value)
}

func TestEthConversionErrors(t *testing.T) {
	block := ethTestBlock(1)
	block.Block.Txs = tmtypes.Txs{ethEncodeTrx(t, ethTestTrx()), {0xff}, ethEncodeTrx(t, ethTestTrx())}
	results := &coretypes.ResultBlockResults{Height: 1, TxsResults: []*abci.ResponseDeliverTx{{GasUsed: 1}, {GasUsed: 1}, {GasUsed: 1}}}
	result, err := formatEthBlock(block, results, 100, big.NewInt(1), true)
	require.NoError(t, err)
	txs := result.Transactions.([]*ethTransaction)
	require.Len(t, txs, 3)
	requireEthJSON(t, map[string]any{
		"hash": hexutil.Encode(block.Block.Txs[1].Hash()), "blockHash": hexutil.Encode(block.BlockID.Hash),
		"blockNumber": "0x1", "blockTimestamp": result.Timestamp, "transactionIndex": "0x1", "from": "0x" + strings.Repeat("00", 20), "to": nil,
		"value": "0x0", "gas": "0x0", "gasPrice": "0x0", "nonce": "0x0", "input": "0xff",
		"type": "0x0", "chainId": "0x1", "v": "0x0", "r": "0x0", "s": "0x0",
	}, txs[1])
	header := ethBlockHeader{hash: common.BytesToHash(block.BlockID.Hash), number: 1, timestamp: 0x10}
	for _, i := range []int{0, 2} {
		want := ethTestNativeTransaction(t, block.Block.Txs[i], header, uint64(i), big.NewInt(1))
		require.Equal(t, want, txs[i])
	}
	_, err = decodeEthTransaction(block.Block.Txs[1])
	require.ErrorContains(t, err, "decode BEATOZ transaction")
	for _, change := range []func(*ctrlertypes.Trx){
		func(tx *ctrlertypes.Trx) { tx.Sig = nil },
		func(tx *ctrlertypes.Trx) { tx.From = nil },
		func(tx *ctrlertypes.Trx) { tx.Nonce = -1 },
		func(tx *ctrlertypes.Trx) { tx.Gas = -1 },
	} {
		tx := ethTestTrx()
		change(tx)
		_, err := decodeEthTransaction(ethEncodeTrx(t, tx))
		require.Error(t, err)
	}
	for _, results := range []*coretypes.ResultBlockResults{
		nil, {TxsResults: []*abci.ResponseDeliverTx{nil}}, {TxsResults: []*abci.ResponseDeliverTx{{GasUsed: -1}}},
		{TxsResults: []*abci.ResponseDeliverTx{{GasUsed: math.MaxInt64}, {GasUsed: math.MaxInt64}, {GasUsed: 2}}},
	} {
		_, err := ethBlockGasUsed(results)
		require.Error(t, err)
	}
	_, err = formatEthBlock(block, &coretypes.ResultBlockResults{Height: 1}, 100, big.NewInt(1), false)
	require.ErrorContains(t, err, "do not match")
}

func TestEthBlockTransactionChainIDRange(t *testing.T) {
	chainID := new(big.Int).Lsh(big.NewInt(1), 256)
	tx := ethTestTrx()
	tx.Sig[64] = ctrlertypes.EthSignatureVBase
	block := ethTestBlock(1)
	block.Block.Txs = tmtypes.Txs{ethEncodeTrx(t, tx)}
	delivery := new(abci.ResponseDeliverTx)
	results := &coretypes.ResultBlockResults{Height: 1, TxsResults: []*abci.ResponseDeliverTx{delivery}}

	result, err := formatEthBlock(block, results, 100, chainID, true)
	require.NoError(t, err)
	requireEthJSON(t, "0x1"+strings.Repeat("0", 64), result.Transactions.([]*ethTransaction)[0].ChainID)

	delivery.Events = []abci.Event{ethReceiptHashEvent(common.HexToHash("0x1234"))}
	_, err = formatEthBlock(block, results, 100, chainID, true)
	require.EqualError(t, err, "hex number > 256 bits")
	_, err = formatEthBlock(block, results, 100, chainID, false)
	require.NoError(t, err)
}

func TestEthBlockTransactionInvalidChainID(t *testing.T) {
	handler, fixture := ethTestRPCHandler(t)
	signed, raw := ethReceiptSigned(t, handler, fixture, nil)
	for _, tx := range []struct {
		name   string
		raw    tmtypes.Tx
		events []abci.Event
	}{
		{"ethereum", raw, []abci.Event{ethReceiptHashEvent(signed.Hash())}},
		{"native", ethEncodeTrx(t, ethTestTrx()), nil},
	} {
		block := ethTestBlock(1)
		block.Block.Txs = tmtypes.Txs{tx.raw}
		results := &coretypes.ResultBlockResults{Height: 1, TxsResults: []*abci.ResponseDeliverTx{{Events: tx.events}}}
		for _, tc := range []struct {
			name string
			id   *big.Int
			want string
		}{
			{"nil", nil, "empty hex string"},
			{"negative", big.NewInt(-1), "negative chain ID: -1"},
		} {
			t.Run(tx.name+"/"+tc.name, func(t *testing.T) {
				_, err := readEthIncludedTransaction(ethBlockHeader{}, results.TxsResults, tx.raw, 0, tc.id)
				require.EqualError(t, err, tc.want)
				_, err = formatEthBlock(block, results, 100, tc.id, true)
				require.EqualError(t, err, tc.want)
			})
		}
	}
}

func TestEthNullEncoding(t *testing.T) {
	for _, block := range []*coretypes.ResultBlock{nil, {}} {
		result, err := ethBlockResponse(nil, block, true)
		require.NoError(t, err)
		encoded, err := tmjson.Marshal(&result)
		require.NoError(t, err)
		require.Equal(t, "null", string(encoded))
	}
}
