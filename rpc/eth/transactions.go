package eth

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"math/big"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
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
	block    ethBlockHeader
	results  []*abci.ResponseDeliverTx
	index    uint64
	chainID  *big.Int
	hash     common.Hash
	ethereum bool
	raw      tmtypes.Tx
	decoded  *ctrlertypes.Trx
}

func readEthIncludedTransaction(block ethBlockHeader, results []*abci.ResponseDeliverTx, raw tmtypes.Tx, index uint64, chainID *big.Int) (*ethIncludedTransaction, error) {
	hash, ethereum, err := ethCanonicalTransactionHash(raw, results[index])
	if err != nil {
		return nil, err
	}
	switch {
	case chainID == nil:
		return nil, hexutil.ErrEmptyString
	case chainID.Sign() < 0:
		return nil, fmt.Errorf("negative chain ID: %s", chainID)
	}
	// An undecodable transaction still has a position, canonical hash and raw input.
	decoded, _ := decodeEthTransaction(raw)
	if decoded != nil && ethereum {
		if !ctrlertypes.IsEthSignatureV(uint64(decoded.Sig[64])) {
			return nil, fmt.Errorf("invalid Ethereum signature marker for transaction %d", index)
		}
		if chainID.BitLen() > 256 {
			return nil, hexutil.ErrBig256Range
		}
	}
	return &ethIncludedTransaction{block: block, results: results, index: index, chainID: chainID,
		hash: hash, ethereum: ethereum, raw: raw, decoded: decoded}, nil
}

func decodeEthTransaction(raw tmtypes.Tx) (*ctrlertypes.Trx, error) {
	tx := new(ctrlertypes.Trx)
	if err := tx.Decode(raw); err != nil {
		return nil, fmt.Errorf("decode BEATOZ transaction: %w", err)
	}
	if len(tx.From) != types.AddrSize || (len(tx.To) != types.AddrSize && !(tx.GetType() == ctrlertypes.TRX_CONTRACT && len(tx.To) == 0)) {
		return nil, fmt.Errorf("invalid transaction address length")
	}
	if len(tx.Sig) != 65 {
		return nil, fmt.Errorf("invalid transaction signature length: got %d, want 65", len(tx.Sig))
	}
	if _, err := ethQuantityInt64(tx.Nonce); err != nil {
		return nil, err
	}
	if _, err := ethQuantityInt64(tx.Gas); err != nil {
		return nil, err
	}
	if tx.GetType() == ctrlertypes.TRX_CONTRACT {
		if payload, ok := tx.Payload.(*ctrlertypes.TrxPayloadContract); !ok || payload == nil {
			return nil, fmt.Errorf("missing contract payload")
		}
	}
	return tx, nil
}

func ethTransactionRecipient(tx *ctrlertypes.Trx) *common.Address {
	// The VM treats both an absent and an all-zero contract recipient as creation.
	if tx.GetType() == ctrlertypes.TRX_CONTRACT && (len(tx.To) == 0 || types.IsZeroAddress(tx.To)) {
		return nil
	}
	to := common.BytesToAddress(tx.To)
	return &to
}

func (in *ethIncludedTransaction) transaction() *ethTransaction {
	result := &ethTransaction{
		Hash: in.hash, BlockHash: in.block.hash, BlockNumber: in.block.number, BlockTimestamp: in.block.timestamp,
		TransactionIndex: hexutil.Uint64(in.index), ChainID: (*hexutil.Big)(in.chainID),
	}
	tx := in.decoded
	if tx == nil {
		result.Input = hexutil.Bytes(in.raw)
		result.Value, result.GasPrice = new(hexutil.Big), new(hexutil.Big)
		result.V, result.R, result.S = new(hexutil.Big), new(hexutil.Big), new(hexutil.Big)
		return result
	}
	result.Nonce, result.Gas = hexutil.Uint64(tx.Nonce), hexutil.Uint64(tx.Gas)
	result.From, result.To = common.BytesToAddress(tx.From), ethTransactionRecipient(tx)
	result.Value, result.GasPrice = (*hexutil.Big)(tx.Amount.ToBig()), (*hexutil.Big)(tx.GasPrice.ToBig())
	if tx.GetType() == ctrlertypes.TRX_CONTRACT {
		result.Input = hexutil.Bytes(tx.Payload.(*ctrlertypes.TrxPayloadContract).Data)
	}
	v := new(big.Int).SetUint64(uint64(tx.Sig[64]))
	if in.ethereum {
		v.Add(v, new(big.Int).Lsh(in.chainID, 1))
	}
	result.V = (*hexutil.Big)(v)
	result.R = (*hexutil.Big)(new(big.Int).SetBytes(tx.Sig[:32]))
	result.S = (*hexutil.Big)(new(big.Int).SetBytes(tx.Sig[32:64]))
	return result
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
	if tx.hash != hash {
		return nil, fmt.Errorf("indexed transaction hash does not match block result")
	}
	return tx, nil
}

func ethGetTransactionByHash(ctx *tmrpctypes.Context, hash common.Hash) (*ethTransaction, error) {
	included, err := ethLookupTransaction(ctx, hash)
	if err != nil || included == nil {
		return nil, err
	}
	return included.transaction(), nil
}
