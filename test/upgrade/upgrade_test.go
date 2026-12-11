package upgrade

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/beatoz/beatoz-go/cmd/commands"
	cfg "github.com/beatoz/beatoz-go/cmd/config"
	"github.com/beatoz/beatoz-go/ctrlers/gov/proposal"
	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/genesis"
	"github.com/beatoz/beatoz-go/libs"
	"github.com/beatoz/beatoz-go/libs/jsonx"
	"github.com/beatoz/beatoz-go/rpc"
	types2 "github.com/beatoz/beatoz-go/types"
	"github.com/beatoz/beatoz-go/types/bytes"
	btzweb3types "github.com/beatoz/beatoz-sdk-go/types"
	btzweb3 "github.com/beatoz/beatoz-sdk-go/web3"
	"github.com/stretchr/testify/require"
	abcitypes "github.com/tendermint/tendermint/abci/types"
	tmcfg "github.com/tendermint/tendermint/config"
	tmjson "github.com/tendermint/tendermint/libs/json"
	"github.com/tendermint/tendermint/types"
)

const (
	upgradeName    = "e2e-v2"
	migrationAddr  = "000000000000000000000000000000000000E2E0"
	votePeriod     = int64(5)
	lazyBlocks     = int64(2)
	minDelayBlocks = int64(5)
)

var (
	oldBinary     string
	testBinary    string
	releaseBinary string
	secret        = []byte("1111")
	gas           = ctrlertypes.DefaultGovParams().MinTrxGas()
	gasPrice      = ctrlertypes.DefaultGovParams().GasPrice()
)

func TestMain(m *testing.M) {
	binDir, err := os.MkdirTemp("", "beatoz-upgrade-bin-")
	if err != nil {
		panic(err)
	}
	oldBinary = filepath.Join(binDir, "beatoz-old")
	testBinary = filepath.Join(binDir, "beatoz-test")
	releaseBinary = filepath.Join(binDir, "beatoz-release")
	if err := buildBinaryWith(binDir, oldBinary, "upgrade_none.go"); err != nil {
		panic(err)
	}
	if err := buildBinaryWith(binDir, testBinary, "upgrade.go"); err != nil {
		panic(err)
	}
	if err := buildBinary(releaseBinary); err != nil {
		panic(err)
	}

	exitCode := m.Run()

	_ = os.RemoveAll(binDir)
	os.Exit(exitCode)
}

func Test_UpgradeApply(t *testing.T) {
	bzweb3 := runUpgrade(t, testBinary, upgradeName)

	addr, err := types2.HexToAddress(migrationAddr)
	require.NoError(t, err)
	acct, err := bzweb3.QueryAccount(addr)
	require.NoError(t, err)
	require.Equal(t, "1", acct.GetBalance().Dec())
}

func Test_UpgradeApply_Release(t *testing.T) {
	name := releaseUpgradeName(t)
	if name == "" {
		t.Skip("no upgrade is defined in node/upgrade.go")
	}

	runUpgrade(t, releaseBinary, name)
}

func Test_UpgradeGenesis(t *testing.T) {
	config := initNode(t, upgradeName)

	newNode := startNode(t, testBinary, config)
	waitRPC(t)
	bzweb3 := btzweb3.NewBeatozWeb3(btzweb3.NewHttpProvider("http://localhost:36677"))
	waitHeight(t, bzweb3, 3)
	stopNode(t, newNode)
}

