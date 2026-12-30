package node

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/beatoz/beatoz-go/cmd/config"
	"github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/genesis"
	"github.com/beatoz/beatoz-go/libs/jsonx"
	types2 "github.com/beatoz/beatoz-go/types"
	"github.com/beatoz/beatoz-sdk-go/web3"
	"github.com/holiman/uint256"
	"github.com/stretchr/testify/require"
	abcitypes "github.com/tendermint/tendermint/abci/types"
	"github.com/tendermint/tendermint/libs/log"
	tmsync "github.com/tendermint/tendermint/libs/sync"
	tmproto "github.com/tendermint/tendermint/proto/tendermint/types"
	tmproxy "github.com/tendermint/tendermint/proxy"
)

const (
	testConnDoneTimeout  = 10 * time.Second
	testConnBlockedDelay = 200 * time.Millisecond
)

type queryTestBeatozApp struct {
	app       *BeatozApp
	conns     tmproxy.AppConns
	chainID   string
	queryMtx  *tmsync.Mutex
	sharedMtx *tmsync.Mutex
	height    int64
	appHash   []byte
}

type queryTestStep func(*queryTestBeatozApp, [][]byte) error

func newQueryTestBeatozApp(t *testing.T, wallets []*web3.Wallet) (*queryTestBeatozApp, func()) {
	appState := genesis.GenesisAppState{
		AssetHolders:   make([]*genesis.GenesisAssetHolder, len(wallets)),
		GovParams:      types.DefaultGovParams(),
		InitBinVersion: UpgradeName,
	}
	for i, w := range wallets {
		appState.AssetHolders[i] = &genesis.GenesisAssetHolder{
			Address: w.Address(),
			Balance: types2.ToGrans(1_000),
		}
	}
	jz, err := jsonx.Marshal(appState)
	require.NoError(t, err)

	rootDir, err := os.MkdirTemp("", "beatoz-query-")
	require.NoError(t, err)
	btxcfg := config.DefaultConfig("1234")
	btxcfg.SetRoot(filepath.Join(rootDir, "beatoz-test"))

	btzApp := NewBeatozApp(btxcfg, log.NewNopLogger())
	require.NoError(t, btzApp.Bootstrap())
	creator := NewBeatozLocalClientCreator(btzApp).(*beatozLocalClientCreator)
	conns := tmproxy.NewAppConns(creator)
	require.NoError(t, conns.Start())

	_, err = conns.Query().InfoSync(tmproxy.RequestInfo)
	require.NoError(t, err)
	_, err = conns.Consensus().InitChainSync(abcitypes.RequestInitChain{
		ChainId: btxcfg.ChainIdHex(),
		ConsensusParams: &abcitypes.ConsensusParams{
			Block: &abcitypes.BlockParams{
				MaxBytes: 22020096,
				MaxGas:   36_000_000,
			},
		},
		Validators: abcitypes.ValidatorUpdates{
			abcitypes.UpdateValidator(wallets[0].GetPubKey(), 1_000_000, "secp256k1"),
		},
		AppStateBytes: jz,
		InitialHeight: 1,
	})
	require.NoError(t, err)

	qa := &queryTestBeatozApp{
		app:       btzApp,
		conns:     conns,
		chainID:   btxcfg.ChainIdHex(),
		queryMtx:  creator.queryMtx,
		sharedMtx: creator.mtx,
	}
	_, err = qa.runBlock(nil)
	require.NoError(t, err)

	cleanup := func() {
		_ = conns.Stop()
		os.RemoveAll(rootDir)
		types.InitSigner(chainId)
	}
	return qa, cleanup
}

func (qa *queryTestBeatozApp) beginBlock(_ [][]byte) error {
	_, err := qa.conns.Consensus().BeginBlockSync(abcitypes.RequestBeginBlock{
		Header: tmproto.Header{Height: qa.height + 1, ChainID: qa.chainID},
	})
	return err
}

func (qa *queryTestBeatozApp) endBlock(txs [][]byte) error {
	var failed []string
	cons := qa.conns.Consensus()
	cons.SetResponseCallback(func(_ *abcitypes.Request, res *abcitypes.Response) {
		if r := res.GetDeliverTx(); r != nil && r.Code != abcitypes.CodeTypeOK {
			failed = append(failed, r.Log)
		}
	})
	for _, tx := range txs {
		cons.DeliverTxAsync(abcitypes.RequestDeliverTx{Tx: tx})
	}
	if _, err := cons.EndBlockSync(abcitypes.RequestEndBlock{Height: qa.height + 1}); err != nil {
		return err
	}
	if len(failed) > 0 {
		return fmt.Errorf("height %d: deliver tx failed: %v", qa.height+1, failed)
	}
	return nil
}

