package commands

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	cfg "github.com/beatoz/beatoz-go/cmd/config"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	tmcfg "github.com/tendermint/tendermint/config"
	"github.com/tendermint/tendermint/libs/cli"
	tmlog "github.com/tendermint/tendermint/libs/log"
	tmnode "github.com/tendermint/tendermint/node"
	tmtypes "github.com/tendermint/tendermint/types"
)

func ethCommandHome(t *testing.T, toml string) string {
	t.Helper()
	savedConfig, savedLogger, savedParams := rootConfig, logger, initParams
	savedHash, savedFeeder := genesisHash, privValSecretFeederAddr
	viper.Reset()
	t.Cleanup(func() {
		viper.Reset()
		rootConfig, logger, initParams = savedConfig, savedLogger, savedParams
		genesisHash, privValSecretFeederAddr = savedHash, savedFeeder
	})
	rootConfig, logger, initParams = cfg.DefaultConfig(), tmlog.NewNopLogger(), DefaultInitParams()
	for _, key := range []string{
		"LADDR", "CORS", "CORS_ALLOWED_ORIGINS", "MAX_OPEN_CONNECTIONS",
		"WS_LADDR", "WS_ALLOWED_ORIGINS", "WS_MAX_OPEN_CONNECTIONS", "WS_MAX_SUBSCRIPTIONS_PER_CONNECTION",
	} {
		t.Setenv("BEATOZ_ETH_RPC_"+key, "")
	}

	home := t.TempDir()
	dir := filepath.Join(home, "config")
	require.NoError(t, os.Mkdir(dir, 0700))
	if toml != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "config.toml"), []byte(toml), 0600))
	}
	return home
}

