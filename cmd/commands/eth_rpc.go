package commands

import (
	"net"

	cfg "github.com/beatoz/beatoz-go/cmd/config"
	"github.com/beatoz/beatoz-go/rpc/eth"
	"github.com/spf13/cobra"
	"github.com/tendermint/tendermint/libs/log"
)

func addEthRPCFlags(cmd *cobra.Command) {
	ethDefaults := cfg.DefaultEthRPCConfig()
	cmd.Flags().String("eth_rpc.laddr", ethDefaults.ListenAddress, "Ethereum HTTP listen address (empty disables HTTP)")
	cmd.Flags().StringSlice("eth_rpc.cors_allowed_origins", ethDefaults.CORSAllowedOrigins, "Comma-separated Ethereum RPC CORS origins")
	cmd.Flags().Int("eth_rpc.max_open_connections", ethDefaults.MaxOpenConnections, "Maximum simultaneous Ethereum RPC connections")
	cmd.Flags().String("eth_rpc.ws_laddr", ethDefaults.WSListenAddress, "Ethereum WebSocket listen address (e.g. 127.0.0.1:8546). An empty address disables WebSocket")
	cmd.Flags().StringSlice("eth_rpc.ws_allowed_origins", ethDefaults.WSAllowedOrigins, "Allowed Ethereum WebSocket browser origins")
	cmd.Flags().Int("eth_rpc.ws_max_open_connections", ethDefaults.WSMaxOpenConnections, "Maximum simultaneous Ethereum WebSocket connections")
	cmd.Flags().Int("eth_rpc.ws_max_subscriptions_per_connection", ethDefaults.WSMaxSubscriptionsPerConnection, "Maximum subscriptions per Ethereum WebSocket connection")
}

type ethRPCServer interface {
	ListenAddresses() (net.Addr, net.Addr)
	Serve() error
}

func ethRPCLogger(server ethRPCServer, logger log.Logger) log.Logger {
	httpAddr, wsAddr := server.ListenAddresses()
	if httpAddr != nil {
		logger = logger.With("address", httpAddr)
	}
	if wsAddr != nil {
		logger = logger.With("ws_address", wsAddr)
	}
	return logger
}

func serveEthRPC(server ethRPCServer, logger log.Logger) {
	logger = ethRPCLogger(server, logger)
	logger.Info("Starting Ethereum RPC")
	if err := server.Serve(); err != nil {
		logger.Error("Ethereum RPC server stopped unexpectedly", "error", err)
	}
}

func stopEthRPC(server *eth.Servers, logger log.Logger) {
	if server == nil {
		return
	}
	logger = ethRPCLogger(server, logger)
	logger.Info("Stopping Ethereum RPC")
	if err := server.Shutdown(); err != nil {
		logger.Error("Ethereum RPC shutdown", "error", err)
	}
}
