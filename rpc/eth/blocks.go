package eth

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	abci "github.com/tendermint/tendermint/abci/types"
	tmrpccore "github.com/tendermint/tendermint/rpc/core"
	coretypes "github.com/tendermint/tendermint/rpc/core/types"
	tmrpctypes "github.com/tendermint/tendermint/rpc/jsonrpc/types"
)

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

func ethBlockTransactionCount(block *coretypes.ResultBlock) *hexutil.Uint64 {
	if block == nil || block.Block == nil {
		return nil
	}
	count := hexutil.Uint64(len(block.Block.Txs))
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
	included, err := ethTransactionAt(ctx, block, results, index)
	if err != nil {
		return nil, err
	}
	return included.transaction(), nil
}

type ethBlockHeader struct {
	hash              common.Hash
	number, timestamp hexutil.Uint64
}

func readEthBlockHeader(block *coretypes.ResultBlock) (ethBlockHeader, error) {
	number, err := ethQuantityInt64(block.Block.Height)
	if err != nil {
		return ethBlockHeader{}, err
	}
	timestamp, err := ethQuantityInt64(block.Block.Time.Unix())
	if err != nil {
		return ethBlockHeader{}, err
	}
	return ethBlockHeader{hash: common.BytesToHash(block.BlockID.Hash), number: number, timestamp: timestamp}, nil
}

func ethTransactionAt(ctx *tmrpctypes.Context, block *coretypes.ResultBlock, results *coretypes.ResultBlockResults, index uint64) (*ethIncludedTransaction, error) {
	header, err := readEthBlockHeader(block)
	if err != nil {
		return nil, err
	}
	chainID, err := ethChainID(ctx)
	if err != nil {
		return nil, err
	}
	return readEthIncludedTransaction(header, results.TxsResults, block.Block.Txs[index], index, chainID)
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
	var chainID *big.Int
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

func ethBlockGasUsed(results *coretypes.ResultBlockResults) (uint64, error) {
	if results == nil {
		return 0, fmt.Errorf("missing block results")
	}
	return ethSumGasUsed(results.TxsResults)
}

func ethSumGasUsed(results []*abci.ResponseDeliverTx) (uint64, error) {
	var total uint64
	for i, result := range results {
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

func formatEthBlock(block *coretypes.ResultBlock, results *coretypes.ResultBlockResults, gasLimit uint64, chainID *big.Int, txDetails bool) (*ethBlock, error) {
	if block == nil || block.Block == nil {
		return nil, fmt.Errorf("missing block")
	}
	b := block.Block
	header, err := readEthBlockHeader(block)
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
		Number: header.number, Hash: header.hash,
		ParentHash: common.BytesToHash(b.LastBlockID.Hash),
		Sha3Uncles: ethtypes.EmptyUncleHash,
		LogsBloom:  bloom, TransactionsRoot: common.BytesToHash(b.DataHash),
		// AppHash is left-padded with zeros, or truncated to its rightmost 32 bytes.
		StateRoot: common.BytesToHash(b.AppHash),
		// LastResultsHash commits to the previous height's ABCI results, not an Ethereum receipts trie.
		// An absent hash is represented by 32 zero bytes.
		ReceiptsRoot: common.BytesToHash(b.LastResultsHash),
		Miner:        common.BytesToAddress(b.ProposerAddress), Difficulty: new(hexutil.Big), TotalDifficulty: new(hexutil.Big),
		// Size is the Tendermint protobuf block size, not Ethereum RLP size.
		Size:     hexutil.Uint64(pb.Size()),
		GasLimit: hexutil.Uint64(gasLimit), GasUsed: hexutil.Uint64(gasUsed), Timestamp: header.timestamp,
		Uncles: []common.Hash{},
	}
	if len(b.Txs) == 0 {
		result.TransactionsRoot = ethtypes.EmptyTxsHash
	}
	if txDetails {
		txs := make([]*ethTransaction, 0, len(b.Txs))
		for i := range b.Txs {
			tx, err := readEthIncludedTransaction(header, results.TxsResults, b.Txs[i], uint64(i), chainID)
			if err != nil {
				return nil, err
			}
			txs = append(txs, tx.transaction())
		}
		result.Transactions = txs
	} else {
		hashes := make([]common.Hash, 0, len(b.Txs))
		for i, bz := range b.Txs {
			hash, _, err := ethCanonicalTransactionHash(bz, results.TxsResults[i])
			if err != nil {
				return nil, err
			}
			hashes = append(hashes, hash)
		}
		result.Transactions = hashes
	}
	// No baseFeePerGas: BEATOZ requires the exact governance gas price for legacy transactions.
	return result, nil
}
