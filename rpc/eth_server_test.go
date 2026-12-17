package rpc

import (
	"errors"
	"net"
	"testing"

	"github.com/beatoz/beatoz-go/cmd/config"
	"github.com/stretchr/testify/require"
	tmcfg "github.com/tendermint/tendermint/config"
)

type testRPCNode struct {
	config *tmcfg.Config
	calls  int
	err    error
}

func (n *testRPCNode) Config() *tmcfg.Config { return n.config }
func (n *testRPCNode) ConfigureRPC() error {
	n.calls++
	return n.err
}

func TestPrepareEthRPCDisabled(t *testing.T) {
	server, err := PrepareEthRPC(nil, config.DefaultEthRPCConfig())
	require.NoError(t, err)
	require.Nil(t, server)
}

func TestPrepareEthRPC(t *testing.T) {
	settings := config.DefaultEthRPCConfig()
	settings.ListenAddress = "tcp://127.0.0.1:0"
	n := &testRPCNode{config: tmcfg.DefaultConfig()}
	server, err := PrepareEthRPC(n, settings)
	require.NoError(t, err)
	require.Zero(t, n.calls)
	t.Cleanup(func() { require.NoError(t, server.Shutdown()) })

	// A bind collision must fail before installing the node's RPC environment.
	settings.ListenAddress = server.Addr().String()
	n.config.RPC.ListenAddress = ""
	other, err := PrepareEthRPC(n, settings)
	var bindErr *net.OpError
	require.ErrorAs(t, err, &bindErr)
	require.Nil(t, other)
	require.Zero(t, n.calls)
	require.NoError(t, server.Shutdown())

	// A backend setup failure must release the reserved address for a retry.
	n.err = errors.New("backend unavailable")
	other, err = PrepareEthRPC(n, settings)
	require.ErrorIs(t, err, n.err)
	require.Nil(t, other)
	require.Equal(t, 1, n.calls)
	n.err = nil
	other, err = PrepareEthRPC(n, settings)
	require.NoError(t, err)
	require.Equal(t, 2, n.calls)
	require.NoError(t, other.Shutdown())
}
