package types_test

import (
	"testing"

	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/stretchr/testify/require"
	abci "github.com/tendermint/tendermint/abci/types"
)

func TestDecodeEVMLogEvent(t *testing.T) {
	attr := func(key, value string) abci.EventAttribute {
		return abci.EventAttribute{Key: []byte(key), Value: []byte(value)}
	}
	evm := func(attrs ...abci.EventAttribute) abci.Event {
		return abci.Event{Type: "evm", Attributes: attrs}
	}
	address := common.HexToAddress("0x1234")
	first, second := common.HexToHash("0xcafe"), common.HexToHash("0xbabe")
	addr := attr("contractAddress", address.Hex()[2:])
	topic0 := attr("topic.0", first.Hex()[2:])
	topic1 := attr("topic.1", second.Hex()[2:])
	data := attr("data", "00ff")

	for _, tc := range []struct {
		name  string
		event abci.Event
		isLog bool
		want  *ethtypes.Log
		err   string
	}{
		{"topics and data", evm(addr, topic1, data, topic0), true,
			&ethtypes.Log{Address: address, Topics: []common.Hash{first, second}, Data: []byte{0x00, 0xff}}, ""},
		{"without data", evm(addr, attr("blockNumber", "1")), true,
			&ethtypes.Log{Address: address, Topics: []common.Hash{}}, ""},
		{"deployment marker", evm(addr), false, nil, ""},
		{"non-evm", abci.Event{Type: "tx", Attributes: []abci.EventAttribute{addr, data}}, false, nil, ""},
		{"non-hex address", evm(attr("contractAddress", "zz"), data), true, nil, "invalid or duplicate contractAddress"},
		{"short address", evm(attr("contractAddress", "00"), data), true, nil, "invalid or duplicate contractAddress"},
		{"duplicate address", evm(addr, addr), true, nil, "invalid or duplicate contractAddress"},
		{"invalid data", evm(addr, attr("data", "zz")), true, nil, "invalid or duplicate data"},
		{"duplicate data", evm(addr, data, data), true, nil, "invalid or duplicate data"},
		{"nonnumeric index", evm(addr, attr("topic.x", first.Hex()[2:])), true, nil, `invalid topic index "x"`},
		{"leading zero", evm(addr, attr("topic.00", first.Hex()[2:])), true, nil, `invalid topic index "00"`},
		{"negative index", evm(addr, attr("topic.-1", first.Hex()[2:])), true, nil, `invalid topic index "-1"`},
		{"non-hex topic", evm(addr, attr("topic.0", "zz")), true, nil, "invalid topic.0"},
		{"short topic", evm(addr, attr("topic.0", "00")), true, nil, "invalid topic.0"},
		{"duplicate topic", evm(addr, topic0, topic0), true, nil, "duplicate topic.0"},
		{"topic gap", evm(addr, topic0, attr("topic.2", second.Hex()[2:])), true, nil, "missing topic.1"},
		{"missing address", evm(data), true, nil, "missing contractAddress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.isLog, ctrlertypes.IsEVMLogEvent(tc.event))
			if !tc.isLog {
				return
			}
			got, err := ctrlertypes.DecodeEVMLogEvent(tc.event)
			if tc.err != "" {
				require.EqualError(t, err, tc.err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
		})
	}
}
