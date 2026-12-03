package node

import (
	"math/big"
	"strconv"
	"testing"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/types"
	"github.com/beatoz/beatoz-go/types/bytes"
	"github.com/beatoz/beatoz-sdk-go/web3"
	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	ethcrypto "github.com/ethereum/go-ethereum/crypto"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
	abcitypes "github.com/tendermint/tendermint/abci/types"
	tmproto "github.com/tendermint/tendermint/proto/tendermint/types"
)

func makeEthereumAppTx(t *testing.T, app *BeatozApp, nonce int64, data []byte, customize ...func(*ethtypes.LegacyTx)) (*ctrlertypes.Trx, *ethtypes.Transaction) {
	t.Helper()
	key, err := ethcrypto.HexToECDSA("0000000000000000000000000000000000000000000000000000000000000001")
	require.NoError(t, err)
	to := common.BytesToAddress(makeTestWallet(2).Address())
	id := uint256.MustFromHex(app.lastBlockCtx.ChainID()).ToBig()
	legacy := &ethtypes.LegacyTx{
		Nonce: uint64(nonce), GasPrice: app.govCtrler.GasPrice().ToBig(),
		Gas: uint64(app.govCtrler.MinTrxGas() + 1234), To: &to, Value: big.NewInt(123), Data: data,
	}
	for _, customize := range customize {
		customize(legacy)
	}
	signed, err := ethtypes.SignTx(ethtypes.NewTx(legacy), ethtypes.NewEIP155Signer(id), key)
	require.NoError(t, err)
	v, r, s := signed.RawSignatureValues()
	sig := make(bytes.HexBytes, 65)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:64])
	sig[64] = byte(new(big.Int).Sub(v, new(big.Int).Mul(id, big.NewInt(2))).Uint64())
	tx := &ctrlertypes.Trx{
		Nonce: nonce, From: ethcrypto.PubkeyToAddress(key.PublicKey).Bytes(),
		Gas: int64(signed.Gas()), GasPrice: uint256.MustFromBig(signed.GasPrice()),
		Amount: uint256.MustFromBig(signed.Value()), Type: ctrlertypes.TRX_TRANSFER, Sig: sig,
	}
	if signed.To() != nil {
		tx.To = signed.To().Bytes()
	}
	if len(signed.Data()) > 0 {
		tx.Type = ctrlertypes.TRX_CONTRACT
		tx.Payload = &ctrlertypes.TrxPayloadContract{Data: signed.Data()}
	}
	return tx, signed
}

func deliverEthereumTestBlock(t *testing.T, app *BeatozApp, client *beatozLocalClient, tx *ctrlertypes.Trx) *abcitypes.ResponseDeliverTx {
	t.Helper()
	bz, err := tx.Encode()
	require.NoError(t, err)
	return deliverEthereumTestTransactions(t, app, client, bz)[0]
}

func deliverEthereumTestTransactions(t *testing.T, app *BeatozApp, client *beatozLocalClient, txs ...[]byte) []*abcitypes.ResponseDeliverTx {
	t.Helper()
	var responses []*abcitypes.ResponseDeliverTx
	client.SetResponseCallback(func(_ *abcitypes.Request, resp *abcitypes.Response) {
		if r := resp.GetDeliverTx(); r != nil {
			responses = append(responses, r)
		}
	})
	height := app.lastBlockCtx.Height() + 1
	app.BeginBlock(abcitypes.RequestBeginBlock{Header: tmproto.Header{
		Height: height, ChainID: app.lastBlockCtx.ChainID(),
	}})
	for _, bz := range txs {
		app.DeliverTx(abcitypes.RequestDeliverTx{Tx: bz})
	}
	app.EndBlock(abcitypes.RequestEndBlock{Height: height})
	require.Len(t, responses, len(txs))
	return responses
}

