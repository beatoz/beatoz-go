package types

import (
	"math"
	"testing"

	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func TestIsEthSignatureVRejectsWideValues(t *testing.T) {
	for _, v := range []uint64{256 + 35, 256 + 36, math.MaxUint64} {
		require.False(t, IsEthSignatureV(v), "v=%d", v)
	}
}

func TestGetSignerRequiresAllSignersInitialized(t *testing.T) {
	v0, v1, eth := signerV0, signerV1, signerEth
	t.Cleanup(func() { signerV0, signerV1, signerEth = v0, v1, eth })
	InitSigner(uint256.NewInt(1234))
	signerEth = nil
	for _, v := range []byte{0, 1, 27, 28, EthSignatureVBase, EthSignatureVBase + 1} {
		require.PanicsWithValue(t, "signer not initialized", func() { _, _ = getSigner(v) })
	}
}
