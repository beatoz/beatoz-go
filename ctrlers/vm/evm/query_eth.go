package evm

import (
	"context"
	"errors"
	"fmt"
	"math/big"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/libs/jsonx"
	"github.com/beatoz/beatoz-go/types"
	"github.com/beatoz/beatoz-go/types/xerrors"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/params"
	abcitypes "github.com/tendermint/tendermint/abci/types"
)

const (
	maxEthRevertData   = 16 << 10
	maxEthReturnData   = 1 << 20
	maxEthErrorMessage = 1024
)

var ethRevertDataTooLarge = fmt.Sprintf("%s: revert data exceeds %d bytes", vm.ErrExecutionReverted, maxEthRevertData)

func (ctrler *EVMCtrler) QueryEth(req abcitypes.RequestQuery, blockGasLimit int64) ([]byte, xerrors.XError) {
	if req.Height <= 0 {
		return nil, xerrors.ErrQuery.Wrapf("invalid query height: %d", req.Height)
	}
	call, ok := ctrlertypes.DecodeEthCallRequest(req.Data)
	if !ok {
		return nil, xerrors.From(fmt.Errorf("invalid %s query data length: %d", req.Path, len(req.Data)))
	}
	if blockGasLimit <= 0 {
		return nil, xerrors.From(fmt.Errorf("invalid block gas limit: %d", blockGasLimit))
	}
	value := new(big.Int).SetBytes(call.Value[:])
	gasLimit := call.Gas

	var (
		gasUsed uint64
		execRet *core.ExecutionResult
		xerr    xerrors.XError
	)
	if req.Path == "eth_estimateGas" {
		gasUsed, execRet, xerr = ctrler.estimateGas(call.From[:], call.To[:], value, call.Data, req.Height, call.BlockTime, gasLimit, blockGasLimit, call.Coinbase)
	} else {
		if gasLimit == 0 || gasLimit > uint64(blockGasLimit) {
			gasLimit = uint64(blockGasLimit)
		}
		execRet, xerr = ctrler.ethCallVM(context.Background(), call.From[:], call.To[:], value, call.Data, req.Height, call.BlockTime, gasLimit, blockGasLimit, call.Coinbase)
		if xerr == nil {
			gasUsed = execRet.UsedGas
		}
	}
	if xerr != nil {
		return nil, xerr
	}

	vmCallRet := &ctrlertypes.VMCallResult{
		UsedGas: int64(gasUsed),
	}
	switch {
	case execRet.Err == vm.ErrExecutionReverted && len(execRet.ReturnData) > maxEthRevertData:
		vmCallRet.Err = ethRevertDataTooLarge
	case execRet.Err == vm.ErrExecutionReverted:
		vmCallRet.Err = execRet.Err.Error()
		vmCallRet.ReturnData = execRet.ReturnData
	case execRet.Err != nil:
		vmCallRet.Err = execRet.Err.Error()
		if len(vmCallRet.Err) > maxEthErrorMessage {
			vmCallRet.Err = fmt.Sprintf("evm error message exceeds %d bytes", maxEthErrorMessage)
		} else if vmCallRet.Err == ethRevertDataTooLarge {
			// Preserve an ordinary error with the reserved text through the ABCI error path.
			return nil, xerrors.NewOrdinary(vmCallRet.Err)
		}
	case req.Path == "eth_call" && len(execRet.ReturnData) > maxEthReturnData:
		vmCallRet.Err = fmt.Sprintf("return data exceeds %d bytes", maxEthReturnData)
	case req.Path == "eth_call":
		vmCallRet.ReturnData = execRet.ReturnData
	}

	retbz, err := jsonx.Marshal(vmCallRet)
	if err != nil {
		return nil, xerrors.From(err)
	}

	return retbz, nil
}

func (ctrler *EVMCtrler) QueryStorageAt(req abcitypes.RequestQuery) ([]byte, xerrors.XError) {
	storage, ok := ctrlertypes.DecodeEthStorageRequest(req.Data)
	if !ok {
		return nil, xerrors.From(fmt.Errorf("invalid eth_getStorageAt query data length: %d", len(req.Data)))
	}

	value, xerr := ctrler.GetStorageAt(storage.Address[:], storage.Slot, req.Height)
	if xerr != nil {
		return nil, xerr
	}
	return value.Bytes(), nil
}

func (ctrler *EVMCtrler) GetStorageAt(addr types.Address, slot common.Hash, height int64) (common.Hash, xerrors.XError) {
	state, xerr := ctrler.MemStateAt(height)
	if xerr != nil {
		return common.Hash{}, xerr
	}

	value := state.GetState(addr.Array20(), slot)
	if err := state.Error(); err != nil {
		return common.Hash{}, xerrors.ErrQuery.Wrap(err)
	}
	return value, nil
}

const (
	estimateGasErrorRatio    = 0.015
	estimateGasMaxExecutions = 32
)