func requireEthereumHashEvent(t *testing.T, response *abcitypes.ResponseDeliverTx, hash common.Hash) {
	t.Helper()
	count := 0
	for _, event := range response.Events {
		for _, attr := range event.Attributes {
			if string(attr.Key) == "ethhash" {
				count++
				require.Equal(t, "tx", event.Type)
				require.True(t, attr.Index)
				require.Equal(t, bytes.HexBytes(hash.Bytes()).String(), string(attr.Value))
			}
		}
	}
	require.Equal(t, 1, count)
	require.NotEmpty(t, response.Data)
}

func requireFailedEthereumHashEvent(t *testing.T, response *abcitypes.ResponseDeliverTx, hash common.Hash) {
	t.Helper()
	require.Equal(t, []abcitypes.Event{{Type: "tx", Attributes: []abcitypes.EventAttribute{{
		Key: []byte("ethhash"), Value: []byte(bytes.HexBytes(hash.Bytes()).String()), Index: true,
	}}}}, response.Events)
	require.Nil(t, response.Data)
}

func TestEthereumTransferMatchesV1(t *testing.T) {
	wallets := []*web3.Wallet{makeTestWallet(1), makeTestWallet(2)}
	ethApp, ethClient, ethCleanup := newTestBeatozApp(t, wallets)
	defer ethCleanup()
	v1App, v1Client, v1Cleanup := newTestBeatozApp(t, wallets)
	defer v1Cleanup()
	tx, signed := makeEthereumAppTx(t, ethApp, 0, nil)
	v1Tx := *tx
	key := make([]byte, 32)
	key[31] = 1
	_, err := ctrlertypes.NewSignerV1(uint256.MustFromHex(v1App.lastBlockCtx.ChainID())).SignSender(&v1Tx, key)
	require.NoError(t, err)
	for i, app := range []*BeatozApp{ethApp, v1App} {
		bz, err := []*ctrlertypes.Trx{tx, &v1Tx}[i].Encode()
		require.NoError(t, err)
		resp := app.CheckTx(abcitypes.RequestCheckTx{Tx: bz})
		require.Equal(t, abcitypes.CodeTypeOK, resp.Code, resp.Log)
		require.Equal(t, tx.Gas, resp.GasUsed)
	}
	ethResp := deliverEthereumTestBlock(t, ethApp, ethClient, tx)
	v1Resp := deliverEthereumTestBlock(t, v1App, v1Client, &v1Tx)
	require.Equal(t, abcitypes.CodeTypeOK, ethResp.Code, ethResp.Log)
	require.Equal(t, abcitypes.CodeTypeOK, v1Resp.Code, v1Resp.Log)
	require.Equal(t, tx.Gas, ethResp.GasUsed)
	require.Equal(t, v1Resp.GasWanted, ethResp.GasWanted)
	require.Equal(t, v1Resp.GasUsed, ethResp.GasUsed)
	requireEthereumHashEvent(t, ethResp, signed.Hash())
	for _, event := range v1Resp.Events {
		for _, attr := range event.Attributes {
			require.NotEqual(t, "ethhash", string(attr.Key))
		}
	}
	fee := types.GasToFee(tx.Gas, tx.GasPrice)
	require.Equal(t, fee.Dec(), ethApp.currBlockCtx.SumFee().Dec())
	require.Equal(t, v1App.currBlockCtx.SumFee().Dec(), ethApp.currBlockCtx.SumFee().Dec())
	states := testAccountStates(t, ethApp, wallets)
	require.Equal(t, testAccountStates(t, v1App, wallets), states)
	require.EqualValues(t, 1, states[0].nonce)
	require.EqualValues(t, 0, states[1].nonce)
	expectedSender := new(uint256.Int).Sub(types.ToGrans(1_000), tx.Amount)
	expectedSender.Sub(expectedSender, fee)
	require.Equal(t, expectedSender.Dec(), states[0].balance)
	require.Equal(t, new(uint256.Int).Add(types.ToGrans(1_000), tx.Amount).Dec(), states[1].balance)
	ethApp.Commit()
	v1App.Commit()
	require.Equal(t, testAccountStates(t, v1App, wallets), testAccountStates(t, ethApp, wallets))
}

