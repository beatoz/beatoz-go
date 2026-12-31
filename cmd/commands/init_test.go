package commands

import (
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	cfg "github.com/beatoz/beatoz-go/cmd/config"
	"github.com/beatoz/beatoz-go/genesis"
	"github.com/beatoz/beatoz-go/libs/jsonx"
	types2 "github.com/beatoz/beatoz-go/types"
	"github.com/beatoz/beatoz-go/types/bytes"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/require"
	tmcfg "github.com/tendermint/tendermint/config"
	tmjson "github.com/tendermint/tendermint/libs/json"
	tmlog "github.com/tendermint/tendermint/libs/log"
	tmtypes "github.com/tendermint/tendermint/types"
)

func Test_InitConfig(t *testing.T) {
	originalRootConfig := rootConfig
	originalInitParams := initParams
	originalLogger := logger
	t.Cleanup(func() {
		rootConfig = originalRootConfig
		initParams = originalInitParams
		logger = originalLogger
	})

	rootConfig = cfg.DefaultConfig()
	rootConfig.SetRoot(filepath.Join(t.TempDir(), "node"))
	rootConfig.App.QueryTimeout = 2 * time.Second
	tmcfg.EnsureRoot(rootConfig.RootDir)
	initParams = DefaultInitParams()
	initParams.ChainID = "1"
	initParams.HolderCnt = 1
	logger = tmlog.NewNopLogger()
	t.Setenv("BEATOZ_VALIDATOR_SECRET", "validator-secret")
	t.Setenv("BEATOZ_HOLDER_SECRET", "holder-secret")

	require.NoError(t, initFiles(nil, nil))

	tmConfigPath := filepath.Join(t.TempDir(), "config.toml")
	tmcfg.WriteConfigFile(tmConfigPath, rootConfig.Config)
	tmConfig, err := os.ReadFile(tmConfigPath)
	require.NoError(t, err)

	config, err := os.ReadFile(filepath.Join(rootConfig.RootDir, "config", "config.toml"))
	require.NoError(t, err)
	appConfigSection := []byte("\n# Beatoz application options\n[app]\nquery_timeout = \"2s\"\n")
	appConfigSection = append(appConfigSection, `
# Ethereum JSON-RPC. An empty listen address disables that transport.
[eth_rpc]
laddr = ""
cors_allowed_origins = []
max_open_connections = 64
# Enabling WebSocket uses one Tendermint rpc.max_subscription_clients slot.
# Example WebSocket listen address: "127.0.0.1:8546".
ws_laddr = ""
# Origins match exactly. "*" allows any origin. Requests without Origin are accepted.
ws_allowed_origins = []
ws_max_open_connections = 100
ws_max_subscriptions_per_connection = 100
`...)
	require.Equal(t, append(tmConfig, appConfigSection...), config)

	viper.Reset()
	t.Cleanup(viper.Reset)
	viper.Set("home", rootConfig.RootDir)
	viper.SetConfigFile(filepath.Join(rootConfig.RootDir, "config", "config.toml"))
	require.NoError(t, viper.ReadInConfig())
	require.False(t, viper.IsSet("instrumentation.query_timeout"))
	require.Equal(t, 2*time.Second, viper.GetDuration("app.query_timeout"))
	parsedConfig, err := ParseConfig()
	require.NoError(t, err)
	require.Equal(t, 2*time.Second, parsedConfig.App.QueryTimeout)
}

func Test_ChainId(t *testing.T) {
	cases := []struct {
		chainId string
		isErr   bool
	}{
		{"", false},
		{"localnet0", false},
		{"12aa", false},
		{"0X12aa", false},
		{"0x123Z", false},
		{"0x123", true},
		{"0x0123", false},
		{"1234", true},
	}
	params := &InitParams{
		CreateEmptyBlocks:         true,
		CreateEmptyBlocksInterval: "1s",
		ValCnt:                    1,
		ValSecret:                 bytes.RandBytes(12),
		HolderCnt:                 1,
		HolderSecret:              bytes.RandBytes(12),
		BlockSizeLimit:            22020096,
		BlockGasLimit:             rand.Int63n(100_000_000),
		MaxTotalSupply:            1000,
		InitTotalSupply:           1000,
		InitVotingPower:           1000,
	}

	for _, c := range cases {
		params.ChainID = c.chainId
		err := params.Validate()
		if c.isErr {
			require.NoError(t, err, "chainId", params.ChainID)
		} else {
			require.Error(t, err, "chainId", params.ChainID)
		}
	}
}

func Test_InitialAmounts(t *testing.T) {

	logger = tmlog.NewNopLogger()
	config := rootConfig
	config.RootDir = filepath.Join(os.TempDir(), "init-cmd-test")

	failCase := 0
	successCase := 0

	for op := 0; op < 100; op++ {
		require.NoError(t, os.RemoveAll(config.RootDir))
		tmcfg.EnsureRoot(config.RootDir)

		// gloval variables
		params := &InitParams{
			CreateEmptyBlocks:         true,
			CreateEmptyBlocksInterval: "1s",
			ChainID:                   "0x1",
			ValCnt:                    rand.Intn(100) + 1,
			ValSecret:                 bytes.RandBytes(12),
			HolderCnt:                 rand.Intn(100) + 1,
			HolderSecret:              bytes.RandBytes(12),
			BlockSizeLimit:            22020096,
			BlockGasLimit:             rand.Int63n(100_000_000),
			MaxTotalSupply:            rand.Int63n(1000) + 100,
			InitTotalSupply:           rand.Int63n(1000) + 100,
			InitVotingPower:           rand.Int63n(1000) + 100,
		}

		err := InitFilesWith(config, params)
		if params.InitTotalSupply > params.MaxTotalSupply || params.InitVotingPower > params.InitTotalSupply {
			require.Error(t, err)
			failCase++
			continue
		}

		require.NoError(t, err)

		// check values in genesis.json
		// Calculate SHA-256 hash of the genesis file.
		f, err := os.Open(config.GenesisFile())
		require.NoError(t, err)
		defer f.Close()

		fi, err := f.Stat()
		require.NoError(t, err)

		jz := make([]byte, fi.Size())
		_, err = f.Read(jz)
		require.NoError(t, err)

		genDoc := &tmtypes.GenesisDoc{}
		require.NoError(t, tmjson.Unmarshal(jz, genDoc))

		//
		// chain id
		require.Equal(t, params.ChainID, genDoc.ChainID)

		appState := genesis.GenesisAppState{}
		require.NoError(t, jsonx.Unmarshal(genDoc.AppState, &appState))

		//
		// voting power
		actualInitPower := int64(0)
		for _, val := range genDoc.Validators {
			actualInitPower += val.Power
		}
		require.Equal(t, params.InitVotingPower, actualInitPower)

		//
		// initial supply
		actualInitSupply := types2.PowerToAmount(actualInitPower)
		for _, holder := range appState.AssetHolders {
			_ = actualInitSupply.Add(actualInitSupply, holder.Balance)
		}
		require.Equal(t, types2.ToGrans(params.InitTotalSupply).Dec(), actualInitSupply.Dec())

		//
		// GovParams
		govParams := appState.GovParams
		require.Equal(t, types2.ToGrans(params.MaxTotalSupply).Dec(), govParams.MaxTotalSupply().Dec())

		require.NoError(t, os.RemoveAll(config.RootDir))

		successCase++
	}

	require.NotEqual(t, 0, failCase, "no fail case")
	require.NotEqual(t, 0, successCase, "no success case")
}
