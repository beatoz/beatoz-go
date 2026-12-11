package eth

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	ethcrypto "github.com/ethereum/go-ethereum/crypto"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
	abci "github.com/tendermint/tendermint/abci/types"
	"github.com/tendermint/tendermint/mempool"
	tmtypes "github.com/tendermint/tendermint/types"
)

func ethRawTestLegacyTx() *ethtypes.LegacyTx {
	to := common.HexToAddress("0x1234567890123456789012345678901234567890")
	return &ethtypes.LegacyTx{
		Nonce: 7, Gas: 21000, GasPrice: big.NewInt(48000000000),
		To: &to, Value: big.NewInt(123456789),
	}
}

func ethSignRawTestTx(t *testing.T, data ethtypes.TxData, signer ethtypes.Signer) *ethtypes.Transaction {
	t.Helper()
	key, err := ethcrypto.HexToECDSA(strings.Repeat("01", 32))
	require.NoError(t, err)
	tx, err := ethtypes.SignTx(ethtypes.NewTx(data), signer, key)
	require.NoError(t, err)
	return tx
}

func ethRawTestParams(t *testing.T, tx *ethtypes.Transaction) string {
	t.Helper()
	data, err := tx.MarshalBinary()
	require.NoError(t, err)
	return fmt.Sprintf(`[%q]`, hexutil.Encode(data))
}

func ethRequireRawAccepted(t *testing.T, handler http.Handler, fixture *ethRPCFixture, signed *ethtypes.Transaction) {
	t.Helper()
	fixture.broadcasts = nil
	response := ethServerRequest(t, handler, "eth_sendRawTransaction", ethRawTestParams(t, signed))
	require.Nil(t, response.Error)
	require.Equal(t, fmt.Sprintf(`%q`, signed.Hash().Hex()), string(response.Result))
	require.Len(t, fixture.broadcasts, 1)
	var tx ctrlertypes.Trx
	require.NoError(t, tx.Decode(fixture.broadcasts[0]))
	from, err := ethtypes.Sender(ethtypes.NewEIP155Signer(signed.ChainId()), signed)
	require.NoError(t, err)
	verified, _, err := ctrlertypes.VerifyTrxRLP(&tx)
	require.NoError(t, err)
	require.Equal(t, from.Bytes(), []byte(verified))
	require.Equal(t, from.Bytes(), []byte(tx.From))
	require.Zero(t, tx.Version)
	require.Zero(t, tx.Time)
	require.Nil(t, tx.Payer)
	require.Nil(t, tx.PayerSig)
	require.Equal(t, int64(signed.Nonce()), tx.Nonce)
	require.Equal(t, int64(signed.Gas()), tx.Gas)
	require.Zero(t, signed.GasPrice().Cmp(tx.GasPrice.ToBig()))
	require.Zero(t, signed.Value().Cmp(tx.Amount.ToBig()))
	if signed.To() == nil {
		require.Nil(t, tx.To)
	} else {
		require.Equal(t, signed.To().Bytes(), []byte(tx.To))
	}
	if len(signed.Data()) == 0 {
		require.Equal(t, ctrlertypes.TRX_TRANSFER, tx.Type)
		require.Nil(t, tx.Payload)
	} else {
		require.Equal(t, ctrlertypes.TRX_CONTRACT, tx.Type)
		payload, ok := tx.Payload.(*ctrlertypes.TrxPayloadContract)
		require.True(t, ok)
		require.Equal(t, signed.Data(), payload.Data)
	}
	require.Len(t, tx.Sig, 65)
	require.Contains(t, []byte{ctrlertypes.EthSignatureVBase, ctrlertypes.EthSignatureVBase + 1}, tx.Sig[64])
	v, r, s := signed.RawSignatureValues()
	require.Equal(t, r.FillBytes(make([]byte, 32)), []byte(tx.Sig[:32]))
	require.Equal(t, s.FillBytes(make([]byte, 32)), []byte(tx.Sig[32:64]))
	wantV := new(big.Int).Lsh(signed.ChainId(), 1)
	wantV.Add(wantV, new(big.Int).SetUint64(uint64(tx.Sig[64])))
	require.Zero(t, v.Cmp(wantV))
	hash, err := ctrlertypes.EthHash(&tx)
	require.NoError(t, err)
	require.Equal(t, signed.Hash().Bytes(), []byte(hash))
}

func ethRequireRawError(t *testing.T, response ethServerTestResponse, code int, message string) {
	t.Helper()
	require.NotNil(t, response.Error)
	require.Equal(t, code, response.Error.Code)
	require.Equal(t, message, response.Error.Message)
	require.Empty(t, response.Result)
}