func TestZeroAddressTransfer(t *testing.T) {
	for _, tc := range []struct {
		name     string
		to       common.Address
		ethereum bool
	}{
		{"V1_ordinary", common.BytesToAddress(makeTestWallet(2).Address()), false},
		{"V1_zero", common.Address{}, false},
		{"Ethereum_zero", common.Address{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, client, cleanup := newTestBeatozApp(t, []*web3.Wallet{makeTestWallet(1)})
			defer cleanup()
			tx, signed := makeEthereumAppTx(t, app, 0, nil, func(tx *ethtypes.LegacyTx) { tx.To = &tc.to })
			if !tc.ethereum {
				key := make([]byte, 32)
				key[31] = 1
				_, err := ctrlertypes.NewSignerV1(uint256.MustFromHex(app.lastBlockCtx.ChainID())).SignSender(tx, key)
				require.NoError(t, err)
			}
			bz, xerr := tx.Encode()
			require.NoError(t, xerr)
			ctx, xerr := ctrlertypes.NewTrxContext(bz, app.lastBlockCtx, true)
			require.NoError(t, xerr)
			require.False(t, ctx.IsHandledByEVM())
			require.True(t, ctx.Receiver().GetBalance().IsZero())

			check := app.CheckTx(abcitypes.RequestCheckTx{Tx: bz})
			require.Equal(t, abcitypes.CodeTypeOK, check.Code, check.Log)
			require.Equal(t, tx.Gas, check.GasUsed)
			resp := deliverEthereumTestTransactions(t, app, client, bz)[0]
			require.Equal(t, abcitypes.CodeTypeOK, resp.Code, resp.Log)
			require.Equal(t, tx.Gas, resp.GasUsed)
			for _, event := range resp.Events {
				require.NotEqual(t, "evm", event.Type)
			}
			if tc.ethereum {
				requireEthereumHashEvent(t, resp, signed.Hash())
			}
			fee := types.GasToFee(tx.Gas, tx.GasPrice)
			require.Equal(t, fee, app.currBlockCtx.SumFee())
			app.Commit()
			sender := app.acctCtrler.FindAccount(tx.From, true)
			receiver := app.acctCtrler.FindAccount(tc.to.Bytes(), true)
			require.NotNil(t, sender)
			require.NotNil(t, receiver)
			require.Equal(t, tx.Amount, receiver.GetBalance())
			require.Nil(t, receiver.Code)
			require.EqualValues(t, 1, sender.GetNonce())
			debit := new(uint256.Int).Add(tx.Amount, fee)
			require.Equal(t, new(uint256.Int).Sub(types.ToGrans(1_000), debit), sender.GetBalance())
		})
	}
}

func TestEthereumRejectsInvalidRecipients(t *testing.T) {
	zero := common.Address{}
	data := []byte{0x60, 0x00}
	for _, tc := range []struct {
		name   string
		to     *common.Address
		data   []byte
		mutate func(*ctrlertypes.Trx)
		log    string
	}{
		{name: "transfer_without_recipient", log: "invalid address"},
		{name: "creation_with_empty_payload", mutate: func(tx *ctrlertypes.Trx) {
			tx.Type = ctrlertypes.TRX_CONTRACT
			tx.Payload = &ctrlertypes.TrxPayloadContract{}
		}, log: "non-canonical Ethereum contract payload"},
		{name: "zero_recipient_call", to: &zero, data: data, log: "invalid Ethereum transaction recipient"},
		{name: "zero_recipient_call_as_transfer", to: &zero, data: data, mutate: func(tx *ctrlertypes.Trx) {
			tx.Type = ctrlertypes.TRX_TRANSFER
			tx.Payload = nil
		}, log: "wrong recover address"},
		{name: "zero_recipient_call_as_creation", to: &zero, data: data, mutate: func(tx *ctrlertypes.Trx) {
			tx.To = nil
		}, log: "wrong recover address"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wallets := []*web3.Wallet{makeTestWallet(1)}
			app, client, cleanup := newTestBeatozApp(t, wallets)
			defer cleanup()
			tx, _ := makeEthereumAppTx(t, app, 0, tc.data, func(tx *ethtypes.LegacyTx) { tx.To = tc.to })
			require.False(t, tx.Amount.IsZero())
			if tc.mutate != nil {
				tc.mutate(tx)
			}
			bz, err := tx.Encode()
			require.NoError(t, err)
			before := testAccountStates(t, app, wallets)

			check := app.CheckTx(abcitypes.RequestCheckTx{Tx: bz})
			require.NotEqual(t, abcitypes.CodeTypeOK, check.Code)
			require.Contains(t, check.Log, tc.log)
			require.Empty(t, check.Events)
			sender := app.acctCtrler.FindAccount(tx.From, false)
			require.NotNil(t, sender)
			require.Equal(t, before[0].nonce, sender.GetNonce())
			require.Equal(t, before[0].balance, sender.GetBalance().Dec())
			require.Nil(t, app.acctCtrler.FindAccount(zero.Bytes(), false))

			resp := deliverEthereumTestTransactions(t, app, client, bz)[0]
			require.NotEqual(t, abcitypes.CodeTypeOK, resp.Code)
			require.Contains(t, resp.Log, tc.log)
			require.Empty(t, resp.Events)
			app.Commit()
			require.Equal(t, before, testAccountStates(t, app, wallets))
			require.Nil(t, app.acctCtrler.FindAccount(zero.Bytes(), true))
		})
	}
}

