package node

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	cfg "github.com/beatoz/beatoz-go/cmd/config"
	"github.com/beatoz/beatoz-go/cmd/version"
	"github.com/beatoz/beatoz-go/ctrlers/account"
	"github.com/beatoz/beatoz-go/ctrlers/gov"
	"github.com/beatoz/beatoz-go/ctrlers/supply"
	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/ctrlers/upgrade"
	"github.com/beatoz/beatoz-go/ctrlers/vm/evm"
	"github.com/beatoz/beatoz-go/ctrlers/vpower"
	"github.com/beatoz/beatoz-go/genesis"
	"github.com/beatoz/beatoz-go/ledger"
	"github.com/beatoz/beatoz-go/libs/jsonx"
	"github.com/beatoz/beatoz-go/types"
	"github.com/beatoz/beatoz-go/types/crypto"
	"github.com/beatoz/beatoz-go/types/xerrors"
	"github.com/holiman/uint256"
	abcicli "github.com/tendermint/tendermint/abci/client"
	abcitypes "github.com/tendermint/tendermint/abci/types"
	"github.com/tendermint/tendermint/libs/log"
	tmproto "github.com/tendermint/tendermint/proto/tendermint/types"
	tmtypes "github.com/tendermint/tendermint/types"
	tmtime "github.com/tendermint/tendermint/types/time"
	tmver "github.com/tendermint/tendermint/version"
)

var _ abcitypes.Application = (*BeatozApp)(nil)

type BeatozApp struct {
	abcitypes.BaseApplication

	lastBlockCtx *ctrlertypes.BlockContext
	currBlockCtx *ctrlertypes.BlockContext

	metaDB        *MetaDB
	acctCtrler    *account.AcctCtrler
	govCtrler     *gov.GovCtrler
	vpowCtrler    *vpower.VPowerCtrler
	supplyCtrler  *supply.SupplyCtrler
	vmCtrler      *evm.EVMCtrler
	upgradeCtrler *upgrade.UpgradeCtrler
	txExecutor    *TrxExecutor

	localClient abcicli.Client
	rootConfig  *cfg.Config

	logger log.Logger
	mtx    sync.Mutex
}

func NewBeatozApp(config *cfg.Config, logger log.Logger) *BeatozApp {
	metaDB, err := OpenMetaDB("beatoz_app", config.DBDir())
	if err != nil {
		panic(err)
	}

	govCtrler, err := gov.NewGovCtrler(config, logger)
	if err != nil {
		panic(err)
	}

	acctCtrler, err := account.NewAcctCtrler(config, logger)
	if err != nil {
		panic(err)
	}

	vpowCtrler, err := vpower.NewVPowerCtrler(config, int(govCtrler.MaxValidatorCnt()), govCtrler.MinValidatorPower(), govCtrler.MinSelfPowerRate(), logger)
	if err != nil {
		panic(err)
	}

	supplyCtrler, err := supply.NewSupplyCtrler(config, logger)
	if err != nil {
		panic(err)
	}

	vmCtrler := evm.NewEVMCtrler(config, acctCtrler, logger)

	upgradeCtrler, err := upgrade.NewUpgradeCtrler(config, logger)
	if err != nil {
		panic(err)
	}

	txExecutor := NewTrxExecutor(logger)

	app := &BeatozApp{
		metaDB:        metaDB,
		acctCtrler:    acctCtrler,
		govCtrler:     govCtrler,
		vpowCtrler:    vpowCtrler,
		supplyCtrler:  supplyCtrler,
		vmCtrler:      vmCtrler,
		upgradeCtrler: upgradeCtrler,
		txExecutor:    txExecutor,
		rootConfig:    config,
		logger:        logger,
	}
	app.upgradeCtrler.SetMigration(UpgradeName, app.migrate)

	return app
}

func (ctrler *BeatozApp) Start() error {
	ctrler.txExecutor.start()
	return nil
}

func (ctrler *BeatozApp) Stop() error {
	ctrler.mtx.Lock()
	defer ctrler.mtx.Unlock()

	ctrler.txExecutor.stop()

	if err := ctrler.acctCtrler.Close(); err != nil {
		return err
	}
	if err := ctrler.govCtrler.Close(); err != nil {
		return err
	}
	if err := ctrler.vpowCtrler.Close(); err != nil {
		return err
	}
	if err := ctrler.supplyCtrler.Close(); err != nil {
		return err
	}
	if err := ctrler.vmCtrler.Close(); err != nil {
		return err
	}
	if err := ctrler.upgradeCtrler.Close(); err != nil {
		return err
	}
	if err := ctrler.metaDB.Close(); err != nil {
		return err
	}
	return nil
}

func (ctrler *BeatozApp) SetLocalClient(client abcicli.Client) {
	ctrler.mtx.Lock()
	defer ctrler.mtx.Unlock()

	ctrler.localClient = client
}

