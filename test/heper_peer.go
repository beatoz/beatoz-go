package test

import (
	"errors"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"time"

	"github.com/beatoz/beatoz-go/cmd/commands"
	cfg "github.com/beatoz/beatoz-go/cmd/config"
	"github.com/beatoz/beatoz-go/genesis"
	"github.com/beatoz/beatoz-go/libs"
	"github.com/beatoz/beatoz-go/libs/jsonx"
	"github.com/beatoz/beatoz-go/node"
	"github.com/beatoz/beatoz-go/rpc"
	"github.com/beatoz/beatoz-go/rpc/eth"
	beatozweb3 "github.com/beatoz/beatoz-sdk-go/web3"
	"github.com/containerd/continuity/fs"
	tmcfg "github.com/tendermint/tendermint/config"
	tmflags "github.com/tendermint/tendermint/libs/cli/flags"
	tmlog "github.com/tendermint/tendermint/libs/log"
	tmnode "github.com/tendermint/tendermint/node"
	"github.com/tendermint/tendermint/types"
)

var (
	peers []*PeerMock
)

type PeerMock struct {
	PeerIdx int
	Config  *cfg.Config
	nd      *tmnode.Node
	RPCURL  string
	WSEnd   string

	Pass []byte

	ethServer *eth.Servers
	logger    tmlog.Logger
}

func NewPeerMock(id int, p2pPort, rpcPort int, logLevel string) *PeerMock {
	config := cfg.DefaultConfig("0x1234")
	config.LogLevel = logLevel
	config.P2P.AllowDuplicateIP = true
	config.P2P.ListenAddress = fmt.Sprintf("tcp://127.0.0.1:%d", p2pPort)
	config.RPC.ListenAddress = fmt.Sprintf("tcp://127.0.0.1:%d", rpcPort)
	config.EthRPC.ListenAddress = fmt.Sprintf("127.0.0.1:%d", 38545+id)
	config.EthRPC.WSListenAddress = fmt.Sprintf("127.0.0.1:%d", 38645+id)
	config.Config.Moniker = fmt.Sprintf("peer-%v@%v", id, config.ChainId())
	config.SetRoot(filepath.Join(os.TempDir(), fmt.Sprintf("beatoz_test_%v", id)))
	_ = os.RemoveAll(config.RootDir) // reset root directory
	tmcfg.EnsureRoot(config.RootDir)

	if err := config.ValidateBasic(); err != nil {
		panic(fmt.Errorf("error in rootConfig file: %v", err))
	}

	return &PeerMock{
		PeerIdx: id,
		Config:  config,
		RPCURL:  fmt.Sprintf("http://localhost:%d", rpcPort),
		WSEnd:   fmt.Sprintf("ws://localhost:%d/websocket", rpcPort),
		Pass:    []byte("1111"),
	}
}

func (peer *PeerMock) CopyFilesFrom(srcPeer *PeerMock) {
	// use genesis file of peer[0]
	if err := fs.CopyFile(peer.Config.GenesisFile(), srcPeer.Config.GenesisFile()); err != nil {
		panic(err)
	}

	//defaultValDirPath := filepath.Join(srcPeer.Config.RootDir, acrypto.DefaultValKeyDir)
	//privValKeyFile := srcPeer.Config.PrivValidatorKeyFile()
	//_keyFilePath := fmt.Sprintf("%s/%s%d%s", defaultValDirPath, strings.TrimSuffix(filepath.Base(privValKeyFile), filepath.Ext(privValKeyFile)), peer.PeerIdx, filepath.Ext(privValKeyFile))
	//
	//if err := fs.CopyFile(peer.Config.PrivValidatorKeyFile(), _keyFilePath); err != nil {
	//	panic(err)
	//}
}

func (peer *PeerMock) IDAddress() (string, error) {
	if peer.nd == nil {
		return "", errors.New("not created node")
	}
	ni := peer.nd.NodeInfo()
	na, _ := ni.NetAddress()
	return fmt.Sprintf("%s@127.0.0.1:%d", ni.ID(), na.Port), nil
}

func (peer *PeerMock) SetPersistentPeer(other *PeerMock) {
	peer.Config.P2P.PersistentPeers, _ = other.IDAddress()
}

func (peer *PeerMock) SetPass(pass []byte) {
	peer.Pass = pass
}

func (peer *PeerMock) Init(valCnt int) error {
	initParams := commands.DefaultInitParams()
	initParams.ChainID = peer.Config.ChainIdHex()
	initParams.ValCnt = valCnt
	initParams.ValSecret = peer.Pass
	initParams.HolderCnt = 500
	initParams.HolderSecret = peer.Pass
	initParams.InitVotingPower = int64(1_000_000 * valCnt)
	initParams.InitTotalSupply = int64(100_000_000*500 + 1_000_000*valCnt)
	initParams.MaxTotalSupply = int64(100_000_000*500 + 1_000_000*valCnt*2)
	return commands.InitFilesWith(peer.Config, initParams, func(genDoc *types.GenesisDoc) {
		appState := &genesis.GenesisAppState{}
		_ = jsonx.Unmarshal(genDoc.AppState, appState)
		appState.GovParams.GetValues().InflationCycleBlocks = 10
		appState.GovParams.GetValues().MinSignedBlocks = 5
		genDoc.AppState, _ = jsonx.Marshal(appState)
	})
}

