package gov

import (
	"math"
	"testing"
	"time"

	cfg "github.com/beatoz/beatoz-go/cmd/config"
	"github.com/beatoz/beatoz-go/ctrlers/gov/proposal"
	supplymock "github.com/beatoz/beatoz-go/ctrlers/mocks/supply"
	upgrademock "github.com/beatoz/beatoz-go/ctrlers/mocks/upgrade"
	"github.com/beatoz/beatoz-go/ctrlers/supply"
	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/ledger/common"
	"github.com/beatoz/beatoz-go/libs/jsonx"
	"github.com/beatoz/beatoz-go/types"
	"github.com/beatoz/beatoz-go/types/bytes"
	"github.com/beatoz/beatoz-go/types/xerrors"
	"github.com/beatoz/beatoz-sdk-go/web3"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
	tmlog "github.com/tendermint/tendermint/libs/log"
)

type Case struct {
	txctx *ctrlertypes.TrxContext
	err   xerrors.XError
}

var (
	cases1 []*Case
	cases2 []*Case
)

func init() {
	bzOpt, err := jsonx.Marshal(govParams0)
	if err != nil {
		panic(err)
	}

	// expect error: too small applying height
	tx0 := web3.NewTrxProposal(
		vpowMock.PickAddress(vpowMock.ValCnt-1), types.ZeroAddress(), 1, defMinGas, defGasPrice, // insufficient fee
		"test govparams proposal",
		10,
		govCtrler.MinVotingPeriodBlocks(),
		10+govCtrler.MinVotingPeriodBlocks()+govCtrler.LazyApplyingBlocks()-1,
		proposal.PROPOSAL_GOVPARAMS, bzOpt)
	_ = signTrx(tx0, vpowMock.PickAddress(vpowMock.ValCnt-1), config.ChainIdHex())

	// expect error: not validator
	tx1 := web3.NewTrxProposal(
		vpowMock.PickAddress(vpowMock.ValCnt+1), types.ZeroAddress(), 1, defMinGas, defGasPrice,
		"test govparams proposal",
		10,
		govCtrler.MinVotingPeriodBlocks(),
		10+govCtrler.MinVotingPeriodBlocks()+govCtrler.LazyApplyingBlocks(),
		proposal.PROPOSAL_GOVPARAMS, bzOpt)
	_ = signTrx(tx1, vpowMock.PickAddress(vpowMock.ValCnt+1), config.ChainIdHex()) // not validator

	// expect error: too small period
	tx3 := web3.NewTrxProposal(
		vpowMock.PickAddress(vpowMock.ValCnt-1), types.ZeroAddress(), 1, defMinGas, defGasPrice,
		"test govparams proposal",
		10,
		govCtrler.MinVotingPeriodBlocks()-1, // too small period
		10+govCtrler.MinVotingPeriodBlocks()+govCtrler.LazyApplyingBlocks(),
		proposal.PROPOSAL_GOVPARAMS, bzOpt,
	)
	_ = signTrx(tx3, vpowMock.PickAddress(vpowMock.ValCnt-1), config.ChainIdHex())

	//expect error: wrong start height
	tx4 := web3.NewTrxProposal(
		vpowMock.PickAddress(vpowMock.ValCnt-1), types.ZeroAddress(), 1, defMinGas, defGasPrice,
		"test govparams proposal",
		10,
		govCtrler.MinVotingPeriodBlocks(),
		10+govCtrler.MinVotingPeriodBlocks()+govCtrler.LazyApplyingBlocks(),
		proposal.PROPOSAL_GOVPARAMS, bzOpt,
	)
	_ = signTrx(tx4, vpowMock.PickAddress(vpowMock.ValCnt-1), config.ChainIdHex())

	// expect success
	tx5 := web3.NewTrxProposal(
		vpowMock.PickAddress(vpowMock.ValCnt-1), types.ZeroAddress(), 1, defMinGas, defGasPrice,
		"test govparams proposal", 10, govCtrler.MinVotingPeriodBlocks(), 10+govCtrler.MinVotingPeriodBlocks()+govCtrler.LazyApplyingBlocks(), proposal.PROPOSAL_GOVPARAMS, bzOpt) // all right
	_ = signTrx(tx5, vpowMock.PickAddress(vpowMock.ValCnt-1), config.ChainIdHex())

	cases1 = []*Case{
		{txctx: makeTrxCtx(tx0, 1, true), err: xerrors.ErrInvalidTrxPayloadParams},  // too small applying height
		{txctx: makeTrxCtx(tx1, 1, true), err: xerrors.ErrNoRight},                  // not validator
		{txctx: makeTrxCtx(tx3, 1, true), err: xerrors.ErrInvalidTrxPayloadParams},  // wrong period
		{txctx: makeTrxCtx(tx4, 20, true), err: xerrors.ErrInvalidTrxPayloadParams}, // wrong start height
		{txctx: makeTrxCtx(tx5, 1, true), err: nil},                                 // success

	}

	tx6 := web3.NewTrxProposal(
		vpowMock.PickAddress(vpowMock.ValCnt-1), types.ZeroAddress(), 1, defMinGas, defGasPrice,
		"test govparams proposal2", 11, 259200, 518400+11, proposal.PROPOSAL_GOVPARAMS, bzOpt)
	_ = signTrx(tx6, vpowMock.PickAddress(vpowMock.ValCnt-1), config.ChainIdHex())

	cases2 = []*Case{
		// the tx6 will be submitted two times.
		// the first must success but the second must fail.
		{txctx: makeTrxCtx(tx6, 1, true), err: nil},
	}
}