func (ctrler *BeatozApp) Bootstrap() xerrors.XError {
	ctrler.logger.Info("Bootstrap", "version", tmver.ABCIVersion, "AppVersion", version.String())

	ctrler.lastBlockCtx = ctrler.metaDB.LastBlockContext()
	if ctrler.lastBlockCtx == nil {
		// genesis ???
		ctrler.lastBlockCtx = ctrlertypes.NewBlockContext(
			abcitypes.RequestBeginBlock{
				Header: tmproto.Header{
					ChainID: ctrler.rootConfig.ChainIdHex(),
					Height:  0,
					Time:    tmtime.Canonical(time.Now()),
				},
			},
			ctrler.govCtrler, ctrler.acctCtrler, ctrler.vmCtrler, ctrler.supplyCtrler, ctrler.vpowCtrler, ctrler.upgradeCtrler,
		)
	} else {
		ctrler.lastBlockCtx.GovHandler = ctrler.govCtrler
		ctrler.lastBlockCtx.AcctHandler = ctrler.acctCtrler
		ctrler.lastBlockCtx.EVMHandler = ctrler.vmCtrler
		ctrler.lastBlockCtx.SupplyHandler = ctrler.supplyCtrler
		ctrler.lastBlockCtx.VPowerHandler = ctrler.vpowCtrler
		ctrler.lastBlockCtx.UpgradeHandler = ctrler.upgradeCtrler

		var chainId *uint256.Int
		var err error
		_cidstr := ctrler.lastBlockCtx.ChainID()
		if strings.HasPrefix(_cidstr, "0x") {
			chainId, err = uint256.FromHex(_cidstr)
		} else {
			chainId, err = uint256.FromDecimal(_cidstr)
		}
		if err != nil {
			return xerrors.NewOrdinary("invalid chain_id").Wrap(err)
		}

		if chainId.Cmp(ctrler.rootConfig.ChainId()) != 0 {
			return xerrors.NewOrdinary("chain_id is not same").Wrapf("genesis(%v), actual(%v)", ctrler.rootConfig.ChainId(), chainId)
		}
	}

	// Apply the ledger version for the next block according to IsBTIP45.
	startupLedgerVersion := ledger.LedgerVersionAt(
		ctrler.lastBlockCtx.ChainID(),
		ctrler.lastBlockCtx.Height()+1,
	)
	if xerr := ctrler.upgradeLedgerVersion(startupLedgerVersion); xerr != nil {
		return xerrors.NewOrdinary("failed to finalize startup ledger version").Wrapf("version %v", startupLedgerVersion).Wrap(xerr)
	}

	if ctrler.lastBlockCtx.Height() > 0 &&
		types.IsBTIP61(ctrler.lastBlockCtx.ChainID(), ctrler.lastBlockCtx.Height()+1) {
		if xerr := ctrler.govCtrler.InitMaxVotingStartDelayBlocks(); xerr != nil {
			return xerrors.NewOrdinary("failed to apply BTIP61 governance parameters").Wrap(xerr)
		}
	}

	if ctrler.lastBlockCtx.Height() > 0 &&
		types.IsBTIP64(ctrler.lastBlockCtx.ChainID(), ctrler.lastBlockCtx.Height()+1) {
		if xerr := ctrler.govCtrler.InitMinUpgradeDelayBlocks(); xerr != nil {
			return xerrors.NewOrdinary("failed to apply BTIP64 governance parameters").Wrap(xerr)
		}
	}

	if !types.IsBTIP64(ctrler.lastBlockCtx.ChainID(), ctrler.lastBlockCtx.Height()+1) {
		if UpgradeName != "" {
			return xerrors.NewOrdinary("wrong binary").Wrapf("binary upgrade name %q before BTIP64", UpgradeName)
		}
	} else if ctrler.lastBlockCtx.Height() > 0 {
		if xerr := ctrler.upgradeCtrler.CheckUpgradeBinary(ctrler.lastBlockCtx.Height()); xerr != nil {
			return xerrors.NewOrdinary("failed to check upgrade binary").Wrap(xerr)
		}
	}

	// create signers
	ctrlertypes.InitSigner(ctrler.rootConfig.ChainId())

	// Reset CreateEmptyBlocksInterval of consensus engine
	// Note that the `create_empty_blocks_interval` of `config.toml` does not work anymore.
	ctrler.rootConfig.Consensus.CreateEmptyBlocksInterval = time.Duration(ctrler.govCtrler.EmptyBlockIntervalSecs()) * time.Second

	ctrler.logger.Info("last block information",
		"chainID", ctrler.lastBlockCtx.ChainID(),
		"height", ctrler.lastBlockCtx.Height(),
		"appHash", ctrler.lastBlockCtx.AppHash(),
		"blockSizeLimit", ctrler.lastBlockCtx.GetBlockSizeLimit(),
		"blockGasLimit", ctrler.lastBlockCtx.GetBlockGasLimit(),
		"blockInterval", ctrler.rootConfig.Consensus.CreateEmptyBlocksInterval.String(),
	)

	return nil
}

func (ctrler *BeatozApp) Info(info abcitypes.RequestInfo) abcitypes.ResponseInfo {
	return abcitypes.ResponseInfo{
		Data:             "",
		Version:          tmver.ABCIVersion,
		AppVersion:       version.Major(),
		LastBlockHeight:  ctrler.lastBlockCtx.Height(),
		LastBlockAppHash: ctrler.lastBlockCtx.AppHash(),
	}
}