func TestEthSendRawTransactionSuccess(t *testing.T) {
	for _, chainID := range []*big.Int{big.NewInt(1), big.NewInt(0xbea701), big.NewInt(0xbea702), new(big.Int).Lsh(big.NewInt(1), 200)} {
		t.Run(chainID.Text(16), func(t *testing.T) {
			handler, fixture := ethTestRPCHandler(t)
			fixture.chainIDValue = chainID.Bytes()
			ctrlertypes.InitSigner(new(uint256.Int).SetBytes(fixture.chainIDValue))
			for _, tt := range []struct {
				name   string
				modify func(*ethtypes.LegacyTx)
			}{
				{"transfer", func(*ethtypes.LegacyTx) {}},
				{"zero recipient transfer", func(tx *ethtypes.LegacyTx) { tx.To = &common.Address{} }},
				{"contract call", func(tx *ethtypes.LegacyTx) { tx.Data = []byte{0xde, 0xad, 0xbe, 0xef}; tx.Gas = 90000 }},
				{"creation", func(tx *ethtypes.LegacyTx) { tx.To = nil; tx.Data = []byte{0x60, 0x00, 0x60, 0x00}; tx.Gas = 100000 }},
				{"zero quantities", func(tx *ethtypes.LegacyTx) {
					tx.Nonce = 0
					tx.Gas = 0
					tx.Value = new(big.Int)
					tx.GasPrice = new(big.Int)
				}},
				{"maximum quantities", func(tx *ethtypes.LegacyTx) {
					tx.Nonce, tx.Gas = math.MaxInt64, math.MaxInt64
					tx.Value = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 256), big.NewInt(1))
					tx.GasPrice = new(big.Int).Set(tx.Value)
				}},
			} {
				t.Run(tt.name, func(t *testing.T) {
					tx := ethRawTestLegacyTx()
					tt.modify(tx)
					signed := ethSignRawTestTx(t, tx, ethtypes.NewEIP155Signer(chainID))
					if chainID.Cmp(big.NewInt(0xff)) > 0 {
						v, _, _ := signed.RawSignatureValues()
						require.Greater(t, v.BitLen(), 8)
					}
					ethRequireRawAccepted(t, handler, fixture, signed)
				})
			}
		})
	}
}

func TestEthSendRawTransactionSignatureEncoding(t *testing.T) {
	handler, fixture := ethTestRPCHandler(t)
	chainID := new(big.Int).SetBytes(fixture.chainIDValue)
	ctrlertypes.InitSigner(new(uint256.Int).SetBytes(fixture.chainIDValue))
	seen := make(map[string]bool)
	for nonce := uint64(0); nonce < 4096 && len(seen) < 4; nonce++ {
		tx := ethRawTestLegacyTx()
		tx.Nonce = nonce
		signed := ethSignRawTestTx(t, tx, ethtypes.NewEIP155Signer(chainID))
		v, r, s := signed.RawSignatureValues()
		kinds := []string{fmt.Sprintf("parity %d", v.Bit(0))}
		if len(r.Bytes()) < 32 {
			kinds = append(kinds, "padded r")
		}
		if len(s.Bytes()) < 32 {
			kinds = append(kinds, "padded s")
		}
		for _, kind := range kinds {
			if !seen[kind] {
				t.Run(kind, func(t *testing.T) { ethRequireRawAccepted(t, handler, fixture, signed) })
				seen[kind] = true
			}
		}
	}
	require.Len(t, seen, 4)
}

func TestEthSendRawTransactionRejectsMalformedParams(t *testing.T) {
	handler, fixture := ethTestRPCHandler(t)
	for _, tt := range []struct{ params, message string }{
		{`[]`, "missing value for required argument 0"},
		{`null`, "missing value for required argument 0"},
		{`[null]`, "invalid argument 0: json: cannot unmarshal non-string into Go value of type hexutil.Bytes"},
		{`[1]`, "invalid argument 0: json: cannot unmarshal non-string into Go value of type hexutil.Bytes"},
		{`[true]`, "invalid argument 0: json: cannot unmarshal non-string into Go value of type hexutil.Bytes"},
		{`[{}]`, "invalid argument 0: json: cannot unmarshal non-string into Go value of type hexutil.Bytes"},
		{`["1234"]`, "invalid argument 0: json: cannot unmarshal hex string without 0x prefix into Go value of type hexutil.Bytes"},
		{`["0x1"]`, "invalid argument 0: json: cannot unmarshal hex string of odd length into Go value of type hexutil.Bytes"},
		{`["0xgg"]`, "invalid argument 0: json: cannot unmarshal invalid hex string into Go value of type hexutil.Bytes"},
		{`["0x",true]`, "too many arguments, want at most 1"},
	} {
		t.Run(tt.params, func(t *testing.T) {
			response := ethServerRequest(t, handler, "eth_sendRawTransaction", tt.params)
			ethRequireRawError(t, response, -32602, tt.message)
			require.Empty(t, fixture.broadcasts)
			require.Empty(t, fixture.queries)
		})
	}
}

