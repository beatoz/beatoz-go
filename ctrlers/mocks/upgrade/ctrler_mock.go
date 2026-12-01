package upgrade

import (
	"bytes"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/types/xerrors"
	abcitypes "github.com/tendermint/tendermint/abci/types"
)

type UpgradeHandlerMock struct {
	ValidateErr xerrors.XError
	ReserveErr  xerrors.XError

	ValidatedOpt         *ctrlertypes.UpgradePlanOption
	ValidatedApplyHeight int64
	ReservedOpt          *ctrlertypes.UpgradePlanOption
	ReservedTxHash       []byte
	ReservedApplyHeight  int64
	MinDelayBlocks       int64
}

func NewUpgradeHandlerMock() *UpgradeHandlerMock {
	return &UpgradeHandlerMock{}
}

func (mock *UpgradeHandlerMock) ValidateTrx(ctx *ctrlertypes.TrxContext) xerrors.XError {
	//TODO implement me
	panic("implement me")
}

func (mock *UpgradeHandlerMock) ExecuteTrx(ctx *ctrlertypes.TrxContext) xerrors.XError {
	//TODO implement me
	panic("implement me")
}

func (mock *UpgradeHandlerMock) BeginBlock(bctx *ctrlertypes.BlockContext) ([]abcitypes.Event, xerrors.XError) {
	//TODO implement me
	panic("implement me")
}

func (mock *UpgradeHandlerMock) EndBlock(bctx *ctrlertypes.BlockContext) ([]abcitypes.Event, xerrors.XError) {
	//TODO implement me
	panic("implement me")
}

func (mock *UpgradeHandlerMock) Commit() ([]byte, int64, xerrors.XError) {
	//TODO implement me
	panic("implement me")
}

func (mock *UpgradeHandlerMock) ValidateUpgrade(opt *ctrlertypes.UpgradePlanOption, applyHeight, minDelayBlocks int64, exec bool) xerrors.XError {
	mock.ValidatedOpt = opt
	mock.ValidatedApplyHeight = applyHeight
	mock.MinDelayBlocks = minDelayBlocks
	return mock.ValidateErr
}

func (mock *UpgradeHandlerMock) ReserveUpgrade(opt *ctrlertypes.UpgradePlanOption, txhash []byte, applyHeight, minDelayBlocks int64) xerrors.XError {
	if mock.ReserveErr != nil {
		return mock.ReserveErr
	}
	mock.ReservedOpt = opt
	mock.ReservedTxHash = bytes.Clone(txhash)
	mock.ReservedApplyHeight = applyHeight
	mock.MinDelayBlocks = minDelayBlocks
	return nil
}

var _ ctrlertypes.IUpgradeHandler = (*UpgradeHandlerMock)(nil)
