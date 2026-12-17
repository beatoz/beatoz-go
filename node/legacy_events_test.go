package node

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"testing"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-sdk-go/web3"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
	abcitypes "github.com/tendermint/tendermint/abci/types"
	tmproto "github.com/tendermint/tendermint/proto/tendermint/types"
)

func TestLegacyTransactionEventVectors(t *testing.T) {
	// Captured from the transaction event responses before EthSig was added.
	vectors := map[int64][2][2]string{
		194_849: {
			{"12384b24962913ed81332df95146d778fbef40da0baf33c7f269281aeb5ceb6d", "84f3884a016b99e5e4300521008df0b5bcb3d8294c646138e6b440fdc3a3f1d0"},
			{"cf84fa54ec8fb0347480aa7d272ddbbe8df74a7055dfc2dffff350891b647ae8", "ab0cc434b2a72d954fa59bdcffe13b23f573b0c503bbbb4029651d42a15e892a"},
		},
		194_850: {
			{"f02ec871fbd6275a725d6a1405f773eae932d6c7f652688de3c8938e8815a242", "804fca494e85f64cb1fd3eb8dacd8ad2a56df4a6acf1972ac335a0a34647804f"},
			{"", "74234e98afe7498fb5daf1f36ac2d78acc339464f950703b8c019892f982b90b"},
		},
		1_000_000: {
			{"53a582b695aba25b8047c47d44be6bf4e0677385ee8f712911129c4842439c91", "804fca494e85f64cb1fd3eb8dacd8ad2a56df4a6acf1972ac335a0a34647804f"},
			{"", "74234e98afe7498fb5daf1f36ac2d78acc339464f950703b8c019892f982b90b"},
		},
	}
	for _, height := range []int64{194_849, 194_850, 999_999, 1_000_000, math.MaxInt64 - 1, math.MaxInt64} {
		for _, version := range []int{0, 1} {
			for _, fail := range []bool{false, true} {
				t.Run(fmt.Sprintf("height_%d/v%d/failure_%t", height, version, fail), func(t *testing.T) {
					wallets := []*web3.Wallet{makeTestWallet(1), makeTestWallet(2)}
					app, _, cleanup := newTestBeatozApp(t, wallets)
					defer cleanup()
					app.BeginBlock(abcitypes.RequestBeginBlock{Header: tmproto.Header{
						Height: 2, ChainID: app.lastBlockCtx.ChainID(),
					}})
					id := uint256.MustFromHex("0xbea701")
					ctrlertypes.InitSigner(id)
					app.currBlockCtx.SetChainID(id.Hex())
					app.currBlockCtx.SetHeight(height)
					tx := &ctrlertypes.Trx{
						From: wallets[0].Address(), To: wallets[1].Address(),
						Amount: uint256.NewInt(1), Gas: app.govCtrler.MinTrxGas(),
						GasPrice: app.govCtrler.GasPrice(), Type: ctrlertypes.TRX_TRANSFER,
					}
					if fail {
						tx.Nonce = 1
					}
					var signer ctrlertypes.ISigner = ctrlertypes.NewSignerV0(id)
					if version == 1 {
						signer = ctrlertypes.NewSignerV1(id)
					}
					key := make([]byte, 32)
					key[31] = 1
					_, err := signer.SignSender(tx, key)
					require.NoError(t, err)
					bz, err := tx.Encode()
					require.NoError(t, err)
					ctx, xerr := ctrlertypes.NewTrxContext(bz, app.currBlockCtx, true)
					require.NoError(t, xerr)
					resp := app.asyncExecTrxContext(ctx)
					require.Equal(t, fail, resp.Code != abcitypes.CodeTypeOK)
					for _, event := range resp.Events {
						for _, attr := range event.Attributes {
							require.NotEqual(t, "ethhash", string(attr.Key))
						}
					}
					events, err := json.Marshal(resp.Events)
					require.NoError(t, err)
					vectorHeight := height
					if height > 1_000_000 {
						vectorHeight = 1_000_000
					} else if height == 999_999 {
						vectorHeight = 194_850
					}
					result := 0
					if fail {
						result = 1
					}
					want := vectors[vectorHeight][result]
					require.Equal(t, want[0], fmt.Sprintf("%x", resp.Data))
					require.Equal(t, want[1], fmt.Sprintf("%x", sha256.Sum256(events)))
				})
			}
		}
	}
}
