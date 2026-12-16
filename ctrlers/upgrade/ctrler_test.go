package upgrade

import (
	"encoding/json"
	"os"
	"testing"

	cfg "github.com/beatoz/beatoz-go/cmd/config"
	"github.com/beatoz/beatoz-go/ctrlers/mocks"
	govmock "github.com/beatoz/beatoz-go/ctrlers/mocks/gov"
	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/genesis"
	"github.com/beatoz/beatoz-go/ledger/common"
	"github.com/beatoz/beatoz-go/types/xerrors"
	"github.com/stretchr/testify/require"
	tmlog "github.com/tendermint/tendermint/libs/log"
)

func Test_BeginBlock_LedgerVersion(t *testing.T) {
	for _, test := range []struct {
		name     string
		chainID  string
		height   int64
		errMsg   string
		versions []int64
	}{
		{name: "before_btip64", chainID: "0xbea701", height: 999_999},
		{name: "activation_testnet", chainID: "0xbea701", height: 1_000_000, versions: []int64{1_000_000, 1_000_001}},
		{name: "activation_non_testnet", chainID: testChainID, height: 1, versions: []int64{1, 2}},
		{name: "empty_ledger_after_activation", chainID: testChainID, height: 2, errMsg: "upgrade ledger is empty"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctrler := newTestUpgradeCtrler(t, common.LedgerV2)
			_ = mocks.InitBlockCtxWith(test.chainID, test.height, nil, nil, nil, nil, nil, ctrler)

			evts, xerr := ctrler.BeginBlock(mocks.CurrBlockCtx())
			if test.errMsg != "" {
				require.ErrorContains(t, xerr, test.errMsg)
				require.EqualValues(t, 0, ctrler.upgradeState.Version())
				return
			}
			require.NoError(t, xerr)
			require.Nil(t, evts)
			if len(test.versions) == 0 {
				require.EqualValues(t, 0, ctrler.upgradeState.Version())
				return
			}
			require.NoError(t, mocks.DoEndBlockAndCommit(ctrler))
			require.Equal(t, test.versions[0], ctrler.upgradeState.Version())
			for _, version := range test.versions[1:] {
				require.NoError(t, mocks.DoAllProcess(ctrler))
				require.Equal(t, version, ctrler.upgradeState.Version())
			}
		})
	}
}

func Test_InitLedger(t *testing.T) {
	for _, test := range []struct {
		name           string
		initBinVersion string
		errMsg         string
	}{
		{name: "same_binary", initBinVersion: "v2"},
		{name: "other_binary", initBinVersion: "v3", errMsg: "wrong binary"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctrler := newTestUpgradeCtrler(t, common.LedgerV2)
			ctrler.SetMigration("v2", nil)

			xerr := ctrler.InitLedger(&genesis.GenesisAppState{InitBinVersion: test.initBinVersion})
			done, getErr := ctrler.getCompletedUpgrade(test.initBinVersion, true)
			require.NoError(t, getErr)
			if test.errMsg != "" {
				require.ErrorContains(t, xerr, test.errMsg)
				require.Nil(t, done)
				return
			}
			require.NoError(t, xerr)
			require.NotNil(t, done)
			require.Equal(t, test.initBinVersion, done.Name())
			require.EqualValues(t, 0, done.Height())
		})
	}
}

func Test_ValidateUpgrade(t *testing.T) {
	applyHeight := int64(2)
	minDelayBlocks := int64(10)

	for _, test := range []struct {
		name   string
		height int64
		errMsg string
	}{
		{name: "equal_to_apply_height", height: applyHeight, errMsg: "upgrade height must be greater than applying height"},
		{name: "under_min_delay", height: applyHeight + minDelayBlocks - 1, errMsg: "upgrade height must be equal to or greater than"},
		{name: "min_delay", height: applyHeight + minDelayBlocks},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctrler := initLedger(t)

			opt := &ctrlertypes.UpgradePlanOption{Name: "v2", Height: test.height}
			xerr := ctrler.ValidateUpgrade(opt, applyHeight, minDelayBlocks, true)
			if test.errMsg != "" {
				require.ErrorContains(t, xerr, test.errMsg)
				require.True(t, xerr.Contains(xerrors.ErrInvalidTrxPayloadParams))
				return
			}
			require.NoError(t, xerr)
		})
	}
}