func TestAddProposal(t *testing.T) {
	props0, _ := govCtrler.ReadAllProposals(false)
	require.NotNil(t, props0)

	for i, c := range cases1 {
		xerr := runCase(c)
		if xerr == nil {
			require.Equal(t, c.err, xerr)
		} else {
			require.True(t, xerr.Contains(c.err), "index", i)
		}

	}

	props1, _ := govCtrler.ReadAllProposals(false)
	require.NotNil(t, props1)
}

func TestProposalDuplicate(t *testing.T) {
	for i, c := range cases2 {
		require.NoError(t, runCase(c), "index", i)
	}

	_, _, err := govCtrler.Commit()
	require.NoError(t, err)

	for _, c := range cases2 {
		prop, xerr := govCtrler.ReadProposal(c.txctx.TxHash, false)
		require.NoError(t, xerr)
		require.EqualValues(t, c.txctx.TxHash, prop.Header().TxHash)
	}
	for i, c := range cases2 {
		require.Error(t, xerrors.ErrDuplicatedKey, runCase(c), "index", i)
	}
}

func TestInvalidGovParamsProposalValidation(t *testing.T) {
	negativeMaxValidatorCount := &ctrlertypes.GovParams{}
	negativeMaxValidatorCount.SetValue(func(v *ctrlertypes.GovParamsProto) {
		v.MaxValidatorCnt = -1
	})
	invalidTxFeeRewardRate := &ctrlertypes.GovParams{}
	invalidTxFeeRewardRate.SetValue(func(v *ctrlertypes.GovParamsProto) {
		v.TxFeeRewardRate = 200
	})
	invalidMinSignedBlocks := &ctrlertypes.GovParams{}
	invalidMinSignedBlocks.SetValue(func(v *ctrlertypes.GovParamsProto) {
		v.MinSignedBlocks = 3
		v.InflationCycleBlocks = 1
	})

	for i, test := range []struct {
		name      string
		govParams *ctrlertypes.GovParams
		wantMsg   string
	}{
		{
			name:      "negative_max_validator_count",
			govParams: negativeMaxValidatorCount,
			wantMsg:   "maxValidatorCnt",
		},
		{
			name:      "tx_fee_reward_rate_over_100",
			govParams: invalidTxFeeRewardRate,
			wantMsg:   "txFeeRewardRate",
		},
		{
			name:      "min_signed_blocks_not_less_than_inflation_cycle_blocks",
			govParams: invalidMinSignedBlocks,
			wantMsg:   "minSignedBlocks",
		},
	} {
		bzOpt, err := jsonx.Marshal(test.govParams)
		require.NoError(t, err, "case=%s", test.name)

		tx := web3.NewTrxProposal(
			vpowMock.PickAddress(vpowMock.ValCnt-1),
			types.ZeroAddress(),
			int64(100+i),
			defMinGas,
			defGasPrice,
			"invalid govparams proposal",
			10,
			govCtrler.MinVotingPeriodBlocks(),
			10+govCtrler.MinVotingPeriodBlocks()+govCtrler.LazyApplyingBlocks(),
			proposal.PROPOSAL_GOVPARAMS,
			bzOpt,
		)
		require.NoError(t, signTrx(tx, vpowMock.PickAddress(vpowMock.ValCnt-1), config.ChainIdHex()), "case=%s", test.name)

		xerr := runTrx(makeTrxCtx(tx, 1, true))
		require.Error(t, xerr, "case=%s", test.name)
		require.True(t, xerr.Contains(xerrors.ErrInvalidTrxPayloadParams), "case=%s error=%v", test.name, xerr)
		require.Contains(t, xerr.Error(), test.wantMsg, "case=%s", test.name)
	}
}