func TestEthereumFailureEvents(t *testing.T) {
	for _, test := range []struct {
		name      string
		nonce     int64
		data      []byte
		customize func(*ethtypes.LegacyTx)
		log       string
	}{
		{name: "wrong_nonce", nonce: 1, log: "invalid nonce"},
		{name: "insufficient_balance", customize: func(tx *ethtypes.LegacyTx) {
			tx.Value = types.ToGrans(1_001).ToBig()
		}, log: "insufficient fund"},
		{name: "block_gas", log: "blockGasLimit"},
		{name: "data_to_account_without_code", data: []byte{1, 2, 3}, log: "invalid account type"},
	} {
		t.Run(test.name, func(t *testing.T) {
			wallets := []*web3.Wallet{makeTestWallet(1), makeTestWallet(2)}
			app, client, cleanup := newTestBeatozApp(t, wallets)
			defer cleanup()
			v1App, v1Client, v1Cleanup := newTestBeatozApp(t, wallets)
			defer v1Cleanup()
			tx, _ := makeEthereumAppTx(t, app, test.nonce, test.data, func(tx *ethtypes.LegacyTx) {
				if test.name == "block_gas" {
					tx.Gas = uint64(app.govCtrler.BlockGasLimit() + 1)
				}
				if test.customize != nil {
					test.customize(tx)
				}
			})
			v1Tx := *tx
			key := make([]byte, 32)
			key[31] = 1
			_, err := ctrlertypes.NewSignerV1(uint256.MustFromHex(v1App.lastBlockCtx.ChainID())).SignSender(&v1Tx, key)
			require.NoError(t, err)
			before := testAccountStates(t, app, wallets)
			bz, err := tx.Encode()
			require.NoError(t, err)
			check := app.CheckTx(abcitypes.RequestCheckTx{Tx: bz})
			require.NotEqual(t, abcitypes.CodeTypeOK, check.Code)
			resp := deliverEthereumTestBlock(t, app, client, tx)
			v1Resp := deliverEthereumTestBlock(t, v1App, v1Client, &v1Tx)
			require.NotEqual(t, abcitypes.CodeTypeOK, resp.Code)
			require.Contains(t, resp.Log, test.log)
			require.Nil(t, resp.Events)
			require.Nil(t, resp.Data)
			require.Zero(t, resp.GasUsed)
			require.Equal(t, v1Resp.Code, resp.Code)
			require.Equal(t, v1Resp.GasWanted, resp.GasWanted)
			require.Equal(t, v1Resp.GasUsed, resp.GasUsed)
			require.Equal(t, v1Resp.Events, resp.Events)
			require.Equal(t, v1Resp.Data, resp.Data)
			require.Equal(t, before, testAccountStates(t, app, wallets))
			app.Commit()
		})
	}
	t.Run("revert", func(t *testing.T) {
		app, client, cleanup := newTestBeatozApp(t, []*web3.Wallet{makeTestWallet(1), makeTestWallet(2)})
		defer cleanup()
		addr := deployEthereumRevertContract(t, app, client)
		tx, signed := makeEthereumAppTx(t, app, 1, []byte{1}, func(tx *ethtypes.LegacyTx) {
			tx.To = &addr
			tx.Gas = 100_000
		})
		resp := deliverEthereumTestBlock(t, app, client, tx)
		require.NotEqual(t, abcitypes.CodeTypeOK, resp.Code)
		require.Contains(t, resp.Log, "execution reverted")
		requireFailedEthereumHashEvent(t, resp, signed.Hash())
	})
}