func runUpgrade(t *testing.T, newBinary, name string) *btzweb3.BeatozWeb3 {
	config := initNode(t, "")

	oldNode := startNode(t, oldBinary, config)
	waitRPC(t)
	bzweb3 := btzweb3.NewBeatozWeb3(btzweb3.NewHttpProvider("http://localhost:36677"))
	waitHeight(t, bzweb3, 2)

	validator := openWallet(t, config.PrivValidatorKeyFile())
	fundValidator(t, config, validator, bzweb3)

	status, err := bzweb3.Status()
	require.NoError(t, err)
	startHeight := status.SyncInfo.LatestBlockHeight + 3
	applyHeight := startHeight + votePeriod + lazyBlocks
	upgradeHeight := applyHeight + minDelayBlocks

	opt, err := jsonx.Marshal(&ctrlertypes.UpgradePlanOption{Name: name, Height: upgradeHeight, Info: "info-" + name})
	require.NoError(t, err)
	proposalResult, err := validator.ProposalCommit(gas, gasPrice, "upgrade apply test", startHeight, votePeriod, applyHeight, proposal.PROPOSAL_UPGRADE, opt, bzweb3)
	require.NoError(t, err)
	require.Equal(t, abcitypes.CodeTypeOK, proposalResult.CheckTx.Code, proposalResult.CheckTx.Log)
	require.Equal(t, abcitypes.CodeTypeOK, proposalResult.DeliverTx.Code, proposalResult.DeliverTx.Log)
	validator.AddNonce()

	waitHeight(t, bzweb3, startHeight)
	votingResult, err := validator.VotingCommit(gas, gasPrice, bytes.HexBytes(proposalResult.Hash), 0, bzweb3)
	require.NoError(t, err)
	require.Equal(t, abcitypes.CodeTypeOK, votingResult.CheckTx.Code, votingResult.CheckTx.Log)
	require.Equal(t, abcitypes.CodeTypeOK, votingResult.DeliverTx.Code, votingResult.DeliverTx.Log)

	waitHeight(t, bzweb3, upgradeHeight)
	time.Sleep(5 * time.Second)
	status, err = bzweb3.Status()
	require.NoError(t, err)
	require.Equal(t, upgradeHeight, status.SyncInfo.LatestBlockHeight)
	resp := queryUpgrade(t, "upgrade_reserved", "0")
	require.Equal(t, abcitypes.CodeTypeOK, resp.Code, resp.Log)
	require.Equal(t, upgradeHeight-1, resp.Height)
	stopNode(t, oldNode)

	bz, err := os.ReadFile(filepath.Join(config.DBDir(), "upgrade-info.json"))
	require.NoError(t, err)
	upgradeInfo := struct {
		Name   string `json:"name"`
		Height int64  `json:"height"`
	}{}
	require.NoError(t, json.Unmarshal(bz, &upgradeInfo))
	require.Equal(t, name, upgradeInfo.Name)
	require.Equal(t, upgradeHeight, upgradeInfo.Height)

	newNode := startNode(t, newBinary, config)
	t.Cleanup(func() {
		stopNode(t, newNode)
	})
	waitRPC(t)
	waitHeight(t, bzweb3, upgradeHeight+2)

	resp = queryUpgrade(t, "upgrade_completed", name, "0")
	require.Equal(t, abcitypes.CodeTypeOK, resp.Code, resp.Log)
	require.JSONEq(t, fmt.Sprintf(`{"name":%q,"height":"%d"}`, name, upgradeHeight), string(resp.Value))

	resp = queryUpgrade(t, "upgrade_reserved", "0")
	require.Equal(t, abcitypes.CodeTypeOK, resp.Code, resp.Log)
	require.Empty(t, resp.Value)

	return bzweb3
}

func releaseUpgradeName(t *testing.T) string {
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join("..", "..", "node", "upgrade.go"), nil, 0)
	require.NoError(t, err)
	for _, decl := range file.Decls {
		genDecl, ok := decl.(*ast.GenDecl)
		if !ok || genDecl.Tok != token.CONST {
			continue
		}
		for _, spec := range genDecl.Specs {
			valueSpec := spec.(*ast.ValueSpec)
			for i, ident := range valueSpec.Names {
				if ident.Name != "UpgradeName" {
					continue
				}
				name, err := strconv.Unquote(valueSpec.Values[i].(*ast.BasicLit).Value)
				require.NoError(t, err)
				return name
			}
		}
	}
	require.FailNow(t, "UpgradeName is not found in node/upgrade.go")
	return ""
}

func buildBinaryWith(dir, output, upgradeFile string) error {
	root, err := filepath.Abs("../..")
	if err != nil {
		return err
	}
	src, err := filepath.Abs(filepath.Join("testdata", upgradeFile))
	if err != nil {
		return err
	}
	bz, err := json.Marshal(map[string]map[string]string{
		"Replace": {filepath.Join(root, "node", "upgrade.go"): src},
	})
	if err != nil {
		return err
	}
	overlay := filepath.Join(dir, upgradeFile+".overlay.json")
	if err := os.WriteFile(overlay, bz, 0644); err != nil {
		return err
	}
	return buildBinary(output, "-overlay", overlay)
}