func TestEthSendRawTransactionRejectsUndecodable(t *testing.T) {
	handler, fixture := ethTestRPCHandler(t)
	for _, tt := range []struct{ data, message string }{
		{"", "typed transaction too short"},
		{"0x", "typed transaction too short"},
		{"0x01", "typed transaction too short"},
		{"0xff", "rlp: value size exceeds available input length"},
		{"0xc0", "rlp: too few elements for types.LegacyTx"},
		{"0x80", "rlp: expected input list for types.LegacyTx"},
	} {
		t.Run(tt.data, func(t *testing.T) {
			response := ethServerRequest(t, handler, "eth_sendRawTransaction", fmt.Sprintf(`[%q]`, tt.data))
			ethRequireRawError(t, response, -32000, tt.message)
			require.Empty(t, fixture.broadcasts)
			require.Empty(t, fixture.queries)
		})
	}
}

func TestEthSendRawTransactionRejectsTyped(t *testing.T) {
	handler, fixture := ethTestRPCHandler(t)
	chainID := new(big.Int).SetBytes(fixture.chainIDValue)
	to := *ethRawTestLegacyTx().To
	for _, data := range []ethtypes.TxData{
		&ethtypes.AccessListTx{ChainID: chainID, To: &to, Gas: 21000, GasPrice: big.NewInt(1), Value: big.NewInt(1)},
		&ethtypes.DynamicFeeTx{ChainID: chainID, To: &to, Gas: 21000, GasFeeCap: big.NewInt(2), GasTipCap: big.NewInt(1), Value: big.NewInt(1)},
		&ethtypes.BlobTx{ChainID: uint256.MustFromBig(chainID), To: to, Gas: 21000, GasFeeCap: uint256.NewInt(2), GasTipCap: uint256.NewInt(1), Value: uint256.NewInt(1), BlobFeeCap: uint256.NewInt(1), BlobHashes: []common.Hash{{1}}},
	} {
		signed := ethSignRawTestTx(t, data, ethtypes.LatestSignerForChainID(chainID))
		t.Run(fmt.Sprintf("type %d", signed.Type()), func(t *testing.T) {
			response := ethServerRequest(t, handler, "eth_sendRawTransaction", ethRawTestParams(t, signed))
			ethRequireRawError(t, response, -32000, "transaction type not supported")
			require.Empty(t, fixture.broadcasts)
			require.Empty(t, fixture.queries)
		})
	}
	response := ethServerRequest(t, handler, "eth_sendRawTransaction", `["0x7fc0"]`)
	ethRequireRawError(t, response, -32000, "transaction type not supported")
	require.Empty(t, fixture.broadcasts)
}