func TestEthereumDuplicateInclusion(t *testing.T) {
	for _, variant := range []string{"same_bytes", "unknown_field"} {
		t.Run(variant, func(t *testing.T) {
			wallets := []*web3.Wallet{makeTestWallet(1), makeTestWallet(2)}
			app, client, cleanup := newTestBeatozApp(t, wallets)
			defer cleanup()
			tx, signed := makeEthereumAppTx(t, app, 0, nil)
			original, err := tx.Encode()
			require.NoError(t, err)
			duplicate := append([]byte(nil), original...)
			if variant == "unknown_field" {
				// Unknown protobuf field 100, wire type varint, value 1.
				duplicate = append(duplicate, 0xa0, 0x06, 0x01)
				require.NotEqual(t, original, duplicate)
			}
			decoded := new(ctrlertypes.Trx)
			require.NoError(t, decoded.Decode(duplicate))
			reencoded, err := decoded.Encode()
			require.NoError(t, err)
			require.Equal(t, original, reencoded)
			hash, err := ctrlertypes.EthHash(decoded)
			require.NoError(t, err)
			require.Equal(t, signed.Hash().Bytes(), []byte(hash))
			responses := deliverEthereumTestTransactions(t, app, client, original, duplicate)
			require.Equal(t, abcitypes.CodeTypeOK, responses[0].Code, responses[0].Log)
			requireEthereumHashEvent(t, responses[0], signed.Hash())
			require.NotEqual(t, abcitypes.CodeTypeOK, responses[1].Code)
			require.Contains(t, responses[1].Log, "invalid nonce")
			require.Nil(t, responses[1].Events)
			require.Nil(t, responses[1].Data)
			require.Zero(t, responses[1].GasUsed)
			require.Equal(t, types.GasToFee(responses[0].GasUsed, tx.GasPrice), app.currBlockCtx.SumFee())
			require.EqualValues(t, 1, testAccountStates(t, app, wallets)[0].nonce)
		})
	}
}

func TestTransferToContractBelowIntrinsicGas(t *testing.T) {
	for _, signer := range []string{"V1", "Ethereum"} {
		t.Run(signer, func(t *testing.T) {
			wallets := []*web3.Wallet{makeTestWallet(1), makeTestWallet(2)}
			app, client, cleanup := newTestBeatozApp(t, wallets)
			defer cleanup()
			addr := deployEthereumRevertContract(t, app, client)
			tx, _ := makeEthereumAppTx(t, app, 1, nil, func(tx *ethtypes.LegacyTx) {
				tx.To = &addr
				tx.Gas = 10_000
			})
			if signer == "V1" {
				key := make([]byte, 32)
				key[31] = 1
				_, err := ctrlertypes.NewSignerV1(uint256.MustFromHex(app.lastBlockCtx.ChainID())).SignSender(tx, key)
				require.NoError(t, err)
			}
			bz, err := tx.Encode()
			require.NoError(t, err)
			before := testAccountStates(t, app, wallets)[0]
			check := app.CheckTx(abcitypes.RequestCheckTx{Tx: bz})
			require.NotEqual(t, abcitypes.CodeTypeOK, check.Code)
			const gasError = "invalid gas: expected(21000+) got(10000)"
			require.Contains(t, check.Log, gasError)
			resp := deliverEthereumTestBlock(t, app, client, tx)
			require.NotEqual(t, abcitypes.CodeTypeOK, resp.Code)
			require.Contains(t, resp.Log, gasError)
			require.Empty(t, resp.Events)
			require.Nil(t, resp.Data)
			require.Zero(t, resp.GasUsed)
			require.Zero(t, app.currBlockCtx.GetBlockGasUsed())
			require.True(t, app.currBlockCtx.SumFee().IsZero())
			app.Commit()
			require.Equal(t, before, testAccountStates(t, app, wallets)[0])
		})
	}
}

