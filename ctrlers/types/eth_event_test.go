package types_test

import (
	"testing"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/ethereum/go-ethereum/common"
	"github.com/stretchr/testify/require"
	abcitypes "github.com/tendermint/tendermint/abci/types"
)

func TestEthHashEventAttribute(t *testing.T) {
	hash := common.HexToHash("4c51e9dbb74e07d9292a1da918eb2c82742b0c3779df51dd1ce3ca9b43860e5a")
	require.Equal(t, abcitypes.EventAttribute{
		Key:   []byte("ethhash"),
		Value: []byte("4C51E9DBB74E07D9292A1DA918EB2C82742B0C3779DF51DD1CE3CA9B43860E5A"),
		Index: true,
	}, ctrlertypes.EthHashEventAttribute(hash[:]))
}

func TestTrxContextLastEventOfType(t *testing.T) {
	txThenEVM := []abcitypes.Event{{Type: "tx"}, {Type: "evm"}, {Type: "evm"}}
	for _, tc := range []struct {
		name   string
		events []abcitypes.Event
		typ    string
		want   int
	}{
		{"tx_only", []abcitypes.Event{{Type: "tx"}}, "tx", 0},
		{"evm_after_tx", txThenEVM, "tx", 0},
		{"last_evm", txThenEVM, "evm", 2},
		{"missing_type", txThenEVM, "missing", -1},
		{"empty", nil, "tx", -1},
		{"no_tx", []abcitypes.Event{{Type: "evm"}}, "tx", -1},
		{"multiple_tx", []abcitypes.Event{{Type: "tx"}, {Type: "tx"}, {Type: "evm"}}, "tx", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := &ctrlertypes.TrxContext{Events: tc.events}
			got := ctx.LastEventOfType(tc.typ)
			if tc.want < 0 {
				require.Nil(t, got)
				return
			}
			require.Same(t, &ctx.Events[tc.want], got)
		})
	}
}
