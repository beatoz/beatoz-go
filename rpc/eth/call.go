package eth

import (
	"bytes"
	"errors"
	"fmt"
	"math/big"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/libs/jsonx"
	"github.com/beatoz/beatoz-go/types/xerrors"
	"github.com/ethereum/go-ethereum/accounts/abi"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/vm"
	tmrpccore "github.com/tendermint/tendermint/rpc/core"
	tmrpctypes "github.com/tendermint/tendermint/rpc/jsonrpc/types"
)

const (
	maxEthRevertReason    = 1024
	ethRevertDataTooLarge = "execution reverted: revert data exceeds 16384 bytes"
)

type ethCallArgs struct {
	From                 *common.Address `json:"from"`
	To                   *common.Address `json:"to"`
	Gas                  *hexutil.Uint64 `json:"gas"`
	GasPrice             *hexutil.Big    `json:"gasPrice"`
	MaxFeePerGas         *hexutil.Big    `json:"maxFeePerGas"`
	MaxPriorityFeePerGas *hexutil.Big    `json:"maxPriorityFeePerGas"`
	Value                *hexutil.Big    `json:"value"`
	Data                 *hexutil.Bytes  `json:"data"`
	Input                *hexutil.Bytes  `json:"input"`
}

func (args ethCallArgs) queryRequest() (*ctrlertypes.EthCallRequest, error) {
	req := new(ctrlertypes.EthCallRequest)
	if args.From != nil {
		req.From = *args.From
	}
	if args.To != nil {
		req.To = *args.To
	}
	if args.Value != nil {
		args.Value.ToInt().FillBytes(req.Value[:])
	}
	if args.Gas != nil {
		req.Gas = uint64(*args.Gas)
	}
	// Fee fields are decoded for compatibility; BEATOZ queries execute at zero gas price.
	if args.Data != nil && args.Input != nil && !bytes.Equal(*args.Data, *args.Input) {
		return nil, ethInvalidParams("both \"data\" and \"input\" are set and not equal")
	}
	input := args.Input
	if input == nil {
		input = args.Data
	}
	if input != nil {
		req.Data = *input
	}
	if err := validateEthRecipient(args.To, req.Data); err != nil {
		return nil, err
	}
	return req, nil
}

func (args ethCallArgs) requestAt(ctx *tmrpctypes.Context, blockTag *ethBlockNumberOrHashParam) (*ctrlertypes.EthCallRequest, int64, error) {
	req, err := args.queryRequest()
	if err != nil {
		return nil, 0, err
	}
	height, err := ethQueryHeight(ctx, blockTag)
	if err != nil {
		return nil, 0, err
	}
	if height == 0 {
		height, err = ethLatestHeight(ctx)
		if err != nil {
			return nil, 0, err
		}
	}
	if height <= 0 {
		return nil, 0, errors.New("header not found")
	}
	info, err := tmrpccore.BlockchainInfo(ctx, height, height)
	if err != nil || info == nil || len(info.BlockMetas) != 1 || info.BlockMetas[0] == nil || info.BlockMetas[0].Header.Height != height {
		return nil, 0, errors.New("header not found")
	}
	header := info.BlockMetas[0].Header
	req.BlockTime = header.Time.Unix()
	req.Coinbase = common.BytesToAddress(header.ProposerAddress)
	return req, height, nil
}

func ethQueryVM(ctx *tmrpctypes.Context, path string, req *ctrlertypes.EthCallRequest, height int64) (*ctrlertypes.VMCallResult, error) {
	value, err := ethABCIQuery(ctx, path, req.Encode(), height)
	if err != nil {
		return nil, err
	}
	var result ctrlertypes.VMCallResult
	if err := jsonx.Unmarshal(value, &result); err != nil {
		return nil, err
	}
	// QueryEth supplies the diagnostic in vmErr when it omits oversized revert data.
	if result.Err == ethRevertDataTooLarge {
		return nil, &ethRPCError{code: 3, message: result.Err}
	}
	if result.Err == vm.ErrExecutionReverted.Error() {
		message := result.Err
		if reason, err := abi.UnpackRevert(result.ReturnData); err == nil && len(reason) <= maxEthRevertReason {
			message += ": " + reason
		}
		return nil, &ethRPCError{code: 3, message: message, data: ethData(result.ReturnData)}
	}
	if result.Err != "" {
		return nil, errors.New(result.Err)
	}
	return &result, nil
}

