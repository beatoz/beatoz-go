package rpc

import (
	"encoding/binary"
	"math/big"
	"regexp"
	"strconv"

	tmrpccore "github.com/tendermint/tendermint/rpc/core"
	coretypes "github.com/tendermint/tendermint/rpc/core/types"
	tmrpctypes "github.com/tendermint/tendermint/rpc/jsonrpc/types"
)

// Deprecated: Use the Ethereum JSON-RPC server (rpc/eth). This handler returns "0x0" for an empty chain ID.
func EthChainId(ctx *tmrpctypes.Context) (string, error) {
	if resp, err := tmrpccore.ABCIQuery(ctx, "chain_id", nil, 0, false); err != nil {
		return "", err
	} else {
		return "0x" + new(big.Int).SetBytes(resp.Response.Value).Text(16), nil
	}
}

// Deprecated: Use the Ethereum JSON-RPC server (rpc/eth). This handler returns the height as a decimal string.
func EthGetBlockNumber(ctx *tmrpctypes.Context) (string, error) {
	if resp, err := tmrpccore.ABCIQuery(ctx, "block_height", nil, 0, false); err != nil {
		return "", err
	} else {
		return strconv.FormatInt(int64(binary.BigEndian.Uint64(resp.Response.Value)), 10), nil
	}
}

var ethAddrReg = regexp.MustCompile(`^0x(?i)[a-f0-9]$`)

// Deprecated: Use the Ethereum JSON-RPC server (rpc/eth). A number of the form 0x followed by one hex digit fails to parse. All other inputs select the latest Tendermint ResultBlock.
func EthGetBlockByNumber(ctx *tmrpctypes.Context, number string, txDetail bool) (*coretypes.ResultBlock, error) {
	ptrHeight := new(int64)
	*ptrHeight = int64(0) // latest block
	if ethAddrReg.MatchString(number) {
		h, err := strconv.ParseInt(number, 16, 64)
		if err != nil {
			return nil, err
		}
		*ptrHeight = h
	}
	if ptrHeight != nil && *ptrHeight == 0 {
		ptrHeight = nil
	}
	return tmrpccore.Block(ctx, ptrHeight)
}