func buildBinary(output string, args ...string) error {
	root, err := filepath.Abs("../..")
	if err != nil {
		return err
	}
	cmdArgs := append([]string{"build"}, args...)
	cmdArgs = append(cmdArgs, "-o", output, "./cmd/")
	cmd := exec.Command("go", cmdArgs...)
	cmd.Dir = root
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func initNode(t *testing.T, initBinVersion string) *cfg.Config {
	config := cfg.DefaultConfig("0x1234")
	config.LogLevel = "*:error"
	config.P2P.ListenAddress = "tcp://127.0.0.1:46676"
	config.RPC.ListenAddress = "tcp://127.0.0.1:36677"
	config.SetRoot(t.TempDir())
	tmcfg.EnsureRoot(config.RootDir)

	initParams := commands.DefaultInitParams()
	initParams.ChainID = config.ChainIdHex()
	initParams.ValCnt = 1
	initParams.ValSecret = secret
	initParams.HolderCnt = 1
	initParams.HolderSecret = secret
	initParams.InitVotingPower = int64(1_000_000)
	initParams.InitTotalSupply = int64(100_000_000 + 1_000_000)
	initParams.MaxTotalSupply = int64(100_000_000 + 1_000_000*2)
	require.NoError(t, commands.InitFilesWith(config, initParams, func(genDoc *types.GenesisDoc) {
		appState := &genesis.GenesisAppState{}
		_ = jsonx.Unmarshal(genDoc.AppState, appState)
		appState.GovParams.GetValues().MinVotingPeriodBlocks = votePeriod
		appState.GovParams.GetValues().LazyApplyingBlocks = lazyBlocks
		appState.GovParams.GetValues().MinUpgradeDelayBlocks = minDelayBlocks
		appState.InitBinVersion = initBinVersion
		genDoc.AppState, _ = jsonx.Marshal(appState)
	}))
	require.NoError(t, cfg.WriteConfigFile(filepath.Join(config.RootDir, "config", "config.toml"), config))
	return config
}

func startNode(t *testing.T, binary string, config *cfg.Config) *exec.Cmd {
	logFile, err := os.OpenFile(filepath.Join(config.RootDir, filepath.Base(binary)+".log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	require.NoError(t, err)
	cmd := exec.Command(binary, "start", "--home", config.RootDir)
	cmd.Env = append(os.Environ(), "BEATOZ_VALIDATOR_SECRET="+string(secret))
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	require.NoError(t, cmd.Start())
	return cmd
}

func stopNode(t *testing.T, cmd *exec.Cmd) {
	require.NoError(t, cmd.Process.Signal(syscall.SIGTERM))
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		_ = cmd.Process.Kill()
		<-done
	}
}

func waitRPC(t *testing.T) {
	require.Eventually(t, func() bool {
		req, err := btzweb3types.NewRequest(0, "status")
		if err != nil {
			return false
		}
		_, err = btzweb3.NewHttpProvider("http://localhost:36677").Call(req)
		return err == nil
	}, time.Minute, 200*time.Millisecond)
}

func waitHeight(t *testing.T, bzweb3 *btzweb3.BeatozWeb3, height int64) {
	require.Eventually(t, func() bool {
		status, err := bzweb3.Status()
		return err == nil && status.SyncInfo.LatestBlockHeight >= height
	}, 2*time.Minute, 200*time.Millisecond)
}

func openWallet(t *testing.T, path string) *btzweb3.Wallet {
	w, err := btzweb3.OpenWallet(libs.NewFileReader(path))
	require.NoError(t, err)
	require.NoError(t, w.Unlock(secret))
	return w
}

func fundValidator(t *testing.T, config *cfg.Config, validator *btzweb3.Wallet, bzweb3 *btzweb3.BeatozWeb3) {
	walletDir := filepath.Join(config.RootDir, "walkeys")
	files, err := os.ReadDir(walletDir)
	require.NoError(t, err)
	var holder *btzweb3.Wallet
	for _, file := range files {
		if !file.IsDir() {
			holder = openWallet(t, filepath.Join(walletDir, file.Name()))
			break
		}
	}
	require.NotNil(t, holder)
	require.NoError(t, holder.SyncAccount(bzweb3))

	result, err := holder.TransferCommit(validator.Address(), gas, gasPrice, types2.ToGrans(1000), bzweb3)
	require.NoError(t, err)
	require.Equal(t, abcitypes.CodeTypeOK, result.CheckTx.Code, result.CheckTx.Log)
	require.Equal(t, abcitypes.CodeTypeOK, result.DeliverTx.Code, result.DeliverTx.Log)
	require.NoError(t, validator.SyncAccount(bzweb3))
}

func queryUpgrade(t *testing.T, method string, args ...interface{}) *rpc.QueryResult {
	req, err := btzweb3types.NewRequest(0, method, args...)
	require.NoError(t, err)
	resp, err := btzweb3.NewHttpProvider("http://localhost:36677").Call(req)
	require.NoError(t, err)
	require.Nil(t, resp.Error)
	queryResp := &rpc.QueryResult{}
	require.NoError(t, tmjson.Unmarshal(resp.Result, queryResp))
	return queryResp
}
