package node

import (
	"bytes"
	"fmt"
	"math/big"
	"strings"
	"testing"

	"github.com/beatoz/beatoz-go/cmd/config"
	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/genesis"
	"github.com/beatoz/beatoz-go/libs/jsonx"
	"github.com/beatoz/beatoz-go/types/xerrors"
	"github.com/beatoz/beatoz-sdk-go/web3"
	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/stretchr/testify/require"
	abcitypes "github.com/tendermint/tendermint/abci/types"
	"github.com/tendermint/tendermint/libs/log"
	tmproto "github.com/tendermint/tendermint/proto/tendermint/types"
)

func TestEthereumQueryBeforeFirstCommit(t *testing.T) {
	cfg := config.DefaultConfig(chainId.Hex())
	cfg.SetRoot(t.TempDir())
	app := NewBeatozApp(cfg, log.NewNopLogger())
	t.Cleanup(func() { require.NoError(t, app.Stop()) })
	app.Info(abcitypes.RequestInfo{})
	state, err := jsonx.Marshal(&genesis.GenesisAppState{GovParams: ctrlertypes.DefaultGovParams()})
	require.NoError(t, err)
	app.InitChain(abcitypes.RequestInitChain{
		ChainId:         cfg.ChainIdHex(),
		ConsensusParams: &abcitypes.ConsensusParams{Block: &abcitypes.BlockParams{MaxBytes: 22020096, MaxGas: 36_000_000}},
		AppStateBytes:   state,
		InitialHeight:   1,
	})

	storage := ctrlertypes.EthStorageRequest{Address: common.HexToAddress("0x1234"), Slot: common.HexToHash("0x1")}
	resp := app.Query(abcitypes.RequestQuery{Path: "eth_getStorageAt", Data: storage.Encode()})
	require.Equal(t, abcitypes.CodeTypeOK, resp.Code, resp.Log)
	require.Zero(t, resp.Height)
	require.Equal(t, common.Hash{}.Bytes(), resp.Value)

	call := ctrlertypes.EthCallRequest{To: storage.Address}
	for _, path := range []string{"eth_call", "eth_estimateGas"} {
		resp := app.Query(abcitypes.RequestQuery{Path: path, Data: call.Encode()})
		require.Equal(t, xerrors.ErrCodeQuery, resp.Code)
		require.Equal(t, "query failed\n\tinvalid query height: 0", resp.Log)
	}
}

func TestEthereumQueryErrorLog(t *testing.T) {
	app, _, cleanup := newTestBeatozApp(t, []*web3.Wallet{makeTestWallet(1)})
	defer cleanup()
	var output bytes.Buffer
	app.logger = log.NewTMLogger(&output)

	plain := common.HexToAddress("0x1234")
	for _, tc := range []struct {
		call    ctrlertypes.EthCallRequest
		message string
	}{
		{ctrlertypes.EthCallRequest{To: plain, Data: []byte{1}}, "invalid account type"},
		{ctrlertypes.EthCallRequest{To: plain, Gas: 1}, "gas required exceeds allowance (1)"},
		{ctrlertypes.EthCallRequest{To: plain, Value: [32]byte{31: 1}}, "insufficient funds for gas * price + value: address 0x0000000000000000000000000000000000000000 have 0 want 1"},
	} {
		resp := app.Query(abcitypes.RequestQuery{Path: "eth_estimateGas", Data: tc.call.Encode(), Height: 1})
		require.Equal(t, abcitypes.CodeTypeOK, resp.Code, resp.Log)
		var result ctrlertypes.VMCallResult
		require.NoError(t, jsonx.Unmarshal(resp.Value, &result))
		require.Equal(t, tc.message, result.Err)
		require.Empty(t, output.String())
	}

	// Only governance has state at this height. Neither controller has the next height.
	_, height, xerr := app.govCtrler.Commit()
	require.NoError(t, xerr)
	call := ctrlertypes.EthCallRequest{To: plain, Data: bytes.Repeat([]byte{0xab}, 64<<10)}
	payload := call.Encode()
	resp := app.Query(abcitypes.RequestQuery{Path: "eth_estimateGas", Data: payload, Height: height})
	require.Equal(t, xerrors.ErrCodeQuery, resp.Code)
	require.Contains(t, output.String(), "BeatozApp - Query returns error")
	require.Contains(t, output.String(), "Data:"+fmt.Sprint(payload[:256]))
	require.Equal(t, 1, strings.Count(output.String(), "\n"))
	require.Less(t, output.Len(), 4<<10)
	for _, tc := range []struct {
		name, codespace string
		height          int64
	}{
		{"vm", "", height},
		{"gov_params", "gov_params", height + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := func(size int) abcitypes.ResponseQuery {
				data := bytes.Repeat([]byte{0xab}, size)
				data[0] = 1
				original := bytes.Clone(data)
				output.Reset()
				resp := app.Query(abcitypes.RequestQuery{Path: "eth_call", Data: data, Height: tc.height})
				require.NotEqual(t, abcitypes.CodeTypeOK, resp.Code)
				require.Equal(t, tc.codespace, resp.Codespace)
				require.Equal(t, original, data)
				if size == 64<<10 {
					t.Logf("%d-byte request logged %d bytes", size, output.Len())
				}
				require.Less(t, output.Len(), 4<<10)
				require.Contains(t, output.String(), "Data:"+fmt.Sprint(original[:min(size, 256)]))
				return resp
			}
			small := query(128)
			for _, size := range []int{256, 64 << 10} {
				resp := query(size)
				require.Equal(t, small.Code, resp.Code)
				require.Equal(t, small.Log, resp.Log)
			}
		})
	}
}

