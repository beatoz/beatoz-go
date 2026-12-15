package gov

import (
	"errors"
	"fmt"

	"github.com/beatoz/beatoz-go/ctrlers/gov/proposal"
	ctrlertypes "github.com/beatoz/beatoz-go/ctrlers/types"
	"github.com/beatoz/beatoz-go/ledger/common"
	"github.com/beatoz/beatoz-go/libs/jsonx"
	"github.com/beatoz/beatoz-go/types/xerrors"
	abcitypes "github.com/tendermint/tendermint/abci/types"
)

func (ctrler *GovCtrler) Query(req abcitypes.RequestQuery, opts ...ctrlertypes.Option) ([]byte, xerrors.XError) {

	atledger, xerr := ctrler.govState.ImitableLedgerAt(req.Height)
	if xerr != nil {
		return nil, xerrors.ErrQuery.Wrap(xerr)
	}

	switch req.Path {
	case "proposal":
		type _response struct {
			Status   string                `json:"status"`
			Proposal *proposal.GovProposal `json:"proposal"`
		}

		txhash := req.Data
		if len(txhash) == 0 {
			var readProposals []*_response
			if xerr := atledger.Seek(common.KeyPrefixProposal, true, func(key common.LedgerKey, item common.ILedgerItem) xerrors.XError {
				prop, _ := item.(*proposal.GovProposal)
				readProposals = append(readProposals, &_response{
					Status:   "voting",
					Proposal: prop,
				})
				return nil
			}); xerr != nil {
				return nil, xerrors.ErrQuery.Wrap(xerr)
			}

			if xerr = atledger.Seek(common.KeyPrefixFrozenProp, true, func(key common.LedgerKey, item common.ILedgerItem) xerrors.XError {
				prop, _ := item.(*proposal.GovProposal)
				readProposals = append(readProposals, &_response{
					Status:   "frozen",
					Proposal: prop,
				})
				return nil
			}); xerr != nil {
				return nil, xerrors.ErrQuery.Wrap(xerr)
			}

			v, err := jsonx.Marshal(readProposals)
			if err != nil {
				return nil, xerrors.ErrQuery.Wrap(err)
			}
			return v, nil
		} else {
			item, xerr := atledger.Get(common.LedgerKeyProposal(txhash))
			resp := &_response{Status: "voting"}
			if xerr != nil {
				if xerr.Code() == xerrors.ErrCodeNotFoundResult {
					item, xerr = atledger.Get(common.LedgerKeyFrozenProp(txhash))
					if xerr != nil {
						return nil, xerrors.ErrQuery.Wrap(xerr)
					}
					resp.Status = "frozen"
				} else {
					return nil, xerrors.ErrQuery.Wrap(xerr)
				}
			}
			prop, _ := item.(*proposal.GovProposal)
			resp.Proposal = prop

			v, err := jsonx.Marshal(resp)
			if err != nil {
				return nil, xerrors.ErrQuery.Wrap(err)
			}

			return v, nil
		}
	case "gov_params":
		govParams, xerr := atledger.Get(common.LedgerKeyGovParams())
		if xerr != nil {
			return nil, xerrors.ErrQuery.Wrap(xerr)
		}
		bz, err := jsonx.Marshal(govParams)
		if err != nil {
			return nil, xerrors.ErrQuery.Wrap(err)
		}
		return bz, nil
	}

	return nil, nil
}

var ErrStateUnavailable = errors.New("governance state unavailable")

func (ctrler *GovCtrler) GasLimitsAt(height int64) (*ctrlertypes.EthGasLimits, xerrors.XError) {
	if height <= 0 {
		return nil, xerrors.ErrQuery.Wrapf("invalid query height: %d", height)
	}
	ctrler.mtx.RLock()
	defer ctrler.mtx.RUnlock()

	if ctrler.govState == nil {
		return nil, xerrors.ErrQuery.Wrap(fmt.Errorf("%w at height %d", ErrStateUnavailable, height))
	}
	snapshot, xerr := ctrler.govState.ImitableLedgerAt(height)
	if xerr != nil {
		return nil, xerrors.ErrQuery.Wrap(xerr)
	}
	item, xerr := snapshot.Get(common.LedgerKeyGovParams())
	if xerr != nil {
		return nil, xerrors.ErrQuery.Wrap(xerr)
	}
	params, ok := item.(*ctrlertypes.GovParams)
	if !ok || params == nil {
		return nil, xerrors.ErrQuery.Wrapf("missing governance parameters at height %d", height)
	}
	v := params.GetValues()
	limits := &ctrlertypes.EthGasLimits{
		BlockGasLimit: v.BlockGasLimit, MinTrxGas: v.MinTrxGas, MissingGasPrice: len(v.XGasPrice) == 0,
	}
	// An EVM estimate checks the admission floor before reporting an invalid block limit.
	if limits.BlockGasLimit <= 0 {
		return limits, xerrors.From(fmt.Errorf("invalid block gas limit %d at height %d", limits.BlockGasLimit, height))
	}
	return limits, nil
}