// The option has non-canonical, unknown or duplicate keys.
func TestInvalidGovParamsProposalKeyValidation(t *testing.T) {
	for i, test := range []struct {
		name    string
		option  string
		wantMsg string
	}{
		{
			name:    "case_variant_key",
			option:  `{"maxTotalSupply":"700000000000000000000000000","maxTotalsupply":"AQ=="}`,
			wantMsg: "unknown key",
		},
		{
			name:    "snake_case_key",
			option:  `{"maxValidatorCnt":21,"max_validator_cnt":1}`,
			wantMsg: "unknown key",
		},
		{
			name:    "duplicate_key",
			option:  `{"slashRate":10,"slashRate":20}`,
			wantMsg: "duplicate key",
		},
		{
			name:    "unknown_key",
			option:  `{"unknownKey":1}`,
			wantMsg: "unknown key",
		},
	} {
		tx := web3.NewTrxProposal(
			vpowMock.PickAddress(vpowMock.ValCnt-1),
			types.ZeroAddress(),
			int64(200+i),
			defMinGas,
			defGasPrice,
			"invalid govparams proposal",
			10,
			govCtrler.MinVotingPeriodBlocks(),
			10+govCtrler.MinVotingPeriodBlocks()+govCtrler.LazyApplyingBlocks(),
			proposal.PROPOSAL_GOVPARAMS,
			[]byte(test.option),
		)
		require.NoError(t, signTrx(tx, vpowMock.PickAddress(vpowMock.ValCnt-1), config.ChainIdHex()), "case=%s", test.name)

		xerr := runTrx(makeTrxCtx(tx, 1, true))
		require.Error(t, xerr, "case=%s", test.name)
		require.True(t, xerr.Contains(xerrors.ErrInvalidTrxPayloadParams), "case=%s error=%v", test.name, xerr)
		require.Contains(t, xerr.Error(), test.wantMsg, "case=%s", test.name)
	}
}

func TestInvalidMaxSupply(t *testing.T) {
	newGovParams := &ctrlertypes.GovParams{}
	newGovParams.SetValue(func(v *ctrlertypes.GovParamsProto) {
		v.XMaxTotalSupply = uint256.NewInt(99).Bytes()
	})
	bzOpt, err := jsonx.Marshal(newGovParams)
	require.NoError(t, err)

	tx := web3.NewTrxProposal(
		vpowMock.PickAddress(vpowMock.ValCnt-1),
		types.ZeroAddress(),
		200,
		defMinGas,
		defGasPrice,
		"max supply below current supply",
		10,
		govCtrler.MinVotingPeriodBlocks(),
		10+govCtrler.MinVotingPeriodBlocks()+govCtrler.LazyApplyingBlocks(),
		proposal.PROPOSAL_GOVPARAMS,
		bzOpt,
	)
	require.NoError(t, signTrx(tx, vpowMock.PickAddress(vpowMock.ValCnt-1), config.ChainIdHex()))

	supplyCtrler, xerr := supply.NewSupplyCtrler(config, tmlog.NewNopLogger())
	require.NoError(t, xerr)
	defer supplyCtrler.Close()
	require.NoError(t, supplyCtrler.InitLedger(uint256.NewInt(100)))

	txctx := makeTrxCtx(tx, 1, true)
	txctx.SupplyHandler = supplyCtrler

	xerr = govCtrler.ValidateTrx(txctx)
	require.Error(t, xerr)
	require.True(t, xerr.Contains(xerrors.ErrInvalidTrxPayloadParams), xerr)
	require.Contains(t, xerr.Error(), "maxTotalSupply")
}

