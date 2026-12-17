package types_test

import (
	"fmt"
	"math/big"
	"testing"
	"time"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/types"
	"github.com/beatoz/beatoz-go/types/bytes"
	"github.com/beatoz/beatoz-go/types/xerrors"
	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	ethcrypto "github.com/ethereum/go-ethereum/crypto"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

const ethereumTestKey = "0000000000000000000000000000000000000000000000000000000000000001"

func ethereumTestTrx(t *testing.T, kind string, recipients ...common.Address) (*ctrlertypes.Trx, *ethtypes.Transaction) {
	t.Helper()
	key, err := ethcrypto.HexToECDSA(ethereumTestKey)
	require.NoError(t, err)
	to := common.HexToAddress("0x1111111111111111111111111111111111111111")
	if len(recipients) > 0 {
		to = recipients[0]
	}
	legacy := &ethtypes.LegacyTx{
		Nonce: 7, GasPrice: govMock.GasPrice().ToBig(), Gas: uint64(govMock.MinTrxGas()),
		To: &to, Value: big.NewInt(123),
	}
	if kind != "transfer" {
		legacy.Data = []byte{0x60, 0x00, 0x60, 0x00}
	}
	if kind == "creation" {
		legacy.To = nil
	}
	signer := ethtypes.NewEIP155Signer(chainId.ToBig())
	signed, err := ethtypes.SignTx(ethtypes.NewTx(legacy), signer, key)
	require.NoError(t, err)
	sender, err := ethtypes.Sender(signer, signed)
	require.NoError(t, err)
	v, r, s := signed.RawSignatureValues()
	sig := make(bytes.HexBytes, 65)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:64])
	sig[64] = byte(new(big.Int).Sub(v, new(big.Int).Mul(chainId.ToBig(), big.NewInt(2))).Uint64())
	tx := &ctrlertypes.Trx{
		Nonce: int64(signed.Nonce()), GasPrice: uint256.MustFromBig(signed.GasPrice()),
		Gas: int64(signed.Gas()), Amount: uint256.MustFromBig(signed.Value()),
		From: sender.Bytes(), Type: ctrlertypes.TRX_TRANSFER, Sig: sig,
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

func TestSignerEthEthereumVectors(t *testing.T) {
	ctrlertypes.InitSigner(chainId)
	key, err := ethcrypto.HexToECDSA(ethereumTestKey)
	require.NoError(t, err)
	for _, kind := range []string{"transfer", "call", "creation"} {
		t.Run(kind, func(t *testing.T) {
			tx, signed := ethereumTestTrx(t, kind)
			original, xerr := tx.Encode()
			require.NoError(t, xerr)
			decoded := new(ctrlertypes.Trx)
			require.NoError(t, decoded.Decode(original))
			addr, pub, xerr := ctrlertypes.VerifyTrxRLP(decoded)
			require.NoError(t, xerr)
			require.Equal(t, ethcrypto.PubkeyToAddress(key.PublicKey).Bytes(), []byte(addr))
			require.Equal(t, ethcrypto.CompressPubkey(&key.PublicKey), []byte(pub))
			hash, xerr := ctrlertypes.NewSignerEth(chainId).TxHash(decoded)
			require.NoError(t, xerr)
			require.Equal(t, signed.Hash().Bytes(), []byte(hash))
			after, xerr := decoded.Encode()
			require.NoError(t, xerr)
			require.Equal(t, original, after)
			sig := append(bytes.HexBytes(nil), tx.Sig...)
			tx.Sig = nil
			got, err := ctrlertypes.NewSignerEth(chainId).SignSender(tx, ethcrypto.FromECDSA(key))
			require.NoError(t, err)
			require.Equal(t, sig, got)
			require.Equal(t, sig, tx.Sig)
		})
	}
}

func TestSignerEthRejectsInvalidTransactions(t *testing.T) {
	ctrlertypes.InitSigner(chainId)
	tests := []struct {
		name   string
		kind   string
		mutate func(*ctrlertypes.Trx)
	}{
		{"nonce", "transfer", func(tx *ctrlertypes.Trx) { tx.Nonce++ }},
		{"gas", "transfer", func(tx *ctrlertypes.Trx) { tx.Gas++ }},
		{"gas_price", "transfer", func(tx *ctrlertypes.Trx) { tx.GasPrice.AddUint64(tx.GasPrice, 1) }},
		{"recipient", "transfer", func(tx *ctrlertypes.Trx) { tx.To[0] ^= 1 }},
		{"amount", "transfer", func(tx *ctrlertypes.Trx) { tx.Amount.AddUint64(tx.Amount, 1) }},
		{"data", "call", func(tx *ctrlertypes.Trx) { tx.Payload.(*ctrlertypes.TrxPayloadContract).Data[0] ^= 1 }},
		{"sender", "transfer", func(tx *ctrlertypes.Trx) { tx.From[0] ^= 1 }},
		{"version", "transfer", func(tx *ctrlertypes.Trx) { tx.Version = 1 }},
		{"time", "transfer", func(tx *ctrlertypes.Trx) { tx.Time = 1 }},
		{"payer", "transfer", func(tx *ctrlertypes.Trx) { tx.Payer = tx.From }},
		{"empty_payer", "transfer", func(tx *ctrlertypes.Trx) { tx.Payer = types.Address{} }},
		{"payer_signature", "transfer", func(tx *ctrlertypes.Trx) { tx.PayerSig = tx.Sig }},
		{"empty_payer_signature", "transfer", func(tx *ctrlertypes.Trx) { tx.PayerSig = bytes.HexBytes{} }},
		{"negative_nonce", "transfer", func(tx *ctrlertypes.Trx) { tx.Nonce = -1 }},
		{"negative_gas", "transfer", func(tx *ctrlertypes.Trx) { tx.Gas = -1 }},
		{"nil_amount", "transfer", func(tx *ctrlertypes.Trx) { tx.Amount = nil }},
		{"nil_gas_price", "transfer", func(tx *ctrlertypes.Trx) { tx.GasPrice = nil }},
		{"transfer_payload", "transfer", func(tx *ctrlertypes.Trx) { tx.Payload = &ctrlertypes.TrxPayloadAssetTransfer{} }},
		{"transfer_contract_payload", "transfer", func(tx *ctrlertypes.Trx) { tx.Payload = &ctrlertypes.TrxPayloadContract{Data: []byte{1}} }},
		{"transfer_nil_to", "transfer", func(tx *ctrlertypes.Trx) { tx.To = nil }},
		{"transfer_short_to", "transfer", func(tx *ctrlertypes.Trx) { tx.To = tx.To[:19] }},
		{"transfer_long_to", "transfer", func(tx *ctrlertypes.Trx) { tx.To = append(tx.To, 1) }},
		{"recipient_changed_to_zero", "transfer", func(tx *ctrlertypes.Trx) { tx.To = types.ZeroAddress() }},
		{"contract_nil_payload", "call", func(tx *ctrlertypes.Trx) { tx.Payload = nil }},
		{"contract_typed_nil_payload", "call", func(tx *ctrlertypes.Trx) { tx.Payload = (*ctrlertypes.TrxPayloadContract)(nil) }},
		{"contract_wrong_payload", "call", func(tx *ctrlertypes.Trx) { tx.Payload = &ctrlertypes.TrxPayloadAssetTransfer{} }},
		{"contract_nil_data", "call", func(tx *ctrlertypes.Trx) { tx.Payload = &ctrlertypes.TrxPayloadContract{} }},
		{"contract_empty_data", "call", func(tx *ctrlertypes.Trx) { tx.Payload = &ctrlertypes.TrxPayloadContract{Data: []byte{}} }},
		{"creation_empty_data", "creation", func(tx *ctrlertypes.Trx) { tx.Payload = &ctrlertypes.TrxPayloadContract{} }},
		{"contract_empty_to", "call", func(tx *ctrlertypes.Trx) { tx.To = types.Address{} }},
		{"contract_short_to", "call", func(tx *ctrlertypes.Trx) { tx.To = tx.To[:19] }},
		{"contract_long_to", "call", func(tx *ctrlertypes.Trx) { tx.To = append(tx.To, 1) }},
		{"contract_zero_to", "call", func(tx *ctrlertypes.Trx) { tx.To = types.ZeroAddress() }},
		{"nil_signature", "transfer", func(tx *ctrlertypes.Trx) { tx.Sig = nil }},
		{"short_signature", "transfer", func(tx *ctrlertypes.Trx) { tx.Sig = tx.Sig[:64] }},
		{"long_signature", "transfer", func(tx *ctrlertypes.Trx) { tx.Sig = append(tx.Sig, 0) }},
		{"v_37", "transfer", func(tx *ctrlertypes.Trx) { tx.Sig[64] = 37 }},
		{"zero_r", "transfer", func(tx *ctrlertypes.Trx) { clear(tx.Sig[:32]) }},
		{"zero_s", "transfer", func(tx *ctrlertypes.Trx) { clear(tx.Sig[32:64]) }},
		{"r_out_of_range", "transfer", func(tx *ctrlertypes.Trx) { ethcrypto.S256().Params().N.FillBytes(tx.Sig[:32]) }},
		{"s_out_of_range", "transfer", func(tx *ctrlertypes.Trx) { ethcrypto.S256().Params().N.FillBytes(tx.Sig[32:64]) }},
		{"high_s", "transfer", func(tx *ctrlertypes.Trx) {
			s := new(big.Int).SetBytes(tx.Sig[32:64])
			new(big.Int).Sub(ethcrypto.S256().Params().N, s).FillBytes(tx.Sig[32:64])
			tx.Sig[64] = ctrlertypes.EthSignatureVBase + ((tx.Sig[64] - ctrlertypes.EthSignatureVBase) ^ 1)
		}},
	}
	for _, typ := range []int32{0, ctrlertypes.TRX_STAKING, ctrlertypes.TRX_UNSTAKING, ctrlertypes.TRX_PROPOSAL, ctrlertypes.TRX_VOTING, ctrlertypes.TRX_SETDOC, ctrlertypes.TRX_WITHDRAW, 99} {
		tests = append(tests, struct {
			name, kind string
			mutate     func(*ctrlertypes.Trx)
		}{
			fmt.Sprintf("type_%d", typ), "transfer", func(tx *ctrlertypes.Trx) { tx.Type = typ },
		})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tx, _ := ethereumTestTrx(t, tt.kind)
			tt.mutate(tx)
			sig := append(bytes.HexBytes(nil), tx.Sig...)
			_, _, xerr := ctrlertypes.VerifyTrxRLP(tx)
			require.Error(t, xerr)
			require.True(t, xerr.Contains(xerrors.ErrInvalidTrxSig), xerr)
			require.Equal(t, sig, tx.Sig)
		})
	}
	t.Run("wrong_chain", func(t *testing.T) {
		tx, _ := ethereumTestTrx(t, "transfer")
		_, _, xerr := ctrlertypes.NewSignerEth(uint256.NewInt(1)).VerifySender(tx)
		require.Error(t, xerr)
	})
}

