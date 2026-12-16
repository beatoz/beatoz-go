package node

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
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
	abcicli "github.com/tendermint/tendermint/abci/client"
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

type recordingClientCreator struct {
	tmproxy.ClientCreator
	clients []*beatozLocalClient
}

func (r *recordingClientCreator) NewABCIClient() (abcicli.Client, error) {
	c, err := r.ClientCreator.NewABCIClient()
	if err != nil {
		return nil, err
	}
	r.clients = append(r.clients, c.(*beatozLocalClient))
	return c, nil
}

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
		AssetHolders: make([]*genesis.GenesisAssetHolder, len(wallets)),
		GovParams:    types.DefaultGovParams(),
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
	creator := &recordingClientCreator{ClientCreator: NewBeatozLocalClientCreator(btzApp)}
	conns := tmproxy.NewAppConns(creator)
	require.NoError(t, conns.Start())

	queryMtx, sharedMtx := splitConnMutexes(t, creator.clients)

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
		queryMtx:  queryMtx,
		sharedMtx: sharedMtx,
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

func splitConnMutexes(t *testing.T, clients []*beatozLocalClient) (*tmsync.Mutex, *tmsync.Mutex) {
	require.Len(t, clients, 4)

	counts := make(map[*tmsync.Mutex]int)
	for _, c := range clients {
		counts[c.mtx]++
	}
	require.Len(t, counts, 2, "query connection must use its own mutex")

	var queryMtx, sharedMtx *tmsync.Mutex
	for mtx, n := range counts {
		switch n {
		case 1:
			queryMtx = mtx
		case 3:
			sharedMtx = mtx
		}
	}
	require.NotNil(t, queryMtx)
	require.NotNil(t, sharedMtx)
	return queryMtx, sharedMtx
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
		{name: "info_not_blocked_by_shared_mutex", held: sharedMtx, call: (*queryTestBeatozApp).info},
		{name: "check_tx_blocked_by_shared_mutex", held: sharedMtx, call: (*queryTestBeatozApp).checkTx, blocked: true},
		{name: "block_not_blocked_by_query_mutex", held: queryMtx, call: (*queryTestBeatozApp).nextBlock},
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

func Test_QueryGate(t *testing.T) {
	for _, test := range []struct {
		name        string
		prepare     []queryTestStep
		call        queryTestStep
		blocked     bool
		queryHeight int64
	}{
		{
			name:        "begin_block_waits_for_query",
			call:        (*queryTestBeatozApp).beginBlock,
			blocked:     true,
			queryHeight: 1,
		},
		{
			name:    "end_block_not_wait_for_query",
			prepare: []queryTestStep{(*queryTestBeatozApp).beginBlock},
			call:    (*queryTestBeatozApp).endBlock,
		},
		{
			name:        "commit_waits_for_query",
			prepare:     []queryTestStep{(*queryTestBeatozApp).beginBlock, (*queryTestBeatozApp).endBlock},
			call:        (*queryTestBeatozApp).commit,
			blocked:     true,
			queryHeight: 2,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			wallets := []*web3.Wallet{makeTestWallet(1), makeTestWallet(2)}
			qa, cleanup := newQueryTestBeatozApp(t, wallets)
			defer cleanup()
			txs := makeTestTransferTxs(t, qa.app, wallets[0], wallets[1], 1, 1)

			for _, step := range test.prepare {
				require.NoError(t, step(qa, txs))
			}

			release := holdLock(qa.app.queryGate.RLock, qa.app.queryGate.RUnlock)
			defer release()

			var err error
			done := runAsync(func() {
				err = test.call(qa, txs)
			})
			if !test.blocked {
				requireDone(t, done, test.name)
				require.NoError(t, err)
				return
			}
			requireBlocked(t, done, test.name)

			var height int64
			var queryErr error
			queryDone := runAsync(func() {
				height, queryErr = qa.queryBlockHeight()
			})
			requireBlocked(t, queryDone, "query arriving while "+test.name)

			release()
			requireDone(t, done, test.name)
			require.NoError(t, err)
			requireDone(t, queryDone, "query arriving while "+test.name)
			require.NoError(t, queryErr)
			require.Equal(t, test.queryHeight, height)
		})
	}
}

