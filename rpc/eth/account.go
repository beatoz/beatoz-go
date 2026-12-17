package eth

import (
	"fmt"
	"math/big"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/libs/jsonx"
	"github.com/beatoz/beatoz-go/types/bytes"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	tmrpctypes "github.com/tendermint/tendermint/rpc/jsonrpc/types"
)

type ethAccount struct {
	Nonce   uint64         `json:"nonce,string"`
	Balance string         `json:"balance"`
	Code    bytes.HexBytes `json:"code,omitempty"`
}

// Pending is latest: there is no mempool account view.
func ethQueryAccount(ctx *tmrpctypes.Context, address common.Address, blockTag *ethBlockNumberOrHashParam) (*ethAccount, error) {
	height, err := ethQueryHeight(ctx, blockTag)
	if err != nil {
		return nil, err
	}
	return ethQueryAccountAt(ctx, address, height)
}

func ethQueryAccountAt(ctx *tmrpctypes.Context, address common.Address, height int64) (*ethAccount, error) {
	data, err := ethABCIQuery(ctx, "account", address[:], height)
	if err != nil {
		return nil, err
	}
	var account ethAccount
	if err := jsonx.Unmarshal(data, &account); err != nil {
		return nil, err
	}
	return &account, nil
}

func (account *ethAccount) balanceInt() (*big.Int, error) {
	balance, ok := new(big.Int).SetString(account.Balance, 10)
	if !ok {
		return nil, fmt.Errorf("invalid account balance %q", account.Balance)
	}
	return balance, nil
}

func ethGetBalance(ctx *tmrpctypes.Context, address common.Address, blockTag *ethBlockNumberOrHashParam) (*hexutil.Big, error) {
	account, err := ethQueryAccount(ctx, address, blockTag)
	if err != nil {
		return nil, err
	}
	balance, err := account.balanceInt()
	if err != nil {
		return nil, err
	}
	return ethQuantityBig(balance)
}

func ethGetTransactionCount(ctx *tmrpctypes.Context, address common.Address, blockTag *ethBlockNumberOrHashParam) (hexutil.Uint64, error) {
	account, err := ethQueryAccount(ctx, address, blockTag)
	if err != nil {
		return 0, err
	}
	return hexutil.Uint64(account.Nonce), nil
}

func ethGetCode(ctx *tmrpctypes.Context, address common.Address, blockTag *ethBlockNumberOrHashParam) (hexutil.Bytes, error) {
	account, err := ethQueryAccount(ctx, address, blockTag)
	if err != nil {
		return nil, err
	}
	return hexutil.Bytes(account.Code), nil
}

func ethGetStorageAt(ctx *tmrpctypes.Context, address common.Address, slot string, blockTag *ethBlockNumberOrHashParam) (common.Hash, error) {
	key, err := parseEthStorageSlot(slot)
	if err != nil {
		return common.Hash{}, err
	}
	height, err := ethQueryHeight(ctx, blockTag)
	if err != nil {
		return common.Hash{}, err
	}
	req := ctrlertypes.EthStorageRequest{Address: address, Slot: common.Hash(key)}
	value, err := ethABCIQuery(ctx, "eth_getStorageAt", req.Encode(), height)
	if err != nil {
		return common.Hash{}, err
	}
	if len(value) != 0 && len(value) != 32 {
		return common.Hash{}, fmt.Errorf("invalid eth_getStorageAt value length: got %d, want 32", len(value))
	}
	return common.BytesToHash(value), nil
}