func (qa *queryTestBeatozApp) commit(_ [][]byte) error {
	res, err := qa.conns.Consensus().CommitSync()
	if err != nil {
		return err
	}
	qa.height++
	qa.appHash = res.Data
	return nil
}

func (qa *queryTestBeatozApp) runBlock(txs [][]byte) ([]byte, error) {
	for _, step := range []queryTestStep{
		(*queryTestBeatozApp).beginBlock,
		(*queryTestBeatozApp).endBlock,
		(*queryTestBeatozApp).commit,
	} {
		if err := step(qa, txs); err != nil {
			return nil, err
		}
	}
	return qa.appHash, nil
}

func (qa *queryTestBeatozApp) nextBlock(txs [][]byte) error {
	_, err := qa.runBlock(txs)
	return err
}

func (qa *queryTestBeatozApp) query(_ [][]byte) error {
	_, err := qa.queryBlockHeight()
	return err
}

func (qa *queryTestBeatozApp) info(_ [][]byte) error {
	_, err := qa.conns.Query().InfoSync(tmproxy.RequestInfo)
	return err
}

func (qa *queryTestBeatozApp) checkTx(txs [][]byte) error {
	_, err := qa.conns.Mempool().CheckTxSync(abcitypes.RequestCheckTx{Tx: txs[0]})
	return err
}

func (qa *queryTestBeatozApp) queryBlockHeight() (int64, error) {
	res, err := qa.conns.Query().QuerySync(abcitypes.RequestQuery{Path: "block_height"})
	if err != nil {
		return 0, err
	}
	if res.Code != abcitypes.CodeTypeOK {
		return 0, fmt.Errorf("block_height: %s", res.Log)
	}
	return int64(binary.BigEndian.Uint64(res.Value)), nil
}

func runAsync(fn func()) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	return done
}

func requireDone(t *testing.T, done <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(testConnDoneTimeout):
		t.Fatalf("not finished: %s", msg)
	}
}

func requireBlocked(t *testing.T, done <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-done:
		t.Fatalf("not blocked: %s", msg)
	case <-time.After(testConnBlockedDelay):
	}
}

func holdLock(lock, unlock func()) func() {
	lock()
	var once sync.Once
	return func() { once.Do(unlock) }
}

func makeTestTransferTxs(t *testing.T, app *BeatozApp, from, to *web3.Wallet, count int, amount uint64) [][]byte {
	txs := make([][]byte, count)
	for i := range txs {
		txs[i] = makeTestTransferTx(t, app, from, to, int64(i), amount)
	}
	return txs
}

func Test_QueryConnMutex(t *testing.T) {
	sharedMtx := func(qa *queryTestBeatozApp) *tmsync.Mutex { return qa.sharedMtx }
	queryMtx := func(qa *queryTestBeatozApp) *tmsync.Mutex { return qa.queryMtx }

	for _, test := range []struct {
		name    string
		held    func(*queryTestBeatozApp) *tmsync.Mutex
		call    queryTestStep
		blocked bool
	}{
		{name: "query_not_blocked_by_shared_mutex", held: sharedMtx, call: (*queryTestBeatozApp).query},
		{name: "info_blocked_by_shared_mutex", held: sharedMtx, call: (*queryTestBeatozApp).info, blocked: true},
		{name: "check_tx_blocked_by_shared_mutex", held: sharedMtx, call: (*queryTestBeatozApp).checkTx, blocked: true},
		{name: "block_not_blocked_by_query_mutex", held: queryMtx, call: (*queryTestBeatozApp).nextBlock},
		{name: "info_not_blocked_by_query_mutex", held: queryMtx, call: (*queryTestBeatozApp).info},
		{name: "query_blocked_by_query_mutex", held: queryMtx, call: (*queryTestBeatozApp).query, blocked: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			wallets := []*web3.Wallet{makeTestWallet(1), makeTestWallet(2)}
			qa, cleanup := newQueryTestBeatozApp(t, wallets)
			defer cleanup()
			txs := makeTestTransferTxs(t, qa.app, wallets[0], wallets[1], 3, 1)

			mtx := test.held(qa)
			release := holdLock(mtx.Lock, mtx.Unlock)
			defer release()

			var err error
			done := runAsync(func() {
				err = test.call(qa, txs)
			})
			if test.blocked {
				requireBlocked(t, done, test.name)
				release()
			}
			requireDone(t, done, test.name)
			require.NoError(t, err)
		})
	}
}

