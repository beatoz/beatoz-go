package eth

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/big"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	abci "github.com/tendermint/tendermint/abci/types"
	tmrpccore "github.com/tendermint/tendermint/rpc/core"
	coretypes "github.com/tendermint/tendermint/rpc/core/types"
	tmrpctypes "github.com/tendermint/tendermint/rpc/jsonrpc/types"
	tmtypes "github.com/tendermint/tendermint/types"
)

const ethEmptyUncleHash = "0x1dcc4de8dec75d7aab85b567b6ccd41ad312451b948a7413f0a142fd40d49347"

func ethGetBlockByNumber(ctx *tmrpctypes.Context, blockNumber ethBlockNumberParam, txDetails bool) (json.RawMessage, error) {
	block, err := ethBlockByNumber(ctx, blockNumber)
	if err != nil {
		return nil, err
	}
	return ethBlockResponse(ctx, block, txDetails)
}

func ethBlockByNumber(ctx *tmrpctypes.Context, blockNumber ethBlockNumberParam) (*coretypes.ResultBlock, error) {
	status, err := tmrpccore.Status(ctx)
	if err != nil {
		return nil, err
	}
	latest, err := ethLatestHeight(ctx)
	if err != nil {
		return nil, err
	}
	h := blockNumber.height(status.SyncInfo.EarliestBlockHeight, latest)
	if h <= 0 || h < status.SyncInfo.EarliestBlockHeight || h > latest {
		return nil, nil
	}
	block, err := tmrpccore.Block(ctx, &h)
	if err != nil {
		// Pruning can advance the base between Status and Block.
		if current, statusErr := tmrpccore.Status(ctx); statusErr == nil && h < current.SyncInfo.EarliestBlockHeight {
			return nil, nil
		}
		return nil, err
	}
	return block, nil
}

func ethGetBlockByHash(ctx *tmrpctypes.Context, blockHash common.Hash, txDetails bool) (json.RawMessage, error) {
	block, err := ethBlockByHash(ctx, blockHash)
	if err != nil {
		return nil, err
	}
	return ethBlockResponse(ctx, block, txDetails)
}

func ethBlockByHash(ctx *tmrpctypes.Context, blockHash common.Hash) (*coretypes.ResultBlock, error) {
	block, err := tmrpccore.BlockByHash(ctx, blockHash[:])
	if err != nil {
		return nil, err
	}
	if block != nil && block.Block != nil {
		latest, err := ethLatestHeight(ctx)
		if err != nil {
			return nil, err
		}
		if block.Block.Height > latest {
			return nil, nil
		}
	}
	return block, nil
}

func ethBlockTransactionCount(block *coretypes.ResultBlock) *string {
	if block == nil || block.Block == nil {
		return nil
	}
	count := ethQuantityUint64(uint64(len(block.Block.Txs)))
	return &count
}

func ethBlockTransactionByIndex(ctx *tmrpctypes.Context, block *coretypes.ResultBlock, index uint64) (*ethTransaction, error) {
	if block == nil || block.Block == nil || index >= uint64(len(block.Block.Txs)) {
		return nil, nil
	}
	results, err := ethTransactionBlockResults(ctx, block)
	if err != nil {
		return nil, err
	}
	return ethTransactionAt(ctx, block, results, index)
}

func ethTransactionAt(ctx *tmrpctypes.Context, block *coretypes.ResultBlock, results *coretypes.ResultBlockResults, index uint64) (*ethTransaction, error) {
	number, err := ethQuantityInt64(block.Block.Height)
	if err != nil {
		return nil, err
	}
	timestamp, err := ethQuantityInt64(block.Block.Time.Unix())
	if err != nil {
		return nil, err
	}
	chainID, err := ethChainID(ctx)
	if err != nil {
		return nil, err
	}
	return formatEthBlockTransaction(block, results.TxsResults[index], index, number, timestamp, chainID)
}

func ethBlockResponse(ctx *tmrpctypes.Context, block *coretypes.ResultBlock, txDetails bool) (json.RawMessage, error) {
	if block == nil || block.Block == nil {
		// A RawMessage preserves a JSON null result.
		return json.RawMessage("null"), nil
	}
	height := block.Block.Height
	results, err := tmrpccore.BlockResults(ctx, &height)
	if err != nil {
		return nil, err
	}
	params, err := ethGovParams(ctx, height)
	if err != nil {
		return nil, err
	}
	var chainID string
	if txDetails && len(block.Block.Txs) > 0 {
		chainID, err = ethChainID(ctx)
		if err != nil {
			return nil, err
		}
	}
	result, err := formatEthBlock(block, results, params.blockGasLimit, chainID, txDetails)
	if err != nil {
		return nil, err
	}
	return json.Marshal(result)
}

