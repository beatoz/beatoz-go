package types

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"reflect"
	"sync"

	"github.com/beatoz/beatoz-go/ledger/common"
	"github.com/beatoz/beatoz-go/libs/jsonx"
	"github.com/beatoz/beatoz-go/types"
	"github.com/beatoz/beatoz-go/types/xerrors"
	"github.com/holiman/uint256"
	tmtypes "github.com/tendermint/tendermint/types"
	"google.golang.org/protobuf/proto"
)

type GovParams struct {
	_v  GovParamsProto
	mtx sync.RWMutex
}

func DefaultGovParams() *GovParams {
	return NewGovParams(1) // 1s interval
}

func NewGovParams(interval int) *GovParams {
	if interval <= 0 {
		interval = 1
	}

	// block interval = `interval` seconds
	// max blocks/1Y = 31,536,000 (if all blocks interval 1s)
	// min blocks/1Y = 31,536,000 / `interval` (if all blocks interval `interval` s)

	ret := &GovParams{
		_v: GovParamsProto{
			Version:                   4,
			EmptyBlockIntervalSecs:    int32(interval),
			MaxValidatorCnt:           21,
			MinValidatorPower:         100_000, // 100,000 BEATOZ
			MinDelegatorPower:         100,
			MaxValidatorsOfDelegator:  1,
			MaxDelegatorsOfValidator:  256,
			MinSelfPowerRate:          50,                                // 50%
			MaxUpdatablePowerRate:     33,                                // 33%
			MaxIndividualPowerRate:    33,                                // 33%
			MinBondingBlocks:          2 * WeekSeconds / int64(interval), // 2 weeks blocks
			MinSignedBlocks:           500,
			LazyUnbondingBlocks:       30 * DaySeconds / int64(interval),                              // 2 weeks blocks
			XMaxTotalSupply:           uint256.MustFromDecimal("700000000000000000000000000").Bytes(), // 700,000,000 BEATOZ
			InflationWeightPermil:     3,                                                              // 0.003
			InflationCycleBlocks:      WeekSeconds / int64(interval),                                  // 1 weeks blocks
			BondingBlocksWeightPermil: 500,                                                            // 0.500
			RipeningBlocks:            YearSeconds / int64(interval),                                  // one year blocks
			XRewardPoolAddress:        types.ZeroAddress(),                                            // zero address
			XTxFeePoolAddress:         types.TxFeePoolAddress(),                                       // zero address
			ValidatorRewardRate:       30,                                                             // 30%
			TxFeeRewardRate:           90,                                                             // 90%
			SlashRate:                 50,                                                             // 50%
			XGasPrice:                 uint256.NewInt(48_000_000_000).Bytes(),                         // 48e9 * 21e3(evm_tx_gas) = 1008e12 = 0.001008 BTOZ
			MinTrxGas:                 5_000,                                                          // 5e3 * 48e9 = 240e12 = 0.00024 BTOZ
			BlockSizeLimit:            22_020_096,                                                     // 21MB
			BlockGasLimit:             120_000_000,
			MinVotingPeriodBlocks:     DaySeconds / int64(interval),     // 1 days blocks
			MaxVotingPeriodBlocks:     7 * DaySeconds / int64(interval), // 7 day blocks
			LazyApplyingBlocks:        DaySeconds / int64(interval),     // 1days blocks
			MaxVotingStartDelayBlocks: 7 * DaySeconds / int64(interval), // 7 day blocks
			MinUpgradeDelayBlocks:     7 * DaySeconds / int64(interval), // 7 day blocks
		},
		mtx: sync.RWMutex{},
	}
	return ret
}

func (govParams *GovParams) CopyFrom(src *GovParams) {
	if govParams == src {
		return
	}
	src.mtx.RLock()
	defer src.mtx.RUnlock()
	govParams.mtx.Lock()
	defer govParams.mtx.Unlock()

	govParams._v = GovParamsProto{}

	refT := reflect.TypeOf(GovParamsProto{})
	refVSrc := reflect.ValueOf(&src._v).Elem()
	refVDst := reflect.ValueOf(&govParams._v).Elem()

	for i := 0; i < refT.NumField(); i++ {
		dstVal := refVDst.Field(i)
		if !dstVal.CanSet() {
			continue
		}

		srcVal := refVSrc.Field(i)
		if srcVal.Kind() == reflect.Slice && srcVal.Type().Elem().Kind() == reflect.Uint8 {
			dstVal.SetBytes(bytes.Clone(srcVal.Bytes()))
		} else {
			dstVal.Set(srcVal)
		}
	}
}