func Test_ReserveUpgrade(t *testing.T) {
	for _, test := range []struct {
		name    string
		prepare func(t *testing.T, ctrler *UpgradeCtrler)
		opt     *ctrlertypes.UpgradePlanOption
		errMsg  string
	}{
		{
			name: "valid",
			opt:  &ctrlertypes.UpgradePlanOption{Name: "v2", Height: 100, Info: "info-v2"},
		},
		{
			name: "replace",
			prepare: func(t *testing.T, ctrler *UpgradeCtrler) {
				reserveTestPlan(t, ctrler, "v2", 100)
			},
			opt: &ctrlertypes.UpgradePlanOption{Name: "v3", Height: 200, Info: "info-v3"},
		},
		{
			name: "already_done",
			prepare: func(t *testing.T, ctrler *UpgradeCtrler) {
				ctrler.SetMigration("v2", nil)
				reserveTestPlan(t, ctrler, "v2", 3)
				require.NoError(t, mocks.DoAllProcess(ctrler))
			},
			opt:    &ctrlertypes.UpgradePlanOption{Name: "v2", Height: 100, Info: "info-v2"},
			errMsg: "upgrade v2 is already done at 3",
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctrler := initLedger(t)
			if test.prepare != nil {
				test.prepare(t, ctrler)
			}

			require.NoError(t, mocks.DoBeginBlock(ctrler))
			xerr := ctrler.ReserveUpgrade(test.opt, []byte{0x01, 0x02}, mocks.CurrBlockHeight(), 0)
			if test.errMsg != "" {
				require.ErrorContains(t, xerr, test.errMsg)
				require.True(t, xerr.Contains(xerrors.ErrInvalidTrxPayloadParams))
				return
			}
			require.NoError(t, xerr)
			require.NoError(t, mocks.DoEndBlockAndCommit(ctrler))

			plan, xerr := ctrler.getReservedUpgrade(false)
			require.NoError(t, xerr)
			require.Equal(t, test.opt.Name, plan.Name())
			require.Equal(t, test.opt.Height, plan.Height())
			require.Equal(t, test.opt.Info, plan.Info())
		})
	}
}

func Test_ExecuteUpgrade(t *testing.T) {
	for _, test := range []struct {
		name        string
		upgradeName string
		migration   func(*ctrlertypes.BlockContext) xerrors.XError
		height      int64
		errMsg      string
		migrated    bool
		done        bool
		infoFile    bool
	}{
		{name: "upgrade_needed", upgradeName: "", migration: testMigration, height: 5, errMsg: "UPGRADE NEEDED", infoFile: true},
		{name: "not_upgrade_height", upgradeName: "v2", migration: testMigration, height: 4},
		{name: "applied", upgradeName: "v2", migration: testMigration, height: 5, migrated: true, done: true},
		{name: "migration_error", upgradeName: "v2", migration: failedTestMigration, height: 5, errMsg: "migration failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctrler := initLedger(t)
			reserveTestPlan(t, ctrler, "v2", 5)
			require.NoError(t, mocks.DoAllProcessTo(test.height, ctrler))

			govMock := govmock.NewGovHandlerMock(ctrlertypes.DefaultGovParams())
			defaultDelay := govMock.MinUpgradeDelayBlocks()
			mocks.CurrBlockCtx().GovHandler = govMock

			ctrler.SetMigration(test.upgradeName, test.migration)

			evts, xerr := ctrler.BeginBlock(mocks.CurrBlockCtx())
			if test.errMsg != "" {
				require.ErrorContains(t, xerr, test.errMsg)
			} else {
				require.NoError(t, xerr)
				require.NoError(t, mocks.DoEndBlockAndCommit(ctrler))
			}

			if test.migrated {
				require.Equal(t, testMigratedDelayBlocks, govMock.MinUpgradeDelayBlocks())
			} else {
				require.Equal(t, defaultDelay, govMock.MinUpgradeDelayBlocks())
			}

			plan, xerr := ctrler.getReservedUpgrade(true)
			require.NoError(t, xerr)
			done, xerr := ctrler.getCompletedUpgrade("v2", true)
			require.NoError(t, xerr)
			if test.done {
				require.Nil(t, plan)
				require.Equal(t, "v2", done.Name())
				require.EqualValues(t, 5, done.Height())
				require.Len(t, evts, 1)
				require.Equal(t, "upgrade", evts[0].Type)
				require.Equal(t, "name", string(evts[0].Attributes[0].Key))
				require.Equal(t, "v2", string(evts[0].Attributes[0].Value))
				require.True(t, evts[0].Attributes[0].Index)
				require.Equal(t, "height", string(evts[0].Attributes[1].Key))
				require.Equal(t, "5", string(evts[0].Attributes[1].Value))
			} else {
				require.Equal(t, "v2", plan.Name())
				require.Nil(t, done)
				require.Nil(t, evts)
			}

			bz, err := os.ReadFile(ctrler.upgradeInfoPath)
			if !test.infoFile {
				require.True(t, os.IsNotExist(err))
				return
			}
			require.NoError(t, err)
			upgradeInfo := struct {
				Name   string `json:"name"`
				Height int64  `json:"height"`
				Info   string `json:"info"`
			}{}
			require.NoError(t, json.Unmarshal(bz, &upgradeInfo))
			require.Equal(t, "v2", upgradeInfo.Name)
			require.EqualValues(t, 5, upgradeInfo.Height)
			require.Equal(t, "info-v2", upgradeInfo.Info)
		})
	}
}