func ethData(bz []byte) string {
	return "0x" + hex.EncodeToString(bz)
}

func ethFixedData(bz []byte, size int) string {
	data := make([]byte, size)
	if len(bz) > size {
		bz = bz[len(bz)-size:]
	}
	copy(data[size-len(bz):], bz)
	return ethData(data)
}

func ethBlockGasUsed(results *coretypes.ResultBlockResults) (uint64, error) {
	if results == nil {
		return 0, fmt.Errorf("missing block results")
	}
	var total uint64
	for i, result := range results.TxsResults {
		if result == nil || result.GasUsed < 0 {
			return 0, fmt.Errorf("invalid gas used for transaction %d", i)
		}
		gas := uint64(result.GasUsed)
		if gas > math.MaxUint64-total {
			return 0, fmt.Errorf("block gas used overflows uint64")
		}
		total += gas
	}
	return total, nil
}

func formatEthBlock(block *coretypes.ResultBlock, results *coretypes.ResultBlockResults, gasLimit uint64, chainID string, txDetails bool) (*ethBlock, error) {
	if block == nil || block.Block == nil {
		return nil, fmt.Errorf("missing block")
	}
	b := block.Block
	number, err := ethQuantityInt64(b.Height)
	if err != nil {
		return nil, err
	}
	timestamp, err := ethQuantityInt64(b.Time.Unix())
	if err != nil {
		return nil, err
	}
	gasUsed, err := ethBlockGasUsed(results)
	if err != nil {
		return nil, err
	}
	if results.Height != b.Height || len(results.TxsResults) != len(b.Txs) {
		return nil, fmt.Errorf("block results do not match block %d", b.Height)
	}
	var bloom ethtypes.Bloom
	err = ethVisitBlockLogs(context.Background(), b.Height, results.TxsResults, 0, func(log *ethtypes.Log) error {
		ethAddLogToBloom(&bloom, log)
		return nil
	})
	if err != nil {
		// Deliberately fail on an undecodable evm event because skipping it would make the bloom claim its log is absent.
		return nil, err
	}
	pb, err := b.ToProto()
	if err != nil {
		return nil, err
	}
	result := &ethBlock{
		Number: number, Hash: ethFixedData(block.BlockID.Hash, 32),
		ParentHash: ethFixedData(b.LastBlockID.Hash, 32),
		Nonce:      "0x0000000000000000", Sha3Uncles: ethEmptyUncleHash,
		LogsBloom: ethData(bloom[:]), TransactionsRoot: ethFixedData(b.DataHash, 32),
		// AppHash is left-padded with zeros, or truncated to its rightmost 32 bytes.
		StateRoot: ethFixedData(b.AppHash, 32),
		// LastResultsHash commits to the previous height's ABCI results, not an Ethereum receipts trie.
		// An absent hash is represented by 32 zero bytes.
		ReceiptsRoot: ethFixedData(b.LastResultsHash, 32),
		Miner:        ethFixedData(b.ProposerAddress, 20), Difficulty: "0x0", TotalDifficulty: "0x0", ExtraData: "0x",
		// Size is the Tendermint protobuf block size, not Ethereum RLP size.
		Size:     ethQuantityUint64(uint64(pb.Size())),
		GasLimit: ethQuantityUint64(gasLimit), GasUsed: ethQuantityUint64(gasUsed), Timestamp: timestamp,
		Uncles: []string{}, MixHash: ethFixedData(nil, 32),
	}
	if len(b.Txs) == 0 {
		result.TransactionsRoot = ethtypes.EmptyTxsHash.Hex()
	}
	if txDetails {
		txs := make([]*ethTransaction, 0, len(b.Txs))
		for i := range b.Txs {
			tx, err := formatEthBlockTransaction(block, results.TxsResults[i], uint64(i), number, timestamp, chainID)
			if err != nil {
				return nil, err
			}
			txs = append(txs, tx)
		}
		result.Transactions = txs
	} else {
		hashes := make([]string, 0, len(b.Txs))
		for i, bz := range b.Txs {
			hash, _, err := ethCanonicalTransactionHash(bz, results.TxsResults[i])
			if err != nil {
				return nil, err
			}
			hashes = append(hashes, hash.Hex())
		}
		result.Transactions = hashes
	}
	// No baseFeePerGas: BEATOZ requires the exact governance gas price for legacy transactions.
	return result, nil
}

