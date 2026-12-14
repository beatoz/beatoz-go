package test

import (
	"testing"

	"github.com/beatoz/beatoz-go/ctrlers/gov/proposal"
	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/libs/jsonx"
	types2 "github.com/beatoz/beatoz-go/types"
	"github.com/beatoz/beatoz-go/types/bytes"
	"github.com/beatoz/beatoz-go/types/xerrors"
	btzweb3 "github.com/beatoz/beatoz-sdk-go/web3"
	"github.com/stretchr/testify/require"
	abcitypes "github.com/tendermint/tendermint/abci/types"
)

func TestUpgradeProposal(t *testing.T) {
	bzweb3 := randBeatozWeb3()
	validatorWallet := validatorWallets[0]
	require.NoError(t, validatorWallet.SyncAccount(bzweb3))
	require.NoError(t, validatorWallet.Unlock(defaultRpcNode.Pass))

	if validatorWallet.GetBalance().IsZero() {
		sender := randCommonWallet()
		require.NoError(t, sender.Unlock([]byte("1111")))
		require.NoError(t, transferFrom(sender, validatorWallet.Address(), types2.ToGrans(1000), bzweb3))
	}

	currGovParams, xerr := bzweb3.GetGovParams()
	require.NoError(t, xerr)

	lastBlockHeight, err := waitBlock(10)
	require.NoError(t, err)

	startHeight := lastBlockHeight + 5
	votePeriod := currGovParams.MinVotingPeriodBlocks()
	applyHeight := startHeight + votePeriod + currGovParams.LazyApplyingBlocks()
	upgradeHeight := applyHeight + currGovParams.MinUpgradeDelayBlocks()

	upgradeOption := func(name string, height int64) []byte {
		bz, err := jsonx.Marshal(&ctrlertypes.UpgradePlanOption{Name: name, Height: height, Info: "info-" + name})
		require.NoError(t, err)
		return bz
	}

	for _, test := range []struct {
		name    string
		options [][]byte
		code    uint32
		errMsg  string
	}{
		{name: "two_options", options: [][]byte{upgradeOption("v2", upgradeHeight), upgradeOption("v3", upgradeHeight)}, code: xerrors.ErrCheckTx.Code(), errMsg: "upgrade proposal must have exactly one option"},
		{name: "invalid_json", options: [][]byte{[]byte("not json")}, code: xerrors.ErrCheckTx.Code(), errMsg: xerrors.ErrInvalidTrxPayloadParams.Error()},
		{name: "invalid_option", options: [][]byte{upgradeOption("v 2", upgradeHeight)}, code: xerrors.ErrCheckTx.Code(), errMsg: "invalid character in upgrade name"},
		{name: "under_min_upgrade_delay", options: [][]byte{upgradeOption("v2", upgradeHeight-1)}, code: xerrors.ErrCheckTx.Code(), errMsg: "upgrade height must be equal to or greater than"},
		{name: "valid", options: [][]byte{upgradeOption("v2", upgradeHeight)}, code: abcitypes.CodeTypeOK},
	} {
		t.Run(test.name, func(t *testing.T) {
			tx := btzweb3.NewTrxProposal(
				validatorWallet.Address(), types2.ZeroAddress(), validatorWallet.GetNonce(), defGas, defGasPrice,
				"upgrade proposal test", startHeight, votePeriod, applyHeight,
				proposal.PROPOSAL_UPGRADE, test.options...)
			result, err := validatorWallet.SendTxCommit(tx, bzweb3)
			require.NoError(t, err)
			require.Equal(t, test.code, result.CheckTx.Code, result.CheckTx.Log)
			if test.errMsg != "" {
				require.Contains(t, result.CheckTx.Log, test.errMsg)
				return
			}
			require.Equal(t, abcitypes.CodeTypeOK, result.DeliverTx.Code, result.DeliverTx.Log)
			validatorWallet.AddNonce()

			prop, err := bzweb3.QueryProposal(bytes.HexBytes(result.Hash), 0)
			require.NoError(t, err)
			require.Equal(t, proposal.PROPOSAL_UPGRADE, prop.Proposal.Header().PropType)
			require.Equal(t, applyHeight, prop.Proposal.Header().ApplyHeight)
			require.Len(t, prop.Proposal.Options(), 1)
			require.Equal(t, test.options[0], prop.Proposal.Option(0).Option)
		})
	}
}

func TestUpgradeQuery(t *testing.T) {
	for _, test := range []struct {
		name   string
		method string
		args   []interface{}
		code   uint32
		result string
	}{
		{name: "reserved_none", method: "upgrade_reserved", args: []interface{}{"0"}, code: abcitypes.CodeTypeOK, result: ""},
		{name: "completed_all", method: "upgrade_completed", args: []interface{}{"", "0"}, code: abcitypes.CodeTypeOK, result: `[{"name":"","height":"0"}]`},
		{name: "completed_unknown_name", method: "upgrade_completed", args: []interface{}{"v2", "0"}, code: xerrors.ErrQuery.Code(), result: ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			resp, err := queryUpgrade(randPeer().RPCURL, test.method, test.args...)
			require.NoError(t, err)
			require.Equal(t, test.code, resp.Code, resp.Log)
			require.Equal(t, test.result, string(resp.Value))
		})
	}
}
