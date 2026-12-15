package types

import (
	"encoding/binary"

	"github.com/ethereum/go-ethereum/common"
)

const (
	// GovParamsCodespace identifies ABCI errors from governance parameter queries.
	GovParamsCodespace = "gov_params"
	// MaxEthRevertDataBytes bounds the raw revert data returned by an Ethereum query.
	MaxEthRevertDataBytes = 16 << 10
	// MaxEthRevertReasonBytes bounds the decoded revert reason included in an RPC error.
	MaxEthRevertReasonBytes = 1024
	// MaxEthVMErrorMessageBytes bounds the VM error text returned by an Ethereum query.
	MaxEthVMErrorMessageBytes = 1024
	// EthRevertDataLimitMessage identifies a revert whose data exceeded the query limit.
	EthRevertDataLimitMessage = "execution reverted: revert data exceeds 16384 bytes"
)

// EthCallRequest is the ABCI payload for eth_call and eth_estimateGas.
type EthCallRequest struct {
	From, To  common.Address
	Value     [32]byte
	Gas       uint64
	BlockTime int64
	Coinbase  common.Address
	Data      []byte
}

const (
	callToOffset       = common.AddressLength
	callValueOffset    = callToOffset + common.AddressLength
	callGasOffset      = callValueOffset + 32
	callTimeOffset     = callGasOffset + 8
	callCoinbaseOffset = callTimeOffset + 8
	callDataOffset     = callCoinbaseOffset + common.AddressLength
)

func (r *EthCallRequest) Encode() []byte {
	b := make([]byte, callDataOffset+len(r.Data))
	copy(b[:callToOffset], r.From[:])
	copy(b[callToOffset:callValueOffset], r.To[:])
	copy(b[callValueOffset:callGasOffset], r.Value[:])
	binary.BigEndian.PutUint64(b[callGasOffset:callTimeOffset], r.Gas)
	binary.BigEndian.PutUint64(b[callTimeOffset:callCoinbaseOffset], uint64(r.BlockTime))
	copy(b[callCoinbaseOffset:callDataOffset], r.Coinbase[:])
	copy(b[callDataOffset:], r.Data)
	return b
}

func DecodeEthCallRequest(b []byte) (*EthCallRequest, bool) {
	if len(b) < callDataOffset {
		return nil, false
	}
	return &EthCallRequest{
		From:      common.Address(b[:callToOffset]),
		To:        common.Address(b[callToOffset:callValueOffset]),
		Value:     [32]byte(b[callValueOffset:callGasOffset]),
		Gas:       binary.BigEndian.Uint64(b[callGasOffset:callTimeOffset]),
		BlockTime: int64(binary.BigEndian.Uint64(b[callTimeOffset:callCoinbaseOffset])),
		Coinbase:  common.Address(b[callCoinbaseOffset:callDataOffset]),
		Data:      b[callDataOffset:],
	}, true
}

type EthGasLimits struct {
	BlockGasLimit   int64
	MinTrxGas       int64
	MissingGasPrice bool
}

// EthStorageRequest is the ABCI payload for eth_getStorageAt.
type EthStorageRequest struct {
	Address common.Address
	Slot    common.Hash
}

func (r EthStorageRequest) Encode() []byte {
	return append(r.Address[:], r.Slot[:]...)
}

func DecodeEthStorageRequest(b []byte) (EthStorageRequest, bool) {
	if len(b) != common.AddressLength+common.HashLength {
		return EthStorageRequest{}, false
	}
	return EthStorageRequest{
		Address: common.Address(b[:common.AddressLength]),
		Slot:    common.Hash(b[common.AddressLength:]),
	}, true
}
