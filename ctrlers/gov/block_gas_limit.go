package gov

import (
	"fmt"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/ledger/common"
	"github.com/beatoz/beatoz-go/types/xerrors"
)

// BlockGasLimitAt returns the governance limit committed at height.
func (ctrler *GovCtrler) BlockGasLimitAt(height int64) (int64, xerrors.XError) {
	if height <= 0 {
		return 0, xerrors.ErrQuery.Wrapf("invalid query height: %d", height)
	}
	ctrler.mtx.RLock()
	defer ctrler.mtx.RUnlock()

	if ctrler.govState == nil {
		return 0, xerrors.ErrQuery.Wrapf("governance state unavailable at height %d", height)
	}
	snapshot, xerr := ctrler.govState.ImitableLedgerAt(height)
	if xerr != nil {
		return 0, xerrors.ErrQuery.Wrap(xerr)
	}
	item, xerr := snapshot.Get(common.LedgerKeyGovParams())
	if xerr != nil {
		return 0, xerrors.ErrQuery.Wrap(xerr)
	}
	params, ok := item.(*ctrlertypes.GovParams)
	if !ok || params == nil {
		return 0, xerrors.ErrQuery.Wrapf("missing governance parameters at height %d", height)
	}
	limit := params.BlockGasLimit()
	if limit <= 0 {
		return 0, xerrors.From(fmt.Errorf("invalid block gas limit %d at height %d", limit, height))
	}
	return limit, nil
}
