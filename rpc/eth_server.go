package rpc

import (
	"errors"
	"fmt"

	"github.com/beatoz/beatoz-go/cmd/config"
	"github.com/beatoz/beatoz-go/rpc/eth"
	tmcfg "github.com/tendermint/tendermint/config"
	tmlog "github.com/tendermint/tendermint/libs/log"
	tmtypes "github.com/tendermint/tendermint/types"
)

type ethRPCNode interface {
	Config() *tmcfg.Config
	ConfigureRPC() error
	EventBus() *tmtypes.EventBus
}

// PrepareEthRPC binds the optional listeners and ensures their backend is ready.
func PrepareEthRPC(n ethRPCNode, settings config.EthRPCConfig, logger tmlog.Logger) (*eth.Servers, error) {
	httpServer, err := eth.BindHTTPServer(settings)
	if err != nil {
		return nil, err
	}
	if httpServer == nil && settings.WSListenAddress == "" {
		return nil, nil
	}
	servers := &eth.Servers{HTTP: httpServer}
	if settings.WSListenAddress != "" {
		servers.WS, err = eth.BindWSServer(settings, n.EventBus(), logger.With("module", "eth-ws"))
		if err != nil {
			if httpServer != nil {
				err = errors.Join(err, httpServer.Shutdown())
			}
			return nil, err
		}
	}
	if n.Config().RPC.ListenAddress == "" {
		if err := n.ConfigureRPC(); err != nil {
			return nil, errors.Join(fmt.Errorf("configure node RPC for Ethereum RPC: %w", err), servers.Shutdown())
		}
	}
	return servers, nil
}
