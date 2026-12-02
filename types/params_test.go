package types

import (
	"testing"

	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func Test_ForkBlocks(t *testing.T) {
	chainId := uint256.MustFromHex("0xbea701")

	require.False(t, IsBTIP27(chainId.Hex(), 0))
	require.False(t, IsBTIP27(chainId.Hex(), 100))
	require.True(t, IsBTIP27(chainId.Hex(), 194_850))
	require.True(t, IsBTIP27(chainId.Hex(), 200_000))

	require.False(t, IsBTIP45(chainId.Hex(), 999_999))
	require.True(t, IsBTIP45(chainId.Hex(), 1_000_000))
	require.True(t, IsBTIP45(chainId.Hex(), 1_000_001))
	require.True(t, IsBTIP45("0xbea700", 0))
	require.True(t, IsBTIP45("0xbea702", 0))
	require.True(t, IsBTIP45("0xabc", 0))

	require.False(t, IsBTIP48(chainId.Hex(), 999_999))
	require.True(t, IsBTIP48(chainId.Hex(), 1_000_000))
	require.True(t, IsBTIP48(chainId.Hex(), 1_000_001))
	require.True(t, IsBTIP48("0xbea700", 0))
	require.True(t, IsBTIP48("0xbea702", 0))
	require.True(t, IsBTIP48("0xabc", 0))

	require.False(t, IsBTIP60(chainId.Hex(), 999_999))
	require.True(t, IsBTIP60(chainId.Hex(), 1_000_000))
	require.True(t, IsBTIP60(chainId.Hex(), 1_000_001))
	require.True(t, IsBTIP60("0xbea700", 0))
	require.True(t, IsBTIP60("0xbea702", 0))
	require.True(t, IsBTIP60("0xabc", 0))

	require.False(t, IsBTIP61(chainId.Hex(), 999_999))
	require.True(t, IsBTIP61(chainId.Hex(), 1_000_000))
	require.True(t, IsBTIP61(chainId.Hex(), 1_000_001))
	require.True(t, IsBTIP61("0xbea700", 0))
	require.True(t, IsBTIP61("0xbea702", 0))
	require.True(t, IsBTIP61("0xabc", 0))

	require.False(t, IsBTIP63(chainId.Hex(), 999_999))
	require.True(t, IsBTIP63(chainId.Hex(), 1_000_000))
	require.True(t, IsBTIP63(chainId.Hex(), 1_000_001))
	require.True(t, IsBTIP63("0xbea700", 0))
	require.True(t, IsBTIP63("0xbea702", 0))
	require.True(t, IsBTIP63("0xabc", 0))

	require.False(t, IsBTIP64(chainId.Hex(), 999_999))
	require.True(t, IsBTIP64(chainId.Hex(), 1_000_000))
	require.True(t, IsBTIP64(chainId.Hex(), 1_000_001))
	require.True(t, IsBTIP64("0xbea700", 0))
	require.True(t, IsBTIP64("0xbea702", 0))
	require.True(t, IsBTIP64("0xabc", 0))
}