// InitChain is called only when Info returns 0 as the ResponseInfo::LastBlockHeight.
func (ctrler *BeatozApp) InitChain(req abcitypes.RequestInitChain) abcitypes.ResponseInitChain {
	appState, initTotalSupply, xerr := checkRequestInitChain(req)
	if xerr != nil {
		ctrler.logger.Error("wrong request", "error", xerr)
		panic(xerr)
	}

	if xerr := ctrler.govCtrler.InitLedger(appState); xerr != nil {
		ctrler.logger.Error("fail to initialize governance controller", "error", xerr)
		panic(xerr)
	}
	if xerr := ctrler.acctCtrler.InitLedger(appState); xerr != nil {
		ctrler.logger.Error("fail to initialize account controller", "error", xerr)
		panic(xerr)
	}

	if xerr := ctrler.supplyCtrler.InitLedger(initTotalSupply); xerr != nil {
		ctrler.logger.Error("fail to initialize supply controller", "error", xerr)
	}

	if xerr := ctrler.vpowCtrler.InitLedger(req.Validators); xerr != nil {
		ctrler.logger.Error("fail to initialize voting power controller", "error", xerr)
		panic(xerr)
	}

	if xerr := ctrler.vmCtrler.InitLedger(req.ChainId); xerr != nil {
		ctrler.logger.Error("fail to initialize vm controller", "error", xerr)
		panic(xerr)
	}

	if xerr := ctrler.upgradeCtrler.InitLedger(appState); xerr != nil {
		ctrler.logger.Error("fail to initialize upgrade controller", "error", xerr)
		panic(xerr)
	}

	appHash, err := appState.Hash()
	if err != nil {
		panic(err)
	}

	reqChainId, err := uint256.FromHex(req.GetChainId())
	if err != nil {
		reqChainId, err = uint256.FromDecimal(req.GetChainId())
	}
	if err != nil || reqChainId.Hex() != ctrler.lastBlockCtx.ChainID() {
		xerr := xerrors.NewOrdinary("chain_id is not same").Wrapf("genesis(%v), actual(%v)", ctrler.lastBlockCtx.ChainID(), req.GetChainId())
		ctrler.logger.Error("wrong request", "error", xerr)
		panic(xerr)
	}

	// set initial block info
	ctrler.lastBlockCtx.SetBlockSizeLimit(req.ConsensusParams.Block.MaxBytes)
	ctrler.lastBlockCtx.SetBlockGasLimit(req.ConsensusParams.Block.MaxGas)
	ctrler.lastBlockCtx.SetAppHash(appHash)

	// Reset CreateEmptyBlocksInterval of consensus engine
	// Note that the `create_empty_blocks_interval` of `config.toml` does not work anymore.
	ctrler.rootConfig.Consensus.CreateEmptyBlocksInterval = time.Duration(ctrler.govCtrler.EmptyBlockIntervalSecs()) * time.Second

	ctrler.logger.Info("InitChain",
		"chainID", ctrler.lastBlockCtx.ChainID(),
		"height", ctrler.lastBlockCtx.Height(),
		"appHash", ctrler.lastBlockCtx.AppHash(),
		"blockSizeLimit", ctrler.lastBlockCtx.GetBlockSizeLimit(),
		"blockGasLimit", ctrler.lastBlockCtx.GetBlockGasLimit(),
		"blockInterval", ctrler.rootConfig.Consensus.CreateEmptyBlocksInterval.String(),
	)

	// these values will be saved as state of the consensus engine.
	return abcitypes.ResponseInitChain{
		AppHash: appHash,
	}
}

