package gov

import (
	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/types/xerrors"
	abcitypes "github.com/tendermint/tendermint/abci/types"
)

type GovHandlerMock struct {
	ctrlertypes.GovParams
}

func NewGovHandlerMock(params *ctrlertypes.GovParams) *GovHandlerMock {
	mock := &GovHandlerMock{}
	mock.GovParams.CopyFrom(params)
	return mock
}

func (mock *GovHandlerMock) BeginBlock(context *ctrlertypes.BlockContext) ([]abcitypes.Event, xerrors.XError) {
	//TODO implement me
	panic("implement me")
}

func (mock *GovHandlerMock) EndBlock(context *ctrlertypes.BlockContext) ([]abcitypes.Event, xerrors.XError) {
	//TODO implement me
	panic("implement me")
}

func (mock *GovHandlerMock) Commit() ([]byte, int64, xerrors.XError) {
	//TODO implement me
	panic("implement me")
}
func (mock *GovHandlerMock) ValidateTrx(context *ctrlertypes.TrxContext) xerrors.XError {
	//TODO implement me
	panic("implement me")
}

func (mock *GovHandlerMock) ExecuteTrx(context *ctrlertypes.TrxContext) xerrors.XError {
	//TODO implement me
	panic("implement me")
}

func (mock *GovHandlerMock) CreateCache(bool) xerrors.XError { return nil }

func (mock *GovHandlerMock) WriteCache(bool) xerrors.XError { return nil }

func (mock *GovHandlerMock) ClearCache(bool) xerrors.XError { return nil }

var _ ctrlertypes.IGovHandler = (*GovHandlerMock)(nil)
