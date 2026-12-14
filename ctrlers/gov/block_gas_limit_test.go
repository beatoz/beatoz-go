package gov

import (
	"fmt"
	"sync"
	"testing"

	cfg "github.com/beatoz/beatoz-go/cmd/config"
	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/genesis"
	"github.com/beatoz/beatoz-go/ledger/common"
	"github.com/beatoz/beatoz-go/types/xerrors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tendermint/tendermint/libs/log"
)

func TestGasLimitsAt(t *testing.T) {
	config := cfg.DefaultConfig("1")
	config.SetRoot(t.TempDir())
	ctrler, err := NewGovCtrler(config, log.NewNopLogger())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, ctrler.Close()) })

	_, missing, xerr := ctrler.Commit()
	require.NoError(t, xerr)
	for _, height := range []int64{missing, missing + 1} {
		limits, xerr := ctrler.GasLimitsAt(height)
		require.Error(t, xerr)
		require.Equal(t, xerrors.ErrCodeQuery, xerr.Code())
		require.NotErrorIs(t, xerr.Cause(), ErrStateUnavailable)
		require.Nil(t, limits)
	}
	const firstLimit = int64(100_000)
	var firstHeight int64
	for _, want := range []int64{firstLimit, 80_000, 0, -1} {
		params := ctrlertypes.DefaultGovParams()
		params.SetValue(func(p *ctrlertypes.GovParamsProto) {
			p.BlockGasLimit = want
			p.MinTrxGas = want / 10
		})
		require.NoError(t, ctrler.InitLedger(&genesis.GenesisAppState{GovParams: params}))
		_, height, xerr := ctrler.Commit()
		require.NoError(t, xerr)
		limits, xerr := ctrler.GasLimitsAt(height)
		if want > 0 {
			require.NoError(t, xerr)
			require.Equal(t, want, limits.BlockGasLimit)
			require.Equal(t, want/10, limits.MinTrxGas)
			if want == firstLimit {
				firstHeight = height
			} else {
				limits, xerr := ctrler.GasLimitsAt(firstHeight)
				require.NoError(t, xerr)
				require.Equal(t, firstLimit, limits.BlockGasLimit)
				require.Equal(t, firstLimit/10, limits.MinTrxGas)
			}
		} else {
			require.Error(t, xerr)
			require.Equal(t, xerrors.ErrCodeOrdinary, xerr.Code())
			require.Equal(t, want, limits.BlockGasLimit)
		}
	}

	checkInvalidHeights := func(t *testing.T) {
		t.Helper()
		for _, height := range []int64{0, -1} {
			limits, xerr := ctrler.GasLimitsAt(height)
			require.ErrorContains(t, xerr, fmt.Sprintf("invalid query height: %d", height))
			require.Equal(t, xerrors.ErrCodeQuery, xerr.Code())
			require.Nil(t, limits)
		}
	}
	t.Run("v1 invalid heights", checkInvalidHeights)
	require.NoError(t, ctrler.UpgradeLedgerVersion(common.LedgerV2))
	t.Run("v2 invalid heights", checkInvalidHeights)
}

func TestGasLimitsAtConcurrentClose(t *testing.T) {
	config := cfg.DefaultConfig("1")
	config.SetRoot(t.TempDir())
	ctrler, err := NewGovCtrler(config, log.NewNopLogger())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, ctrler.Close()) })

	const want = int64(100_000)
	params := ctrlertypes.DefaultGovParams()
	params.SetValue(func(p *ctrlertypes.GovParamsProto) {
		p.BlockGasLimit = want
		p.MinTrxGas = want / 10
	})
	require.NoError(t, ctrler.InitLedger(&genesis.GenesisAppState{GovParams: params}))
	_, height, xerr := ctrler.Commit()
	require.NoError(t, xerr)

	const readers = 4
	var ready, done sync.WaitGroup
	ready.Add(readers)
	done.Add(readers)
	start := make(chan struct{})
	for range readers {
		go func() {
			defer done.Done()
			limits, xerr := ctrler.GasLimitsAt(height)
			assert.NoError(t, xerr)
			assert.Equal(t, want, limits.BlockGasLimit)
			ready.Done()
			<-start
			for range 32 {
				limits, xerr := ctrler.GasLimitsAt(height)
				if xerr == nil {
					assert.Equal(t, want, limits.BlockGasLimit)
				} else {
					assert.Equal(t, xerrors.ErrCodeQuery, xerr.Code())
					assert.Nil(t, limits)
				}
			}
		}()
	}
	ready.Wait()
	close(start)
	xerr = ctrler.Close()
	done.Wait()
	require.NoError(t, xerr)

	limits, xerr := ctrler.GasLimitsAt(height)
	require.Error(t, xerr)
	require.Equal(t, xerrors.ErrCodeQuery, xerr.Code())
	require.ErrorIs(t, xerr.Cause(), ErrStateUnavailable)
	require.Nil(t, limits)
}
