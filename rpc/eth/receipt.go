package eth

import (
	"context"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"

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

// ethVisitBlockLogs numbers committed logs in delivery order. A receipt counts
// earlier transactions for logIndex but only decodes events from firstTx onward.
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
			if !ethIsLogEvent(event) {
				continue
			}
			if i >= firstTx {
				log, err := ethParseLog(event)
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

func ethIsLogEvent(event abci.Event) bool {
	// A creation without logs emits only a contractAddress deployment marker.
	// Real logs always also include blockNumber and removed attributes.
	return event.Type == "evm" && !(len(event.Attributes) == 1 && string(event.Attributes[0].Key) == "contractAddress")
}

func ethParseLog(event abci.Event) (*ethtypes.Log, error) {
	log := &ethtypes.Log{Topics: make([]common.Hash, 0)}
	topics := make(map[int]common.Hash)
	var addressSeen, dataSeen bool
	for _, attr := range event.Attributes {
		key, value := string(attr.Key), string(attr.Value)
		switch {
		case key == "contractAddress":
			decoded, err := hex.DecodeString(value)
			if err != nil || len(decoded) != common.AddressLength || addressSeen {
				return nil, fmt.Errorf("invalid or duplicate contractAddress")
			}
			log.Address, addressSeen = common.BytesToAddress(decoded), true
		case key == "data":
			decoded, err := hex.DecodeString(value)
			if err != nil || dataSeen {
				return nil, fmt.Errorf("invalid or duplicate data")
			}
			log.Data, dataSeen = decoded, true
		case strings.HasPrefix(key, "topic."):
			suffix := strings.TrimPrefix(key, "topic.")
			index, err := strconv.Atoi(suffix)
			if err != nil || index < 0 || strconv.Itoa(index) != suffix {
				return nil, fmt.Errorf("invalid topic index %q", suffix)
			}
			decoded, err := hex.DecodeString(value)
			if err != nil || len(decoded) != common.HashLength {
				return nil, fmt.Errorf("invalid topic.%d", index)
			}
			if _, exists := topics[index]; exists {
				return nil, fmt.Errorf("duplicate topic.%d", index)
			}
			topics[index] = common.BytesToHash(decoded)
		}
	}
	if !addressSeen {
		return nil, fmt.Errorf("missing contractAddress")
	}
	for i := 0; i < len(topics); i++ {
		topic, ok := topics[i]
		if !ok {
			return nil, fmt.Errorf("missing topic.%d", i)
		}
		log.Topics = append(log.Topics, topic)
	}
	return log, nil
}