func TestSignerEthSignedZeroRecipient(t *testing.T) {
	ctrlertypes.InitSigner(chainId)
	key, err := ethcrypto.HexToECDSA(ethereumTestKey)
	require.NoError(t, err)
	signer := ctrlertypes.NewSignerEth(chainId)
	t.Run("transfer", func(t *testing.T) {
		tx, signed := ethereumTestTrx(t, "transfer", common.Address{})
		require.Equal(t, types.ZeroAddress(), tx.To)
		from, _, xerr := ctrlertypes.VerifyTrxRLP(tx)
		require.NoError(t, xerr)
		require.Equal(t, tx.From, from)
		hash, xerr := ctrlertypes.EthHash(tx)
		require.NoError(t, xerr)
		require.Equal(t, signed.Hash().Bytes(), []byte(hash))
		wantSig := tx.Sig
		tx.Sig = nil
		sig, err := signer.SignSender(tx, ethcrypto.FromECDSA(key))
		require.NoError(t, err)
		require.Equal(t, wantSig, sig)
	})
	t.Run("call", func(t *testing.T) {
		tx, _ := ethereumTestTrx(t, "call", common.Address{})
		require.Equal(t, types.ZeroAddress(), tx.To)
		_, _, xerr := ctrlertypes.VerifyTrxRLP(tx)
		require.ErrorContains(t, xerr, "invalid Ethereum transaction recipient")
		_, err := signer.SignSender(tx, ethcrypto.FromECDSA(key))
		require.ErrorContains(t, err, "invalid Ethereum transaction recipient")
	})
}