func (govParams *GovParams) Encode() ([]byte, xerrors.XError) {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	if bz, err := proto.Marshal(&govParams._v); err != nil {
		return nil, xerrors.From(err)
	} else {
		return bz, nil
	}
}

func (govParams *GovParams) Decode(k, v []byte) xerrors.XError {
	govParams.mtx.Lock()
	defer govParams.mtx.Unlock()

	govParams._v = GovParamsProto{}
	if err := proto.Unmarshal(v, &govParams._v); err != nil {
		return xerrors.From(err)
	}
	return nil
}

func (govParams *GovParams) ValidateBasic() xerrors.XError {
	govParams.mtx.RLock()
	v := govParams._v
	govParams.mtx.RUnlock()

	if v.EmptyBlockIntervalSecs <= 0 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("emptyBlockIntervalSecs must be positive")
	}
	if v.MaxValidatorCnt <= 0 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("maxValidatorCnt must be positive")
	}
	if v.MinValidatorPower < 0 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("minValidatorPower must be non-negative")
	}
	if v.MinDelegatorPower < 0 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("minDelegatorPower must be non-negative")
	}
	if v.MaxValidatorsOfDelegator <= 0 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("maxValidatorsOfDelegator must be positive")
	}
	if v.MaxDelegatorsOfValidator <= 0 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("maxDelegatorsOfValidator must be positive")
	}
	if xerr := validatePercentRate("minSelfPowerRate", v.MinSelfPowerRate); xerr != nil {
		return xerr
	}
	if xerr := validatePercentRate("maxUpdatablePowerRate", v.MaxUpdatablePowerRate); xerr != nil {
		return xerr
	}
	if xerr := validatePercentRate("maxIndividualPowerRate", v.MaxIndividualPowerRate); xerr != nil {
		return xerr
	}
	if v.MinBondingBlocks < 0 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("minBondingBlocks must be non-negative")
	}
	if v.MinSignedBlocks < 0 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("minSignedBlocks must be non-negative")
	}
	if v.LazyUnbondingBlocks < 0 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("lazyUnbondingBlocks must be non-negative")
	}
	if new(uint256.Int).SetBytes(v.XMaxTotalSupply).IsZero() {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("maxTotalSupply must be positive")
	}
	if xerr := validatePermilRate("inflationWeightPermil", v.InflationWeightPermil); xerr != nil {
		return xerr
	}
	if v.InflationCycleBlocks <= 0 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("inflationCycleBlocks must be positive")
	}
	if xerr := validatePermilRate("bondingBlocksWeightPermil", v.BondingBlocksWeightPermil); xerr != nil {
		return xerr
	}
	if v.RipeningBlocks < 0 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("ripeningBlocks must be non-negative")
	}
	if len(v.XRewardPoolAddress) != types.AddrSize {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("rewardPoolAddress must be %d bytes", types.AddrSize)
	}
	if len(v.XTxFeePoolAddress) != types.AddrSize {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("txFeePoolAddress must be %d bytes", types.AddrSize)
	}
	if xerr := validatePercentRate("validatorRewardRate", v.ValidatorRewardRate); xerr != nil {
		return xerr
	}
	if xerr := validatePercentRate("txFeeRewardRate", v.TxFeeRewardRate); xerr != nil {
		return xerr
	}
	if xerr := validatePercentRate("slashRate", v.SlashRate); xerr != nil {
		return xerr
	}
	if new(uint256.Int).SetBytes(v.XGasPrice).IsZero() {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("gasPrice must be positive")
	}
	if v.MinTrxGas <= 0 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("minTrxGas must be positive")
	}
	if v.BlockSizeLimit <= 0 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("blockSizeLimit must be positive")
	}
	if v.BlockGasLimit <= 0 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("blockGasLimit must be positive")
	}
	if v.MinVotingPeriodBlocks <= 0 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("minVotingPeriodBlocks must be positive")
	}
	if v.MaxVotingPeriodBlocks < v.MinVotingPeriodBlocks {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("maxVotingPeriodBlocks must be greater than or equal to minVotingPeriodBlocks")
	}
	if v.LazyApplyingBlocks < 0 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("lazyApplyingBlocks must be non-negative")
	}
	if v.MaxVotingStartDelayBlocks < 0 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("maxVotingStartDelayBlocks must be non-negative")
	}
	if v.MinUpgradeDelayBlocks < 0 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("minUpgradeDelayBlocks must be non-negative")
	}
	if v.MinTrxGas > v.BlockGasLimit {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("minTrxGas must be less than or equal to blockGasLimit")
	}
	if v.BlockSizeLimit < tmtypes.DefaultEvidenceParams().MaxBytes {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("blockSizeLimit must be greater than or equal to %d", tmtypes.DefaultEvidenceParams().MaxBytes)
	}
	if v.BlockSizeLimit > tmtypes.MaxBlockSizeBytes {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("blockSizeLimit must be less than or equal to %d", tmtypes.MaxBlockSizeBytes)
	}
	if _, overflow := new(uint256.Int).MulOverflow(
		new(uint256.Int).SetBytes(v.XGasPrice),
		uint256.NewInt(uint64(v.BlockGasLimit)),
	); overflow {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("gasPrice * blockGasLimit must not overflow")
	}
	if v.MinSignedBlocks >= v.InflationCycleBlocks {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("minSignedBlocks must be less than inflationCycleBlocks")
	}
	return nil
}