func (ctrler *BeatozApp) CheckTx(req abcitypes.RequestCheckTx) abcitypes.ResponseCheckTx {
	ctrler.mtx.Lock()
	defer ctrler.mtx.Unlock()

	switch req.Type {
	case abcitypes.CheckTxType_New:
		_bctx := ctrlertypes.ExpectNextBlockContext(
			ctrler.lastBlockCtx,
			time.Duration(ctrler.govCtrler.EmptyBlockIntervalSecs())*time.Second,
		)
		txctx, xerr := ctrlertypes.NewTrxContext(
			req.Tx,
			_bctx,
			false,
		)
		if xerr != nil {
			xerr = xerrors.ErrCheckTx.Wrap(xerr)
			ctrler.logger.Error("CheckTx", "error", xerr)
			return abcitypes.ResponseCheckTx{
				Code: xerr.Code(),
				Log:  xerr.Error(),
			}
		}

		xerr = ctrler.txExecutor.ExecuteSync(txctx)
		if xerr != nil {
			xerr = xerrors.ErrCheckTx.Wrap(xerr)
			ctrler.logger.Error("CheckTx", "error", xerr)
			return abcitypes.ResponseCheckTx{
				Code:      xerr.Code(),
				Log:       xerr.Error(),
				GasWanted: txctx.Tx.Gas,
			}
		}

		return abcitypes.ResponseCheckTx{
			Code:      abcitypes.CodeTypeOK,
			GasWanted: txctx.Tx.Gas,
			GasUsed:   txctx.GasUsed,
		}
	case abcitypes.CheckTxType_Recheck:
		// do Tx validation minimally
		// validate amount and nonce of sender, which may have been changed.
		tx := &ctrlertypes.Trx{}
		if xerr := tx.Decode(req.Tx); xerr != nil {
			xerr = xerrors.ErrCheckTx.Wrap(xerr)
			ctrler.logger.Error("ReCheckTx", "error", xerr)
			return abcitypes.ResponseCheckTx{
				Code: xerr.Code(),
				Log:  xerr.Error(),
			}
		}

		sender := ctrler.acctCtrler.FindAccount(tx.From, false)
		if sender == nil {
			xerr := xerrors.ErrCheckTx.Wrap(xerrors.ErrNotFoundAccount.Wrapf("sender address: %v", tx.From))
			ctrler.logger.Error("ReCheckTx", "error", xerr)
			return abcitypes.ResponseCheckTx{
				Code:      xerr.Code(),
				Log:       xerr.Error(),
				GasWanted: tx.Gas,
			}
		}

		var payer *ctrlertypes.Account
		if tx.Payer != nil {
			payer = ctrler.acctCtrler.FindAccount(tx.Payer, false)
			if payer == nil {
				xerr := xerrors.ErrCheckTx.Wrap(xerrors.ErrNotFoundAccount.Wrapf("payer address: %v", tx.Payer))
				ctrler.logger.Error("ReCheckTx", "error", xerr)
				return abcitypes.ResponseCheckTx{
					Code:      xerr.Code(),
					Log:       xerr.Error(),
					GasWanted: tx.Gas,
				}
			}
		}

		var xerr xerrors.XError
		for {
			//
			// simple tx validation
			// check balance
			feeAmt := types.GasToFee(tx.Gas, tx.GasPrice)
			if payer == nil {
				needAmt := new(uint256.Int).Add(feeAmt, tx.Amount)
				if xerr = sender.CheckBalance(needAmt); xerr != nil {
					break
				}
			} else {
				if xerr = sender.CheckBalance(tx.Amount); xerr != nil {
					break
				}
				if xerr = payer.CheckBalance(feeAmt); xerr != nil {
					break
				}
			}

			// check nonce
			if xerr = sender.CheckNonce(tx.Nonce); xerr != nil {
				xerr = xerr.Wrap(fmt.Errorf("ledger: %v, tx:%v, address: %v, txhash: %X", sender.GetNonce(), tx.Nonce, sender.Address, tmtypes.Tx(req.Tx).Hash()))
				break
			}

			//
			// simple tx execution
			// update account

			sender.AddNonce()

			if payer == nil {
				needAmt := new(uint256.Int).Add(feeAmt, tx.Amount)
				if xerr = sender.SubBalance(needAmt); xerr != nil {
					break
				}
				if xerr = ctrler.acctCtrler.SetAccount(sender, false); xerr != nil {
					break
				}
			} else {
				if xerr = sender.SubBalance(tx.Amount); xerr != nil {
					break
				}
				if xerr = payer.SubBalance(feeAmt); xerr != nil {
					break
				}
				if xerr = ctrler.acctCtrler.SetAccount(sender, false); xerr != nil {
					break
				}
				if xerr = ctrler.acctCtrler.SetAccount(payer, false); xerr != nil {
					break
				}
			}
			break
		}

		errCode := abcitypes.CodeTypeOK
		errLog := ""
		if xerr != nil {
			xerr = xerrors.ErrCheckTx.Wrap(xerr)
			errCode = xerr.Code()
			errLog = xerr.Error()
		}

		return abcitypes.ResponseCheckTx{
			Code:      errCode,
			Log:       errLog,
			GasWanted: tx.Gas,
			GasUsed:   tx.Gas,
		}
	}
	return abcitypes.ResponseCheckTx{Code: abcitypes.CodeTypeOK}
}