func TestSignerEthPayerUnsupported(t *testing.T) {
	tx, _ := ethereumTestTrx(t, "transfer")
	signer := ctrlertypes.NewSignerEth(chainId)
	_, err := signer.SignPayer(tx, nil)
	require.Error(t, err)
	_, _, err = signer.VerifyPayer(tx)
	require.Error(t, err)
	tx.PayerSig = tx.Sig
	_, _, err = ctrlertypes.VerifyPayerTrxRLP(tx)
	require.Error(t, err)
	for _, v := range []byte{ctrlertypes.EthSignatureVBase, ctrlertypes.EthSignatureVBase + 1, 37} {
		tx.PayerSig[64] = v
		_, _, err = ctrlertypes.VerifyPayerTrxRLP(tx)
		require.EqualError(t, err, xerrors.ErrInvalidTrxSig.Wrapf("invalid v value - %v", v).Error())
	}
}

func TestSignerEthRecoveryIDs(t *testing.T) {
	ctrlertypes.InitSigner(chainId)
	key, err := ethcrypto.HexToECDSA(ethereumTestKey)
	require.NoError(t, err)
	tx, _ := ethereumTestTrx(t, "transfer")
	signer := ctrlertypes.NewSignerEth(chainId)
	seen := map[byte]bool{}
	for tx.Nonce = 0; tx.Nonce < 100 && len(seen) < 2; tx.Nonce++ {
		_, err := signer.SignSender(tx, ethcrypto.FromECDSA(key))
		require.NoError(t, err)
		require.Contains(t, []byte{ctrlertypes.EthSignatureVBase, ctrlertypes.EthSignatureVBase + 1}, tx.Sig[64])
		seen[tx.Sig[64]] = true
		sig := append(bytes.HexBytes(nil), tx.Sig...)
		_, _, xerr := ctrlertypes.VerifyTrxRLP(tx)
		require.NoError(t, xerr)
		to := common.BytesToAddress(tx.To)
		signed, err := ethtypes.SignTx(ethtypes.NewTx(&ethtypes.LegacyTx{
			Nonce: uint64(tx.Nonce), Gas: uint64(tx.Gas), GasPrice: tx.GasPrice.ToBig(), To: &to, Value: tx.Amount.ToBig(),
		}), ethtypes.NewEIP155Signer(chainId.ToBig()), key)
		require.NoError(t, err)
		hash, xerr := ctrlertypes.EthHash(tx)
		require.NoError(t, xerr)
		require.Equal(t, signed.Hash().Bytes(), []byte(hash))
		require.Equal(t, sig, tx.Sig)
	}
	require.Len(t, seen, 2)
	tx.Version = 1
	_, err = signer.SignSender(tx, ethcrypto.FromECDSA(key))
	require.Error(t, err)
	_, err = ctrlertypes.EthHash(tx)
	require.Error(t, err)
}