func TestEthereumPreBTIP35FailureEvents(t *testing.T) {
	for _, revert := range []bool{false, true} {
		t.Run("revert_"+strconv.FormatBool(revert), func(t *testing.T) {
			app, client, cleanup := newTestBeatozApp(t, []*web3.Wallet{makeTestWallet(1), makeTestWallet(2)})
			defer cleanup()
			tx, signed := makeEthereumAppTx(t, app, 1, nil)
			if revert {
				addr := deployEthereumRevertContract(t, app, client)
				tx, signed = makeEthereumAppTx(t, app, 1, []byte{1}, func(tx *ethtypes.LegacyTx) {
					tx.To = &addr
					tx.Gas = 100_000
				})
			}
			app.BeginBlock(abcitypes.RequestBeginBlock{Header: tmproto.Header{
				Height: app.lastBlockCtx.Height() + 1, ChainID: app.lastBlockCtx.ChainID(),
			}})
			bz, err := tx.Encode()
			require.NoError(t, err)
			ctx, err := ctrlertypes.NewTrxContext(bz, app.currBlockCtx, true)
			require.NoError(t, err)
			resp := app._asyncExecTrxContext(ctx)
			require.NotEqual(t, abcitypes.CodeTypeOK, resp.Code)
			wantAttrs := []abcitypes.EventAttribute{
				{Key: []byte(ctrlertypes.EVENT_ATTR_TXTYPE), Value: []byte(tx.TypeString()), Index: true},
				{Key: []byte(ctrlertypes.EVENT_ATTR_TXSENDER), Value: []byte(tx.From.String()), Index: true},
				{Key: []byte(ctrlertypes.EVENT_ATTR_TXSTATUS), Value: []byte(strconv.Itoa(int(resp.Code)))},
			}
			if revert {
				require.Contains(t, resp.Log, "execution reverted")
				wantAttrs = append(wantAttrs, abcitypes.EventAttribute{
					Key: []byte("ethhash"), Value: []byte(bytes.HexBytes(signed.Hash().Bytes()).String()), Index: true,
				})
			} else {
				require.Contains(t, resp.Log, "invalid nonce")
				require.Zero(t, resp.GasUsed)
			}
			wantEvents := []abcitypes.Event{{Type: "tx", Attributes: wantAttrs}}
			require.Equal(t, wantEvents, resp.Events)
			ctx.Events = wantEvents
			_, wantRoot := ctx.EventRoot()
			require.Equal(t, wantRoot, resp.Data)
		})
	}
}

func deployEthereumRevertContract(t *testing.T, app *BeatozApp, client *beatozLocalClient) common.Address {
	t.Helper()
	// Deploy runtime code that emits LOG0 and then reverts.
	initCode := common.FromHex("600a600c600039600a6000f360006000a060006000fd")
	tx, _ := makeEthereumAppTx(t, app, 0, initCode, func(tx *ethtypes.LegacyTx) {
		tx.To = nil
		tx.Value = new(big.Int)
		tx.Gas = 200_000
	})
	resp := deliverEthereumTestBlock(t, app, client, tx)
	require.Equal(t, abcitypes.CodeTypeOK, resp.Code, resp.Log)
	app.Commit()
	addr := ethcrypto.CreateAddress(common.BytesToAddress(tx.From), uint64(tx.Nonce))
	require.NotEmpty(t, app.acctCtrler.FindAccount(addr.Bytes(), true).Code)
	return addr
}