func TestOverflowBlockHeight(t *testing.T) {
	bzOpt, err := jsonx.Marshal(govParams0)
	require.NoError(t, err)

	oriMaxVotingStartDelayBlocks := govCtrler.MaxVotingStartDelayBlocks()
	govCtrler.GovParams.SetValue(func(v *ctrlertypes.GovParamsProto) {
		v.MaxVotingStartDelayBlocks = math.MaxInt64 - 1
	})
	defer govCtrler.GovParams.SetValue(func(v *ctrlertypes.GovParamsProto) {
		v.MaxVotingStartDelayBlocks = oriMaxVotingStartDelayBlocks
	})

	// case 1: `StartVotingHeight + VotingPeriodBlocks` (endVotingHeight) overflows. (issue #51)
	tx := web3.NewTrxProposal(
		vpowMock.PickAddress(vpowMock.ValCnt-1), types.ZeroAddress(), 1, defMinGas, defGasPrice,
		"test govparams proposal", math.MaxInt64, 259200, 518400+10, proposal.PROPOSAL_GOVPARAMS, bzOpt)
	require.NoError(t, signTrx(tx, vpowMock.PickAddress(vpowMock.ValCnt-1), config.ChainIdHex()))
	xerr := runTrx(makeTrxCtx(tx, 1, true))
	require.Error(t, xerr)
	require.Contains(t, xerr.Error(), "overflow occurs")

	// case 2: `endVotingHeight + LazyApplyingBlocks` (minApplyingHeight) overflows.
	oriLazyApplyingBlocks := govCtrler.LazyApplyingBlocks()
	govCtrler.GovParams.SetValue(func(v *ctrlertypes.GovParamsProto) {
		v.LazyApplyingBlocks = math.MaxInt64
	})
	defer govCtrler.GovParams.SetValue(func(v *ctrlertypes.GovParamsProto) {
		v.LazyApplyingBlocks = oriLazyApplyingBlocks
	})

	tx = web3.NewTrxProposal(
		vpowMock.PickAddress(vpowMock.ValCnt-1), types.ZeroAddress(), 1, defMinGas, defGasPrice,
		"test govparams proposal", 10, 259200, 518400+10, proposal.PROPOSAL_GOVPARAMS, bzOpt)
	require.NoError(t, signTrx(tx, vpowMock.PickAddress(vpowMock.ValCnt-1), config.ChainIdHex()))
	xerr = runTrx(makeTrxCtx(tx, 1, true))
	require.Error(t, xerr)
	require.Contains(t, xerr.Error(), "overflow occurs: endVotingHeight")
}

func TestApplyingHeight(t *testing.T) {
	bzOpt, err := jsonx.Marshal(govParams0)
	require.NoError(t, err)

	tx0 := web3.NewTrxProposal( // applyingHeight : 518410
		vpowMock.PickAddress(vpowMock.ValCnt-1), types.ZeroAddress(), 1, defMinGas, defGasPrice,
		"test govparams proposal", 10, 259200, 518400+10, proposal.PROPOSAL_GOVPARAMS, bzOpt)
	require.NoError(t, signTrx(tx0, vpowMock.PickAddress(vpowMock.ValCnt-1), config.ChainIdHex()))
	xerr := runTrx(makeTrxCtx(tx0, 1, true))
	require.NoError(t, xerr)

	tx1 := web3.NewTrxProposal( // applyingHeight : start + period + lazyApplyingBlocks
		vpowMock.PickAddress(vpowMock.ValCnt-1), types.ZeroAddress(), 1, defMinGas, defGasPrice,
		"test govparams proposal", 10, 259200, ctrlertypes.DefaultGovParams().LazyApplyingBlocks()+259200+10, proposal.PROPOSAL_GOVPARAMS, bzOpt)
	require.NoError(t, signTrx(tx1, vpowMock.PickAddress(vpowMock.ValCnt-1), config.ChainIdHex()))
	xerr = runTrx(makeTrxCtx(tx1, 1, true))
	require.NoError(t, xerr)

	tx2 := web3.NewTrxProposal( // wrong applyingHeight
		vpowMock.PickAddress(vpowMock.ValCnt-1), types.ZeroAddress(), 1, defMinGas, defGasPrice,
		"test govparams proposal", 10, 259200, 1, proposal.PROPOSAL_GOVPARAMS, bzOpt)
	require.NoError(t, signTrx(tx2, vpowMock.PickAddress(vpowMock.ValCnt-1), config.ChainIdHex()))
	xerr = runTrx(makeTrxCtx(tx2, 1, true))
	require.Error(t, xerr)
	require.Contains(t, xerr.Error(), "wrong applyingHeight")

	tx3 := web3.NewTrxProposal( // applyingHeight : start + period + lazyApplyingBlocks - 1
		vpowMock.PickAddress(vpowMock.ValCnt-1), types.ZeroAddress(), 1, defMinGas, defGasPrice,
		"test govparams proposal", 10, 259200, ctrlertypes.DefaultGovParams().LazyApplyingBlocks()+259200+10-1, proposal.PROPOSAL_GOVPARAMS, bzOpt)
	require.NoError(t, signTrx(tx3, vpowMock.PickAddress(vpowMock.ValCnt-1), config.ChainIdHex()))
	xerr = runTrx(makeTrxCtx(tx3, 1, true))
	require.Error(t, xerr)
	require.Contains(t, xerr.Error(), "wrong applyingHeight")

	tx4 := web3.NewTrxProposal( // applyingHeight : -518410
		vpowMock.PickAddress(vpowMock.ValCnt-1), types.ZeroAddress(), 1, defMinGas, defGasPrice,
		"test govparams proposal", 10, 259200, -518410, proposal.PROPOSAL_GOVPARAMS, bzOpt)
	require.NoError(t, signTrx(tx4, vpowMock.PickAddress(vpowMock.ValCnt-1), config.ChainIdHex()))
	xerr = runTrx(makeTrxCtx(tx4, 1, true))
	require.Error(t, xerr)
	require.Contains(t, xerr.Error(), "wrong applyingHeight")

}