func (peer *PeerMock) Create() error {
	var err error

	logger := tmlog.NewNopLogger()
	if peer.Config.LogLevel != "" {
		logger = tmlog.NewTMLogger(tmlog.NewSyncWriter(os.Stdout))
		if peer.Config.LogFormat == "json" {
			logger = tmlog.NewTMJSONLogger(tmlog.NewSyncWriter(os.Stdout))
		}
		logger, _ = tmflags.ParseLogLevel(peer.Config.LogLevel, logger, tmcfg.DefaultLogLevel)
	}

	peer.logger = logger
	peer.Config.RPC.MaxSubscriptionClients = 501
	if peer.Config.EthRPC.WSListenAddress != "" {
		// The dispatcher shares this limit with the 500 concurrent commit clients.
		peer.Config.RPC.MaxSubscriptionClients++
	}
	peer.Config.RPC.MaxSubscriptionsPerClient = 100
	peer.Config.RPC.SubscriptionBufferSize = 10000
	//peer.Config.Mempool.Version = "v1"
	peer.Config.FastSyncMode = false

	peer.nd, err = node.NewBeatozNode(peer.Config, peer.Pass, logger)
	if err != nil {
		return fmt.Errorf("failed to create beatoz: %w", err)
	}
	return nil
}

func (peer *PeerMock) Start() error {
	if err := peer.nd.Start(); err != nil {
		return fmt.Errorf("failed to start beatoz: %w", err)
	}
	var err error
	peer.ethServer, err = rpc.PrepareEthRPC(peer.nd, peer.Config.EthRPC, peer.logger)
	if err != nil {
		peer.Stop()
		return fmt.Errorf("failed to start Ethereum RPC: %w", err)
	}
	if server := peer.ethServer; server != nil {
		go func() {
			if err := server.Serve(); err != nil {
				panic(err)
			}
		}()
	}
	return nil
}

func (peer *PeerMock) EthRPCURL() string {
	if peer.ethServer == nil {
		return ""
	}
	addr, _ := peer.ethServer.ListenAddresses()
	if addr == nil {
		return ""
	}
	return "http://" + addr.String()
}

func (peer *PeerMock) EthWSURL() string {
	if peer.ethServer == nil {
		return ""
	}
	_, addr := peer.ethServer.ListenAddresses()
	if addr == nil {
		return ""
	}
	return "ws://" + addr.String()
}

func (peer *PeerMock) Stop() {
	var ethErr error
	if peer.ethServer != nil {
		ethErr = peer.ethServer.Shutdown()
	}
	if peer.nd.IsRunning() {
		if err := peer.nd.ProxyApp().Stop(); err != nil {
			panic(fmt.Errorf("unable to stop the beatoz proxy app: %v", err))
		}
		if err := peer.nd.Stop(); err != nil {
			panic(fmt.Errorf("unable to stop the beatoz node: %v", err))
		}
	}
	if ethErr != nil {
		panic(fmt.Errorf("unable to stop Ethereum RPC: %w", ethErr))
	}
}

func (peer *PeerMock) WalletPath() string {
	return filepath.Join(peer.Config.RootDir, "walkeys")
}

func (peer *PeerMock) PrivValKeyPath() string {
	return peer.Config.PrivValidatorKeyFile()
}

func (peer *PeerMock) PrivValWallet() *beatozweb3.Wallet {
	if w, err := beatozweb3.OpenWallet(libs.NewFileReader(peer.PrivValKeyPath())); err != nil {
		panic(err)
	} else {
		return w
	}
}

func randPeer() *PeerMock {
	rand.Seed(time.Now().UnixNano())
	n := rand.Intn(len(peers))
	return peers[n]
}

func randBeatozWeb3() *beatozweb3.BeatozWeb3 {
	peer := randPeer()
	return beatozweb3.NewBeatozWeb3(beatozweb3.NewHttpProvider(peer.RPCURL))
}

func runPeers(n int) {
	for i := 0; i < n; i++ {
		ll := "" //"*:error"

		if i == 1 {
			// change log level only on the first peer.
			//ll = "beatoz:debug,beatoz_VPowerCtrler:debug,*:error"
			ll = "*:error"
		}
		_peer := NewPeerMock(i, 46656+i, 36657+i, ll)
		if err := _peer.Init(1); err != nil { // with only one validator
			panic(err)
		}

		if i > 0 {
			// use init files of peer[0]
			_peer.CopyFilesFrom(peers[0])
			_ = os.RemoveAll(_peer.WalletPath())

			prevPeer := peers[i-1]
			_peer.SetPersistentPeer(prevPeer)
		}

		if err := _peer.Create(); err != nil {
			panic(err)
		}
		peers = append(peers, _peer)
	}

	for i, _peer := range peers {
		if err := _peer.Start(); err != nil {
			panic(err)
		}

		fmt.Printf("peer_%d: p2p(%s) root(%s)\n", i, _peer.Config.P2P.ListenAddress, _peer.Config.RootDir)

		time.Sleep(time.Second)
	}
}