func (ctrler *BeatozApp) BeginBlock(req abcitypes.RequestBeginBlock) abcitypes.ResponseBeginBlock {
	if req.Header.Height != ctrler.lastBlockCtx.Height()+1 {
		panic(fmt.Errorf("error block height: expected(%v), actual(%v)", ctrler.lastBlockCtx.Height()+1, req.Header.Height))
	}
	ctrler.logger.Debug("BeatozApp::BeginBlock",
		"height", req.Header.Height,
		"hash", req.Hash,
		"prev.hash", req.Header.LastBlockId.Hash)

	ctrler.mtx.Lock()
	defer ctrler.mtx.Unlock()

	ctrler.currBlockCtx = ctrlertypes.NewBlockContext(
		req,
		ctrler.govCtrler,
		ctrler.acctCtrler,
		ctrler.vmCtrler,
		ctrler.supplyCtrler,
		ctrler.vpowCtrler,
		ctrler.upgradeCtrler,
	)
	ctrler.currBlockCtx.SetBlockSizeLimit(ctrler.govCtrler.BlockSizeLimit())
	ctrler.currBlockCtx.SetBlockGasLimit(ctrler.govCtrler.BlockGasLimit())

	var beginBlockEvents []abcitypes.Event

	evs, xerr := ctrler.upgradeCtrler.BeginBlock(ctrler.currBlockCtx)
	if xerr != nil {
		ctrler.logger.Error("failed to execute BeginBlock of upgradeCtrler", "error", xerr)
		panic(xerr)
	}
	beginBlockEvents = append(beginBlockEvents, evs...)

	evs, xerr = ctrler.govCtrler.BeginBlock(ctrler.currBlockCtx)
	if xerr != nil {
		ctrler.logger.Error("failed to execute BeginBlock of govCtrler", "error", xerr)
		panic(xerr)
	}
	beginBlockEvents = append(beginBlockEvents, evs...)

	evs, xerr = ctrler.acctCtrler.BeginBlock(ctrler.currBlockCtx)
	if xerr != nil {
		ctrler.logger.Error("failed to execute BeginBlock of acctCtrler", "error", xerr)
		panic(xerr)
	}
	beginBlockEvents = append(beginBlockEvents, evs...)

	evs, xerr = ctrler.supplyCtrler.BeginBlock(ctrler.currBlockCtx)
	if xerr != nil {
		ctrler.logger.Error("failed to execute BeginBlock of supplyCtrler", "error", xerr)
		panic(xerr)
	}
	beginBlockEvents = append(beginBlockEvents, evs...)

	evs, xerr = ctrler.vpowCtrler.BeginBlock(ctrler.currBlockCtx)
	if xerr != nil {
		ctrler.logger.Error("failed to execute BeginBlock of vpowCtrler", "error", xerr)
		panic(xerr)
	}
	beginBlockEvents = append(beginBlockEvents, evs...)

	evs, xerr = ctrler.vmCtrler.BeginBlock(ctrler.currBlockCtx)
	if xerr != nil {
		ctrler.logger.Error("failed to execute BeginBlock of vmCtrler", "error", xerr)
		panic(xerr)
	}
	beginBlockEvents = append(beginBlockEvents, evs...)

	return abcitypes.ResponseBeginBlock{
		Events: beginBlockEvents,
	}
}

func (ctrler *BeatozApp) upgradeLedgerVersion(target ledger.LedgerVersion) xerrors.XError {
	handlers := []ctrlertypes.ILedgerVersionHandler{
		ctrler.acctCtrler,
		ctrler.govCtrler,
		ctrler.supplyCtrler,
		ctrler.vpowCtrler,
		ctrler.upgradeCtrler,
	}
	for _, h := range handlers {
		if xerr := h.UpgradeLedgerVersion(target); xerr != nil {
			return xerr
		}
	}
	return nil
}

func (ctrler *BeatozApp) DeliverTx(req abcitypes.RequestDeliverTx) abcitypes.ResponseDeliverTx {
	ctrler.mtx.Lock()
	defer ctrler.mtx.Unlock()

	//
	// Parallel tx processing.
	// Just request to create `TrxContext` with `req RequestDeliverTx`.
	// The executions for this `req RequestDeliverTx` will be done in `EncBlockSync`
	ctrler.currBlockCtx.AddTxsCnt(1)
	ctrler.txExecutor.Add(
		&req,
		func(req *abcitypes.RequestDeliverTx, idx int) (*ctrlertypes.TrxContext, *abcitypes.ResponseDeliverTx) {
			txctx, xerr := ctrlertypes.NewTrxContext(req.Tx,
				ctrler.currBlockCtx,
				true)
			if xerr != nil {
				xerr = xerrors.ErrDeliverTx.Wrap(xerr)
				ctrler.logger.Error("asyncPrepareTrxContext", "error", xerr)

				return nil, &abcitypes.ResponseDeliverTx{
					Code: xerr.Code(),
					Log:  xerr.Error(),
				}
			}

			txctx.TxIdx = idx
			return txctx, nil
		},
	)

	// this return value has no meaning.
	return abcitypes.ResponseDeliverTx{}
}

// asyncExecTrxContext is called in parallel tx processing
func (ctrler *BeatozApp) asyncExecTrxContext(txctx *ctrlertypes.TrxContext) *abcitypes.ResponseDeliverTx {
	if types.IsBTIP35(txctx.ChainID(), txctx.Height()) {
		return ctrler.asyncExecTrxContextBTIP35(txctx)
	}
	return ctrler._asyncExecTrxContext(txctx)
}