func Test_CheckUpgradeBinary(t *testing.T) {
	emptyLedgerV1 := func(t *testing.T) *UpgradeCtrler {
		return newTestUpgradeCtrler(t, common.LedgerV1)
	}
	reserved := func(t *testing.T) *UpgradeCtrler {
		ctrler := initLedger(t)
		reserveTestPlan(t, ctrler, "v2", 5)
		require.NoError(t, mocks.DoAllProcessTo(5, ctrler))
		return ctrler
	}
	upgraded := func(t *testing.T) *UpgradeCtrler {
		ctrler := reserved(t)
		ctrler.SetMigration("v2", nil)
		require.NoError(t, mocks.DoAllProcess(ctrler))
		return ctrler
	}

	for _, test := range []struct {
		name        string
		prepare     func(t *testing.T) *UpgradeCtrler
		upgradeName string
		lastHeight  int64
		errMsg      string
	}{
		{name: "empty_ledger_v1", prepare: emptyLedgerV1, upgradeName: "", lastHeight: 0},
		{name: "empty_ledger_old_binary", prepare: initLedger, upgradeName: "", lastHeight: 1},
		{name: "empty_ledger_new_binary", prepare: initLedger, upgradeName: "v2", lastHeight: 1, errMsg: "wrong binary"},
		{name: "reserved_old_binary", prepare: reserved, upgradeName: "", lastHeight: 4},
		{name: "reserved_new_binary_at_upgrade_height", prepare: reserved, upgradeName: "v2", lastHeight: 4},
		{name: "reserved_new_binary_before_upgrade_height", prepare: reserved, upgradeName: "v2", lastHeight: 3, errMsg: "wrong binary"},
		{name: "reserved_other_binary", prepare: reserved, upgradeName: "v3", lastHeight: 4, errMsg: "wrong binary"},
		{name: "upgraded_new_binary", prepare: upgraded, upgradeName: "v2", lastHeight: 5},
		{name: "upgraded_old_binary", prepare: upgraded, upgradeName: "", lastHeight: 5, errMsg: "wrong binary"},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctrler := test.prepare(t)
			ctrler.SetMigration(test.upgradeName, nil)

			xerr := ctrler.CheckUpgradeBinary(test.lastHeight)
			if test.errMsg != "" {
				require.ErrorContains(t, xerr, test.errMsg)
				return
			}
			require.NoError(t, xerr)
		})
	}
}

const testChainID = "0x1234"

func newTestUpgradeCtrler(t *testing.T, ledgerVersion common.LedgerVersion) *UpgradeCtrler {
	config := cfg.DefaultConfig(testChainID)
	config.SetRoot(t.TempDir())

	ctrler, xerr := NewUpgradeCtrler(config, tmlog.NewNopLogger())
	require.NoError(t, xerr)
	require.NoError(t, ctrler.UpgradeLedgerVersion(ledgerVersion))
	t.Cleanup(func() {
		require.NoError(t, ctrler.Close())
	})
	return ctrler
}

func initLedger(t *testing.T) *UpgradeCtrler {
	ctrler := newTestUpgradeCtrler(t, common.LedgerV2)
	_ = mocks.InitBlockCtxWith(testChainID, 1, nil, nil, nil, nil, nil, ctrler)
	require.NoError(t, mocks.DoAllProcess(ctrler))
	return ctrler
}

func reserveTestPlan(t *testing.T, ctrler *UpgradeCtrler, name string, upgradeHeight int64) {
	require.NoError(t, mocks.DoBeginBlock(ctrler))
	opt := &ctrlertypes.UpgradePlanOption{Name: name, Height: upgradeHeight, Info: "info-" + name}
	require.NoError(t, ctrler.ReserveUpgrade(opt, []byte{0x01, 0x02}, mocks.CurrBlockHeight(), 0))
	require.NoError(t, mocks.DoEndBlockAndCommit(ctrler))
}

const testMigratedDelayBlocks = int64(1234)

func testMigration(bctx *ctrlertypes.BlockContext) xerrors.XError {
	bctx.GovHandler.(*govmock.GovHandlerMock).SetValue(func(v *ctrlertypes.GovParamsProto) {
		v.MinUpgradeDelayBlocks = testMigratedDelayBlocks
	})
	return nil
}

func failedTestMigration(_ *ctrlertypes.BlockContext) xerrors.XError {
	return xerrors.NewOrdinary("migration failed")
}
