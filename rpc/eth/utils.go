package eth

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math/big"

	"github.com/ethereum/go-ethereum/common/hexutil"
	coretypes "github.com/tendermint/tendermint/rpc/core/types"
)

func recoverError(err *error, format string, args ...any) {
	if failure := recover(); failure != nil {
		*err = fmt.Errorf("%s: %v", fmt.Sprintf(format, args...), failure)
	}
}

func ethQuantityInt64(n int64) (hexutil.Uint64, error) {
	if n < 0 {
		return 0, fmt.Errorf("negative Ethereum quantity: %d", n)
	}
	return hexutil.Uint64(n), nil
}

func ethQuantityBig(n *big.Int) (*hexutil.Big, error) {
	if n == nil || n.Sign() < 0 {
		return nil, fmt.Errorf("Ethereum quantity must be a non-negative integer")
	}
	return (*hexutil.Big)(n), nil
}

func decodeEthBlockHeight(value []byte) (hexutil.Uint64, error) {
	if len(value) != 8 {
		return 0, fmt.Errorf("invalid block_height length: got %d, want 8", len(value))
	}
	return hexutil.Uint64(binary.BigEndian.Uint64(value)), nil
}

func formatNetVersion(chainID []byte) string {
	return new(big.Int).SetBytes(chainID).Text(10)
}

func formatEthSyncing(info coretypes.SyncInfo) (json.RawMessage, error) {
	if !info.CatchingUp {
		return json.RawMessage("false"), nil
	}
	startingBlock, err := ethQuantityInt64(info.EarliestBlockHeight)
	if err != nil {
		return nil, err
	}
	currentBlock, err := ethQuantityInt64(info.LatestBlockHeight)
	if err != nil {
		return nil, err
	}
	return json.Marshal(&struct {
		StartingBlock hexutil.Uint64 `json:"startingBlock"`
		CurrentBlock  hexutil.Uint64 `json:"currentBlock"`
		HighestBlock  hexutil.Uint64 `json:"highestBlock"`
	}{
		StartingBlock: startingBlock,
		CurrentBlock:  currentBlock,
		HighestBlock:  currentBlock,
	})
}