func (ctrler *BeatozApp) asyncExecTrxContextBTIP35(txctx *ctrlertypes.TrxContext) *abcitypes.ResponseDeliverTx {
	// add default event attrs
	txctx.Events = append(txctx.Events, abcitypes.Event{
		Type: ctrlertypes.TxEventType,
		Attributes: []abcitypes.EventAttribute{
			{Key: []byte(ctrlertypes.EVENT_ATTR_TXTYPE), Value: []byte(txctx.Tx.TypeString()), Index: true},
			{Key: []byte(ctrlertypes.EVENT_ATTR_TXSENDER), Value: []byte(txctx.Tx.From.String()), Index: true},
			{Key: []byte(ctrlertypes.EVENT_ATTR_TXRECVER), Value: []byte(txctx.Tx.To.String()), Index: true},
			{Key: []byte(ctrlertypes.EVENT_ATTR_AMOUNT), Value: []byte(txctx.Tx.Amount.Dec()), Index: false},
		},
	})
	ethHashAttr := appendEthHashEventAttribute(txctx)

	xerr := ctrler.txExecutor.ExecuteSync(txctx)
	if xerr == nil || types.IsBTIP45(txctx.ChainID(), txctx.Height()) {
		ctrler.currBlockCtx.AddFee(types.GasToFee(txctx.GasUsed, ctrler.govCtrler.GasPrice()))
	}

	if xerr != nil {
		xerr = xerrors.ErrDeliverTx.Wrap(xerr)
		ctrler.logger.Error("asyncExecTrxContextBTIP35", "error", xerr)

		resp := &abcitypes.ResponseDeliverTx{
			Code:      xerr.Code(),
			Log:       xerr.Error(),
			GasWanted: txctx.Tx.Gas,
			GasUsed:   txctx.GasUsed,
		}
		if ethHashAttr != nil && txctx.GasUsed > 0 {
			txctx.Events = []abcitypes.Event{{Type: ctrlertypes.TxEventType, Attributes: []abcitypes.EventAttribute{*ethHashAttr}}}
			resp.Events = txctx.Events
		}
		return resp
	}

	_, evtRoot := txctx.EventRoot()
	return &abcitypes.ResponseDeliverTx{
		Code:      abcitypes.CodeTypeOK,
		GasWanted: txctx.Tx.Gas,
		GasUsed:   txctx.GasUsed,
		Data:      evtRoot,
		Events:    txctx.Events,
	}
}

func (ctrler *BeatozApp) _asyncExecTrxContext(txctx *ctrlertypes.TrxContext) *abcitypes.ResponseDeliverTx {
	xerr := ctrler.txExecutor.ExecuteSync(txctx)
	if xerr != nil {
		xerr = xerrors.ErrDeliverTx.Wrap(xerr)
		ctrler.logger.Error("asyncExecTrxContext", "error", xerr)

		// add event
		txctx.Events = append(txctx.Events, abcitypes.Event{
			Type: ctrlertypes.TxEventType,
			Attributes: []abcitypes.EventAttribute{
				{Key: []byte(ctrlertypes.EVENT_ATTR_TXTYPE), Value: []byte(txctx.Tx.TypeString()), Index: true},
				{Key: []byte(ctrlertypes.EVENT_ATTR_TXSENDER), Value: []byte(txctx.Tx.From.String()), Index: true},
				{Key: []byte(ctrlertypes.EVENT_ATTR_TXSTATUS), Value: []byte(strconv.Itoa(int(xerr.Code()))), Index: false},
			},
		})

		if txctx.GasUsed > 0 {
			appendEthHashEventAttribute(txctx)
		}
		_, evtRoot := txctx.EventRoot()
		return &abcitypes.ResponseDeliverTx{
			Code:      xerr.Code(),
			Log:       xerr.Error(),
			GasWanted: txctx.Tx.Gas,
			GasUsed:   txctx.GasUsed,
			Data:      evtRoot,
			Events:    txctx.Events,
		}
	} else {

		ctrler.currBlockCtx.AddFee(types.GasToFee(txctx.GasUsed, ctrler.govCtrler.GasPrice()))

		// add event
		txctx.Events = append(txctx.Events, abcitypes.Event{
			Type: ctrlertypes.TxEventType,
			Attributes: []abcitypes.EventAttribute{
				{Key: []byte(ctrlertypes.EVENT_ATTR_TXTYPE), Value: []byte(txctx.Tx.TypeString()), Index: true},
				{Key: []byte(ctrlertypes.EVENT_ATTR_TXSENDER), Value: []byte(txctx.Tx.From.String()), Index: true},
				{Key: []byte(ctrlertypes.EVENT_ATTR_TXRECVER), Value: []byte(txctx.Tx.To.String()), Index: true},
				{Key: []byte(ctrlertypes.EVENT_ATTR_ADDRPAIR), Value: []byte(txctx.Tx.From.String() + txctx.Tx.To.String()), Index: true},
				{Key: []byte(ctrlertypes.EVENT_ATTR_AMOUNT), Value: []byte(txctx.Tx.Amount.Dec()), Index: false},
				{Key: []byte(ctrlertypes.EVENT_ATTR_TXSTATUS), Value: []byte("0"), Index: false},
			},
		})

		appendEthHashEventAttribute(txctx)
		_, evtRoot := txctx.EventRoot()
		return &abcitypes.ResponseDeliverTx{
			Code:      abcitypes.CodeTypeOK,
			GasWanted: txctx.Tx.Gas,
			GasUsed:   txctx.GasUsed,
			Data:      evtRoot,
			Events:    txctx.Events,
		}
	}
}

func appendEthHashEventAttribute(txctx *ctrlertypes.TrxContext) *abcitypes.EventAttribute {
	event := txctx.LastEventOfType(ctrlertypes.TxEventType)
	if event == nil {
		return nil
	}
	hash, xerr := ctrlertypes.EthHash(txctx.Tx)
	if xerr != nil || hash == nil {
		return nil
	}
	attr := ctrlertypes.EthHashEventAttribute(hash)
	event.Attributes = append(event.Attributes, attr)
	return &attr
}

