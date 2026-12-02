package gov

import (
	"github.com/beatoz/beatoz-go/ctrlers/gov/proposal"
	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/libs/jsonx"
	"github.com/beatoz/beatoz-go/types/xerrors"
)

func (ctrler *GovCtrler) validateUpgradeProposal(ctx *ctrlertypes.TrxContext, txpayload *ctrlertypes.TrxPayloadProposal) xerrors.XError {
	if len(txpayload.Options) != 1 {
		return xerrors.ErrInvalidTrxPayloadParams.Wrapf("wrong options: upgrade proposal must have exactly one option")
	}
	if ctx.UpgradeHandler == nil {
		return xerrors.ErrInvalidTrx.Wrapf("upgrade handler is not set")
	}
	checkUpgradeOpt := &ctrlertypes.UpgradePlanOption{}
	if err := jsonx.Unmarshal(txpayload.Options[0], checkUpgradeOpt); err != nil {
		return xerrors.ErrInvalidTrxPayloadParams.Wrap(err)
	}
	if xerr := checkUpgradeOpt.ValidateBasic(); xerr != nil {
		return xerr
	}
	return ctx.UpgradeHandler.ValidateUpgrade(checkUpgradeOpt, txpayload.ApplyingHeight, ctrler.MinUpgradeDelayBlocks(), ctx.Exec)
}

func (ctrler *GovCtrler) applyUpgradeProposal(bctx *ctrlertypes.BlockContext, prop *proposal.GovProposal) xerrors.XError {
	if bctx.UpgradeHandler == nil {
		return xerrors.NewOrdinary("upgrade handler is not set")
	}
	upgradeOpt := &ctrlertypes.UpgradePlanOption{}
	if err := jsonx.Unmarshal(prop.MajorOption().Option, upgradeOpt); err != nil {
		return xerrors.ErrInvalidTrxPayloadParams.Wrap(err)
	}
	if xerr := upgradeOpt.ValidateBasic(); xerr != nil {
		return xerr
	}
	return bctx.UpgradeHandler.ReserveUpgrade(upgradeOpt, prop.Header().TxHash, bctx.Height(), ctrler.MinUpgradeDelayBlocks())
}