func TestTrxContextAcceptsSignersAcrossChains(t *testing.T) {
	key, err := ethcrypto.HexToECDSA(ethereumTestKey)
	require.NoError(t, err)
	defer ctrlertypes.InitSigner(chainId)
	for _, id := range []*uint256.Int{chainId, uint256.MustFromHex("0xbea700"), uint256.MustFromHex("0xbea701"), uint256.MustFromHex("0xbea702")} {
		ctrlertypes.InitSigner(id)
		for _, height := range []int64{0, 1, 1_000_000} {
			for _, exec := range []bool{false, true} {
				for _, version := range []int{0, 1, 2} {
					t.Run(fmt.Sprintf("%s/%d/exec_%t/signer_%d", id.Hex(), height, exec, version), func(t *testing.T) {
						tx, _ := ethereumTestTrx(t, "transfer")
						var signer ctrlertypes.ISigner
						switch version {
						case 0:
							signer = ctrlertypes.NewSignerV0(id)
						case 1:
							signer = ctrlertypes.NewSignerV1(id)
						case 2:
							signer = ctrlertypes.NewSignerEth(id)
						}
						_, err := signer.SignSender(tx, ethcrypto.FromECDSA(key))
						require.NoError(t, err)
						bz, err := tx.Encode()
						require.NoError(t, err)
						bctx := ctrlertypes.TempBlockContext(id.Hex(), height, time.Time{}, govMock, nil, nil, nil, nil, nil)
						_, xerr := ctrlertypes.NewTrxContext(bz, bctx, exec)
						require.NoError(t, xerr)
					})
				}
			}
		}
	}
}
