package node

import (
	"encoding/binary"
	"fmt"

	"github.com/beatoz/beatoz-go/libs/jsonx"
	rtypes "github.com/beatoz/beatoz-go/types"
	"github.com/beatoz/beatoz-go/types/bytes"
	"github.com/beatoz/beatoz-go/types/crypto"
	"github.com/beatoz/beatoz-go/types/xerrors"
	abcitypes "github.com/tendermint/tendermint/abci/types"
)

func (ctrler *BeatozApp) Query(req abcitypes.RequestQuery) abcitypes.ResponseQuery {
	if req.Height == 0 {
		// last block height
		req.Height = ctrler.lastBlockCtx.Height()
	}

	// req.Data maybe too long in case of vm_call or vm_estimate_gas.
	key := req.Data
	if len(key) > 32 {
		key = crypto.DefaultHash(req.Data)
	}

	response := abcitypes.ResponseQuery{
		Code:   abcitypes.CodeTypeOK,
		Key:    key,
		Height: req.Height,
	}

	var xerr xerrors.XError

	switch req.Path {
	case "chain_id":
		response.Value = ctrler.rootConfig.ChainId().Bytes()
	case "block_height":
		val := make([]byte, 8)
		binary.BigEndian.PutUint64(val, uint64(ctrler.lastBlockCtx.Height()))
		response.Value = val
	case "account":
		response.Value, xerr = ctrler.acctCtrler.Query(req)
		if xerr != nil {
			break
		}

		_acct := &struct {
			Address rtypes.Address `json:"address"`
			Name    string         `json:"name,omitempty"`
			Nonce   uint64         `json:"nonce,string"`
			Balance string         `json:"balance"`
			Code    bytes.HexBytes `json:"code,omitempty"`
			DocURL  string         `json:"docURL,omitempty"`
		}{}

		if err := jsonx.Unmarshal(response.Value, _acct); err != nil {
			xerr = xerrors.ErrQuery.Wrap(err)
			break
		}
		if _acct.Code != nil {
			// _acct.Code is the hash value of contract deployed code.
			// replace it with real code.
			if _acct.Code, xerr = ctrler.vmCtrler.GetCode(_acct.Address, req.Height); xerr != nil {
				xerr = xerrors.ErrQuery.Wrap(xerr)
				break
			}
			if val, err := jsonx.Marshal(_acct); err != nil {
				xerr = xerrors.ErrQuery.Wrap(err)
				break
			} else {
				response.Value = val
			}
		}

	case "stakes", "stakes/total_power", "stakes/voting_power", "delegatee":
		response.Value, xerr = ctrler.vpowCtrler.Query(
			req,
			func() interface{} {
				return ctrler.govCtrler.MaxValidatorCnt()
			},
			func() interface{} {
				return ctrler.govCtrler.MinValidatorPower()
			},
			func() interface{} {
				return ctrler.govCtrler.MinSelfPowerRate()
			},
		)
	case "reward", "total_supply":
		response.Value, xerr = ctrler.supplyCtrler.Query(req)
	case "proposal", "gov_params":
		response.Value, xerr = ctrler.govCtrler.Query(req)
	case "vm_call", "vm_estimate_gas":
		response.Value, xerr = ctrler.vmCtrler.Query(req)
	case "eth_call", "eth_estimateGas":
		const maxLoggedDataLen = 256
		if req.Height < 0 {
			req.Height = ctrler.lastBlockCtx.Height()
			response.Height = req.Height
		}
		var blockGasLimit int64
		blockGasLimit, xerr = ctrler.govCtrler.BlockGasLimitAt(req.Height)
		if xerr != nil {
			response.Codespace = "gov_params"
			req.Data = req.Data[:min(len(req.Data), maxLoggedDataLen)]
			break
		}
		response.Value, xerr = ctrler.vmCtrler.QueryEth(req, blockGasLimit)
		if xerr != nil && len(req.Data) > maxLoggedDataLen {
			req.Data = req.Data[:maxLoggedDataLen]
		}
	case "eth_getStorageAt":
		response.Value, xerr = ctrler.vmCtrler.QueryStorageAt(req)
		req.Data = req.Data[:min(len(req.Data), 256)]
	case "upgrade_reserved", "upgrade_completed":
		response.Value, xerr = ctrler.upgradeCtrler.Query(req)
	case "txn":
		txn := ctrler.metaDB.Txn()
		response.Value, xerr = []byte(fmt.Sprintf("\"%d\"", txn)), nil
	case "total_txfee":
		totalFee := ctrler.metaDB.TotalTxFee()
		response.Value, xerr = []byte(fmt.Sprintf("\"%d\"", totalFee)), nil
	default:
		response.Value, xerr = nil, xerrors.ErrInvalidQueryPath
	}

	if xerr != nil {
		ctrler.logger.Error("BeatozApp - Query returns error", "error", xerr, "request", req)
		response.Code = xerr.Code()
		response.Log = xerr.Error()
	}

	return response
}