func ethCall(ctx *tmrpctypes.Context, args ethCallArgs, blockTag *ethBlockNumberOrHashParam) (string, error) {
	req, height, err := args.requestAt(ctx, blockTag)
	if err != nil {
		return "", err
	}
	result, err := ethQueryVM(ctx, "eth_call", req, height)
	if err != nil {
		return "", err
	}
	return ethData(result.ReturnData), nil
}

func ethCheckTransferBalance(ctx *tmrpctypes.Context, req *ctrlertypes.EthCallRequest, height int64, receiver *ethAccount) error {
	value := new(big.Int).SetBytes(req.Value[:])
	if value.Sign() == 0 {
		return nil
	}
	sender := receiver
	if req.From != req.To {
		var err error
		sender, err = ethQueryAccountAt(ctx, req.From, height)
		if err != nil {
			return err
		}
	}
	balance, err := sender.balanceInt()
	if err != nil {
		return err
	}
	if balance.Cmp(value) < 0 {
		return fmt.Errorf("%w: address %s have %s want %s", core.ErrInsufficientFunds, req.From.Hex(), balance, value)
	}
	return nil
}

// For EVM execution, ethEstimateGas uses the eth_estimateGas ABCI query's peak gas
// (used + refunded) with the 63/64 rule, then binary search within 32 total executions
// and one shared query timeout. Only legacy vm_estimate_gas returns single-run usage.
func ethEstimateGas(ctx *tmrpctypes.Context, args ethCallArgs, blockTag *ethBlockNumberOrHashParam) (string, error) {
	req, height, err := args.requestAt(ctx, blockTag)
	if err != nil {
		return "", err
	}
	var receiver *ethAccount
	var accountErr error
	if args.To != nil {
		receiver, accountErr = ethQueryAccountAt(ctx, req.To, height)
		if accountErr == nil && len(receiver.Code) == 0 && len(req.Data) != 0 {
			return "", xerrors.ErrInvalidAccountType
		}
	}
	// Preserve the governance error when both historical reads fail.
	params, err := ethGovGasFieldsAt(ctx, height)
	if err != nil {
		return "", err
	}
	nativeTransfer := receiver != nil && len(receiver.Code) == 0
	if nativeTransfer || accountErr != nil {
		// EVM estimates validate the block limit in the ABCI query.
		if _, err := params.priceAndLimit(); err != nil {
			return "", err
		}
	}
	if accountErr != nil {
		return "", accountErr
	}
	minGas, err := params.minimumGas()
	if err != nil {
		return "", err
	}
	if nativeTransfer {
		if err := ethCheckTransferBalance(ctx, req, height, receiver); err != nil {
			return "", err
		}
	}
	if req.Gas != 0 && req.Gas < uint64(minGas) {
		return "", fmt.Errorf("gas required exceeds allowance (%d)", req.Gas)
	}
	if nativeTransfer {
		return ethQuantityUint64(uint64(minGas)), nil
	}
	result, err := ethQueryVM(ctx, "eth_estimateGas", req, height)
	if err != nil {
		return "", err
	}
	if result.UsedGas < 0 {
		return "", fmt.Errorf("invalid negative gas used: %d", result.UsedGas)
	}
	return ethQuantityUint64(uint64(max(result.UsedGas, minGas))), nil
}

func validateEthRecipient(to *common.Address, input []byte) error {
	if to == nil && len(input) == 0 {
		return errors.New("contract creation with empty data is not supported")
	}
	if to != nil && *to == (common.Address{}) && len(input) != 0 {
		return errors.New("sending data to the zero address is not supported")
	}
	return nil
}