func (ctrler *BeatozApp) EndBlock(req abcitypes.RequestEndBlock) abcitypes.ResponseEndBlock {
	ctrler.logger.Debug("BeatozApp::EndBlock",
		"height", req.Height)

	ctrler.mtx.Lock()
	defer ctrler.mtx.Unlock()

	{
		//
		// Execute all transactions
		//
		client := ctrler.localClient.(*beatozLocalClient)

		ctrler.txExecutor.TrxPreparer.Wait()
		// for debugging
		if ctrler.txExecutor.TrxPreparer.resultCount() != ctrler.currBlockCtx.TxsCnt() {
			ctrler.logger.Error("transaction count mismatch",
				"prepared", ctrler.txExecutor.TrxPreparer.resultCount(),
				"blockTxs", ctrler.currBlockCtx.TxsCnt())
		}

		// Execute every transaction in its own `TrxContext` sequentially
		for idx, ret := range ctrler.txExecutor.TrxPreparer.resultList() {
			// for debugging
			if ret == nil {
				panic(fmt.Sprintf("error: ret[%v] is nil. total result count: %v", idx, ctrler.txExecutor.TrxPreparer.resultCount()))
			} else if idx != ret.idx {
				panic(fmt.Sprintf("error: wrong transaction index. idx:%v, param.idx:%v", idx, ret.idx))
			}

			// `param.txctx` may be `nil`, which means an error occurred in generating `TrxContext`.
			// The `ResponseDeliverTx` with the error for this tx (`param.reqDeliverTx`)
			// already exists in `param.resDeliverTx` and it is written to blockchain as invalid tx.
			if ret.txctx != nil {
				ret.resDeliverTx = ctrler.asyncExecTrxContext(ret.txctx)
			}

			// the `client.Callback` will be called.
			// this callback function is set before calling `client.DeliverTxAsync`
			// in `execBlockOnProxyApp`(`github.com/tendermint/tendermint/state/execution.go`).
			client.callback(
				abcitypes.ToRequestDeliverTx(*ret.reqDeliverTx),
				abcitypes.ToResponseDeliverTx(*ret.resDeliverTx),
			)
		}
		ctrler.txExecutor.TrxPreparer.reset()
	}

	var beginBlockEvents []abcitypes.Event

	evts, xerr := ctrler.govCtrler.EndBlock(ctrler.currBlockCtx)
	if xerr != nil {
		ctrler.logger.Error("fail to execute EndBlock of govCtrler", "error", xerr)
		panic(xerr)
	}
	beginBlockEvents = append(beginBlockEvents, evts...)

	evts, xerr = ctrler.acctCtrler.EndBlock(ctrler.currBlockCtx)
	if xerr != nil {
		ctrler.logger.Error("fail to execute EndBlock of acctCtrler", "error", xerr)
		panic(xerr)
	}
	beginBlockEvents = append(beginBlockEvents, evts...)

	//
	// NOTE:
	// supplyCtrler.EncBlock should be called before vpowCtrler.EndBlock
	// to mint additional issuance based on the vpowCtrler.lastValidators of the previous block.
	// If you want to mint based on the lastValidators updated by transactions in the current block,
	// call it after vpowCtrler.EndBlock.
	evts, xerr = ctrler.supplyCtrler.EndBlock(ctrler.currBlockCtx)
	if xerr != nil {
		ctrler.logger.Error("fail to execute EndBlock of supplyCtrler", "error", xerr)
		panic(xerr)
	}
	beginBlockEvents = append(beginBlockEvents, evts...)

	evts, xerr = ctrler.vpowCtrler.EndBlock(ctrler.currBlockCtx)
	if xerr != nil {
		ctrler.logger.Error("fail to execute EndBlock of vpowCtrler", "error", xerr)
		panic(xerr)
	}
	beginBlockEvents = append(beginBlockEvents, evts...)

	evts, xerr = ctrler.vmCtrler.EndBlock(ctrler.currBlockCtx)
	if xerr != nil {
		ctrler.logger.Error("fail to execute EndBlock of vmCtrler", "error", xerr)
		panic(xerr)
	}
	beginBlockEvents = append(beginBlockEvents, evts...)

	evts, xerr = ctrler.upgradeCtrler.EndBlock(ctrler.currBlockCtx)
	if xerr != nil {
		ctrler.logger.Error("fail to execute EndBlock of upgradeCtrler", "error", xerr)
		panic(xerr)
	}
	beginBlockEvents = append(beginBlockEvents, evts...)

	var consensusParams *abcitypes.ConsensusParams
	nxBlockSizeLimit := ctrler.govCtrler.BlockSizeLimit()
	nxBlockGasLimit := ctrler.govCtrler.BlockGasLimit()

	if nxBlockSizeLimit != ctrler.currBlockCtx.GetBlockSizeLimit() ||
		nxBlockGasLimit != ctrler.currBlockCtx.GetBlockGasLimit() {

		consensusParams = &abcitypes.ConsensusParams{
			Block: &abcitypes.BlockParams{
				MaxBytes: nxBlockSizeLimit,
				MaxGas:   nxBlockGasLimit,
			},
		}

		ctrler.logger.Info("Update BlockParams",
			"height", req.Height,
			"block size limit(origin)", ctrler.currBlockCtx.GetBlockSizeLimit(),
			"block size limit(new)   ", nxBlockSizeLimit,
			"block size limit(origin)", ctrler.currBlockCtx.GetBlockGasLimit(),
			"block size limit(origin)", nxBlockGasLimit,
		)
	}

	return abcitypes.ResponseEndBlock{
		ValidatorUpdates:      ctrler.currBlockCtx.ValUpdates,
		ConsensusParamUpdates: consensusParams,
		Events:                beginBlockEvents,
	}
}

