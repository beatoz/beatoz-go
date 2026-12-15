package node

import (
	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/types/xerrors"
	abcitypes "github.com/tendermint/tendermint/abci/types"
)

func (ctrler *BeatozApp) queryEthCall(req *abcitypes.RequestQuery, response *abcitypes.ResponseQuery) xerrors.XError {
	if req.Height < 0 {
		req.Height = ctrler.lastBlockCtx.Height()
		response.Height = req.Height
	}
	limits, govErr := ctrler.govCtrler.GasLimitsAt(req.Height)
	value, xerr := ctrler.vmCtrler.QueryEth(*req, limits, govErr)
	response.Value = value
	if govErr != nil && xerr == govErr {
		response.Codespace = ctrlertypes.GovParamsCodespace
	}
	return xerr
}