func TestStartVotingHeightUpperBound(t *testing.T) {
	maxDelay := govCtrler.MaxVotingStartDelayBlocks()
	require.Positive(t, maxDelay)

	proposer := vpowMock.PickAddress(vpowMock.ValCnt - 1)
	period := govCtrler.MinVotingPeriodBlocks()

	for _, test := range []struct {
		name      string
		height    int64
		delay     int64
		wantError bool
	}{
		{name: "before_btip61", height: 999_999, delay: maxDelay + 1},
		{name: "btip61_max_delay", height: 1_000_000, delay: maxDelay},
		{name: "btip61_over_max_delay", height: 1_000_000, delay: maxDelay + 1, wantError: true},
	} {
		start := test.height + test.delay
		tx := web3.NewTrxProposal(
			proposer, types.ZeroAddress(), 1, defMinGas, defGasPrice,
			"test start voting height", start, period, start+period+govCtrler.LazyApplyingBlocks(),
			proposal.PROPOSAL_COMMON, []byte("option"))

		txctx := &ctrlertypes.TrxContext{
			BlockContext: ctrlertypes.TempBlockContext(
				"0xbea701", test.height, time.Now(),
				govCtrler, acctMock, nil, supplymock.NewSupplyHandlerMock(), vpowMock, nil),
			Tx:     tx,
			TxHash: bytes.RandBytes(32),
			Exec:   true,
		}

		xerr := govCtrler.ValidateTrx(txctx)
		if test.wantError {
			require.ErrorContains(t, xerr, "wrong startVotingHeight", "case=%s", test.name)
		} else {
			require.NoError(t, xerr, "case=%s", test.name)
		}
	}
}

func TestInitNewGovParam(t *testing.T) {
	localCfg := cfg.DefaultConfig("0x1234")
	localCfg.SetRoot(t.TempDir())

	localGovCtrler, err := NewGovCtrler(localCfg, tmlog.NewNopLogger())
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, localGovCtrler.Close())
	})
	localGovCtrler.GovParams.CopyFrom(ctrlertypes.DefaultGovParams())

	defaultValue := ctrlertypes.DefaultGovParams().MaxVotingStartDelayBlocks()
	localGovCtrler.GovParams.SetValue(func(v *ctrlertypes.GovParamsProto) {
		v.MaxVotingStartDelayBlocks = 0
		v.MaxVotingPeriodBlocks = defaultValue + 1
	})
	require.NoError(t, localGovCtrler.InitMaxVotingStartDelayBlocks())
	require.Equal(t, defaultValue, localGovCtrler.MaxVotingStartDelayBlocks())

	_, _, xerr := localGovCtrler.Commit()
	require.NoError(t, xerr)
	item, xerr := localGovCtrler.govState.Get(common.LedgerKeyGovParams(), true)
	require.NoError(t, xerr)
	require.Equal(t, defaultValue, item.(*ctrlertypes.GovParams).MaxVotingStartDelayBlocks())

	localGovCtrler.GovParams.SetValue(func(v *ctrlertypes.GovParamsProto) {
		v.MaxVotingStartDelayBlocks = 100
	})
	require.NoError(t, localGovCtrler.InitMaxVotingStartDelayBlocks())
	require.EqualValues(t, 100, localGovCtrler.MaxVotingStartDelayBlocks())
}