func (ctrler *BeatozApp) Commit() abcitypes.ResponseCommit {
	ctrler.mtx.Lock()
	defer ctrler.mtx.Unlock()

	height := ctrler.currBlockCtx.Height()
	ctrler.logger.Debug("BeatozApp::Commit", "height", height)

	hasher := crypto.DefaultHasher()

	// NOTE: DON'T CHANGE the controllers order.
	ctrlers := []ctrlertypes.ILedgerHandler{
		ctrler.govCtrler,
		ctrler.acctCtrler,
		ctrler.supplyCtrler,
		ctrler.vpowCtrler,
		ctrler.vmCtrler,
	}
	if types.IsBTIP64(ctrler.currBlockCtx.ChainID(), height) {
		ctrlers = append(ctrlers, ctrler.upgradeCtrler)
	}

	for _, ctr := range ctrlers {
		hash, ver, xerr := ctr.Commit()
		if xerr != nil {
			panic(xerr)
		}
		if height != ver {
			panic(fmt.Sprintf("Not same version: expected(height): %d, actual: %d, controller: %s",
				height, ver, reflect.TypeOf(ctr).Elem().Name()))
		}
		_, _ = hasher.Write(hash)
	}

	appHash := hasher.Sum(nil)

	ctrler.currBlockCtx.SetAppHash(appHash)
	ctrler.logger.Debug("Finish BeatozApp::Commit",
		"height", height,
		"txs", ctrler.currBlockCtx.TxsCnt(),
		"appHash", ctrler.currBlockCtx.AppHash())
	_ = ctrler.metaDB.PutLastBlockContext(ctrler.currBlockCtx)
	ctrler.lastBlockCtx = ctrler.currBlockCtx
	ctrler.currBlockCtx = nil

	// Apply the ledger version for the next block according to IsBTIP45.
	targetLedgerVersion := ledger.LedgerVersionAt(ctrler.lastBlockCtx.ChainID(), height+1)
	if xerr := ctrler.upgradeLedgerVersion(targetLedgerVersion); xerr != nil {
		ctrler.logger.Error("failed to upgrade ledger version", "error", xerr)
		panic(xerr)
	}

	if types.IsBTIP61(ctrler.lastBlockCtx.ChainID(), height+1) {
		if xerr := ctrler.govCtrler.InitMaxVotingStartDelayBlocks(); xerr != nil {
			ctrler.logger.Error("failed to apply BTIP61 governance parameters", "error", xerr)
			panic(xerr)
		}
	}

	if types.IsBTIP64(ctrler.lastBlockCtx.ChainID(), height+1) {
		if xerr := ctrler.govCtrler.InitMinUpgradeDelayBlocks(); xerr != nil {
			ctrler.logger.Error("failed to apply BTIP64 governance parameters", "error", xerr)
			panic(xerr)
		}
	}

	if ctrler.rootConfig.RPC.ListenAddress != "" {
		if ctrler.lastBlockCtx.TxsCnt() > 0 {
			txn := ctrler.metaDB.Txn() + uint64(ctrler.lastBlockCtx.TxsCnt())
			_ = ctrler.metaDB.PutTxn(txn)
		}
		if ctrler.lastBlockCtx.SumFee().Sign() > 0 {
			feeTotal := new(uint256.Int).Add(ctrler.metaDB.TotalTxFee(), ctrler.lastBlockCtx.SumFee())
			_ = ctrler.metaDB.PutTotalTxFee(feeTotal)
		}
	}

	return abcitypes.ResponseCommit{
		Data: appHash[:],
	}
}

func checkRequestInitChain(req abcitypes.RequestInitChain) (*genesis.GenesisAppState, *uint256.Int, error) {
	//
	// genesis voting power
	genVotinPower := int64(0)
	for _, val := range req.Validators {
		genVotinPower += val.Power
	}
	genVotingPowerAmt := types.PowerToAmount(genVotinPower)

	genAppState := &genesis.GenesisAppState{}
	if err := jsonx.Unmarshal(req.AppStateBytes, genAppState); err != nil {
		return nil, nil, err
	}

	//
	// initial supply
	genTotalSupply := genVotingPowerAmt.Clone()
	for _, holder := range genAppState.AssetHolders {
		_ = genTotalSupply.Add(genTotalSupply, holder.Balance)
	}

	govParams := genAppState.GovParams
	maxTotalSupply := govParams.MaxTotalSupply()
	if genTotalSupply.Cmp(maxTotalSupply) > 0 {
		return nil, nil, fmt.Errorf("error: initial supply (%d) cannot exceed max total supply (%d)", genTotalSupply, maxTotalSupply)
	}
	return genAppState, genTotalSupply, nil
}
