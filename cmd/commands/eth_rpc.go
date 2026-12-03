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
	cmd.Flags().String("eth_rpc.laddr", ethDefaults.ListenAddress, "Ethereum RPC listen address (empty disables the server)")
	cmd.Flags().StringSlice("eth_rpc.cors_allowed_origins", ethDefaults.CORSAllowedOrigins, "Comma-separated Ethereum RPC CORS origins")
	cmd.Flags().Int("eth_rpc.max_open_connections", ethDefaults.MaxOpenConnections, "Maximum simultaneous Ethereum RPC connections")
}

type ethRPCServer interface {
	Addr() net.Addr
	Serve() error
}

func serveEthRPC(server ethRPCServer, logger log.Logger) {
	logger.Info("eth rpc: listening on " + server.Addr().String())
	if err := server.Serve(); err != nil {
		logger.Error("Ethereum RPC server stopped unexpectedly", "address", server.Addr(), "error", err)
	}
}

func stopEthRPC(server *eth.HTTPServer, logger log.Logger) {
	if server == nil {
		return
	}
	logger.Info("Stopping Ethereum RPC", "address", server.Addr())
	if err := server.Shutdown(); err != nil {
		logger.Error("Ethereum RPC shutdown", "error", err)
	}
}