func validatePercentRate(name string, rate int32) xerrors.XError {
	if rate < 0 || rate > 100 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("%s must be in [0, 100]", name)
	}
	return nil
}

func validatePermilRate(name string, rate int32) xerrors.XError {
	if rate < 0 || rate > 1000 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("%s must be in [0, 1000]", name)
	}
	return nil
}

func (govParams *GovParams) MarshalJSON() ([]byte, error) {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	jz, err := jsonx.Marshal(&govParams._v)
	if err != nil {
		return nil, err
	}

	tmp := make(map[string]interface{})
	if err := jsonx.Unmarshal(jz, &tmp); err != nil {
		return nil, err
	}
	for k, v := range tmp {
		if k == "maxTotalSupply" || k == "gasPrice" {
			// v is base64 string
			_v, err := base64.StdEncoding.DecodeString(v.(string))
			if err != nil {
				return nil, err
			}
			tmp[k] = new(uint256.Int).SetBytes(_v).String() // decimal string
		} else if k == "txFeePoolAddress" || k == "rewardPoolAddress" {
			// v is base64 string
			_v, err := base64.StdEncoding.DecodeString(v.(string))
			if err != nil {
				return nil, err
			}
			tmp[k] = types.Address(_v).String()
		}
	}

	return jsonx.Marshal(tmp)
}

func (govParams *GovParams) UnmarshalJSON(d []byte) error {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	tmp := make(map[string]interface{})
	if err := jsonx.Unmarshal(d, &tmp); err != nil {
		return err
	}

	// deadAddress is deprecated, but remains supported for testnet backward compatibility.
	_, hasLegacyDeadAddress := tmp["deadAddress"]
	if hasLegacyDeadAddress {
		delete(tmp, "txFeePoolAddress")
	}

	for k, v := range tmp {
		switch k {
		case "maxTotalSupply", "gasPrice", "deadAddress", "txFeePoolAddress", "rewardPoolAddress":
			strValue, ok := v.(string)
			if !ok {
				return fmt.Errorf("invalid %s: expected string", k)
			}

			if k == "maxTotalSupply" || k == "gasPrice" {
				_v, err := uint256.FromDecimal(strValue)
				if err != nil {
					return fmt.Errorf("invalid %s: %w", k, err)
				}
				tmp[k] = base64.StdEncoding.EncodeToString(_v.Bytes())
				continue
			}

			_v, err := hex.DecodeString(strValue)
			if err != nil {
				return fmt.Errorf("invalid %s: %w", k, err)
			}
			tmp[k] = base64.StdEncoding.EncodeToString(_v)
		}
	}
	if hasLegacyDeadAddress {
		tmp["txFeePoolAddress"] = tmp["deadAddress"]
		delete(tmp, "deadAddress")
	}
	jz, err := jsonx.Marshal(tmp)
	if err != nil {
		return err
	}

	return jsonx.Unmarshal(jz, &govParams._v)
}