func TestInitMinUpgradeDelayBlocks(t *testing.T) {
	defaultValue := ctrlertypes.DefaultGovParams().MinUpgradeDelayBlocks()

	for _, test := range []struct {
		name    string
		initial int64
		value   int64
		stored  bool
	}{
		{name: "init_default_value", initial: 0, value: defaultValue, stored: true},
		{name: "keep_existing_value", initial: 100, value: 100},
	} {
		t.Run(test.name, func(t *testing.T) {
			localCfg := cfg.DefaultConfig("0x1234")
			localCfg.SetRoot(t.TempDir())

			localGovCtrler, err := NewGovCtrler(localCfg, tmlog.NewNopLogger())
			require.NoError(t, err)
			t.Cleanup(func() {
				require.NoError(t, localGovCtrler.Close())
			})
			localGovCtrler.GovParams.CopyFrom(ctrlertypes.DefaultGovParams())
			localGovCtrler.GovParams.SetValue(func(v *ctrlertypes.GovParamsProto) {
				v.MinUpgradeDelayBlocks = test.initial
			})

			require.NoError(t, localGovCtrler.InitMinUpgradeDelayBlocks())
			require.Equal(t, test.value, localGovCtrler.MinUpgradeDelayBlocks())

			_, _, xerr := localGovCtrler.Commit()
			require.NoError(t, xerr)
			item, xerr := localGovCtrler.govState.Get(common.LedgerKeyGovParams(), true)
			if !test.stored {
				require.Equal(t, xerrors.ErrNotFoundResult, xerr)
				return
			}
			require.NoError(t, xerr)
			require.Equal(t, test.value, item.(*ctrlertypes.GovParams).MinUpgradeDelayBlocks())
		})
	}
}

func TestValidateUpgradeProposal(t *testing.T) {
	proposer := vpowMock.PickAddress(vpowMock.ValCnt - 1)
	period := govCtrler.MinVotingPeriodBlocks()
	minDelay := govCtrler.MinUpgradeDelayBlocks()

	for _, test := range []struct {
		name       string
		chainID    string
		height     int64
		options    [][]byte
		noHandler  bool
		handlerErr xerrors.XError
		errMsg     string
		handled    bool
	}{
		{name: "before_btip64", chainID: "0xbea701", height: 999_999, options: [][]byte{[]byte("not json")}},
		{name: "valid", chainID: config.ChainIdHex(), height: 10, options: [][]byte{upgradeOption(t, "v2", 100)}, handled: true},
		{name: "two_options", chainID: config.ChainIdHex(), height: 10, options: [][]byte{upgradeOption(t, "v2", 100), upgradeOption(t, "v3", 100)}, errMsg: "upgrade proposal must have exactly one option"},
		{name: "invalid_json", chainID: config.ChainIdHex(), height: 10, options: [][]byte{[]byte("not json")}, errMsg: xerrors.ErrInvalidTrxPayloadParams.Error()},
		{name: "invalid_option", chainID: config.ChainIdHex(), height: 10, options: [][]byte{upgradeOption(t, "v 2", 100)}, errMsg: "invalid character in upgrade name"},
		{name: "no_upgrade_handler", chainID: config.ChainIdHex(), height: 10, options: [][]byte{upgradeOption(t, "v2", 100)}, noHandler: true, errMsg: "upgrade handler is not set"},
		{name: "upgrade_handler_error", chainID: config.ChainIdHex(), height: 10, options: [][]byte{upgradeOption(t, "v2", 100)}, handlerErr: xerrors.NewOrdinary("handler error"), errMsg: "handler error", handled: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			start := test.height + 1
			applyHeight := start + period + govCtrler.LazyApplyingBlocks()
			tx := web3.NewTrxProposal(
				proposer, types.ZeroAddress(), 1, defMinGas, defGasPrice,
				"test upgrade proposal", start, period, applyHeight,
				proposal.PROPOSAL_UPGRADE, test.options...)

			upgradeMock := upgrademock.NewUpgradeHandlerMock()
			upgradeMock.ValidateErr = test.handlerErr
			var upgradeHandler ctrlertypes.IUpgradeHandler
			if !test.noHandler {
				upgradeHandler = upgradeMock
			}
			txctx := &ctrlertypes.TrxContext{
				BlockContext: ctrlertypes.TempBlockContext(
					test.chainID, test.height, time.Now(),
					govCtrler, acctMock, nil, supplymock.NewSupplyHandlerMock(), vpowMock, upgradeHandler),
				Tx:     tx,
				TxHash: bytes.RandBytes(32),
				Exec:   true,
			}

			xerr := govCtrler.ValidateTrx(txctx)
			if test.errMsg != "" {
				require.ErrorContains(t, xerr, test.errMsg)
			} else {
				require.NoError(t, xerr)
			}
			if !test.handled {
				require.Nil(t, upgradeMock.ValidatedOpt)
				return
			}
			require.Equal(t, "v2", upgradeMock.ValidatedOpt.Name)
			require.EqualValues(t, 100, upgradeMock.ValidatedOpt.Height)
			require.Equal(t, applyHeight, upgradeMock.ValidatedApplyHeight)
			require.Equal(t, minDelay, upgradeMock.MinDelayBlocks)
		})
	}
}

