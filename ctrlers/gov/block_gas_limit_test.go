package gov

import (
	"testing"

	cfg "github.com/beatoz/beatoz-go/cmd/config"
	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/genesis"
	"github.com/beatoz/beatoz-go/ledger/common"
	"github.com/beatoz/beatoz-go/types/xerrors"
	"github.com/stretchr/testify/require"
	"github.com/tendermint/tendermint/libs/log"
)

func TestBlockGasLimitAt(t *testing.T) {
	config := cfg.DefaultConfig("1")
	config.SetRoot(t.TempDir())
	ctrler, err := NewGovCtrler(config, log.NewNopLogger())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, ctrler.Close()) })

	_, missing, xerr := ctrler.Commit()
	require.NoError(t, xerr)
	for _, height := range []int64{missing, missing + 1} {
		limit, xerr := ctrler.BlockGasLimitAt(height)
		require.Error(t, xerr)
		require.Equal(t, xerrors.ErrCodeQuery, xerr.Code())
		require.Zero(t, limit)
	}
	const firstLimit = int64(100_000)
	var firstHeight int64
	for _, want := range []int64{firstLimit, 80_000, 0, -1} {
		params := ctrlertypes.DefaultGovParams()
		params.SetValue(func(p *ctrlertypes.GovParamsProto) { p.BlockGasLimit = want })
		require.NoError(t, ctrler.InitLedger(&genesis.GenesisAppState{GovParams: params}))
		_, height, xerr := ctrler.Commit()
		require.NoError(t, xerr)
		limit, xerr := ctrler.BlockGasLimitAt(height)
		if want > 0 {
			require.NoError(t, xerr)
			require.Equal(t, want, limit)
			if want == firstLimit {
				firstHeight = height
			} else {
				limit, xerr := ctrler.BlockGasLimitAt(firstHeight)
				require.NoError(t, xerr)
				require.Equal(t, firstLimit, limit)
			}
		} else {
			require.Error(t, xerr)
			require.Equal(t, xerrors.ErrCodeOrdinary, xerr.Code())
			require.Zero(t, limit)
		}
	}

	require.NoError(t, ctrler.UpgradeLedgerVersion(common.LedgerV2))
	for _, height := range []int64{0, -1} {
		limit, xerr := ctrler.BlockGasLimitAt(height)
		require.Error(t, xerr)
		require.Equal(t, xerrors.ErrCodeQuery, xerr.Code())
		require.Zero(t, limit)
	}
}
