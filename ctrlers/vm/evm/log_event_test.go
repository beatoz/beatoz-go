package evm

import (
	"slices"
	"testing"
	"time"

	"github.com/beatoz/beatoz-go/cmd/config"
	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-sdk-go/web3"
	"github.com/ethereum/go-ethereum/common"
	ethtypes "github.com/ethereum/go-ethereum/core/types"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
	"github.com/tendermint/tendermint/libs/log"
)

func TestLogEventRoundTrip(t *testing.T) {
	cfg := config.DefaultConfig("1")
	cfg.SetRoot(t.TempDir())
	accounts := &acctHandlerMock{}
	ctrler := NewEVMCtrler(cfg, accounts, log.NewNopLogger())
	t.Cleanup(func() { require.NoError(t, ctrler.Close()) })
	block := ctrlertypes.TempBlockContext(cfg.ChainIdHex(), 1, time.Unix(1, 0), govMock, accounts, ctrler, nil, nil, nil)
	_, xerr := ctrler.BeginBlock(block)
	require.NoError(t, xerr)

	create := &ctrlertypes.TrxContext{
		BlockContext: block, Exec: true,
		Tx: web3.NewTrxContract(common.HexToAddress("0x1234").Bytes(), nil, 0, 100_000, new(uint256.Int), new(uint256.Int), nil),
	}
	require.NoError(t, ctrler.ExecuteTrx(create))
	require.Len(t, create.Events, 1)
	require.Equal(t, "evm", create.Events[0].Type)
	require.False(t, ctrlertypes.IsEVMLogEvent(create.Events[0]))

	txHash := common.HexToHash("0x42")
	address := common.BytesToAddress(create.RetData)
	logs := []*ethtypes.Log{
		{Address: address, Topics: []common.Hash{}},
		{
			Address: address,
			Topics:  []common.Hash{common.HexToHash("0xcafe"), common.HexToHash("0xbabe")},
			Data:    []byte{0x00, 0xff},
		},
	}
	ctrler.stateDBWrapper.SetTxContext(txHash, 1)
	for _, entry := range logs {
		ctrler.stateDBWrapper.AddLog(entry)
	}
	events := ctrler.evmLogsToEvent(txHash)
	require.Len(t, events, len(logs))
	for i, event := range events {
		require.True(t, ctrlertypes.IsEVMLogEvent(event))
		got, err := ctrlertypes.DecodeEVMLogEvent(event)
		require.NoError(t, err)
		require.Equal(t, logs[i].Address, got.Address)
		require.Equal(t, logs[i].Topics, got.Topics)
		require.Equal(t, logs[i].Data, got.Data)
	}

	args, err := abiERC20Contract.Pack("", "Token", "TKN")
	require.NoError(t, err)
	input := slices.Concat[[]byte](erc20BuildInfo.Bytecode, args)
	deploy := &ctrlertypes.TrxContext{
		BlockContext: block, Exec: true, TxHash: common.HexToHash("0x43").Bytes(), TxIdx: 2,
		Tx: web3.NewTrxContract(common.HexToAddress("0x5678").Bytes(), nil, 0, 3_000_000, new(uint256.Int), new(uint256.Int), input),
	}
	require.NoError(t, ctrler.ExecuteTrx(deploy))
	require.NotEmpty(t, deploy.Events)
	for _, event := range deploy.Events {
		require.True(t, ctrlertypes.IsEVMLogEvent(event))
		got, err := ctrlertypes.DecodeEVMLogEvent(event)
		require.NoError(t, err)
		require.Equal(t, common.BytesToAddress(deploy.RetData), got.Address)
	}
}
