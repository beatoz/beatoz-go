package config

import (
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

func TestEthRPCConfig(t *testing.T) {
	defaults := DefaultConfig().EthRPC
	require.Equal(t, EthRPCConfig{CORSAllowedOrigins: []string{}, MaxOpenConnections: 64}, defaults)
	for _, address := range []string{"", ":8545", "tcp://127.0.0.1:0", "[::1]:8545", "tcp://[fe80::1%en0]:0", "node_0:8545"} {
		settings := defaults
		settings.ListenAddress = address
		require.NoError(t, settings.NormalizeAndValidate(), address)
	}
	for _, address := range []string{"localhost", "tcp://", "localhost:", "tcp://localhost:65536", ":invalid-port", "http://node:80", "node/path:80", "node:80/path", "a,b:80", "node:80,other:81", "::1:80", "[oops]:80", "bad host:80"} {
		settings := defaults
		settings.ListenAddress = address
		require.ErrorContains(t, settings.NormalizeAndValidate(), "eth_rpc.laddr", address)
	}
	for _, cap := range []int{0, -1} {
		settings := defaults
		settings.MaxOpenConnections = cap
		require.ErrorContains(t, settings.NormalizeAndValidate(), "eth_rpc.max_open_connections")
	}
	settings := defaults
	settings.CORSAllowedOrigins = []string{"https://bad\norigin"}
	require.ErrorContains(t, settings.NormalizeAndValidate(), "eth_rpc.cors_allowed_origins")
}

func TestEthRPCConfigRoundTrip(t *testing.T) {
	c := DefaultConfig()
	c.EthRPC = EthRPCConfig{
		ListenAddress: "tcp://[::1]:8545", CORSAllowedOrigins: []string{"chrome-extension://abc", "https://wallet.example"}, MaxOpenConnections: 8,
	}
	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, WriteConfigFile(path, c))
	v := viper.New()
	v.SetConfigFile(path)
	require.NoError(t, v.ReadInConfig())
	var got EthRPCConfig
	require.NoError(t, v.UnmarshalKey("eth_rpc", &got))
	require.Equal(t, c.EthRPC, got)
}
