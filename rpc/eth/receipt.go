package eth

import (
	"context"
	"fmt"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	ethcrypto "github.com/ethereum/go-ethereum/crypto"
	abci "github.com/tendermint/tendermint/abci/types"
	tmrpctypes "github.com/tendermint/tendermint/rpc/jsonrpc/types"
)

type ethReceipt struct {
	TransactionHash   common.Hash     `json:"transactionHash"`
	TransactionIndex  hexutil.Uint64  `json:"transactionIndex"`
	BlockHash         common.Hash     `json:"blockHash"`
	BlockNumber       hexutil.Uint64  `json:"blockNumber"`
	From              common.Address  `json:"from"`
	To                *common.Address `json:"to"`
	Status            hexutil.Uint64  `json:"status"`
	GasUsed           hexutil.Uint64  `json:"gasUsed"`
	CumulativeGasUsed hexutil.Uint64  `json:"cumulativeGasUsed"`
	EffectiveGasPrice *hexutil.Big    `json:"effectiveGasPrice"`
	ContractAddress   *common.Address `json:"contractAddress"`
	Logs              []*ethtypes.Log `json:"logs"`
	LogsBloom         ethtypes.Bloom  `json:"logsBloom"`
	Type              hexutil.Uint64  `json:"type"`
}

func ethGetTransactionReceipt(ctx *tmrpctypes.Context, hash common.Hash) (*ethReceipt, error) {
	included, err := ethLookupTransaction(ctx, hash)
	if err != nil || included == nil {
		return nil, err
	}
	index := included.index
	results := included.results[:index+1]
	result := results[index]
	gasUsed, err := ethQuantityInt64(result.GasUsed)
	if err != nil {
		return nil, err
	}
	cumulative, err := ethSumGasUsed(results)
	if err != nil {
		return nil, err
	}
	receipt := &ethReceipt{
		TransactionHash: hash, TransactionIndex: hexutil.Uint64(index),
		BlockHash: included.block.hash, BlockNumber: included.block.number,
		GasUsed: gasUsed, CumulativeGasUsed: hexutil.Uint64(cumulative), Logs: make([]*ethtypes.Log, 0),
	}
	if result.Code == 0 {
		receipt.Status = 1
	}
	if tx := included.decoded; tx != nil {
		receipt.From, receipt.To = common.BytesToAddress(tx.From), ethTransactionRecipient(tx)
		receipt.EffectiveGasPrice = (*hexutil.Big)(tx.GasPrice.ToBig())
		if receipt.Status == 1 && receipt.To == nil {
			address := ethcrypto.CreateAddress(receipt.From, uint64(tx.Nonce))
			receipt.ContractAddress = &address
		}
	} else {
		receipt.EffectiveGasPrice = new(hexutil.Big)
	}
	err = ethVisitBlockLogs(ctx.Context(), int64(receipt.BlockNumber), results, int(index), func(log *ethtypes.Log) error {
		log.BlockHash, log.TxHash = receipt.BlockHash, hash
		receipt.Logs = append(receipt.Logs, log)
		ethAddLogToBloom(&receipt.LogsBloom, log)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return receipt, nil
}

func ethAddLogToBloom(bloom *ethtypes.Bloom, log *ethtypes.Log) {
	bloom.Add(log.Address[:])
	for _, topic := range log.Topics {
		bloom.Add(topic[:])
	}
}

// Logs from earlier transactions advance the block-wide index so a single receipt
// gets the correct logIndex values even though decoding starts at firstTx.
func ethVisitBlockLogs(ctx context.Context, height int64, txs []*abci.ResponseDeliverTx, firstTx int, visit func(*ethtypes.Log) error) error {
	var index uint
	for i, tx := range txs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if tx == nil {
			return fmt.Errorf("missing result for transaction %d in block %d", i, height)
		}
		// Before BTIP35 a failed delivery could retain execution events.
		if tx.Code != abci.CodeTypeOK {
			continue
		}
		for _, event := range tx.Events {
			if err := ctx.Err(); err != nil {
				return err
			}
			if !ctrlertypes.IsEVMLogEvent(event) {
				continue
			}
			if i >= firstTx {
				log, err := ctrlertypes.DecodeEVMLogEvent(event)
				if err != nil {
					return fmt.Errorf("invalid evm event for transaction %d: %w", i, err)
				}
				log.BlockNumber, log.TxIndex, log.Index = uint64(height), uint(i), index
				if err := visit(log); err != nil {
					return err
				}
			}
			index++
		}
	}
	return ctx.Err()
}
