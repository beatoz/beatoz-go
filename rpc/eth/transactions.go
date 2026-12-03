package eth

import (
	"bytes"
	"encoding/hex"
	"fmt"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/ethereum/go-ethereum/common"
	abci "github.com/tendermint/tendermint/abci/types"
	tmrpccore "github.com/tendermint/tendermint/rpc/core"
	coretypes "github.com/tendermint/tendermint/rpc/core/types"
	tmrpctypes "github.com/tendermint/tendermint/rpc/jsonrpc/types"
	tmtypes "github.com/tendermint/tendermint/types"
)

// The delivery result, rather than the signature marker, determines the public hash.
func ethCanonicalTransactionHash(tx tmtypes.Tx, result *abci.ResponseDeliverTx) (common.Hash, bool, error) {
	if result == nil {
		return common.Hash{}, false, fmt.Errorf("missing transaction result")
	}
	hash := common.BytesToHash(tx.Hash())
	found := false
	for _, event := range result.Events {
		if event.Type != "tx" {
			continue
		}
		for _, attr := range event.Attributes {
			if string(attr.Key) != ctrlertypes.EthHashAttributeKey {
				continue
			}
			if found {
				return common.Hash{}, false, fmt.Errorf("duplicate %s attribute", ctrlertypes.EthHashAttributeKey)
			}
			decoded, err := hex.DecodeString(string(attr.Value))
			if err != nil || len(decoded) != common.HashLength {
				return common.Hash{}, false, fmt.Errorf("invalid %s attribute: expected 32 bytes of hex", ctrlertypes.EthHashAttributeKey)
			}
			hash, found = common.BytesToHash(decoded), true
		}
	}
	return hash, found, nil
}

func ethTransactionBlockResults(ctx *tmrpctypes.Context, block *coretypes.ResultBlock) (*coretypes.ResultBlockResults, error) {
	height := block.Block.Height
	results, err := tmrpccore.BlockResults(ctx, &height)
	if err != nil {
		return nil, err
	}
	if results == nil || results.Height != height || len(results.TxsResults) != len(block.Block.Txs) {
		return nil, fmt.Errorf("block results do not match block %d", height)
	}
	return results, nil
}

type ethIncludedTransaction struct {
	block   *coretypes.ResultBlock
	results *coretypes.ResultBlockResults
	index   uint64
	tx      *ethTransaction
}

func ethLookupTransaction(ctx *tmrpctypes.Context, hash common.Hash) (*ethIncludedTransaction, error) {
	page, perPage := 1, 1
	// The core sorts by height and index before pagination.
	query := fmt.Sprintf("tx.%s='%s'", ctrlertypes.EthHashAttributeKey, ctrlertypes.EthHashIndexValue(hash[:]))
	// The index's database reads can panic on store errors instead of returning them.
	// Keep recovery scoped to the two index calls.
	search, err := func() (result *coretypes.ResultTxSearch, err error) {
		defer func() {
			if failure := recover(); failure != nil {
				result, err = nil, fmt.Errorf("transaction index search failed: %v", failure)
			}
		}()
		return tmrpccore.TxSearch(ctx, query, false, &page, &perPage, "asc")
	}()
	if err != nil {
		return nil, err
	}
	var indexed *coretypes.ResultTx
	if len(search.Txs) != 0 {
		indexed = search.Txs[0]
		canonical, ethereum, err := ethCanonicalTransactionHash(indexed.Tx, &indexed.TxResult)
		if err != nil {
			return nil, err
		}
		if !ethereum || canonical != hash {
			return nil, fmt.Errorf("transaction search result does not match requested hash")
		}
	} else {
		indexed, err = func() (result *coretypes.ResultTx, err error) {
			defer func() {
				if failure := recover(); failure != nil {
					result, err = nil, fmt.Errorf("transaction index lookup failed: %v", failure)
				}
			}()
			return tmrpccore.Tx(ctx, hash[:], false)
		}()
		if err != nil {
			// This fork has no typed not-found error; match its complete message only.
			if err.Error() == fmt.Sprintf("tx (%X) not found", hash[:]) {
				return nil, nil
			}
			return nil, err
		}
		canonical, ethereum, err := ethCanonicalTransactionHash(indexed.Tx, &indexed.TxResult)
		if err != nil {
			return nil, err
		}
		if ethereum || canonical != hash {
			return nil, nil
		}
	}

	block, err := tmrpccore.Block(ctx, &indexed.Height)
	if err != nil {
		return nil, err
	}
	if block == nil || block.Block == nil {
		return nil, fmt.Errorf("missing block %d for indexed transaction", indexed.Height)
	}
	index := uint64(indexed.Index)
	if block.Block.Height != indexed.Height || len(block.BlockID.Hash) != common.HashLength ||
		index >= uint64(len(block.Block.Txs)) || !bytes.Equal(block.Block.Txs[index], indexed.Tx) {
		return nil, fmt.Errorf("indexed transaction does not match block %d", indexed.Height)
	}
	results, err := ethTransactionBlockResults(ctx, block)
	if err != nil {
		return nil, err
	}
	tx, err := ethTransactionAt(ctx, block, results, index)
	if err != nil {
		return nil, err
	}
	if tx.Hash != hash.Hex() {
		return nil, fmt.Errorf("indexed transaction hash does not match block result")
	}
	return &ethIncludedTransaction{block: block, results: results, index: index, tx: tx}, nil
}

func ethGetTransactionByHash(ctx *tmrpctypes.Context, hash common.Hash) (*ethTransaction, error) {
	included, err := ethLookupTransaction(ctx, hash)
	if err != nil || included == nil {
		return nil, err
	}
	return included.tx, nil
}
