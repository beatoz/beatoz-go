package rpc

import (
	"errors"
	"net"
	"testing"

	"github.com/beatoz/beatoz-go/cmd/config"
	"github.com/stretchr/testify/require"
	tmcfg "github.com/tendermint/tendermint/config"
	tmlog "github.com/tendermint/tendermint/libs/log"
	tmtypes "github.com/tendermint/tendermint/types"
)

type testRPCNode struct {
	bus    *tmtypes.EventBus
	config *tmcfg.Config
	calls  int
	err    error
}

func (n *testRPCNode) EventBus() *tmtypes.EventBus { return n.bus }
func (n *testRPCNode) Config() *tmcfg.Config       { return n.config }
func (n *testRPCNode) ConfigureRPC() error {
	n.calls++
	return n.err
}

func TestPrepareEthRPCDisabled(t *testing.T) {
	server, err := PrepareEthRPC(nil, config.DefaultEthRPCConfig(), nil)
	require.NoError(t, err)
	require.Nil(t, server)
}

func TestPrepareEthRPC(t *testing.T) {
	settings := config.EthRPCConfig{ListenAddress: "tcp://127.0.0.1:0", MaxOpenConnections: 1}
	logger := tmlog.NewNopLogger()
	n := &testRPCNode{config: tmcfg.DefaultConfig()}
	server, err := PrepareEthRPC(n, settings, logger)
	require.NoError(t, err)
	require.Zero(t, n.calls)
	t.Cleanup(func() { require.NoError(t, server.Shutdown()) })

	// A bind collision must fail before installing the node's RPC environment.
	httpAddr, wsAddr := server.ListenAddresses()
	require.Nil(t, wsAddr)
	settings.ListenAddress = httpAddr.String()
	n.config.RPC.ListenAddress = ""
	other, err := PrepareEthRPC(n, settings, logger)
	var bindErr *net.OpError
	require.ErrorAs(t, err, &bindErr)
	require.Nil(t, other)
	require.Zero(t, n.calls)
	require.NoError(t, server.Shutdown())

	// A backend setup failure must release the reserved address for a retry.
	n.err = errors.New("backend unavailable")
	other, err = PrepareEthRPC(n, settings, logger)
	require.ErrorIs(t, err, n.err)
	require.Nil(t, other)
	require.Equal(t, 1, n.calls)
	n.err = nil
	other, err = PrepareEthRPC(n, settings, logger)
	require.NoError(t, err)
	require.Equal(t, 2, n.calls)
	require.NoError(t, other.Shutdown())
}

func TestPrepareWebSocketListeners(t *testing.T) {
	bus := tmtypes.NewEventBus()
	require.NoError(t, bus.Start())
	t.Cleanup(func() { require.NoError(t, bus.Stop()) })
	logger := tmlog.NewNopLogger()
	n := &testRPCNode{config: tmcfg.DefaultConfig(), bus: bus}
	settings := config.DefaultEthRPCConfig()
	settings.WSListenAddress = "127.0.0.1:0"
	wsOnly, err := PrepareEthRPC(n, settings, logger)
	require.NoError(t, err)
	require.Nil(t, wsOnly.HTTP)
	require.Equal(t, 1, bus.NumClients())
	httpAddr, wsAddr := wsOnly.ListenAddresses()
	require.Nil(t, httpAddr)
	settings.WSListenAddress = wsAddr.String()
	reserved, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	settings.ListenAddress = reserved.Addr().String()
	require.NoError(t, reserved.Close())
	_, err = PrepareEthRPC(n, settings, logger)
	require.ErrorContains(t, err, "eth_rpc.ws_laddr")
	require.NoError(t, wsOnly.Shutdown())
	// Retrying on the same two ports also checks rollback of the first bind.
	n.config.RPC.ListenAddress = ""
	n.err = errors.New("backend unavailable")
	_, err = PrepareEthRPC(n, settings, logger)
	require.ErrorIs(t, err, n.err)
	require.Zero(t, bus.NumClients())
	n.err = nil
	both, err := PrepareEthRPC(n, settings, logger)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- both.Serve() }()
	require.NoError(t, both.Shutdown())
	require.NoError(t, <-done)
	require.Zero(t, bus.NumClients())
}