func TestEthereumEstimateAdmission(t *testing.T) {
	wallet := makeTestWallet(1)
	app, client, cleanup := newTestBeatozApp(t, []*web3.Wallet{wallet})
	defer cleanup()
	from := common.BytesToAddress(wallet.Address())
	plain := common.HexToAddress("0x1234")
	zero := common.Address{}
	one := big.NewInt(1)
	deploy := common.FromHex("6001600c60003960016000f300")

	estimate := func(t *testing.T, height int64, call ctrlertypes.EthCallRequest) (int64, string) {
		t.Helper()
		req := abcitypes.RequestQuery{Path: "eth_estimateGas", Height: height, Data: call.Encode()}
		resp, err := client.QuerySync(req)
		require.NoError(t, err)
		require.Equal(t, app.Query(req), *resp)
		if resp.Code != abcitypes.CodeTypeOK {
			return 0, resp.Log
		}
		var estimate ctrlertypes.VMCallResult
		require.NoError(t, jsonx.Unmarshal(resp.Value, &estimate))
		return estimate.UsedGas, estimate.Err
	}

	check := func(t *testing.T, to *common.Address, value *big.Int, data []byte, gas uint64, wantError, admissionError string) int64 {
		t.Helper()
		call := ctrlertypes.EthCallRequest{From: from, Gas: gas, Data: data}
		if to != nil {
			call.To = *to
		}
		value.FillBytes(call.Value[:])
		used, message := estimate(t, app.lastBlockCtx.Height(), call)
		require.Equal(t, wantError, message)
		txGas := used
		if message != "" {
			txGas = int64(gas)
			if txGas == 0 {
				txGas = app.govCtrler.MinTrxGas()
			}
		}
		sender := app.acctCtrler.FindAccount(from.Bytes(), true)
		tx, _ := makeEthereumAppTx(t, app, sender.GetNonce(), data, func(tx *ethtypes.LegacyTx) {
			tx.To, tx.Value, tx.Gas = to, value, uint64(txGas)
		})
		bz, xerr := tx.Encode()
		require.NoError(t, xerr)
		checked := app.CheckTx(abcitypes.RequestCheckTx{Tx: bz})
		delivered := deliverEthereumTestTransactions(t, app, client, bz)[0]
		if admissionError == "" {
			require.Equal(t, abcitypes.CodeTypeOK, checked.Code, checked.Log)
			require.Equal(t, abcitypes.CodeTypeOK, delivered.Code, delivered.Log)
			require.Equal(t, used, delivered.GasWanted)
			require.Positive(t, delivered.GasUsed)
			require.LessOrEqual(t, delivered.GasUsed, used)
		} else {
			require.NotEqual(t, abcitypes.CodeTypeOK, checked.Code)
			require.Contains(t, checked.Log, admissionError)
			require.NotEqual(t, abcitypes.CodeTypeOK, delivered.Code)
			require.Contains(t, delivered.Log, admissionError)
		}
		app.Commit()
		return used
	}

	minGas := app.govCtrler.MinTrxGas()
	for _, tc := range []struct {
		name  string
		to    *common.Address
		value *big.Int
		gas   uint64
	}{
		{"plain", &plain, one, 0},
		{"no value", &plain, new(big.Int), 0},
		{"self", &from, one, 0},
		{"zero recipient", &zero, one, 0},
		{"at floor", &plain, one, uint64(minGas)},
		{"above floor", &plain, one, uint64(minGas + 1)},
	} {
		t.Run(tc.name, func(t *testing.T) { require.Equal(t, minGas, check(t, tc.to, tc.value, nil, tc.gas, "", "")) })
	}
	t.Run("plain with data", func(t *testing.T) {
		check(t, &plain, one, []byte{0}, 0, "invalid account type", "invalid account type")
	})
	t.Run("insufficient funds", func(t *testing.T) {
		have := app.acctCtrler.FindAccount(from.Bytes(), true).GetBalance().ToBig()
		want := new(big.Int).Add(have, one)
		check(t, &plain, want, nil, 0, fmt.Sprintf("insufficient funds for gas * price + value: address %s have %s want %s", from.Hex(), have, want), "insufficient fund")
	})
	t.Run("below floor", func(t *testing.T) {
		check(t, &plain, one, nil, uint64(minGas-1), fmt.Sprintf("gas required exceeds allowance (%d)", minGas-1), "too small gas")
	})
	t.Run("marker without runtime code", func(t *testing.T) {
		nonce := app.acctCtrler.FindAccount(from.Bytes(), true).GetNonce()
		factory := crypto.CreateAddress(from, uint64(nonce))
		child := crypto.CreateAddress(factory, 1)
		factoryRuntime := common.FromHex("366000600037600060006000600060003660006000f05af100")
		factoryInit := common.FromHex(fmt.Sprintf("60%02x600c60003960%02x6000f3", len(factoryRuntime), len(factoryRuntime)))
		check(t, nil, new(big.Int), append(factoryInit, factoryRuntime...), 0, "", "")
		childInit := common.FromHex("6133ff6000526002601ef3")
		check(t, &factory, new(big.Int), childInit, 0, "", "")
		account := app.acctCtrler.FindAccount(child.Bytes(), true)
		require.NotNil(t, account)
		require.Equal(t, crypto.Keccak256(common.FromHex("33ff")), []byte(account.Code))
		code, xerr := app.vmCtrler.GetCode(child.Bytes(), app.lastBlockCtx.Height())
		require.NoError(t, xerr)
		require.Empty(t, code)
		require.Greater(t, check(t, &child, one, nil, 0, "", ""), minGas)
		require.Greater(t, check(t, &child, one, []byte{1}, 0, "", ""), minGas)
	})

	t.Run("admission before deployment", func(t *testing.T) {
		nonce := app.acctCtrler.FindAccount(from.Bytes(), true).GetNonce()
		contract := crypto.CreateAddress(from, uint64(nonce+1))
		check(t, &contract, one, []byte{0}, 0, "invalid account type", "invalid account type")
		require.Equal(t, minGas, check(t, &contract, one, nil, 0, "", ""))
	})
	before := app.lastBlockCtx.Height()
	nonce := app.acctCtrler.FindAccount(from.Bytes(), true).GetNonce()
	contract := crypto.CreateAddress(from, uint64(nonce))
	creationGas := check(t, nil, one, deploy, 0, "", "")
	t.Run("creation", func(t *testing.T) {
		require.Greater(t, creationGas, minGas)
	})
	t.Run("historical recipient", func(t *testing.T) {
		call := ctrlertypes.EthCallRequest{From: from, To: contract}
		gas, message := estimate(t, before, call)
		require.Empty(t, message)
		require.Equal(t, minGas, gas)
		call.Data = []byte{0}
		_, message = estimate(t, before, call)
		require.Equal(t, "invalid account type", message)
		require.Greater(t, check(t, &contract, one, call.Data, 0, "", ""), minGas)
	})

	const floor = 40_000
	height := app.lastBlockCtx.Height() + 1
	app.BeginBlock(abcitypes.RequestBeginBlock{Header: tmproto.Header{Height: height, ChainID: app.lastBlockCtx.ChainID()}})
	app.EndBlock(abcitypes.RequestEndBlock{Height: height})
	params := ctrlertypes.DefaultGovParams()
	params.SetValue(func(p *ctrlertypes.GovParamsProto) { p.MinTrxGas = floor })
	require.NoError(t, app.govCtrler.InitLedger(&genesis.GenesisAppState{GovParams: params}))
	app.Commit()
	t.Run("contract below floor", func(t *testing.T) {
		check(t, &contract, one, nil, floor-1, "gas required exceeds allowance (39999)", "too small gas")
		require.EqualValues(t, floor, check(t, &contract, one, nil, floor, "", ""))
	})
}