func (ctrler *EVMCtrler) estimateGas(from, to types.Address, value *big.Int, data []byte, height, blockTime int64, gasLimit uint64, blockGasLimit int64, coinbase common.Address) (uint64, *core.ExecutionResult, xerrors.XError) {
	// All trials share one query deadline because ABCI queries also block consensus.
	ctx, cancel := context.WithTimeout(context.Background(), ctrler.queryTimeout)
	defer cancel()

	runTrial := func(gas uint64) (*core.ExecutionResult, xerrors.XError) {
		result, xerr := ctrler.ethCallVM(ctx, from, to, value, data, height, blockTime, gas, blockGasLimit, coinbase)
		if xerr == nil && result.Err == nil {
			result.ReturnData = nil
		}
		return result, xerr
	}

	hi := uint64(blockGasLimit)
	if gasLimit >= params.TxGas && gasLimit < hi {
		hi = gasLimit
	}
	initialHi := hi
	result, xerr := runTrial(hi)
	if xerr != nil || result.Err != nil {
		if xerr == nil && (errors.Is(result.Err, vm.ErrOutOfGas) || errors.Is(result.Err, core.ErrIntrinsicGas)) {
			result.Err = fmt.Errorf("gas required exceeds allowance (%d)", hi)
		}
		return 0, result, xerr
	}
	executions := 1
	peakGas := result.UsedGas + result.RefundedGas
	lo := peakGas - 1

	// Include refunds and the 63/64 forwarding rule, as in geth's gas estimator.
	// Divide before multiplying to avoid overflow for very large block gas limits.
	optimisticGas := peakGas + params.CallStipend
	optimisticGas = optimisticGas/63*64 + optimisticGas%63*64/63
	if optimisticGas < hi {
		trial, xerr := runTrial(optimisticGas)
		executions++
		if xerr != nil {
			return 0, nil, xerr
		}
		if trial.Err != nil {
			lo = optimisticGas
		} else {
			hi = optimisticGas
		}
	}
	for lo+1 < hi && float64(hi-lo)/float64(hi) > estimateGasErrorRatio && executions < estimateGasMaxExecutions {
		mid := (hi + lo) / 2
		if mid > lo*2 {
			mid = lo * 2
		}
		trial, xerr := runTrial(mid)
		executions++
		if xerr != nil {
			if hi < initialHi && xerr.Cause() == context.DeadlineExceeded {
				// A successful trial has already narrowed the sufficient gas limit.
				return hi, result, nil
			}
			return 0, nil, xerr
		}
		if trial.Err != nil {
			lo = mid
		} else {
			hi = mid
		}
	}
	return hi, result, nil
}

// VM setup is intentionally duplicated so Ethereum and legacy queries can evolve independently.
func (ctrler *EVMCtrler) ethCallVM(parent context.Context, from, to types.Address, value *big.Int, data []byte, height, blockTime int64, gasLimit uint64, blockGasLimit int64, coinbase common.Address) (*core.ExecutionResult, xerrors.XError) {
	ctx, cancel := context.WithTimeout(parent, ctrler.queryTimeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return nil, xerrors.ErrQuery.Wrap(err)
	}

	// Get the stateDB at block<height> and the `stateDBWrapper` that has account ledger(acctCtrler)
	state, xerr := ctrler.MemStateAt(height)
	if xerr != nil {
		return nil, xerr
	}

	state.Initiate(nil, 0, from, to, 0, false)
	defer func() { state = nil }()
	if err := state.Error(); err != nil {
		return nil, xerrors.ErrQuery.Wrap(err)
	}

	var sender common.Address
	var toAddr *common.Address
	copy(sender[:], from)
	if to != nil &&
		!types.IsZeroAddress(to) {
		toAddr = new(common.Address)
		copy(toAddr[:], to)
	}

	vmmsg := &core.Message{
		From:              sender,
		To:                toAddr,
		Value:             value,
		GasLimit:          gasLimit,
		GasPrice:          new(big.Int),
		GasFeeCap:         new(big.Int),
		GasTipCap:         new(big.Int),
		Data:              data,
		AccessList:        nil,
		SkipAccountChecks: true,
	}

	blockContext := evmBlockContext(coinbase, blockGasLimit, height, blockTime, ctrler.blockHashProvider(height))

	txContext := core.NewEVMTxContext(vmmsg)
	vmevm := vm.NewEVM(blockContext, txContext, state, ctrler.ethChainConfig, vm.Config{NoBaseFee: true})

	gp := new(core.GasPool).AddGas(blockContext.GasLimit)
	if err := ctx.Err(); err != nil {
		return nil, xerrors.ErrQuery.Wrap(err)
	}

	clearTimeoutCallback := context.AfterFunc(ctx, vmevm.Cancel)
	result, err := NewVMStateTransition(vmevm, vmmsg, gp).TransitionDb()
	timeoutCallbackCleared := clearTimeoutCallback()
	if stateErr := state.Error(); stateErr != nil {
		return nil, xerrors.ErrQuery.Wrap(stateErr)
	}
	if !timeoutCallbackCleared || ctx.Err() != nil {
		return nil, xerrors.ErrQuery.Wrap(ctx.Err())
	}
	if err != nil {
		return &core.ExecutionResult{Err: err}, nil
	}
	return result, nil
}
