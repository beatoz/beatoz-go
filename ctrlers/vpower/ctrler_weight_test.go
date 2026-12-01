package vpower

import (
	"fmt"
	"math/rand"
	"os"
	"testing"

	"github.com/beatoz/beatoz-go/ctrlers/mocks"
	"github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/libs/fxnum"
	btztypes "github.com/beatoz/beatoz-go/types"
	"github.com/beatoz/beatoz-go/types/bytes"
	"github.com/stretchr/testify/require"
)

func Test_VPowerCtrler_ComputeWeight(t *testing.T) {
	require.NoError(t, os.RemoveAll(config.RootDir))

	ctrler, lastValUps0, valWallets0, xerr := initLedger(config)
	require.NoError(t, xerr)
	require.Equal(t, len(lastValUps0), len(valWallets0))

	_ = mocks.InitBlockCtxWith(config.ChainIdHex(), 1, govMock, acctMock, nil, nil, ctrler, nil)
	require.NoError(t, mocks.DoBeginBlock(ctrler))
	require.NoError(t, mocks.DoEndBlockAndCommit(ctrler))

	//var fromWals0, toWals0 []*web3.Wallet
	var powChunks0 []*PowerChunkProto
	for _, val := range lastValUps0 {
		//fromWals0 = append(fromWals0, valWallets0[i])
		//toWals0 = append(toWals0, valWallets0[i])
		powChunks0 = append(powChunks0, &PowerChunkProto{
			Power:  val.Power,
			Height: 1,
		})
	}
	for h := mocks.CurrBlockHeight(); h <= govMock.RipeningBlocks()*2; h += govMock.InflationCycleBlocks() {
		for i := mocks.CurrBlockHeight(); i < h; i++ {
			require.NoError(t, mocks.DoCommit(ctrler))
		}

		// processing random staking(delegating) txs
		cnt := rand.Intn(100)
		if cnt > 0 {
			froms, tos, powers, txhashes := testRandDelegate(t, cnt, ctrler, valWallets0, mocks.CurrBlockHeight())
			require.Equal(t, len(froms), len(tos), "len(froms)", len(froms), "len(tos)", len(tos))
			require.Equal(t, len(froms), len(powers), "len(froms)", len(froms), "len(powers)", len(powers))
			require.Equal(t, len(froms), len(txhashes), "len(froms)", len(froms), "len(txhashes)", len(txhashes))
			for i, pow := range powers {
				powChunks0 = append(powChunks0, &PowerChunkProto{
					Power:  pow,
					Height: mocks.CurrBlockHeight(),
					TxHash: txhashes[i],
				})
				//fmt.Println("new tx", "from", froms[i].Address(), "to", tos[i].Address(), "txhash", bytes.HexBytes(txhashes[i]))
			}
			//fromWals0 = append(fromWals0, froms...)
			//toWals0 = append(toWals0, tos...)
		}

		require.NoError(t, mocks.DoEndBlockAndCommit(ctrler))

		// compute weight
		// fxnumWeightOfPowerChunks
		w_waex64pc := fxnumWeightOfPowerChunks(powChunks0, mocks.CurrBlockHeight(), govMock.RipeningBlocks(), govMock.BondingBlocksWeightPermil(), totalSupply)
		//fmt.Println("--- decimalWeightOfPowerChunks return", w_waex64pc)
		w_waex64pc = w_waex64pc.Truncate(fxnum.GetWantPrecision())

		// ComputeWeight
		weightComputed, xerr := ctrler.ComputeWeight(
			mocks.CurrBlockHeight(),
			govMock.InflationCycleBlocks(),
			govMock.RipeningBlocks(),
			govMock.BondingBlocksWeightPermil(),
			totalSupply)
		require.NoError(t, xerr)

		expectedSumWeights, expectedValsSumWeights := fxnum.ZERO, fxnum.ZERO
		for _, benef := range weightComputed.Beneficiaries() {
			expectedSumWeights = expectedSumWeights.Add(benef.Weight())
			if benef.IsValidator() {
				expectedValsSumWeights = expectedValsSumWeights.Add(benef.Weight())
			}
		}
		require.Equal(t, expectedSumWeights, weightComputed.SumWeight(), expectedSumWeights.String(), weightComputed.SumWeight().String())
		require.Equal(t, expectedValsSumWeights, weightComputed.ValWeight(), expectedValsSumWeights.String(), weightComputed.ValWeight().String())

		//fmt.Println("--- ComputeWeight return", weightComputed.SumWeight())
		w_computed := weightComputed.SumWeight().Truncate(fxnum.GetWantPrecision())

		sumIndW := fxnum.New(0, 0)
		for _, b := range weightComputed.Beneficiaries() {
			sumIndW = sumIndW.Add(b.Weight())
		}
		sumIndW = sumIndW.Truncate(fxnum.GetWantPrecision())

		require.True(t, w_waex64pc.LessThanOrEqual(fxnum.ONE), "fxnumWeightOfPowerChunks", w_waex64pc, "height", mocks.CurrBlockHeight())
		require.True(t, w_computed.LessThanOrEqual(fxnum.ONE), "ComputeWeight", w_computed, "height", mocks.CurrBlockHeight())
		require.Equal(t, w_computed.String(), sumIndW.String())
		require.Equal(t, w_waex64pc.String(), w_computed.String(), fmt.Sprintf("fxnumWeightOfPowerChunks:%v, ComputeWeight:%v, height:%v", w_waex64pc, w_computed, mocks.CurrBlockHeight()))

		//fmt.Printf("Block[%v] the %v delegate txs are executed and the weight is %v <> %v\n", mocks.CurrBlockHeight(), cnt, w_waex64pc, w_computed)
	}
	require.NoError(t, ctrler.Close())
	require.NoError(t, os.RemoveAll(config.DBDir()))
}