func Test_QueryDuringBlockExecution(t *testing.T) {
	const (
		blockCnt      = 20
		txsInBlock    = 5
		queryRoutines = 8
		amount        = 1
	)

	for _, test := range []struct {
		name    string
		checkTx bool
	}{
		{name: "queries"},
		{name: "queries_and_check_tx", checkTx: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			wallets := []*web3.Wallet{makeTestWallet(1), makeTestWallet(2), makeTestWallet(3), makeTestWallet(4)}
			qa, cleanup := newQueryTestBeatozApp(t, wallets)
			defer cleanup()
			refApp, refClient, refCleanup := newTestBeatozApp(t, wallets)
			defer refCleanup()

			txs := makeTestTransferTxs(t, qa.app, wallets[0], wallets[1], blockCnt*txsInBlock, amount)
			checkTxs := makeTestTransferTxs(t, qa.app, wallets[2], wallets[3], 1, amount)
			initBalance := types2.ToGrans(1_000)
			expectedBalance := func(height int64) string {
				received := uint256.NewInt(uint64((height - 1) * txsInBlock * amount))
				return new(uint256.Int).Add(initBalance, received).Dec()
			}

			vmCallData := append(append([]byte{}, wallets[0].Address()...), wallets[1].Address()...)
			reqs := []abcitypes.RequestQuery{
				{Path: "total_supply"},
				{Path: "reward", Data: wallets[0].Address()},
				{Path: "stakes", Data: wallets[0].Address()},
				{Path: "delegatee", Data: wallets[0].Address()},
				{Path: "stakes/total_power"},
				{Path: "stakes/voting_power"},
				{Path: "gov_params"},
				{Path: "proposal"},
				{Path: "vm_call", Data: vmCallData},
				{Path: "txn"},
				{Path: "total_txfee"},
			}

			var committed atomic.Int64
			committed.Store(1)
			stop := make(chan struct{})
			errCh := make(chan error, queryRoutines+1)
			var wg sync.WaitGroup
			var stopOnce sync.Once
			stopAll := func() {
				stopOnce.Do(func() { close(stop) })
				wg.Wait()
			}
			defer stopAll()

			report := func(err error) {
				select {
				case errCh <- err:
				default:
				}
			}

			for r := range queryRoutines {
				wg.Add(1)
				go func(r int) {
					defer wg.Done()
					lastHeight := int64(0)
					for i := r; ; i++ {
						select {
						case <-stop:
							return
						default:
						}

						height, err := qa.queryBlockHeight()
						if err != nil {
							report(err)
							return
						}
						if height < lastHeight {
							report(fmt.Errorf("block_height decreased: %d -> %d", lastHeight, height))
							return
						}
						lastHeight = height

						atHeight := 1 + int64(i)%committed.Load()
						res, err := qa.conns.Query().QuerySync(abcitypes.RequestQuery{
							Path:   "account",
							Data:   wallets[1].Address(),
							Height: atHeight,
						})
						if err != nil || res.Code != abcitypes.CodeTypeOK {
							report(fmt.Errorf("account at %d: %v %s", atHeight, err, res.GetLog()))
							return
						}
						acct := &struct {
							Balance string `json:"balance"`
						}{}
						if err := jsonx.Unmarshal(res.Value, acct); err != nil {
							report(err)
							return
						}
						if acct.Balance != expectedBalance(atHeight) {
							report(fmt.Errorf("account at %d: balance %s, expected %s", atHeight, acct.Balance, expectedBalance(atHeight)))
							return
						}

						req := reqs[i%len(reqs)]
						res, err = qa.conns.Query().QuerySync(req)
						if err != nil || res.Code != abcitypes.CodeTypeOK {
							report(fmt.Errorf("%s: %v %s", req.Path, err, res.GetLog()))
							return
						}
					}
				}(r)
			}

			if test.checkTx {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for {
						select {
						case <-stop:
							return
						default:
						}
						if err := qa.checkTx(checkTxs); err != nil {
							report(err)
							return
						}
					}
				}()
			}

			var hashes [][]byte
			var blockErr error
			blockDone := runAsync(func() {
				for b := range blockCnt {
					hash, err := qa.runBlock(txs[b*txsInBlock : (b+1)*txsInBlock])
					if err != nil {
						blockErr = err
						return
					}
					hashes = append(hashes, hash)
					committed.Store(qa.height)
				}
			})
			select {
			case <-blockDone:
			case <-time.After(time.Minute):
				t.Fatal("block execution did not finish")
			}

			stopAll()
			close(errCh)
			require.NoError(t, blockErr)
			for err := range errCh {
				require.NoError(t, err)
			}

			for b := range blockCnt {
				refHash := runTestBlock(t, refApp, refClient, txs[b*txsInBlock:(b+1)*txsInBlock])
				require.Equal(t, refHash, hashes[b], "app hash at height %d", b+2)
			}
		})
	}
}