func TestEthSendRawTransactionRejectsLegacy(t *testing.T) {
	handler, fixture := ethTestRPCHandler(t)
	chainID := new(big.Int).SetBytes(fixture.chainIDValue)
	signer := ethtypes.NewEIP155Signer(chainID)
	for _, tt := range []struct {
		name, message string
		modify        func(*ethtypes.LegacyTx)
	}{
		{"nonce overflow", "nonce exceeds int64", func(tx *ethtypes.LegacyTx) { tx.Nonce = uint64(math.MaxInt64) + 1 }},
		{"gas overflow", "gas exceeds int64", func(tx *ethtypes.LegacyTx) { tx.Gas = uint64(math.MaxInt64) + 1 }},
		{"value overflow", "value exceeds 256 bits", func(tx *ethtypes.LegacyTx) { tx.Value = new(big.Int).Lsh(big.NewInt(1), 256) }},
		{"gas price overflow", "gas price exceeds 256 bits", func(tx *ethtypes.LegacyTx) { tx.GasPrice = new(big.Int).Lsh(big.NewInt(1), 256) }},
		{"empty creation", "unsupported Ethereum recipient/data combination (to=<nil>, has data=false)", func(tx *ethtypes.LegacyTx) { tx.To = nil }},
		{"zero recipient call", "unsupported Ethereum recipient/data combination (to=0x0000000000000000000000000000000000000000, has data=true)", func(tx *ethtypes.LegacyTx) {
			tx.To = &common.Address{}
			tx.Data = []byte{1}
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tx := ethRawTestLegacyTx()
			tt.modify(tx)
			signed := ethSignRawTestTx(t, tx, signer)
			response := ethServerRequest(t, handler, "eth_sendRawTransaction", ethRawTestParams(t, signed))
			ethRequireRawError(t, response, -32000, tt.message)
			require.Empty(t, fixture.broadcasts)
		})
	}
	for _, unprotected := range []ethtypes.Signer{ethtypes.HomesteadSigner{}, ethtypes.FrontierSigner{}} {
		signed := ethSignRawTestTx(t, ethRawTestLegacyTx(), unprotected)
		response := ethServerRequest(t, handler, "eth_sendRawTransaction", ethRawTestParams(t, signed))
		ethRequireRawError(t, response, -32000, "only replay-protected (EIP-155) transactions allowed over RPC")
		require.Empty(t, fixture.broadcasts)
	}
	wrongChainID := new(big.Int).Add(chainID, big.NewInt(1))
	signed := ethSignRawTestTx(t, ethRawTestLegacyTx(), ethtypes.NewEIP155Signer(wrongChainID))
	response := ethServerRequest(t, handler, "eth_sendRawTransaction", ethRawTestParams(t, signed))
	ethRequireRawError(t, response, -32000, fmt.Sprintf("invalid chain id for signer: have %s want %s", wrongChainID, chainID))
	require.Empty(t, fixture.broadcasts)

	oversizedChainID := new(big.Int).Lsh(big.NewInt(1), 256)
	signed = ethSignRawTestTx(t, ethRawTestLegacyTx(), ethtypes.NewEIP155Signer(oversizedChainID))
	response = ethServerRequest(t, handler, "eth_sendRawTransaction", ethRawTestParams(t, signed))
	ethRequireRawError(t, response, -32000, "invalid chain id for signer")
	require.Empty(t, fixture.broadcasts)

	for _, tt := range []struct {
		name string
		r, s *big.Int
	}{
		{"zero r", new(big.Int), big.NewInt(1)},
		{"zero s", big.NewInt(1), new(big.Int)},
		{"r out of range", new(big.Int).Set(ethcrypto.S256().Params().N), big.NewInt(1)},
		{"high s", big.NewInt(1), new(big.Int).Sub(ethcrypto.S256().Params().N, big.NewInt(1))},
	} {
		t.Run(tt.name, func(t *testing.T) {
			tx := ethRawTestLegacyTx()
			tx.V = new(big.Int).Add(new(big.Int).Lsh(new(big.Int).Set(chainID), 1), big.NewInt(ctrlertypes.EthSignatureVBase))
			tx.R, tx.S = tt.r, tt.s
			response := ethServerRequest(t, handler, "eth_sendRawTransaction", ethRawTestParams(t, ethtypes.NewTx(tx)))
			ethRequireRawError(t, response, -32000, "invalid sender")
			require.Empty(t, fixture.broadcasts)
		})
	}
}

func TestEthSendRawTransactionConcurrentSignerInit(t *testing.T) {
	handler, fixture := ethTestRPCHandler(t)
	chainID := new(big.Int).SetBytes(fixture.chainIDValue)
	otherID := uint256.MustFromBig(new(big.Int).Add(chainID, big.NewInt(1)))
	ctrlertypes.InitSigner(otherID)
	t.Cleanup(func() { ctrlertypes.InitSigner(uint256.MustFromBig(chainID)) })
	signed := ethSignRawTestTx(t, ethRawTestLegacyTx(), ethtypes.NewEIP155Signer(chainID))
	params := ethRawTestParams(t, signed)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctrlertypes.InitSigner(otherID)
	}()
	response := ethServerRequest(t, handler, "eth_sendRawTransaction", params)
	<-done
	require.Nil(t, response.Error)
	require.Equal(t, fmt.Sprintf(`%q`, signed.Hash().Hex()), string(response.Result))
	require.Len(t, fixture.broadcasts, 1)
}

