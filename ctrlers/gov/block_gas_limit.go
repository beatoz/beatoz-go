package gov

import (
	"errors"
	"fmt"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/ledger/common"
	"github.com/beatoz/beatoz-go/types/xerrors"
)

var ErrStateUnavailable = errors.New("governance state unavailable")

func (ctrler *GovCtrler) GasLimitsAt(height int64) (*ctrlertypes.EthGasLimits, xerrors.XError) {
	if height <= 0 {
		return nil, xerrors.ErrQuery.Wrapf("invalid query height: %d", height)
	}
	ctrler.mtx.RLock()
	defer ctrler.mtx.RUnlock()

	if ctrler.govState == nil {
		return nil, xerrors.ErrQuery.Wrap(fmt.Errorf("%w at height %d", ErrStateUnavailable, height))
	}
	snapshot, xerr := ctrler.govState.ImitableLedgerAt(height)
	if xerr != nil {
		return nil, xerrors.ErrQuery.Wrap(xerr)
	}
	item, xerr := snapshot.Get(common.LedgerKeyGovParams())
	if xerr != nil {
		return nil, xerrors.ErrQuery.Wrap(xerr)
	}
	params, ok := item.(*ctrlertypes.GovParams)
	if !ok || params == nil {
		return nil, xerrors.ErrQuery.Wrapf("missing governance parameters at height %d", height)
	}
	v := params.GetValues()
	limits := &ctrlertypes.EthGasLimits{
		BlockGasLimit: v.BlockGasLimit, MinTrxGas: v.MinTrxGas, MissingGasPrice: len(v.XGasPrice) == 0,
	}
	// An EVM estimate checks the admission floor before reporting an invalid block limit.
	if limits.BlockGasLimit <= 0 {
		return limits, xerrors.From(fmt.Errorf("invalid block gas limit %d at height %d", limits.BlockGasLimit, height))
	}
	return limits, nil
}
