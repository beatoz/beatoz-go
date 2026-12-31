package config

import (
	"path/filepath"
	"testing"

	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
)

func TestEthRPCConfig(t *testing.T) {
	defaults := DefaultConfig().EthRPC
	require.Equal(t, EthRPCConfig{CORSAllowedOrigins: []string{}, MaxOpenConnections: 64, WSAllowedOrigins: []string{}, WSMaxOpenConnections: 100, WSMaxSubscriptionsPerConnection: 100}, defaults)
	for _, address := range []string{"", ":8545", "tcp://127.0.0.1:0", "[::1]:8545", "tcp://[fe80::1%en0]:0", "node_0:8545"} {
		settings := defaults
		settings.WSListenAddress = address
		settings.ListenAddress = address
		require.NoError(t, settings.NormalizeAndValidate(), address)
	}
	for _, address := range []string{"localhost", "tcp://", "localhost:", "tcp://localhost:65536", ":invalid-port", "http://node:80", "node/path:80", "node:80/path", "a,b:80", "node:80,other:81", "::1:80", "[oops]:80", "bad host:80"} {
		settings := defaults
		settings.ListenAddress = address
		require.ErrorContains(t, settings.NormalizeAndValidate(), "eth_rpc.laddr", address)
		settings.ListenAddress, settings.WSListenAddress = "", address
		require.ErrorContains(t, settings.NormalizeAndValidate(), "eth_rpc.ws_laddr", address)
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

func TestEthRPCWebSocketOriginValidation(t *testing.T) {
	settings := DefaultEthRPCConfig()
	settings.ListenAddress = ":8545"
	settings.WSAllowedOrigins = []string{"https://bad\norigin"}
	require.NoError(t, settings.NormalizeAndValidate())
	require.Equal(t, []string{"https://bad\norigin"}, settings.WSAllowedOrigins)

	settings.WSListenAddress = ":8546"
	require.ErrorContains(t, settings.NormalizeAndValidate(), "eth_rpc.ws_allowed_origins")
}

func TestEthRPCOriginValidationPreservesListsOnError(t *testing.T) {
	for _, tc := range []struct {
		key        string
		wsAddress  string
		corsOrigin string
		wsOrigin   string
	}{
		{"cors_allowed_origins", "", "https://bad\norigin", " https://ws.example "},
		{"ws_allowed_origins", ":8546", " https://cors.example ", "https://bad\norigin"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			settings := DefaultEthRPCConfig()
			settings.WSListenAddress = tc.wsAddress
			settings.CORSAllowedOrigins = []string{tc.corsOrigin}
			settings.WSAllowedOrigins = []string{tc.wsOrigin}
			for attempt := 0; attempt < 2; attempt++ {
				require.ErrorContains(t, settings.NormalizeAndValidate(), "eth_rpc."+tc.key)
				require.Equal(t, []string{tc.corsOrigin}, settings.CORSAllowedOrigins)
				require.Equal(t, []string{tc.wsOrigin}, settings.WSAllowedOrigins)
			}
		})
	}
}

func TestEthRPCConfigRoundTrip(t *testing.T) {
	c := DefaultConfig()
	c.EthRPC = EthRPCConfig{
		WSListenAddress: ":8546", WSAllowedOrigins: []string{"https://example.org"}, WSMaxOpenConnections: 3, WSMaxSubscriptionsPerConnection: 2,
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