// Test_VPowerCtrler_ComputeWeight_ValidatorMark is designed to test the following scenario.
// When a single account was both a validator and a delegator,
// ComputeWeight had a bug where it merged the two power records into a single beneficiary when calculating weight.
// As a result, the weight as a validator and the weight as a delegator were not distinguished,
// and only one of the reward ratios was applied.
// This has been fixed so that the two roles are handled separately:
//
//	one can receive rewards as a validator, and the other can receive rewards as a delegator.
func Test_VPowerCtrler_ComputeWeight_ValidatorMark(t *testing.T) {
	require.NoError(t, os.RemoveAll(config.RootDir))

	ctrler, lastValUps0, valWallets0, xerr := initLedger(config)
	require.NoError(t, xerr)
	require.Equal(t, len(lastValUps0), len(valWallets0))

	_, h, xerr := ctrler.Commit()
	require.NoError(t, xerr)

	//printValidators(ctrler.lastValidators)

	from := ctrler.lastValidators[0].addr
	toVal := ctrler.lastValidators[1]

	vpow := NewVPower(from, toVal.addr)
	xerr = ctrler.bondPowerChunk(toVal, vpow, 1234, h+1, bytes.ZeroBytes(32), true)
	require.NoError(t, xerr)

	//fmt.Printf("Delegate: from(%v), to(%v)\n", from, toVal.addr)

	for i := 0; i < 100; i++ {
		_, h, xerr = ctrler.Commit()
		require.NoError(t, xerr)
	}

	//printValidators(ctrler.lastValidators)

	weightComputed, xerr := ctrler.ComputeWeight(
		h+1,
		govMock.InflationCycleBlocks(),
		govMock.RipeningBlocks(),
		govMock.BondingBlocksWeightPermil(),
		totalSupply)
	require.NoError(t, xerr)

	// lastValidators(21) + delegator(1)
	require.Equal(t, len(ctrler.lastValidators)+1, len(weightComputed.Beneficiaries()))

	chkV, chkD := false, false
	for _, b := range weightComputed.Beneficiaries() {
		if bytes.Equal(b.Address(), from) {
			// The `from` account should exist as a validator and a delegator.
			if b.IsValidator() {
				chkV = true
			} else {
				chkD = true
			}
		} else {
			require.True(t, b.IsValidator())
		}
	}
	require.True(t, chkV)
	require.True(t, chkD)

	//printWeightResult(weightComputed)
}