func TestEthereumRevertConsumesNonceAndFee(t *testing.T) {
	wallets := []*web3.Wallet{makeTestWallet(1), makeTestWallet(2)}
	app, client, cleanup := newTestBeatozApp(t, wallets)
	defer cleanup()
	addr := deployEthereumRevertContract(t, app, client)
	require.True(t, types.IsBTIP45(app.lastBlockCtx.ChainID(), app.lastBlockCtx.Height()+1))
	tx, signed := makeEthereumAppTx(t, app, 1, []byte{1}, func(tx *ethtypes.LegacyTx) {
		tx.To = &addr
		tx.Gas = 100_000
	})
	before := testAccountStates(t, app, wallets)
	receiverBalance := app.acctCtrler.FindAccount(addr.Bytes(), true).GetBalance().Clone()
	resp := deliverEthereumTestBlock(t, app, client, tx)
	require.NotEqual(t, abcitypes.CodeTypeOK, resp.Code)
	require.Contains(t, resp.Log, "execution reverted")
	require.Positive(t, resp.GasUsed)
	requireFailedEthereumHashEvent(t, resp, signed.Hash())
	fee := types.GasToFee(resp.GasUsed, tx.GasPrice)
	require.Equal(t, fee, app.currBlockCtx.SumFee())
	after := testAccountStates(t, app, wallets)
	require.Equal(t, before[0].nonce+1, after[0].nonce)
	require.Equal(t, new(uint256.Int).Sub(uint256.MustFromDecimal(before[0].balance), fee).Dec(), after[0].balance)
	require.Equal(t, before[1], after[1])
	require.Equal(t, receiverBalance, app.acctCtrler.FindAccount(addr.Bytes(), true).GetBalance())
	app.Commit()
	require.Equal(t, after, testAccountStates(t, app, wallets))
	t.Logf("revert consumed nonce %d -> %d; gas used %d; fee charged %s", before[0].nonce, after[0].nonce, resp.GasUsed, fee.Dec())
}

func TestEthereumCheckAndDeliverAcrossChains(t *testing.T) {
	for _, id := range []string{"0xbea700", "0xbea701", "0xbea702", "0x1234"} {
		t.Run(id, func(t *testing.T) {
			wallets := []*web3.Wallet{makeTestWallet(1), makeTestWallet(2)}
			app, client, cleanup := newTestBeatozApp(t, wallets)
			defer cleanup()
			app.lastBlockCtx.SetChainID(id)
			ctrlertypes.InitSigner(uint256.MustFromHex(id))
			tx, signed := makeEthereumAppTx(t, app, 0, nil)
			bz, err := tx.Encode()
			require.NoError(t, err)
			resp := app.CheckTx(abcitypes.RequestCheckTx{Tx: bz})
			require.Equal(t, abcitypes.CodeTypeOK, resp.Code, resp.Log)
			deliver := deliverEthereumTestBlock(t, app, client, tx)
			require.Equal(t, abcitypes.CodeTypeOK, deliver.Code, deliver.Log)
			requireEthereumHashEvent(t, deliver, signed.Hash())
		})
	}
}

func TestAppendEthHashEventAttribute(t *testing.T) {
	app, _, cleanup := newTestBeatozApp(t, []*web3.Wallet{makeTestWallet(1)})
	defer cleanup()
	tx, signed := makeEthereumAppTx(t, app, 0, nil)

	t.Run("evm_after_tx", func(t *testing.T) {
		ctx := &ctrlertypes.TrxContext{Tx: tx, Events: []abcitypes.Event{{Type: "tx"}, {Type: "evm"}}}
		want := ctrlertypes.EthHashEventAttribute(signed.Hash().Bytes())
		require.Equal(t, &want, appendEthHashEventAttribute(ctx))
		require.Equal(t, []abcitypes.Event{
			{Type: "tx", Attributes: []abcitypes.EventAttribute{want}},
			{Type: "evm"},
		}, ctx.Events)
	})

	t.Run("empty", func(t *testing.T) {
		ctx := &ctrlertypes.TrxContext{Tx: tx}
		require.Nil(t, appendEthHashEventAttribute(ctx))
		require.Nil(t, ctx.Events)
	})
}
