package eth

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"math/big"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/common/hexutil"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/holiman/uint256"
	"github.com/tendermint/tendermint/mempool"
	tmrpccore "github.com/tendermint/tendermint/rpc/core"
	tmrpctypes "github.com/tendermint/tendermint/rpc/jsonrpc/types"
)

func ethSendRawTransaction(ctx *tmrpctypes.Context, data []byte) (common.Hash, error) {
	var decoded ethtypes.Transaction
	if err := decoded.UnmarshalBinary(data); err != nil {
		return common.Hash{}, err
	}
	if decoded.Type() != ethtypes.LegacyTxType {
		return common.Hash{}, errors.New("transaction type not supported")
	}
	if !decoded.Protected() {
		return common.Hash{}, errors.New("only replay-protected (EIP-155) transactions allowed over RPC")
	}
	chainIDHex, err := ethChainID(ctx)
	if err != nil {
		return common.Hash{}, err
	}
	chainID, err := hexutil.DecodeBig(chainIDHex)
	if err != nil {
		return common.Hash{}, err
	}
	haveChainID := decoded.ChainId()
	if haveChainID.BitLen() > 256 {
		return common.Hash{}, errors.New("invalid chain id for signer")
	}
	if haveChainID.Cmp(chainID) != 0 {
		return common.Hash{}, fmt.Errorf("invalid chain id for signer: have %s want %s", haveChainID, chainID)
	}
	from, err := ethtypes.Sender(ethtypes.NewEIP155Signer(chainID), &decoded)
	if err != nil {
		return common.Hash{}, errors.New("invalid sender")
	}
	if decoded.Nonce() > math.MaxInt64 {
		return common.Hash{}, errors.New("nonce exceeds int64")
	}
	if decoded.Gas() > math.MaxInt64 {
		return common.Hash{}, errors.New("gas exceeds int64")
	}
	amount, overflow := uint256.FromBig(decoded.Value())
	if overflow {
		return common.Hash{}, errors.New("value exceeds 256 bits")
	}
	gasPrice, overflow := uint256.FromBig(decoded.GasPrice())
	if overflow {
		return common.Hash{}, errors.New("gas price exceeds 256 bits")
	}
	to := decoded.To()
	input := decoded.Data()

	tx := &ctrlertypes.Trx{
		From: from.Bytes(), Nonce: int64(decoded.Nonce()), Gas: int64(decoded.Gas()),
		GasPrice: gasPrice, Amount: amount, Type: ctrlertypes.TRX_TRANSFER,
	}
	if to != nil {
		tx.To = to.Bytes()
	}
	if len(input) != 0 {
		tx.Type = ctrlertypes.TRX_CONTRACT
		tx.Payload = &ctrlertypes.TrxPayloadContract{Data: input}
	}
	v, r, s := decoded.RawSignatureValues()
	recid := new(big.Int).Sub(v, new(big.Int).Lsh(new(big.Int).Set(chainID), 1))
	recid.Sub(recid, big.NewInt(ctrlertypes.EthSignatureVBase))
	// Sender recovery has already validated recid and both signature scalars.
	tx.Sig = make([]byte, 65)
	r.FillBytes(tx.Sig[:32])
	s.FillBytes(tx.Sig[32:64])
	tx.Sig[64] = ctrlertypes.EthSignatureVBase + byte(recid.Uint64())

	hash := decoded.Hash()
	convertedHash, err := ctrlertypes.NewSignerEth(uint256.MustFromBig(chainID)).TxHash(tx)
	if err != nil {
		return common.Hash{}, fmt.Errorf("unsupported Ethereum recipient/data combination (to=%v, has data=%t)", to, len(input) != 0)
	}
	if !bytes.Equal(convertedHash, hash[:]) {
		return common.Hash{}, errors.New("internal error: Ethereum transaction hash mismatch")
	}
	encoded, err := tx.Encode()
	if err != nil {
		return common.Hash{}, err
	}
	result, err := tmrpccore.BroadcastTxSync(ctx, encoded)
	if errors.Is(err, mempool.ErrTxInCache) {
		return common.Hash{}, errors.New("already known")
	}
	if err != nil {
		return common.Hash{}, err
	}
	if result.Code != 0 {
		if result.Log != "" {
			return common.Hash{}, errors.New(result.Log)
		}
		return common.Hash{}, fmt.Errorf("transaction rejected with code %d", result.Code)
	}
	return hash, nil
}
