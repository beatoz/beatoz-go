package node

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/beatoz/beatoz-go/cmd/config"
	"github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/genesis"
	"github.com/beatoz/beatoz-go/libs/jsonx"
	types2 "github.com/beatoz/beatoz-go/types"
	"github.com/beatoz/beatoz-go/types/xerrors"
	"github.com/beatoz/beatoz-sdk-go/web3"
	"github.com/stretchr/testify/require"
	abcitypes "github.com/tendermint/tendermint/abci/types"
	"github.com/tendermint/tendermint/libs/log"
	tmsync "github.com/tendermint/tendermint/libs/sync"
	tmproto "github.com/tendermint/tendermint/proto/tendermint/types"
)

func newForkTestBeatozApp(t *testing.T, chainID string, wallets []*web3.Wallet) (*BeatozApp, *beatozLocalClient, func()) {
	appState := genesis.GenesisAppState{
		AssetHolders:   make([]*genesis.GenesisAssetHolder, len(wallets)),
		GovParams:      types.DefaultGovParams(),
		InitBinVersion: UpgradeName,
	}
	for i, w := range wallets {
		appState.AssetHolders[i] = &genesis.GenesisAssetHolder{
			Address: w.Address(),
			Balance: types2.ToGrans(1_000),
		}
	}
	jz, err := jsonx.Marshal(appState)
	require.NoError(t, err)

	rootDir, err := os.MkdirTemp("", "beatoz-fork-")
	require.NoError(t, err)
	btxcfg := config.DefaultConfig(chainID)
	btxcfg.SetRoot(filepath.Join(rootDir, "beatoz-test"))

	btzApp := NewBeatozApp(btxcfg, log.NewNopLogger())
	btzClient := NewBeatozLocalClient(&tmsync.Mutex{}, nil, btzApp)
	btzClient.SetResponseCallback(func(*abcitypes.Request, *abcitypes.Response) {})
	btzApp.SetLocalClient(btzClient)

	require.NoError(t, btzApp.Bootstrap())
	btzApp.InitChain(abcitypes.RequestInitChain{
		ChainId: btxcfg.ChainIdHex(),
		ConsensusParams: &abcitypes.ConsensusParams{
			Block: &abcitypes.BlockParams{
				MaxBytes: 22020096,
				MaxGas:   36_000_000,
			},
		},
		Validators: abcitypes.ValidatorUpdates{
			abcitypes.UpdateValidator(wallets[0].GetPubKey(), 1_000_000, "secp256k1"),
		},
		AppStateBytes: jz,
		InitialHeight: 1,
	})
	btzApp.Start()

	btzApp.BeginBlock(abcitypes.RequestBeginBlock{
		Header: tmproto.Header{Height: 1, ChainID: btxcfg.ChainIdHex()},
	})
	btzApp.EndBlock(abcitypes.RequestEndBlock{Height: 1})
	btzApp.Commit()

	cleanup := func() {
		btzApp.Stop()
		os.RemoveAll(rootDir)
		types.InitSigner(chainId)
	}
	return btzApp, btzClient.(*beatozLocalClient), cleanup
}

func Test_BTIP64_UpgradeLedgerCommit(t *testing.T) {
	for _, test := range []struct {
		name      string
		chainID   string
		activated bool
		code      uint32
		errMsg    string
	}{
		{name: "before_btip64", chainID: "0xbea701", activated: false, code: xerrors.ErrCodeQuery, errMsg: "version does not exist"},
		{name: "after_btip64", chainID: "1234", activated: true, code: abcitypes.CodeTypeOK},
	} {
		t.Run(test.name, func(t *testing.T) {
			if !test.activated && UpgradeName != "" {
				t.Skip("a binary with an upgrade name cannot run before BTIP64")
			}
			wallets := []*web3.Wallet{makeTestWallet(1)}
			app, client, cleanup := newForkTestBeatozApp(t, test.chainID, wallets)
			defer cleanup()

			require.Equal(t, test.activated, types2.IsBTIP64(app.lastBlockCtx.ChainID(), app.lastBlockCtx.Height()+1))
			runTestBlock(t, app, client, nil)
			runTestBlock(t, app, client, nil)

			for h := int64(1); h <= app.lastBlockCtx.Height(); h++ {
				resp := app.Query(abcitypes.RequestQuery{Path: "upgrade_reserved", Height: h})
				require.Equal(t, test.code, resp.Code, "height=%d: %s", h, resp.Log)
				if test.errMsg != "" {
					require.Contains(t, resp.Log, test.errMsg, "height=%d", h)
				}
			}
		})
	}
}