func TestApplyUpgradeProposal(t *testing.T) {
	for _, test := range []struct {
		name       string
		chainID    string
		height     int64
		option     []byte
		handlerErr xerrors.XError
		status     string
		reserved   bool
	}{
		{name: "before_btip64", chainID: "0xbea701", height: 999_999, option: upgradeOption(t, "v2", 1_100_000), status: "applied"},
		{name: "valid", chainID: config.ChainIdHex(), height: 10, option: upgradeOption(t, "v2", 100), status: "applied", reserved: true},
		{name: "invalid_json", chainID: config.ChainIdHex(), height: 10, option: []byte("not json"), status: "rejected"},
		{name: "invalid_option", chainID: config.ChainIdHex(), height: 10, option: upgradeOption(t, "v 2", 100), status: "rejected"},
		{name: "upgrade_handler_error", chainID: config.ChainIdHex(), height: 10, option: upgradeOption(t, "v2", 100), handlerErr: xerrors.NewOrdinary("handler error"), status: "rejected"},
	} {
		t.Run(test.name, func(t *testing.T) {
			localCfg := cfg.DefaultConfig("0x1234")
			localCfg.SetRoot(t.TempDir())

			localGovCtrler, err := NewGovCtrler(localCfg, tmlog.NewNopLogger())
			require.NoError(t, err)
			t.Cleanup(func() {
				require.NoError(t, localGovCtrler.Close())
			})
			localGovCtrler.GovParams.CopyFrom(ctrlertypes.DefaultGovParams())

			upgradeMock := upgrademock.NewUpgradeHandlerMock()
			upgradeMock.ReserveErr = test.handlerErr

			txHash := bytes.RandBytes(32)
			prop := proposal.NewGovProposal(proposal.PROPOSAL_UPGRADE, txHash, 1, 1, 1, test.height)
			prop.AddOption(test.option)
			require.NotNil(t, prop.UpdateMajorOption())
			require.NoError(t, localGovCtrler.govState.Set(common.LedgerKeyFrozenProp(txHash), prop, true))

			bctx := ctrlertypes.TempBlockContext(test.chainID, test.height, time.Now(), localGovCtrler, nil, nil, nil, nil, upgradeMock)
			evts, xerr := localGovCtrler.BeginBlock(bctx)
			require.NoError(t, xerr)
			if !types.IsBTIP63(bctx.ChainID(), bctx.Height()) {
				evts, xerr = localGovCtrler.EndBlock(bctx)
				require.NoError(t, xerr)
			}
			require.Len(t, evts, 1)
			require.Equal(t, test.status, string(evts[0].Attributes[0].Key))

			if !test.reserved {
				require.Nil(t, upgradeMock.ReservedOpt)
				return
			}
			require.Equal(t, "v2", upgradeMock.ReservedOpt.Name)
			require.EqualValues(t, 100, upgradeMock.ReservedOpt.Height)
			require.EqualValues(t, txHash, upgradeMock.ReservedTxHash)
			require.Equal(t, test.height, upgradeMock.ReservedApplyHeight)
			require.Equal(t, localGovCtrler.MinUpgradeDelayBlocks(), upgradeMock.MinDelayBlocks)
		})
	}
}
