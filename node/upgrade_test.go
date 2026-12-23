package node

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/types/xerrors"
	"github.com/beatoz/beatoz-sdk-go/web3"
	"github.com/stretchr/testify/require"
	abcitypes "github.com/tendermint/tendermint/abci/types"
	"github.com/tendermint/tendermint/libs/log"
	tmsync "github.com/tendermint/tendermint/libs/sync"
	tmproto "github.com/tendermint/tendermint/proto/tendermint/types"
)

func Test_UpgradeHaltAndRestart(t *testing.T) {
	wallets := []*web3.Wallet{makeTestWallet(1)}
	app, client, _ := newTestBeatozApp(t, wallets)
	rootConfig := app.rootConfig
	chainID := app.lastBlockCtx.ChainID()
	defer func() {
		require.NoError(t, os.RemoveAll(filepath.Dir(rootConfig.RootDir)))
		types.InitSigner(chainId)
	}()

	app.BeginBlock(abcitypes.RequestBeginBlock{Header: tmproto.Header{Height: 2, ChainID: chainID}})
	opt := &types.UpgradePlanOption{Name: "v2", Height: 4, Info: "info-v2"}
	require.NoError(t, app.upgradeCtrler.ReserveUpgrade(opt, []byte{0x01}, 2, 0))
	app.EndBlock(abcitypes.RequestEndBlock{Height: 2})
	app.Commit()
	runTestBlock(t, app, client, nil)

	require.ErrorContains(t, recoverPanicError(func() {
		app.BeginBlock(abcitypes.RequestBeginBlock{Header: tmproto.Header{Height: 4, ChainID: chainID}})
	}), "UPGRADE NEEDED")
	bz, err := os.ReadFile(filepath.Join(rootConfig.DBDir(), "upgrade-info.json"))
	require.NoError(t, err)
	upgradeInfo := struct {
		Name   string `json:"name"`
		Height int64  `json:"height"`
	}{}
	require.NoError(t, json.Unmarshal(bz, &upgradeInfo))
	require.Equal(t, "v2", upgradeInfo.Name)
	require.EqualValues(t, 4, upgradeInfo.Height)

	t.Run("other_binary", func(t *testing.T) {
		app = restartTestBeatozApp(t, app, "v3", nil)
		require.ErrorContains(t, recoverPanicError(func() {
			app.Info(abcitypes.RequestInfo{})
		}), "wrong binary")
	})

	t.Run("old_binary", func(t *testing.T) {
		app = restartTestBeatozApp(t, app, UpgradeName, nil)
		app.Info(abcitypes.RequestInfo{})
		app.Start()
		require.ErrorContains(t, recoverPanicError(func() {
			app.BeginBlock(abcitypes.RequestBeginBlock{Header: tmproto.Header{Height: 4, ChainID: chainID}})
		}), "UPGRADE NEEDED")
	})

	t.Run("new_binary", func(t *testing.T) {
		var migratedHeight int64
		app = restartTestBeatozApp(t, app, "v2", func(bctx *types.BlockContext) xerrors.XError {
			migratedHeight = bctx.Height()
			return nil
		})
		app.Info(abcitypes.RequestInfo{})
		app.Start()
		require.EqualValues(t, 3, app.lastBlockCtx.Height())

		resp := app.BeginBlock(abcitypes.RequestBeginBlock{Header: tmproto.Header{Height: 4, ChainID: chainID}})
		require.EqualValues(t, 4, migratedHeight)
		require.Len(t, resp.Events, 1)
		require.Equal(t, "upgrade", resp.Events[0].Type)
		app.EndBlock(abcitypes.RequestEndBlock{Height: 4})
		app.Commit()
		require.EqualValues(t, 4, app.lastBlockCtx.Height())

		queryResp := app.Query(abcitypes.RequestQuery{Path: "upgrade_completed", Data: []byte("v2"), Height: 4})
		require.Equal(t, abcitypes.CodeTypeOK, queryResp.Code, queryResp.Log)
		require.JSONEq(t, `{"name":"v2","height":"4"}`, string(queryResp.Value))
	})

	require.NoError(t, app.Stop())
}

func restartTestBeatozApp(t *testing.T, app *BeatozApp, upgradeName string, migration func(*types.BlockContext) xerrors.XError) *BeatozApp {
	require.NoError(t, app.Stop())

	restarted := NewBeatozApp(app.rootConfig, log.NewNopLogger())
	client := NewBeatozLocalClient(&tmsync.Mutex{}, nil, restarted)
	client.SetResponseCallback(func(*abcitypes.Request, *abcitypes.Response) {})
	restarted.SetLocalClient(client)
	restarted.upgradeCtrler.SetMigration(upgradeName, migration)
	return restarted
}

func recoverPanicError(fn func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err, _ = r.(error)
		}
	}()
	fn()
	return nil
}