func (qa *queryTestBeatozApp) queryAt(path string, data []byte, height int64) (*abcitypes.ResponseQuery, error) {
	res, err := qa.conns.Query().QuerySync(abcitypes.RequestQuery{Path: path, Data: data, Height: height})
	if err != nil {
		return nil, err
	}
	if res.Code != abcitypes.CodeTypeOK {
		return nil, fmt.Errorf("%s: %s", path, res.Log)
	}
	return res, nil
}

func (qa *queryTestBeatozApp) checkQueries(validator, receiver types2.Address, amountPerBlock uint64, last int64) (int64, error) {
	res, err := qa.queryAt("block_height", nil, 0)
	if err != nil {
		return 0, err
	}
	height := int64(binary.BigEndian.Uint64(res.Value))
	if res.Height != height || height < last {
		return 0, fmt.Errorf("block_height: response height %d, value %d, last %d", res.Height, height, last)
	}

	res, err = qa.queryAt("account", receiver, height)
	if err != nil {
		return 0, err
	}
	acct := &struct {
		Balance string `json:"balance"`
	}{}
	if err := jsonx.Unmarshal(res.Value, acct); err != nil {
		return 0, err
	}
	expected := new(uint256.Int).Add(types2.ToGrans(1_000), uint256.NewInt(uint64(height-1)*amountPerBlock))
	if acct.Balance != expected.Dec() {
		return 0, fmt.Errorf("account at height %d: balance %s, expected %s", height, acct.Balance, expected.Dec())
	}

	for _, q := range []struct {
		path string
		data []byte
	}{
		{path: "total_supply"},
		{path: "stakes", data: validator},
		{path: "delegatee", data: validator},
		{path: "stakes/total_power"},
		{path: "stakes/voting_power"},
		{path: "gov_params"},
		{path: "vm_call", data: make([]byte, types2.AddrSize*2)},
		{path: "txn"},
		{path: "total_txfee"},
	} {
		if _, err := qa.queryAt(q.path, q.data, 0); err != nil {
			return 0, err
		}
	}
	return height, nil
}

func Test_QueryDuringBlockExecution(t *testing.T) {
	const (
		blocks      = 20
		txsPerBlock = 5
		queriers    = 4
	)
	wallets := []*web3.Wallet{makeTestWallet(1), makeTestWallet(2)}

	var txs [][]byte
	var expectedHashes [][]byte
	func() {
		qa, cleanup := newQueryTestBeatozApp(t, wallets)
		defer cleanup()
		txs = makeTestTransferTxs(t, qa.app, wallets[0], wallets[1], blocks*txsPerBlock, 1)
		for i := 0; i < blocks; i++ {
			hash, err := qa.runBlock(txs[i*txsPerBlock : (i+1)*txsPerBlock])
			require.NoError(t, err)
			expectedHashes = append(expectedHashes, hash)
		}
	}()

	qa, cleanup := newQueryTestBeatozApp(t, wallets)
	defer cleanup()

	stop := make(chan struct{})
	var counts [queriers]int
	var queryErrs [queriers]error
	var wg sync.WaitGroup
	for i := 0; i < queriers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			last := int64(0)
			for queryErrs[i] == nil {
				select {
				case <-stop:
					return
				default:
					last, queryErrs[i] = qa.checkQueries(wallets[0].Address(), wallets[1].Address(), txsPerBlock, last)
					counts[i]++
				}
			}
		}(i)
	}

	var blockErr error
	var hashes [][]byte
	blocksDone := runAsync(func() {
		for i := 0; i < blocks; i++ {
			for _, step := range []queryTestStep{
				(*queryTestBeatozApp).beginBlock,
				(*queryTestBeatozApp).endBlock,
				(*queryTestBeatozApp).commit,
			} {
				if blockErr = step(qa, txs[i*txsPerBlock:(i+1)*txsPerBlock]); blockErr != nil {
					return
				}
				height, err := qa.queryBlockHeight()
				if err != nil || height != qa.height {
					blockErr = fmt.Errorf("query between steps: height %d, expected %d: %v", height, qa.height, err)
					return
				}
			}
			hashes = append(hashes, qa.appHash)
		}
	})
	requireDone(t, blocksDone, "block execution")
	close(stop)
	requireDone(t, runAsync(wg.Wait), "queries")

	require.NoError(t, blockErr)
	for i := range queryErrs {
		require.NoError(t, queryErrs[i])
		require.Positive(t, counts[i])
	}
	require.Equal(t, expectedHashes, hashes)
}