func TestEthSendRawTransactionBroadcastErrors(t *testing.T) {
	handler, fixture := ethTestRPCHandler(t)
	chainID := new(big.Int).SetBytes(fixture.chainIDValue)
	ctrlertypes.InitSigner(new(uint256.Int).SetBytes(fixture.chainIDValue))
	signed := ethSignRawTestTx(t, ethRawTestLegacyTx(), ethtypes.NewEIP155Signer(chainID))
	for _, tt := range []struct {
		name, message string
		result        abci.ResponseCheckTx
		err           error
	}{
		{name: "check rejected", message: "gas price must equal 48000000000", result: abci.ResponseCheckTx{Code: 7, Log: "gas price must equal 48000000000"}},
		{name: "empty rejection log", message: "transaction rejected with code 7", result: abci.ResponseCheckTx{Code: 7}},
		{name: "literal log", message: "chain rule: 100% required", result: abci.ResponseCheckTx{Code: 7, Log: "chain rule: 100% required"}},
		{name: "duplicate", message: "already known", err: mempool.ErrTxInCache},
		{name: "wrapped duplicate", message: "already known", err: fmt.Errorf("check transaction: %w", mempool.ErrTxInCache)},
		{name: "broadcast unavailable", message: "mempool unavailable", err: fmt.Errorf("mempool unavailable")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fixture.broadcasts = nil
			fixture.checkTxResult, fixture.broadcastError = tt.result, tt.err
			response := ethServerRequest(t, handler, "eth_sendRawTransaction", ethRawTestParams(t, signed))
			ethRequireRawError(t, response, -32000, tt.message)
			require.Len(t, fixture.broadcasts, 1)
		})
	}
	fixture.checkTxResult, fixture.broadcastError = abci.ResponseCheckTx{}, nil
	ethRequireRawAccepted(t, handler, fixture, signed)
	first := bytes.Clone(fixture.broadcasts[0])
	fixture.broadcastError = mempool.ErrTxInCache
	response := ethServerRequest(t, handler, "eth_sendRawTransaction", ethRawTestParams(t, signed))
	ethRequireRawError(t, response, -32000, "already known")
	require.Len(t, fixture.broadcasts, 2)
	require.Equal(t, first, []byte(fixture.broadcasts[1]))
}

func TestEthSendRawTransactionChainIDErrors(t *testing.T) {
	for _, tt := range []struct {
		name, message string
		setup         func(*ethRPCFixture)
	}{
		{"query failure", "chain query unavailable", func(f *ethRPCFixture) { f.queryError = fmt.Errorf("chain query unavailable") }},
		{"query rejected", "chain query rejected", func(f *ethRPCFixture) { f.queryCode = 7; f.queryLog = "chain query rejected" }},
		{"empty chain id", "chain_id returned empty value", func(f *ethRPCFixture) { f.chainIDValue = nil }},
		{"oversized chain id", "hex number > 256 bits", func(f *ethRPCFixture) {
			f.chainIDValue = new(big.Int).Lsh(big.NewInt(1), 256).Bytes()
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			handler, fixture := ethTestRPCHandler(t)
			chainID := new(big.Int).SetBytes(fixture.chainIDValue)
			signed := ethSignRawTestTx(t, ethRawTestLegacyTx(), ethtypes.NewEIP155Signer(chainID))
			tt.setup(fixture)
			response := ethServerRequest(t, handler, "eth_sendRawTransaction", ethRawTestParams(t, signed))
			ethRequireRawError(t, response, -32000, tt.message)
			require.Empty(t, fixture.broadcasts)
		})
	}
}

type pendingBroadcast struct {
	mempool.Mempool
	callback chan func(*abci.Response)
}

func (m *pendingBroadcast) CheckTx(_ tmtypes.Tx, callback func(*abci.Response), _ mempool.TxInfo) error {
	m.callback <- callback
	return nil
}

func TestEthSendRawTransactionCancellation(t *testing.T) {
	handler, fixture := ethTestRPCHandler(t)
	pool := &pendingBroadcast{callback: make(chan func(*abci.Response), 1)}
	fixture.env.Mempool = pool
	tx := ethSignRawTestTx(t, ethRawTestLegacyTx(), ethtypes.NewEIP155Signer(new(big.Int).SetBytes(fixture.chainIDValue)))
	body := `{"jsonrpc":"2.0","id":1,"method":"eth_sendRawTransaction","params":` + ethRawTestParams(t, tx) + `}`
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequest("POST", "/", strings.NewReader(body)).WithContext(ctx)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		handler.ServeHTTP(w, req)
		close(done)
	}()
	select {
	case callback := <-pool.callback:
		defer callback(abci.ToResponseCheckTx(abci.ResponseCheckTx{}))
	case <-time.After(5 * time.Second):
		t.Fatal("transaction did not reach the mempool")
	}
	cancel()
	awaitHTTP(t, done)
	require.Contains(t, w.Body.String(), "broadcast confirmation not received: context canceled")
}