func TestEthRPCStartConfig(t *testing.T) {
	t.Setenv("BEATOZHOME", "")
	t.Setenv("BEATOZ_HOME", "")
	const oldConfig = "moniker = 'old'\n"
	const section = "[eth_rpc]\nladdr = ':1234'\ncors_allowed_origins = ['https://file']\nmax_open_connections = 8\n"
	const wsSettings = "ws_laddr = ':1235'\nws_allowed_origins = ['https://file']\nws_max_open_connections = 4\nws_max_subscriptions_per_connection = 5\n"
	const corsEnv = " https://wallet.example, ,\tchrome-extension://abc,\n* ,"
	origins := []string{"https://wallet.example", "chrome-extension://abc", "*"}
	for _, tt := range []struct {
		name, toml, address, cors, alias, cap string
		wsEnv                                 bool
		flags                                 []string
		want                                  cfg.EthRPCConfig
		badSetting                            string
	}{
		{name: "old TOML", toml: oldConfig, want: cfg.DefaultEthRPCConfig()},
		{name: "env only", toml: oldConfig, address: ":8545", cors: corsEnv, cap: "7", wsEnv: true,
			want: cfg.EthRPCConfig{
				ListenAddress:                   ":8545",
				CORSAllowedOrigins:              origins,
				MaxOpenConnections:              7,
				WSListenAddress:                 ":8546",
				WSAllowedOrigins:                []string{"https://ws-one", "https://ws-two"},
				WSMaxOpenConnections:            11,
				WSMaxSubscriptionsPerConnection: 12,
			}},
		{name: "legacy CORS alone is ignored", toml: oldConfig, alias: "https://legacy.example",
			want: cfg.EthRPCConfig{CORSAllowedOrigins: []string{}, MaxOpenConnections: 64}},
		{name: "TOML", toml: section, want: cfg.EthRPCConfig{ListenAddress: ":1234", CORSAllowedOrigins: []string{"https://file"}, MaxOpenConnections: 8}},
		{name: "env over TOML", toml: section + wsSettings, address: "tcp://[::1]:0", cors: corsEnv, cap: "7", wsEnv: true,
			want: cfg.EthRPCConfig{
				ListenAddress:                   "tcp://[::1]:0",
				CORSAllowedOrigins:              origins,
				MaxOpenConnections:              7,
				WSListenAddress:                 ":8546",
				WSAllowedOrigins:                []string{"https://ws-one", "https://ws-two"},
				WSMaxOpenConnections:            11,
				WSMaxSubscriptionsPerConnection: 12,
			}},
		{name: "flags over env", toml: section + wsSettings, address: ":2", cors: "*", cap: "9", wsEnv: true,
			flags: []string{"--eth_rpc.laddr=", "--eth_rpc.cors_allowed_origins= https://one,https://two", "--eth_rpc.max_open_connections=1",
				"--eth_rpc.ws_laddr=:9001", "--eth_rpc.ws_allowed_origins=https://flag", "--eth_rpc.ws_max_open_connections=2", "--eth_rpc.ws_max_subscriptions_per_connection=3"},
			want: cfg.EthRPCConfig{
				CORSAllowedOrigins:              []string{"https://one", "https://two"},
				MaxOpenConnections:              1,
				WSListenAddress:                 ":9001",
				WSAllowedOrigins:                []string{"https://flag"},
				WSMaxOpenConnections:            2,
				WSMaxSubscriptionsPerConnection: 3,
			}},
		{name: "empty CORS flag", toml: section, cors: "*", flags: []string{"--eth_rpc.cors_allowed_origins="},
			want: cfg.EthRPCConfig{ListenAddress: ":1234", CORSAllowedOrigins: []string{}, MaxOpenConnections: 8}},
		{name: "WebSocket flags", toml: oldConfig, flags: []string{"--eth_rpc.ws_laddr=:8546", "--eth_rpc.ws_allowed_origins=https://one,*", "--eth_rpc.ws_max_open_connections=3", "--eth_rpc.ws_max_subscriptions_per_connection=2"},
			want: cfg.EthRPCConfig{CORSAllowedOrigins: []string{}, MaxOpenConnections: 64, WSListenAddress: ":8546", WSAllowedOrigins: []string{"https://one", "*"}, WSMaxOpenConnections: 3, WSMaxSubscriptionsPerConnection: 2}},
		{name: "bad WebSocket cap", flags: []string{"--eth_rpc.ws_laddr=:8546", "--eth_rpc.ws_max_open_connections=0"}, badSetting: "eth_rpc.ws_max_open_connections"},
		{name: "bad subscription cap", flags: []string{"--eth_rpc.ws_laddr=:8546", "--eth_rpc.ws_max_subscriptions_per_connection=-1"}, badSetting: "eth_rpc.ws_max_subscriptions_per_connection"},
		{name: "bad address", address: "missing-port", badSetting: "eth_rpc.laddr"},
		{name: "bad cap while disabled", cap: "0", badSetting: "eth_rpc.max_open_connections"},
		{name: "malformed cap", cap: "invalid", badSetting: "eth_rpc.max_open_connections"},
	} {
		for _, command := range []string{"start", "run"} {
			t.Run(command+"/"+tt.name, func(t *testing.T) {
				home := ethCommandHome(t, tt.toml)
				t.Setenv("BEATOZ_ETH_RPC_LADDR", tt.address)
				t.Setenv("BEATOZ_ETH_RPC_CORS", tt.alias)
				t.Setenv("BEATOZ_ETH_RPC_CORS_ALLOWED_ORIGINS", tt.cors)
				t.Setenv("BEATOZ_ETH_RPC_MAX_OPEN_CONNECTIONS", tt.cap)
				if tt.wsEnv {
					t.Setenv("BEATOZ_ETH_RPC_WS_LADDR", ":8546")
					t.Setenv("BEATOZ_ETH_RPC_WS_ALLOWED_ORIGINS", "https://ws-one,https://ws-two")
					t.Setenv("BEATOZ_ETH_RPC_WS_MAX_OPEN_CONNECTIONS", "11")
					t.Setenv("BEATOZ_ETH_RPC_WS_MAX_SUBSCRIPTIONS_PER_CONNECTION", "12")
				}
				t.Setenv("BEATOZ_VALIDATOR_SECRET", "test-secret")

				stop := errors.New("provider reached")
				root := testRootCmd()
				root.AddCommand(NewRunNodeCmd(func(c *cfg.Config, secret []byte, _ tmlog.Logger) (*tmnode.Node, error) {
					want := tt.want
					if want.WSAllowedOrigins == nil {
						want.WSAllowedOrigins = []string{}
						want.WSMaxOpenConnections, want.WSMaxSubscriptionsPerConnection = 100, 100
					}
					require.Equal(t, want, c.EthRPC)
					return nil, stop
				}))
				// Invalid settings must fail even before the missing genesis file is opened.
				if tt.badSetting == "" {
					require.NoError(t, os.WriteFile(filepath.Join(home, "config", "genesis.json"), []byte(`{"chain_id":"1"}`), 0600))
				}
				cli.PrepareBaseCmd(root, "BEATOZ", home)
				root.SilenceUsage, root.SilenceErrors = true, true
				root.SetArgs(append([]string{command}, tt.flags...))
				err := root.Execute()
				if tt.badSetting != "" {
					require.ErrorContains(t, err, tt.badSetting)
				} else {
					require.ErrorIs(t, err, stop)
				}
			})
		}
	}
}

