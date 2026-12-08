package node

import (
	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/types/xerrors"
)

const upgradeName = ""

func (ctrler *BeatozApp) migrate(_ *ctrlertypes.BlockContext) xerrors.XError {
	return nil
}