func (govParams *GovParams) Version() int32 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.Version
}

func (govParams *GovParams) EmptyBlockIntervalSecs() int32 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.EmptyBlockIntervalSecs
}

func (govParams *GovParams) MaxValidatorCnt() int32 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.MaxValidatorCnt
}
func (govParams *GovParams) MinValidatorPower() int64 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.MinValidatorPower
}
func (govParams *GovParams) MinDelegatorPower() int64 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.MinDelegatorPower
}
func (govParams *GovParams) MaxValidatorsOfDelegator() int32 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.MaxValidatorsOfDelegator
}
func (govParams *GovParams) MaxDelegatorsOfValidator() int32 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.MaxDelegatorsOfValidator
}
func (govParams *GovParams) MinSelfPowerRate() int32 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.MinSelfPowerRate
}
func (govParams *GovParams) MaxUpdatablePowerRate() int32 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.MaxUpdatablePowerRate
}
func (govParams *GovParams) MaxIndividualPowerRate() int32 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.MaxIndividualPowerRate
}
func (govParams *GovParams) MinBondingBlocks() int64 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.MinBondingBlocks
}
func (govParams *GovParams) MinSignedBlocks() int64 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.MinSignedBlocks
}
func (govParams *GovParams) LazyUnbondingBlocks() int64 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.LazyUnbondingBlocks
}
func (govParams *GovParams) MaxTotalSupply() *uint256.Int {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return new(uint256.Int).SetBytes(govParams._v.XMaxTotalSupply)
}

func (govParams *GovParams) ValidateCurrentSupply(currentTotalSupply *uint256.Int) xerrors.XError {
	maxTotalSupply := govParams.MaxTotalSupply()
	if maxTotalSupply.Cmp(currentTotalSupply) < 0 {
		return xerrors.NewOrdinary("invalid governance params").Wrapf(
			"maxTotalSupply(%s) must be greater than or equal to currentTotalSupply(%s)",
			maxTotalSupply.Dec(),
			currentTotalSupply.Dec(),
		)
	}
	return nil
}

func (govParams *GovParams) InflationWeightPermil() int32 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.InflationWeightPermil
}

func (govParams *GovParams) InflationCycleBlocks() int64 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.InflationCycleBlocks
}
func (govParams *GovParams) BondingBlocksWeightPermil() int32 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.BondingBlocksWeightPermil
}
func (govParams *GovParams) RipeningBlocks() int64 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.RipeningBlocks
}
func (govParams *GovParams) RewardPoolAddress() types.Address {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return types.Address(govParams._v.XRewardPoolAddress).Copy()
}
func (govParams *GovParams) TxFeePoolAddress() types.Address {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return types.Address(govParams._v.XTxFeePoolAddress).Copy()
}
func (govParams *GovParams) ValidatorRewardRate() int32 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.ValidatorRewardRate
}
func (govParams *GovParams) TxFeeRewardRate() int32 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.TxFeeRewardRate
}
func (govParams *GovParams) SlashRate() int32 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.SlashRate
}

