package types_test

import (
	"encoding/hex"
	"reflect"
	"testing"
	"testing/quick"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
)

func TestEthCallRequest(t *testing.T) {
	req := ctrlertypes.EthCallRequest{
		From:      common.HexToAddress("000102030405060708090a0b0c0d0e0f10111213"),
		To:        common.HexToAddress("202122232425262728292a2b2c2d2e2f30313233"),
		Value:     common.HexToHash("fedcba98765432100123456789abcdef00112233445566778899aabbccddeeff"),
		Gas:       0x0102030405060708,
		BlockTime: 0x12345678,
		Coinbase:  common.HexToAddress("404142434445464748494a4b4c4d4e4f50515253"),
		Data:      []byte{0, 0xde, 0xad, 0xc0, 0xde, 0},
	}
	wire, err := hex.DecodeString("000102030405060708090a0b0c0d0e0f10111213202122232425262728292a2b2c2d2e2f30313233" +
		"fedcba98765432100123456789abcdef00112233445566778899aabbccddeeff01020304050607080000000012345678" +
		"404142434445464748494a4b4c4d4e4f5051525300deadc0de00")
	require.NoError(t, err)
	require.Equal(t, wire, req.Encode())
	decoded, ok := ctrlertypes.DecodeEthCallRequest(wire)
	require.True(t, ok)
	require.Equal(t, &req, decoded)

	require.NoError(t, quick.Check(func(r ctrlertypes.EthCallRequest) bool {
		got, ok := ctrlertypes.DecodeEthCallRequest(r.Encode())
		return ok && reflect.DeepEqual(got, &r)
	}, nil))
}

func TestEthStorageRequest(t *testing.T) {
	req := ctrlertypes.EthStorageRequest{
		Address: common.HexToAddress("000102030405060708090a0b0c0d0e0f10111213"),
		Slot:    common.HexToHash("fedcba98765432100123456789abcdef00112233445566778899aabbccddeeff"),
	}
	wire, err := hex.DecodeString("000102030405060708090a0b0c0d0e0f10111213fedcba98765432100123456789abcdef00112233445566778899aabbccddeeff")
	require.NoError(t, err)
	require.Equal(t, wire, req.Encode())
	decoded, ok := ctrlertypes.DecodeEthStorageRequest(wire)
	require.True(t, ok)
	require.Equal(t, req, decoded)

	require.NoError(t, quick.Check(func(r ctrlertypes.EthStorageRequest) bool {
		got, ok := ctrlertypes.DecodeEthStorageRequest(r.Encode())
		return ok && got == r
	}, nil))
}