func formatEthBlockTransaction(block *coretypes.ResultBlock, result *abci.ResponseDeliverTx, index uint64, number, timestamp, chainID string) (*ethTransaction, error) {
	bz := block.Block.Txs[index]
	hash, ethereum, err := ethCanonicalTransactionHash(bz, result)
	if err != nil {
		return nil, err
	}
	tx, err := formatEthTransaction(bz, block.BlockID.Hash, block.Block.Height, index, timestamp, chainID)
	if err != nil {
		// Tendermint can include undecodable transactions; preserve their position and raw bytes.
		tx = &ethTransaction{
			Hash: ethData(bz.Hash()), BlockHash: ethFixedData(block.BlockID.Hash, 32), BlockNumber: number, BlockTimestamp: timestamp,
			TransactionIndex: ethQuantityUint64(index), From: ethFixedData(nil, types.AddrSize),
			To: nil, Value: "0x0", Gas: "0x0", GasPrice: "0x0", Nonce: "0x0",
			Input: ethData(bz), Type: "0x0", ChainID: chainID, V: "0x0", R: "0x0", S: "0x0",
		}
	} else if ethereum {
		v, err := hexutil.DecodeUint64(tx.V)
		if err != nil || !ctrlertypes.IsEthSignatureV(v) {
			return nil, fmt.Errorf("invalid Ethereum signature marker for transaction %d", index)
		}
		id, err := hexutil.DecodeBig(chainID)
		if err != nil {
			return nil, err
		}
		id.Lsh(id, 1).Add(id, new(big.Int).SetUint64(v))
		tx.V, err = ethQuantityBig(id)
		if err != nil {
			return nil, err
		}
	}
	tx.Hash = hash.Hex()
	return tx, nil
}

// formatEthTransaction converts an included BEATOZ transaction; chainID is an Ethereum quantity.
func formatEthTransaction(bz []byte, blockHash []byte, height int64, index uint64, timestamp, chainID string) (*ethTransaction, error) {
	tx := &ctrlertypes.Trx{}
	if err := tx.Decode(bz); err != nil {
		return nil, fmt.Errorf("decode BEATOZ transaction: %w", err)
	}
	if len(tx.From) != types.AddrSize || (len(tx.To) != types.AddrSize && !(tx.GetType() == ctrlertypes.TRX_CONTRACT && len(tx.To) == 0)) {
		return nil, fmt.Errorf("invalid transaction address length")
	}
	if len(tx.Sig) != 65 {
		return nil, fmt.Errorf("invalid transaction signature length: got %d, want 65", len(tx.Sig))
	}
	nonce, err := ethQuantityInt64(tx.Nonce)
	if err != nil {
		return nil, err
	}
	gas, err := ethQuantityInt64(tx.Gas)
	if err != nil {
		return nil, err
	}
	blockNumber, err := ethQuantityInt64(height)
	if err != nil {
		return nil, err
	}
	value, err := ethQuantityBig(tx.Amount.ToBig())
	if err != nil {
		return nil, err
	}
	gasPrice, err := ethQuantityBig(tx.GasPrice.ToBig())
	if err != nil {
		return nil, err
	}
	to := ethData(tx.To)
	result := &ethTransaction{
		Hash: ethData(tmtypes.Tx(bz).Hash()), Nonce: nonce,
		BlockHash: ethFixedData(blockHash, 32), BlockNumber: blockNumber, BlockTimestamp: timestamp, TransactionIndex: ethQuantityUint64(index),
		From: ethData(tx.From), To: &to, Value: value, Gas: gas, GasPrice: gasPrice,
		Input: "0x", Type: "0x0", ChainID: chainID,
	}
	if tx.GetType() == ctrlertypes.TRX_CONTRACT {
		payload, ok := tx.Payload.(*ctrlertypes.TrxPayloadContract)
		if !ok || payload == nil {
			return nil, fmt.Errorf("missing contract payload")
		}
		result.Input = ethData(payload.Data)
		// The BEATOZ VM treats both an absent and an all-zero recipient as contract creation.
		if len(tx.To) == 0 || types.IsZeroAddress(tx.To) {
			result.To = nil
		}
	}
	// Sig is r[0:32] || s[32:64] || v[64]. Preserve BEATOZ's v (0/1 or 27/28),
	// without inventing EIP-155 protection for its non-Ethereum signing preimage.
	result.R, _ = ethQuantityBig(new(big.Int).SetBytes(tx.Sig[:32]))
	result.S, _ = ethQuantityBig(new(big.Int).SetBytes(tx.Sig[32:64]))
	result.V = ethQuantityUint64(uint64(tx.Sig[64]))
	return result, nil
}
