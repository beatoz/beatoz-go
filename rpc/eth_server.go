package rpc

import (
	"errors"
	"fmt"

	"github.com/beatoz/beatoz-go/cmd/config"
	"github.com/beatoz/beatoz-go/rpc/eth"
	tmcfg "github.com/tendermint/tendermint/config"
)

type ethRPCNode interface {
	Config() *tmcfg.Config
	ConfigureRPC() error
}

// PrepareEthRPC binds the optional listener and ensures that its backend is ready.
func PrepareEthRPC(n ethRPCNode, settings config.EthRPCConfig) (*eth.HTTPServer, error) {
	server, err := eth.BindHTTPServer(settings)
	if err != nil || server == nil {
		return nil, err
	}
	if n.Config().RPC.ListenAddress == "" {
		if err := n.ConfigureRPC(); err != nil {
			return nil, errors.Join(fmt.Errorf("configure node RPC for Ethereum RPC: %w", err), server.Shutdown())
		}
	}
	return server, nil
}
