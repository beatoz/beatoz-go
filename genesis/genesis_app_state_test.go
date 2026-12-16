package genesis

import (
	"testing"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/types"
	"github.com/beatoz/beatoz-go/types/crypto"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
)

func Test_GenesisAppStateHash_InitBinVersion(t *testing.T) {
	appState := &GenesisAppState{
		AssetHolders: []*GenesisAssetHolder{
			{Address: types.RandAddress(), Balance: uint256.NewInt(100)},
			{Address: types.RandAddress(), Balance: uint256.NewInt(200)},
		},
		GovParams: ctrlertypes.DefaultGovParams(),
	}
	legacyHash := func(ga *GenesisAppState) []byte {
		hasher := crypto.DefaultHasher()
		bz, err := ga.GovParams.Encode()
		require.NoError(t, err)
		_, _ = hasher.Write(bz)
		for _, h := range ga.AssetHolders {
			_, _ = hasher.Write(h.Hash())
		}
		return hasher.Sum(nil)
	}

	emptyHash, err := appState.Hash()
	require.NoError(t, err)
	require.Equal(t, legacyHash(appState), emptyHash)

	appState.InitBinVersion = "v2"
	v2Hash, err := appState.Hash()
	require.NoError(t, err)
	require.NotEqual(t, emptyHash, v2Hash)

	appState.InitBinVersion = "v3"
	v3Hash, err := appState.Hash()
	require.NoError(t, err)
	require.NotEqual(t, v2Hash, v3Hash)

	appState.InitBinVersion = "v2"
	again, err := appState.Hash()
	require.NoError(t, err)
	require.Equal(t, v2Hash, again)
}
