package types

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/beatoz/beatoz-go/libs/jsonx"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
	tmtypes "github.com/tendermint/tendermint/types"
	"google.golang.org/protobuf/proto"
)

func Test_ProtoCodec(t *testing.T) {
	params0 := DefaultGovParams()
	bz, err := params0.Encode()
	require.NoError(t, err)

	params1 := &GovParams{}

	err = params1.Decode(nil, bz)
	require.NoError(t, err)

	require.True(t, proto.Equal(&params0._v, &params1._v))

}

func Test_JsonCodec(t *testing.T) {
	govParams := DefaultGovParams()
	jz, err := jsonx.MarshalIndent(govParams, "", "  ")
	require.NoError(t, err)

	govParams2 := &GovParams{}
	err = jsonx.Unmarshal(jz, govParams2)
	require.NoError(t, err)

	require.True(t, reflect.DeepEqual(govParams, govParams2))

	jz2, err := jsonx.MarshalIndent(govParams2, "", "  ")
	require.NoError(t, err)
	require.Equal(t, jz, jz2)
}

func TestGovParamsRename(t *testing.T) {
	canonicalParams := DefaultGovParams()
	canonicalJSON, err := jsonx.Marshal(canonicalParams)
	require.NoError(t, err)
	require.Contains(t, string(canonicalJSON), `"txFeePoolAddress"`)
	require.NotContains(t, string(canonicalJSON), `"deadAddress"`)

	canonicalProto, xerr := canonicalParams.Encode()
	require.NoError(t, xerr)
	legacyAddr := canonicalParams.TxFeePoolAddress()
	legacyWire := append([]byte{0xa2, 0x01, byte(len(legacyAddr))}, legacyAddr...)

	testCases := []struct {
		name      string
		input     []byte
		decode    func([]byte, *GovParams) error
		wantProto []byte
	}{
		{
			name:  "legacy json",
			input: bytes.Replace(canonicalJSON, []byte(`"txFeePoolAddress"`), []byte(`"deadAddress"`), 1),
			decode: func(input []byte, params *GovParams) error {
				return jsonx.Unmarshal(input, params)
			},
			wantProto: canonicalProto,
		},
		{
			name:  "proto field 20",
			input: legacyWire,
			decode: func(input []byte, params *GovParams) error {
				return params.Decode(nil, input)
			},
			wantProto: legacyWire,
		},
		{
			name:  "legacy precedence",
			input: []byte(`{"deadAddress":"` + legacyAddr.String() + `","txFeePoolAddress":"0000000000000000000000000000000000000001"}`),
			decode: func(input []byte, params *GovParams) error {
				return jsonx.Unmarshal(input, params)
			},
			wantProto: legacyWire,
		},
	}

	for _, testCase := range testCases {
		t.Run(testCase.name, func(t *testing.T) {
			params := &GovParams{}
			require.NoError(t, testCase.decode(testCase.input, params))
			require.Equal(t, legacyAddr, params.TxFeePoolAddress())

			gotProto, xerr := params.Encode()
			require.NoError(t, xerr)
			require.Equal(t, testCase.wantProto, gotProto)
		})
	}
}

func TestGovParamsValidateBasic(t *testing.T) {
	require.NoError(t, DefaultGovParams().ValidateBasic())

	zeroMaxVotingStartDelayBlocks := DefaultGovParams()
	zeroMaxVotingStartDelayBlocks.SetValue(func(v *GovParamsProto) {
		v.MaxVotingStartDelayBlocks = 0
	})
	require.NoError(t, zeroMaxVotingStartDelayBlocks.ValidateBasic())

	zeroMinUpgradeDelayBlocks := DefaultGovParams()
	zeroMinUpgradeDelayBlocks.SetValue(func(v *GovParamsProto) {
		v.MinUpgradeDelayBlocks = 0
	})
	require.NoError(t, zeroMinUpgradeDelayBlocks.ValidateBasic())
}