func TestEthereumEstimateReadErrors(t *testing.T) {
	app, _, cleanup := newTestBeatozApp(t, []*web3.Wallet{makeTestWallet(1)})
	defer cleanup()
	call := ctrlertypes.EthCallRequest{To: common.HexToAddress("0x1234")}
	height := app.lastBlockCtx.Height() + 1
	query := func(path string, data []byte) abcitypes.ResponseQuery {
		return app.Query(abcitypes.RequestQuery{Path: path, Data: data, Height: height})
	}
	requireError := func(want, got abcitypes.ResponseQuery, codespace string) {
		t.Helper()
		require.NotEqual(t, abcitypes.CodeTypeOK, want.Code)
		require.Equal(t, want.Code, got.Code)
		require.Equal(t, want.Log, got.Log)
		require.Equal(t, codespace, got.Codespace)
	}
	requireError(query("gov_params", nil), query("eth_estimateGas", call.Encode()), "gov_params")
	_, _, xerr := app.govCtrler.Commit()
	require.NoError(t, xerr)
	requireError(query("account", call.To[:]), query("eth_estimateGas", call.Encode()), "")
	_, _, xerr = app.acctCtrler.Commit()
	require.NoError(t, xerr)
	height++
	_, _, xerr = app.acctCtrler.Commit()
	require.NoError(t, xerr)
	requireError(query("gov_params", nil), query("eth_estimateGas", call.Encode()), "gov_params")
	call.Data = []byte{0}
	resp := query("eth_estimateGas", call.Encode())
	require.Equal(t, abcitypes.CodeTypeOK, resp.Code, resp.Log)
	var result ctrlertypes.VMCallResult
	require.NoError(t, jsonx.Unmarshal(resp.Value, &result))
	require.Equal(t, "invalid account type", result.Err)
	require.Empty(t, resp.Codespace)
}

func TestEthereumEstimateAfterShutdown(t *testing.T) {
	app, _, cleanup := newTestBeatozApp(t, []*web3.Wallet{makeTestWallet(1)})
	defer cleanup()
	require.NoError(t, app.acctCtrler.Close())
	require.NoError(t, app.govCtrler.Close())
	require.NoError(t, app.vmCtrler.Close())
	for _, to := range []common.Address{common.HexToAddress("0x1234"), {}} {
		call := ctrlertypes.EthCallRequest{To: to, Data: []byte{1}}
		for _, path := range []string{"eth_call", "eth_estimateGas"} {
			resp := app.Query(abcitypes.RequestQuery{Path: path, Height: 1, Data: call.Encode()})
			require.Equal(t, xerrors.ErrCodeQuery, resp.Code)
			require.Equal(t, "gov_params", resp.Codespace)
			require.Equal(t, "query failed\n\tgovernance state unavailable at height 1", resp.Log)
		}
	}
}
