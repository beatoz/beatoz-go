package node

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/beatoz/beatoz-sdk-go/web3"
	"github.com/stretchr/testify/require"
	abcitypes "github.com/tendermint/tendermint/abci/types"
	"github.com/tendermint/tendermint/libs/log"
)

func TestEthereumQueryErrorLog(t *testing.T) {
	app, _, cleanup := newTestBeatozApp(t, []*web3.Wallet{makeTestWallet(1)})
	defer cleanup()
	var output bytes.Buffer
	app.logger = log.NewTMLogger(&output)

	// Only governance has state at this height. Neither controller has the next height.
	_, height, xerr := app.govCtrler.Commit()
	require.NoError(t, xerr)
	for _, tc := range []struct {
		name, codespace string
		height          int64
	}{
		{"vm", "", height},
		{"gov_params", "gov_params", height + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			query := func(size int) abcitypes.ResponseQuery {
				data := bytes.Repeat([]byte{0xab}, size)
				data[0] = 1
				original := bytes.Clone(data)
				output.Reset()
				resp := app.Query(abcitypes.RequestQuery{Path: "eth_call", Data: data, Height: tc.height})
				require.NotEqual(t, abcitypes.CodeTypeOK, resp.Code)
				require.Equal(t, tc.codespace, resp.Codespace)
				require.Equal(t, original, data)
				if size == 64<<10 {
					t.Logf("%d-byte request logged %d bytes", size, output.Len())
				}
				require.Less(t, output.Len(), 4<<10)
				require.Contains(t, output.String(), "Data:"+fmt.Sprint(original[:min(size, 256)]))
				return resp
			}
			small := query(128)
			for _, size := range []int{256, 64 << 10} {
				resp := query(size)
				require.Equal(t, small.Code, resp.Code)
				require.Equal(t, small.Log, resp.Log)
			}
		})
	}
}