// Test_VPowerCtrler_ComputeWeight_SignRate tests that the sign rate is not negative
// when the missed block count of a validator exceeds the inflation cycle.
// (e.g. the inflation cycle is shortened by governance after the missed block count is accumulated.)
// The sign rate of the validator and its delegators should be zero.
func Test_VPowerCtrler_ComputeWeight_SignRate(t *testing.T) {
	require.NoError(t, os.RemoveAll(config.RootDir))

	ctrler, _, _, xerr := initLedger(config)
	require.NoError(t, xerr)

	_, h, xerr := ctrler.Commit()
	require.NoError(t, xerr)

	missedVal := ctrler.lastValidators[0]
	delegator := btztypes.RandAddress()

	vpow := NewVPower(delegator, missedVal.addr)
	xerr = ctrler.bondPowerChunk(missedVal, vpow, 1234, h+1, bytes.ZeroBytes(32), true)
	require.NoError(t, xerr)

	// sign rate = 1 - (inflationCycle * 2) / inflationCycle = -1
	xerr = ctrler.setMissedBlockCount(missedVal.addr, BlockCount(govMock.InflationCycleBlocks()*2), true)
	require.NoError(t, xerr)

	_, h, xerr = ctrler.Commit()
	require.NoError(t, xerr)

	weightComputed, xerr := ctrler.ComputeWeight(
		h+1,
		govMock.InflationCycleBlocks(),
		govMock.RipeningBlocks(),
		govMock.BondingBlocksWeightPermil(),
		totalSupply)
	require.NoError(t, xerr)

	// lastValidators + delegator(1)
	require.Equal(t, len(ctrler.lastValidators)+1, len(weightComputed.Beneficiaries()))

	for _, b := range weightComputed.Beneficiaries() {
		if bytes.Equal(b.Address(), missedVal.addr) || bytes.Equal(b.Address(), delegator) {
			require.True(t, fxnum.ZERO.Equal(b.SignRate()), b.SignRate())
		} else {
			require.True(t, fxnum.ONE.Equal(b.SignRate()), b.SignRate())
		}
	}

	require.NoError(t, ctrler.Close())
	require.NoError(t, os.RemoveAll(config.DBDir()))
}

func printValidators(vals []*Delegatee) {
	fmt.Println("--- validators ---")
	for i, v := range vals {
		fmt.Printf("Validator[%d]: 0x%v, sum.power: %v, self.power: %v\n", i, v.addr, v.SumPower, v.SelfPower)
		for j, d := range v.Delegators {
			ch := "D"
			if bytes.Equal(d, v.addr) {
				ch = "V"
			}
			fmt.Printf("  %v[%d]: 0x%x\n", ch, j, d)
		}
	}
}

func printWeightResult(weightRet types.IWeightResult) {
	fmt.Println("--- weight result ---")
	fmt.Printf("sum.weight: %v, val.weight: %v\n", weightRet.SumWeight(), weightRet.ValWeight())
	sumWeight := fxnum.ZERO
	benefs := weightRet.Beneficiaries()
	for i, b := range benefs {
		sumWeight = sumWeight.Add(b.Weight())
		ch := "D"
		if b.IsValidator() {
			ch = "V"
		}
		fmt.Printf("  %s[%02d]: 0x%v, w: %v, signingRate: %v\n", ch, i, b.Address(), b.Weight(), b.SignRate())
	}
	fmt.Println("sumWeight", sumWeight)
}