func TestEthRPCInitWithEnv(t *testing.T) {
	for _, toml := range []string{"", "[eth_rpc]\nladdr = ':8545'\ncors_allowed_origins = ['*']\nmax_open_connections = 1\n"} {
		home := ethCommandHome(t, toml)
		t.Setenv("BEATOZ_ETH_RPC_LADDR", ":9000")
		t.Setenv("BEATOZ_ETH_RPC_CORS_ALLOWED_ORIGINS", "*")
		t.Setenv("BEATOZ_ETH_RPC_MAX_OPEN_CONNECTIONS", "3")
		t.Setenv("BEATOZ_VALIDATOR_SECRET", "test-secret")
		t.Setenv("BEATOZ_HOLDER_SECRET", "test-secret")
		root := testRootCmd()
		root.AddCommand(NewInitFilesCmd())
		cli.PrepareBaseCmd(root, "BEATOZ", home)
		root.SetArgs([]string{"init", "--home", home, "--chain_id", "1", "--holders", "1"})
		require.NoError(t, root.Execute())

		v := viper.New()
		v.SetConfigFile(filepath.Join(home, "config", "config.toml"))
		require.NoError(t, v.ReadInConfig())
		require.Equal(t, "", v.Get("eth_rpc.laddr"))
		require.Empty(t, v.Get("eth_rpc.cors_allowed_origins"))
		require.Equal(t, 64, v.GetInt("eth_rpc.max_open_connections"))
		require.Equal(t, "", v.Get("eth_rpc.ws_laddr"))
		require.Empty(t, v.Get("eth_rpc.ws_allowed_origins"))
		require.Equal(t, 100, v.GetInt("eth_rpc.ws_max_open_connections"))
		require.Equal(t, 100, v.GetInt("eth_rpc.ws_max_subscriptions_per_connection"))
	}
}

type failingEthRPCServer struct{}

func (failingEthRPCServer) ListenAddresses() (net.Addr, net.Addr) {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8545}, &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8546}
}

func (failingEthRPCServer) Serve() error { return errors.New("accept failed") }

func TestServeEthRPCLogsFailure(t *testing.T) {
	var output strings.Builder
	serveEthRPC(failingEthRPCServer{}, tmlog.NewTMJSONLoggerNoTS(&output))

	lines := strings.Split(strings.TrimSpace(output.String()), "\n")
	require.Len(t, lines, 2)
	require.JSONEq(t, `{"level":"info","_msg":"Starting Ethereum RPC","address":"127.0.0.1:8545","ws_address":"127.0.0.1:8546"}`, lines[0])
	require.JSONEq(t, `{"level":"error","_msg":"Ethereum RPC server stopped unexpectedly","address":"127.0.0.1:8545","ws_address":"127.0.0.1:8546","error":"accept failed"}`, lines[1])
}

func TestEthRPCStartupFailureStopsNode(t *testing.T) {
	home := ethCommandHome(t, "")
	rootConfig.Config = tmcfg.TestConfig().SetRoot(home)
	tmcfg.EnsureRoot(home)
	rootConfig.RPC.ListenAddress = ""
	rootConfig.P2P.ListenAddress = "tcp://127.0.0.1:0"
	rootConfig.P2P.PexReactor = false
	validator, _ := tmtypes.RandValidator(false, 1)
	genesis := tmtypes.GenesisDoc{
		ChainID:    "1",
		Validators: []tmtypes.GenesisValidator{{PubKey: validator.PubKey, Power: validator.VotingPower}},
	}
	require.NoError(t, genesis.SaveAs(rootConfig.GenesisFile()))
	t.Setenv("BEATOZ_VALIDATOR_SECRET", "test-secret")

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer listener.Close()
	rootConfig.EthRPC.ListenAddress = listener.Addr().String()

	var n *tmnode.Node
	cmd := NewRunNodeCmd(func(c *cfg.Config, _ []byte, logger tmlog.Logger) (*tmnode.Node, error) {
		var err error
		n, err = tmnode.DefaultNewNode(c.Config, logger)
		return n, err
	})
	err = cmd.RunE(cmd, nil)
	require.ErrorContains(t, err, "failed to start Ethereum RPC:")
	var bindErr *net.OpError
	require.ErrorAs(t, err, &bindErr)
	require.False(t, n.ProxyApp().IsRunning())
	require.False(t, n.IsRunning())
}