func TestGovParamsValidateBasic_InvalidValues(t *testing.T) {
	negativeMaxValidatorCount := DefaultGovParams()
	negativeMaxValidatorCount.SetValue(func(v *GovParamsProto) {
		v.MaxValidatorCnt = -1
	})
	zeroInflationCycleBlocks := DefaultGovParams()
	zeroInflationCycleBlocks.SetValue(func(v *GovParamsProto) {
		v.InflationCycleBlocks = 0
	})
	negativeInflationCycleBlocks := DefaultGovParams()
	negativeInflationCycleBlocks.SetValue(func(v *GovParamsProto) {
		v.InflationCycleBlocks = -1
	})
	negativeBlockGasLimit := DefaultGovParams()
	negativeBlockGasLimit.SetValue(func(v *GovParamsProto) {
		v.BlockGasLimit = -1
	})
	invalidTxFeeRewardRate := DefaultGovParams()
	invalidTxFeeRewardRate.SetValue(func(v *GovParamsProto) {
		v.TxFeeRewardRate = 200
	})
	invalidSlashRate := DefaultGovParams()
	invalidSlashRate.SetValue(func(v *GovParamsProto) {
		v.SlashRate = 200
	})
	negativeMaxVotingStartDelayBlocks := DefaultGovParams()
	negativeMaxVotingStartDelayBlocks.SetValue(func(v *GovParamsProto) {
		v.MaxVotingStartDelayBlocks = -1
	})
	negativeMinUpgradeDelayBlocks := DefaultGovParams()
	negativeMinUpgradeDelayBlocks.SetValue(func(v *GovParamsProto) {
		v.MinUpgradeDelayBlocks = -1
	})
	minTrxGasOverBlockGasLimit := DefaultGovParams()
	minTrxGasOverBlockGasLimit.SetValue(func(v *GovParamsProto) {
		v.MinTrxGas = v.BlockGasLimit + 1
	})
	blockSizeLimitUnderEvidenceMaxBytes := DefaultGovParams()
	blockSizeLimitUnderEvidenceMaxBytes.SetValue(func(v *GovParamsProto) {
		v.BlockSizeLimit = tmtypes.DefaultEvidenceParams().MaxBytes - 1
	})
	blockSizeLimitOverMaxBlockSize := DefaultGovParams()
	blockSizeLimitOverMaxBlockSize.SetValue(func(v *GovParamsProto) {
		v.BlockSizeLimit = tmtypes.MaxBlockSizeBytes + 1
	})
	gasPriceOverflow := DefaultGovParams()
	gasPriceOverflow.SetValue(func(v *GovParamsProto) {
		v.XGasPrice = new(uint256.Int).Lsh(uint256.NewInt(1), 255).Bytes()
	})
	minSignedBlocksNotLessThanInflationCycleBlocks := DefaultGovParams()
	minSignedBlocksNotLessThanInflationCycleBlocks.SetValue(func(v *GovParamsProto) {
		v.MinSignedBlocks = v.InflationCycleBlocks
	})

	for _, test := range []struct {
		name   string
		params *GovParams
	}{
		{
			name:   "negative_max_validator_count",
			params: negativeMaxValidatorCount,
		},
		{
			name:   "zero_inflation_cycle_blocks",
			params: zeroInflationCycleBlocks,
		},
		{
			name:   "negative_inflation_cycle_blocks",
			params: negativeInflationCycleBlocks,
		},
		{
			name:   "negative_block_gas_limit",
			params: negativeBlockGasLimit,
		},
		{
			name:   "tx_fee_reward_rate_over_100",
			params: invalidTxFeeRewardRate,
		},
		{
			name:   "slash_rate_over_100",
			params: invalidSlashRate,
		},
		{
			name:   "negative_max_voting_start_delay_blocks",
			params: negativeMaxVotingStartDelayBlocks,
		},
		{
			name:   "negative_min_upgrade_delay_blocks",
			params: negativeMinUpgradeDelayBlocks,
		},
		{
			name:   "min_trx_gas_over_block_gas_limit",
			params: minTrxGasOverBlockGasLimit,
		},
		{
			name:   "block_size_limit_under_evidence_max_bytes",
			params: blockSizeLimitUnderEvidenceMaxBytes,
		},
		{
			name:   "block_size_limit_over_max_block_size",
			params: blockSizeLimitOverMaxBlockSize,
		},
		{
			name:   "gas_price_mul_block_gas_limit_overflow",
			params: gasPriceOverflow,
		},
		{
			name:   "min_signed_blocks_not_less_than_inflation_cycle_blocks",
			params: minSignedBlocksNotLessThanInflationCycleBlocks,
		},
	} {
		require.Error(t, test.params.ValidateBasic(), "case=%s", test.name)
	}
}

