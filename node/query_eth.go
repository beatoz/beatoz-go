package node

import (
	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/types/xerrors"
	abcitypes "github.com/tendermint/tendermint/abci/types"
)

func (ctrler *BeatozApp) queryEthCall(req *abcitypes.RequestQuery, response *abcitypes.ResponseQuery) xerrors.XError {
	if req.Height < 0 {
		req.Height = 0
		if bctx := ctrler.metaDB.LastBlockContext(); bctx != nil {
			req.Height = bctx.Height()
		}
		response.Height = req.Height
	}
	limits, xerr := ctrler.govCtrler.GasLimitsAt(req.Height)
	if xerr != nil {
		response.Codespace = ctrlertypes.GovParamsCodespace
		return xerr
	}
	response.Value, xerr = ctrler.vmCtrler.QueryEth(*req, limits)
	return xerr
}
