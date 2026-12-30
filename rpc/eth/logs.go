package eth

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	gethrpc "github.com/ethereum/go-ethereum/rpc"
	tmrpccore "github.com/tendermint/tendermint/rpc/core"
	coretypes "github.com/tendermint/tendermint/rpc/core/types"
	tmrpctypes "github.com/tendermint/tendermint/rpc/jsonrpc/types"
)

type ethLogFilter struct {
	BlockHash *common.Hash         `json:"blockHash"`
	FromBlock *ethBlockNumberParam `json:"fromBlock"`
	ToBlock   *ethBlockNumberParam `json:"toBlock"`
	Addresses ethLogAddresses      `json:"address"`
	Topics    ethLogTopics         `json:"topics"`
}

type ethLogAddresses map[common.Address]struct{}
type ethLogTopics []ethLogTopicSet
type ethLogTopicSet map[common.Hash]struct{}

var (
	errEthLogBlockLimit = ethLimitExceeded("log query exceeds the limit of %d blocks", ethMaxLogBlocks)
	errEthLogRange      = errors.New("invalid block range params")
)

func (addresses *ethLogAddresses) UnmarshalJSON(data []byte) error {
	return addresses.decode(data, 0)
}

func (addresses *ethLogAddresses) decode(data []byte, limit int) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	token, err := dec.Token()
	if err != nil {
		return boundedNumberError(err)
	}
	set := make(ethLogAddresses)
	add := func(token json.Token) error {
		value, ok := token.(string)
		if !ok {
			return errors.New("expected an address string")
		}
		var address common.Address
		if err := address.UnmarshalText([]byte(value)); err != nil {
			return fmt.Errorf("invalid address: %w", err)
		}
		set[address] = struct{}{}
		return nil
	}
	switch token {
	case nil:
	case json.Delim('['):
		for count := 0; dec.More(); count++ {
			if limit > 0 && count == limit {
				return fmt.Errorf("filter exceeds %d addresses", limit)
			}
			value, err := dec.Token()
			if err != nil {
				return boundedNumberError(err)
			}
			if err := add(value); err != nil {
				return err
			}
		}
	default:
		if err := add(token); err != nil {
			return err
		}
	}
	*addresses = set
	return nil
}

// Stop decoding at the protocol limits even when a small request contains many nulls.
func ethDecodeTopicArray[T any](data []byte, limit int) ([]T, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	token, err := dec.Token()
	if err != nil {
		return nil, boundedNumberError(err)
	}
	if token != json.Delim('[') {
		return nil, errors.New("expected topic array")
	}
	var values []T
	for dec.More() {
		if len(values) == limit {
			return nil, errors.New("exceed max topics")
		}
		var value T
		if err := dec.Decode(&value); err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	return values, nil
}

func (topics *ethLogTopics) UnmarshalJSON(data []byte) error {
	if string(data) == "null" {
		*topics = nil
		return nil
	}
	positions, err := ethDecodeTopicArray[ethLogTopicSet](data, 4)
	*topics = positions
	return err
}

func (topics *ethLogTopicSet) UnmarshalJSON(data []byte) error {
	values := []json.RawMessage{data}
	if data[0] == '[' {
		var err error
		values, err = ethDecodeTopicArray[json.RawMessage](data, 1000)
		if err != nil {
			return err
		}
	}
	// Repeated alternatives need only one retained map key.
	set := make(ethLogTopicSet)
	for _, value := range values {
		if string(value) == "null" {
			*topics = nil
			return nil
		}
		var encoded string
		if err := json.Unmarshal(value, &encoded); err != nil {
			return err
		}
		var topic common.Hash
		if err := topic.UnmarshalText([]byte(encoded)); err != nil {
			return fmt.Errorf("invalid topic: %w", err)
		}
		set[topic] = struct{}{}
	}
	*topics = set
	return nil
}

func (filter *ethLogFilter) matches(log *ethtypes.Log) bool {
	if _, ok := filter.Addresses[log.Address]; !ok && len(filter.Addresses) != 0 {
		return false
	}
	if len(filter.Topics) > len(log.Topics) {
		return false
	}
	for i, alternatives := range filter.Topics {
		if _, ok := alternatives[log.Topics[i]]; !ok && len(alternatives) != 0 {
			return false
		}
	}
	return true
}

func ethGetLogs(ctx *tmrpctypes.Context, filter ethLogFilter) ([]*ethtypes.Log, error) {
	if err := ctx.Context().Err(); err != nil {
		return nil, err
	}
	logs := make([]*ethtypes.Log, 0)
	if filter.BlockHash != nil {
		if filter.FromBlock != nil || filter.ToBlock != nil {
			return nil, ethInvalidParams("cannot specify both blockHash and fromBlock/toBlock")
		}
		block, err := ethBlockByHash(ctx, *filter.BlockHash)
		if err != nil {
			return nil, err
		}
		if block == nil || block.Block == nil {
			return nil, errors.New("unknown block")
		}
		return filter.appendBlockLogs(ctx, block.Block.Height, block, logs)
	}
	from, to, err := filter.blockRange(ctx)
	if err != nil {
		return nil, err
	}
	for offset := int64(0); offset <= to-from; offset++ {
		logs, err = filter.appendBlockLogs(ctx, from+offset, nil, logs)
		if err != nil {
			return nil, err
		}
	}
	return logs, nil
}

func ethLogInitialHeight(ctx *tmrpctypes.Context) (int64, error) {
	genesis, err := tmrpccore.Genesis(ctx)
	if err == nil && genesis.Genesis != nil {
		return genesis.Genesis.InitialHeight, nil
	}
	if err == nil {
		return 0, errors.New("genesis initial height unavailable")
	}
	// The first genesis chunk contains initial_height before validators and app_state.
	chunk, err := tmrpccore.GenesisChunked(ctx, 0)
	if err != nil {
		return 0, err
	}
	dec := json.NewDecoder(base64.NewDecoder(base64.StdEncoding, strings.NewReader(chunk.Data)))
	if _, err := dec.Token(); err != nil {
		return 0, err
	}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return 0, err
		}
		var value string
		if err := dec.Decode(&value); err != nil {
			return 0, err
		}
		if key == "initial_height" {
			return strconv.ParseInt(value, 10, 64)
		}
	}
	return 0, errors.New("genesis initial height unavailable")
}

