package types

import (
	"math/big"

	"github.com/beatoz/beatoz-go/types"
	"github.com/beatoz/beatoz-go/types/bytes"
	"github.com/beatoz/beatoz-go/types/crypto"
	"github.com/beatoz/beatoz-go/types/xerrors"
	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	ethcrypto "github.com/ethereum/go-ethereum/crypto"
	"github.com/holiman/uint256"
)

// EthSignatureVBase is the base v marker for Ethereum-signed transactions.
const EthSignatureVBase = 35

// IsEthSignatureV reports whether v marks an Ethereum-signed transaction.
func IsEthSignatureV(v uint64) bool {
	return v == EthSignatureVBase || v == EthSignatureVBase+1
}

// SignerEth signs canonical Ethereum legacy transactions using EIP-155.
type SignerEth struct {
	signer ethtypes.EIP155Signer
}

func NewSignerEth(chainId *uint256.Int) *SignerEth {
	return &SignerEth{signer: ethtypes.NewEIP155Signer(chainId.ToBig())}
}

func (s *SignerEth) SignSender(tx *Trx, prvBytes bytes.HexBytes) (bytes.HexBytes, error) {
	ethTx, xerr := ethereumLegacyTx(tx)
	if xerr != nil {
		return nil, xerr
	}
	key, err := ethcrypto.ToECDSA(prvBytes)
	if err != nil {
		return nil, err
	}
	sig, err := ethcrypto.Sign(s.signer.Hash(ethTx).Bytes(), key)
	if err != nil {
		return nil, err
	}
	sig[64] += EthSignatureVBase
	tx.Sig = sig
	return sig, nil
}

func (s *SignerEth) VerifySender(tx *Trx) (bytes.HexBytes, bytes.HexBytes, xerrors.XError) {
	ethTx, xerr := ethereumLegacyTx(tx)
	if xerr != nil {
		return nil, nil, xerr
	}
	sig, xerr := ethereumSignature(tx.Sig)
	if xerr != nil {
		return nil, nil, xerr
	}
	pub, err := ethcrypto.SigToPub(s.signer.Hash(ethTx).Bytes(), sig)
	if err != nil {
		return nil, nil, xerrors.ErrInvalidTrxSig.Wrap(err)
	}
	addr := crypto.Pub2Addr(pub)
	if !bytes.Equal(tx.From, addr) {
		return nil, nil, xerrors.ErrInvalidTrxSig.Wrapf("wrong recover address - expected: %v, actual: %v", tx.From, addr)
	}
	return addr, crypto.CompressPubkey(pub), nil
}

func (s *SignerEth) SignPayer(*Trx, bytes.HexBytes) (bytes.HexBytes, error) {
	return nil, xerrors.ErrInvalidTrxSig.Wrapf("Ethereum signatures do not support a payer")
}

func (s *SignerEth) VerifyPayer(*Trx) (bytes.HexBytes, bytes.HexBytes, xerrors.XError) {
	return nil, nil, xerrors.ErrInvalidTrxSig.Wrapf("Ethereum signatures do not support a payer")
}

// EthHash returns the signed Ethereum transaction hash for tx using the chain ID
// from InitSigner, or nil if tx uses another signature format.
func EthHash(tx *Trx) (bytes.HexBytes, xerrors.XError) {
	return signerEth.TxHash(tx)
}

// TxHash returns the signed Ethereum transaction hash for this signer's chain ID,
// or nil for a transaction using another signature format.
func (s *SignerEth) TxHash(tx *Trx) (bytes.HexBytes, xerrors.XError) {
	if len(tx.Sig) != ethcrypto.SignatureLength || !IsEthSignatureV(uint64(tx.Sig[64])) {
		return nil, nil
	}
	ethTx, xerr := ethereumLegacyTx(tx)
	if xerr != nil {
		return nil, xerr
	}
	sig, xerr := ethereumSignature(tx.Sig)
	if xerr != nil {
		return nil, xerr
	}
	if s == nil {
		panic("signer not initialized")
	}
	signed, err := ethTx.WithSignature(s.signer, sig)
	if err != nil {
		return nil, xerrors.ErrInvalidTrxSig.Wrap(err)
	}
	return signed.Hash().Bytes(), nil
}

func ethereumSignature(sig bytes.HexBytes) ([]byte, xerrors.XError) {
	if len(sig) != ethcrypto.SignatureLength || !IsEthSignatureV(uint64(sig[64])) {
		return nil, xerrors.ErrInvalidTrxSig.Wrapf("invalid Ethereum signature format")
	}
	recid := sig[64] - EthSignatureVBase
	r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:64])
	if !ethcrypto.ValidateSignatureValues(recid, r, s, true) {
		return nil, xerrors.ErrInvalidTrxSig.Wrapf("invalid Ethereum signature values")
	}
	normalized := append([]byte(nil), sig...)
	normalized[64] = recid
	return normalized, nil
}

func ethereumLegacyTx(tx *Trx) (*ethtypes.Transaction, xerrors.XError) {
	if tx.Version != 0 || tx.Time != 0 || tx.Payer != nil || tx.PayerSig != nil {
		return nil, xerrors.ErrInvalidTrxSig.Wrapf("non-canonical Ethereum transaction fields")
	}
	if tx.Nonce < 0 || tx.Gas < 0 || tx.GasPrice == nil || tx.Amount == nil {
		return nil, xerrors.ErrInvalidTrxSig.Wrapf("invalid Ethereum transaction quantities")
	}
	var data []byte
	switch tx.Type {
	case TRX_TRANSFER:
		if tx.Payload != nil || len(tx.To) != types.AddrSize {
			return nil, xerrors.ErrInvalidTrxSig.Wrapf("non-canonical Ethereum transfer")
		}
	case TRX_CONTRACT:
		payload, ok := tx.Payload.(*TrxPayloadContract)
		if !ok || payload == nil || len(payload.Data) == 0 {
			return nil, xerrors.ErrInvalidTrxSig.Wrapf("non-canonical Ethereum contract payload")
		}
		data = payload.Data
	default:
		return nil, xerrors.ErrInvalidTrxSig.Wrapf("unsupported Ethereum transaction type")
	}
	var to *common.Address
	if tx.To != nil {
		if len(tx.To) != types.AddrSize || (tx.Type == TRX_CONTRACT && types.IsZeroAddress(tx.To)) {
			return nil, xerrors.ErrInvalidTrxSig.Wrapf("invalid Ethereum transaction recipient")
		}
		addr := common.BytesToAddress(tx.To)
		to = &addr
	}
	return ethtypes.NewTx(&ethtypes.LegacyTx{
		Nonce: uint64(tx.Nonce), GasPrice: tx.GasPrice.ToBig(), Gas: uint64(tx.Gas),
		To: to, Value: tx.Amount.ToBig(), Data: data,
	}), nil
}

var _ ISigner = (*SignerEth)(nil)