func (govParams *GovParams) GasPrice() *uint256.Int {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return new(uint256.Int).SetBytes(govParams._v.XGasPrice)
}
func (govParams *GovParams) MinTrxFee() *uint256.Int {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	gasPrice := new(uint256.Int).SetBytes(govParams._v.XGasPrice)
	return new(uint256.Int).Mul(uint256.NewInt(uint64(govParams._v.MinTrxGas)), gasPrice)
}
func (govParams *GovParams) MinTrxGas() int64 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.MinTrxGas
}
func (govParams *GovParams) BlockSizeLimit() int64 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.BlockSizeLimit
}
func (govParams *GovParams) BlockGasLimit() int64 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.BlockGasLimit
}
func (govParams *GovParams) MaxVotingPeriodBlocks() int64 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.MaxVotingPeriodBlocks
}
func (govParams *GovParams) MinVotingPeriodBlocks() int64 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.MinVotingPeriodBlocks
}
func (govParams *GovParams) LazyApplyingBlocks() int64 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.LazyApplyingBlocks
}
func (govParams *GovParams) MaxVotingStartDelayBlocks() int64 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.MaxVotingStartDelayBlocks
}

func (govParams *GovParams) MinUpgradeDelayBlocks() int64 {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return govParams._v.MinUpgradeDelayBlocks
}

func (govParams *GovParams) GetValues() *GovParamsProto {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	return &govParams._v
}

func (govParams *GovParams) Equal(o *GovParams) bool {
	return proto.Equal(&govParams._v, &o._v)
}

func (govParams *GovParams) String() string {
	govParams.mtx.RLock()
	defer govParams.mtx.RUnlock()

	if bz, err := jsonx.MarshalIndent(govParams, "", "  "); err != nil {
		return err.Error()
	} else {
		return string(bz)
	}
}

// utility methods
func MaxTotalPower() int64 {
	return tmtypes.MaxTotalVotingPower
}

func MergeGovParams(fromPrams, toParams *GovParams) {
	refT := reflect.TypeOf(GovParamsProto{})
	refVOld := reflect.ValueOf(fromPrams.GetValues()).Elem()
	refVNew := reflect.ValueOf(toParams.GetValues()).Elem()

	for i := 0; i < refT.NumField(); i++ {
		field0 := refT.Field(i)
		fieldName := field0.Name
		fieldType := field0.Type

		newVal := refVNew.FieldByName(fieldName)
		if !newVal.IsValid() || !newVal.CanSet() {
			//fmt.Printf("skip %v\n", fieldName)
			continue
		}

		zeroInf := reflect.Zero(fieldType).Interface()

		newInf := newVal.Interface()
		if reflect.DeepEqual(newInf, zeroInf) {
			oldVal := refVOld.FieldByName(fieldName)
			newVal.Set(oldVal)
			//fmt.Printf("%-10s | %-20s | %#v -> %#v\n", fieldName, fieldType, newInf, newVal.Interface())
		}
	}
}

var govParamsJSONKeys = func() map[string]struct{} {
	keys := make(map[string]struct{})
	refT := reflect.TypeOf(GovParamsProto{})
	for i := 0; i < refT.NumField(); i++ {
		field := refT.Field(i)
		if !field.IsExported() {
			continue
		}
		if name, ok := jsonx.JSONName(field.Name, field.Tag.Get("json")); ok {
			keys[name] = struct{}{}
		}
	}
	return keys
}()

func ValidateGovParamsJSON(d []byte) xerrors.XError {
	dec := json.NewDecoder(bytes.NewReader(d))
	tok, err := dec.Token()
	if err != nil {
		return xerrors.From(err)
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return xerrors.NewOrdinary("invalid governance params").Wrapf("must be a JSON object")
	}

	seen := make(map[string]struct{})
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return xerrors.From(err)
		}
		key, _ := tok.(string)
		if _, ok := govParamsJSONKeys[key]; !ok {
			return xerrors.NewOrdinary("invalid governance params").Wrapf("unknown key: %q", key)
		}
		if _, ok := seen[key]; ok {
			return xerrors.NewOrdinary("invalid governance params").Wrapf("duplicate key: %q", key)
		}
		seen[key] = struct{}{}

		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return xerrors.From(err)
		}
	}
	return nil
}

var _ common.ILedgerItem = (*GovParams)(nil)
var _ IGovParams = (*GovParams)(nil)

// functions for test
type setFunc func(*GovParamsProto)

// DEPRECATED: Use for test only
func (govParams *GovParams) SetValue(cb setFunc) {
	cb(&govParams._v)
}
