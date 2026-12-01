package upgrade

import (
	"encoding/json"
	"os"
	"strconv"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/types"
	"github.com/beatoz/beatoz-go/types/xerrors"
	abcitypes "github.com/tendermint/tendermint/abci/types"
)

func (ctrler *UpgradeCtrler) BeginBlock(bctx *ctrlertypes.BlockContext) ([]abcitypes.Event, xerrors.XError) {
	height := bctx.Height()
	if !types.IsBTIP64(bctx.ChainID(), height) {
		return nil, nil
	}

	ctrler.mtx.Lock()

	if ctrler.upgradeState.Version() == 0 && height > 1 {
		if types.IsBTIP64(bctx.ChainID(), height-1) {
			ctrler.mtx.Unlock()
			return nil, xerrors.NewOrdinary("upgrade ledger is empty").Wrapf("non-activation height: %d", height)
		}
		if xerr := ctrler.upgradeState.SetInitialVersion(height); xerr != nil {
			ctrler.mtx.Unlock()
			return nil, xerr
		}
	}

	plan, xerr := ctrler.getReservedUpgrade(true)
	ctrler.mtx.Unlock()

	if xerr != nil {
		return nil, xerr
	}
	if plan == nil || plan.Height() != height {
		return nil, nil
	}
	return ctrler.executeUpgrade(bctx, plan)
}

func (ctrler *UpgradeCtrler) executeUpgrade(bctx *ctrlertypes.BlockContext, plan *UpgradePlan) ([]abcitypes.Event, xerrors.XError) {
	if plan.Name() != ctrler.upgradeName {
		if xerr := ctrler.writeUpgradeInfo(plan); xerr != nil {
			ctrler.logger.Error("failed to write upgrade info", "error", xerr)
		}
		return nil, xerrors.NewOrdinary("UPGRADE NEEDED").Wrapf("name %q, height %d, info %s", plan.Name(), plan.Height(), plan.Info())
	}

	if ctrler.migration != nil {
		if xerr := ctrler.migration(bctx); xerr != nil {
			return nil, xerr
		}
	}
	if xerr := ctrler.completeUpgrade(plan); xerr != nil {
		return nil, xerr
	}

	return []abcitypes.Event{
		{
			Type: "upgrade",
			Attributes: []abcitypes.EventAttribute{
				{Key: []byte("name"), Value: []byte(plan.Name()), Index: true},
				{Key: []byte("height"), Value: []byte(strconv.FormatInt(plan.Height(), 10)), Index: false},
			},
		},
	}, nil
}

func (ctrler *UpgradeCtrler) writeUpgradeInfo(plan *UpgradePlan) xerrors.XError {
	bz, err := json.Marshal(&plan._proto)
	if err != nil {
		return xerrors.From(err)
	}
	if err := os.WriteFile(ctrler.upgradeInfoPath, bz, 0o644); err != nil {
		return xerrors.From(err)
	}
	return nil
}

func (ctrler *UpgradeCtrler) EndBlock(_ *ctrlertypes.BlockContext) ([]abcitypes.Event, xerrors.XError) {
	return nil, nil
}

func (ctrler *UpgradeCtrler) Commit() ([]byte, int64, xerrors.XError) {
	ctrler.mtx.Lock()
	defer ctrler.mtx.Unlock()

	h, v, xerr := ctrler.upgradeState.Commit()
	if xerr != nil {
		return nil, 0, xerr
	}

	return h, v, nil
}