func TestValidateCurrentSupply(t *testing.T) {
	for _, test := range []struct {
		name          string
		maxSupply     uint64
		currentSupply uint64
		wantErr       bool
	}{
		{
			name:          "max_supply_less_than_current_supply",
			maxSupply:     99,
			currentSupply: 100,
			wantErr:       true,
		},
		{
			name:          "max_supply_equal_to_current_supply",
			maxSupply:     100,
			currentSupply: 100,
		},
		{
			name:          "max_supply_greater_than_current_supply",
			maxSupply:     101,
			currentSupply: 100,
		},
	} {
		params := DefaultGovParams()
		params.SetValue(func(v *GovParamsProto) {
			v.XMaxTotalSupply = uint256.NewInt(test.maxSupply).Bytes()
		})

		xerr := params.ValidateCurrentSupply(uint256.NewInt(test.currentSupply))
		if test.wantErr {
			require.Error(t, xerr, "case=%s", test.name)
			require.Contains(t, xerr.Error(), "maxTotalSupply", "case=%s", test.name)
			continue
		}
		require.NoError(t, xerr, "case=%s", test.name)
	}
}

func TestGovParamsUnmarshalError(t *testing.T) {
	for _, test := range []struct {
		name     string
		input    string
		errField string
	}{
		{
			name:     "gas price type",
			input:    `{"gasPrice": 1}`,
			errField: "gasPrice",
		},
		{
			name:     "gas price value",
			input:    `{"gasPrice": "not-a-number"}`,
			errField: "gasPrice",
		},
		{
			name:     "total supply type",
			input:    `{"maxTotalSupply": 1}`,
			errField: "maxTotalSupply",
		},
		{
			name:     "total supply value",
			input:    `{"maxTotalSupply": "not-a-number"}`,
			errField: "maxTotalSupply",
		},
		{
			name:     "dead address type",
			input:    `{"deadAddress": 1}`,
			errField: "deadAddress",
		},
		{
			name:     "dead address value",
			input:    `{"deadAddress": "not-hex"}`,
			errField: "deadAddress",
		},
		{
			name:     "reward address type",
			input:    `{"rewardPoolAddress": 1}`,
			errField: "rewardPoolAddress",
		},
		{
			name:     "reward address value",
			input:    `{"rewardPoolAddress": "not-hex"}`,
			errField: "rewardPoolAddress",
		},
	} {
		params := &GovParams{}
		err := jsonx.Unmarshal([]byte(test.input), params)
		require.Error(t, err, "case=%s", test.name)
		require.ErrorContains(t, err, test.errField, "case=%s", test.name)
	}
}

func Test_GovParamsCopyFrom(t *testing.T) {
	src := &GovParams{}
	refV := reflect.ValueOf(&src._v).Elem()
	refT := refV.Type()
	for i := 0; i < refT.NumField(); i++ {
		if !refT.Field(i).IsExported() {
			continue
		}
		field := refV.Field(i)
		switch field.Kind() {
		case reflect.Int32, reflect.Int64:
			field.SetInt(int64(i + 1))
		case reflect.Slice:
			field.SetBytes([]byte{byte(i + 1)})
		default:
			t.Fatalf("unsupported field kind: %s %s", refT.Field(i).Name, field.Kind())
		}
	}

	dst := DefaultGovParams()
	dst.CopyFrom(src)
	require.True(t, src.Equal(dst), "a GovParamsProto field is missing in CopyFrom")

	src._v.XGasPrice[0]++
	require.False(t, src.Equal(dst))

	dst.CopyFrom(&GovParams{})
	require.True(t, dst.Equal(&GovParams{}))

	dst.CopyFrom(dst)
}
