package node

import (
	"encoding/hex"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/types"
	"github.com/beatoz/beatoz-go/types/xerrors"
	"github.com/holiman/uint256"
)

const UpgradeName = "e2e-v2"

func (ctrler *BeatozApp) migrate(_ *ctrlertypes.BlockContext) xerrors.XError {
	addr, err := hex.DecodeString("000000000000000000000000000000000000E2E0")
	if err != nil {
		return xerrors.From(err)
	}
	return ctrler.acctCtrler.AddBalance(types.Address(addr), uint256.NewInt(1), true)
}