func (number *ethBlockNumberParam) isNumeric() bool {
	return number != nil && !number.earliest && number.BlockNumber >= 0
}

func (filter *ethLogFilter) blockRange(ctx *tmrpctypes.Context) (int64, int64, error) {
	start, end := filter.FromBlock, filter.ToBlock
	if start != nil && start.BlockNumber == gethrpc.PendingBlockNumber {
		if end != nil && end.BlockNumber == gethrpc.PendingBlockNumber {
			return 1, 0, nil
		}
		return 0, 0, errEthLogRange
	}

	var from int64
	if start.isNumeric() {
		first, err := ethLogInitialHeight(ctx)
		if err != nil {
			return 0, 0, err
		}
		from = max(start.Int64(), first)
		if end.isNumeric() {
			to := end.Int64()
			if to > 0 && from > to {
				return 0, 0, errEthLogRange
			}
			if to-from >= ethMaxLogBlocks {
				return 0, 0, errEthLogBlockLimit
			}
		}
	}
	status, err := tmrpccore.Status(ctx)
	if err != nil {
		return 0, 0, err
	}
	latest, err := ethLatestHeight(ctx)
	if err != nil {
		return 0, 0, err
	}
	earliest := status.SyncInfo.EarliestBlockHeight
	if !start.isNumeric() {
		from = start.height(earliest, latest)
	}
	to := end.height(earliest, latest)
	// Both endpoints and future heights count toward the requested span.
	if to-from >= ethMaxLogBlocks {
		return 0, 0, errEthLogBlockLimit
	}
	if latest == 0 {
		return 1, 0, nil
	}
	if earliest == 0 {
		return 0, 0, errors.New("earliest retained block unavailable")
	}
	if from < earliest || to < earliest {
		return 0, 0, fmt.Errorf("log query precedes earliest retained block %d", earliest)
	}
	// A poll starting after the head has no committed logs yet.
	return from, min(to, latest), nil
}

func (filter *ethLogFilter) appendBlockLogs(ctx *tmrpctypes.Context, height int64, block *coretypes.ResultBlock, logs []*ethtypes.Log) ([]*ethtypes.Log, error) {
	if err := ctx.Context().Err(); err != nil {
		return nil, err
	}
	results, err := readEthBlockResults(ctx, height)
	if err != nil {
		return nil, err
	}
	start := len(logs)
	err = ethVisitBlockLogs(ctx.Context(), height, results.TxsResults, 0, func(log *ethtypes.Log) error {
		if filter.matches(log) {
			if len(logs) == ethMaxQueryLogs {
				return ethLimitExceeded("log query exceeds the limit of %d matching logs", ethMaxQueryLogs)
			}
			logs = append(logs, log)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if block == nil {
		if len(logs) == start {
			return logs, nil
		}
		block, err = tmrpccore.Block(ctx, &height)
		if err != nil {
			return nil, err
		}
	}
	if err := validateEthLogBlock(height, block, results); err != nil {
		return nil, err
	}
	blockHash := common.BytesToHash(block.BlockID.Hash)
	var txHash common.Hash
	matched := logs[start:]
	for i, log := range matched {
		if err := ctx.Context().Err(); err != nil {
			return nil, err
		}
		if i == 0 || log.TxIndex != matched[i-1].TxIndex {
			txHash, _, err = ethCanonicalTransactionHash(block.Block.Txs[log.TxIndex], results.TxsResults[log.TxIndex])
			if err != nil {
				return nil, err
			}
		}
		log.BlockHash, log.TxHash = blockHash, txHash
	}
	return logs, nil
}
