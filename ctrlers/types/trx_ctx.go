package types

import (
	"errors"

	"github.com/beatoz/beatoz-go/types"
	bytes2 "github.com/beatoz/beatoz-go/types/bytes"
	"github.com/beatoz/beatoz-go/types/merkle"
	"github.com/beatoz/beatoz-go/types/xerrors"
	abcitypes "github.com/tendermint/tendermint/abci/types"
	tmtypes "github.com/tendermint/tendermint/types"
)

type TrxContext struct {
	*BlockContext

	Tx     *Trx
	TxIdx  int
	TxHash bytes2.HexBytes
	Exec   bool

	SenderPubKey []byte
	GasUsed      int64
	RetData      []byte
	Events       []abcitypes.Event

	ValidateResult interface{}
	Callback       func(*TrxContext, xerrors.XError)
}

type NewTrxContextCb func(*TrxContext) xerrors.XError

func NewTrxContext(txbz []byte, bctx *BlockContext, exec bool) (*TrxContext, xerrors.XError) {
	tx := &Trx{}
	if xerr := tx.Decode(txbz); xerr != nil {
		return nil, xerr
	}
	if xerr := tx.Validate(); xerr != nil {
		return nil, xerr
	}

	txctx := &TrxContext{
		BlockContext: bctx,
		Tx:           tx,
		TxIdx:        bctx.TxsCnt(),
		TxHash:       tmtypes.Tx(txbz).Hash(),
		Exec:         exec,
		GasUsed:      0,
	}

	//
	// validation gas.
	if tx.Gas < txctx.BlockContext.GovHandler.MinTrxGas() {
		return nil, xerrors.ErrInvalidGas.Wrapf("the tx has too small gas (min: %v)", txctx.GovHandler.MinTrxGas())
	}

	if tx.GasPrice.Cmp(txctx.BlockContext.GovHandler.GasPrice()) != 0 {
		return nil, xerrors.ErrInvalidGasPrice
	}

	if types.IsBTIP62(bctx.ChainID(), bctx.Height()) {
		if tx.HasPayerFlag() {
			if tx.PayerSig == nil {
				return nil, xerrors.ErrInvalidTrx.Wrapf("payer flag is set but payer sig is missing")
			}
		} else if tx.PayerSig != nil {
			return nil, xerrors.ErrInvalidTrx.Wrapf("payer flag is not set but payer sig exists")
		}
	} else if tx.HasPayerFlag() {
		return nil, xerrors.ErrInvalidTrxPayloadType.Wrapf("payer flag is not allowed before BTIP62")
	}

	//
	// verify signature.
	_, pubKeyBytes, xerr := VerifyTrxRLP(tx)
	if xerr != nil {
		return nil, xerr
	}
	txctx.SenderPubKey = pubKeyBytes

	//
	// verify payer's signature.
	if tx.PayerSig != nil {
		_, _, xerr = VerifyPayerTrxRLP(tx)
		if xerr != nil {
			return nil, xerr.Wrap(errors.New("payer signature is invalid"))
		}
	}

	//
	//

	return txctx, nil
}

func (ctx *TrxContext) Sender() *Account {
	acct := ctx.AcctHandler.FindAccount(ctx.Tx.From, ctx.Exec)
	if acct == nil {
		panic("trx context sender is nil")
	}
	return acct
}

func (ctx *TrxContext) Receiver() *Account {
	acct := ctx.AcctHandler.FindOrNewAccount(ctx.receiverAddress(), ctx.Exec)
	if acct == nil {
		panic("trx context receiver is nil")
	}
	return acct
}

func (ctx *TrxContext) Payer() *Account {
	payer := ctx.Tx.Payer
	if payer == nil {
		payer = ctx.Tx.From
	}
	acct := ctx.AcctHandler.FindAccount(payer, ctx.Exec)
	if acct == nil {
		panic("trx context payer is nil")
	}
	return acct
}

func (ctx *TrxContext) receiverAddress() types.Address {
	if ctx.Tx.To != nil {
		return ctx.Tx.To
	}
	return types.ZeroAddress()
}

func (ctx *TrxContext) IsHandledByEVM() bool {
	b := ctx.Tx.GetType() == TRX_CONTRACT || (ctx.Tx.GetType() == TRX_TRANSFER && ctx.Receiver().Code != nil)
	return b
}

// LastEventOfType returns the last event of the given type, or nil if none exists.
// The returned pointer points into ctx.Events and may become stale after an append to the slice.
func (ctx *TrxContext) LastEventOfType(typ string) *abcitypes.Event {
	for i := len(ctx.Events) - 1; i >= 0; i-- {
		if ctx.Events[i].Type == typ {
			return &ctx.Events[i]
		}
	}
	return nil
}

func (ctx *TrxContext) EventRoot() (*merkle.MerkleTree, []byte) {
	if types.IsBTIP48(ctx.ChainID(), ctx.Height()) {
		return ctx.eventRootBTIP48()
	}
	if types.IsBTIP27(ctx.ChainID(), ctx.Height()) {
		return ctx.eventRootBTIP27()
	}
	return ctx.eventRoot()
}

// eventRoot returns the merkle tree instance and root hash of the event log.
// The merkle tree's leaf are constructed as follows:
//
//	[event type + attribute key + attribute value]
func (ctx *TrxContext) eventRoot() (*merkle.MerkleTree, []byte) {
	if len(ctx.Events) == 0 {
		return nil, nil
	}

	var leaves [][]byte
	for _, evt := range ctx.Events {
		ety := evt.Type
		for _, attr := range evt.Attributes {
			leaves = append(leaves, append(append([]byte(ety), attr.Key...), attr.Value...))
		}
	}

	tree := merkle.NewMerkleTree(merkle.WithRawLeaves(leaves))
	return tree, tree.Root()
}

// eventRootBTIP27 returns the merkle tree instance and root hash of the event log
// using a two-level merkle tree construction defined in BTIP27.
//
// Unlike [eventRoot], which flattens all event attributes into a single merkle tree,
// eventRootBTIP27 builds the tree in two stages:
//
//  1. For each event, a merkle tree is constructed from its attributes, where each
//     leaf is formed as [event type + attribute key + attribute value]. The root hash
//     of this per-event tree is used as a summary of that event.
//
//  2. The per-event root hashes (already hashed) are then used as leaves of a second
//     merkle tree. The root of this top-level tree is the final merkle root.
//
// This two-level approach preserves event boundaries, allowing efficient proof
// generation and verification at the individual event level.
func (ctx *TrxContext) eventRootBTIP27() (*merkle.MerkleTree, []byte) {
	if len(ctx.Events) == 0 {
		return nil, nil
	}

	// 1. Each Event -> merkle tree -> root
	roots := make([][]byte, len(ctx.Events))
	for i, evt := range ctx.Events {
		leaves := make([][]byte, len(evt.Attributes))
		for j, attr := range evt.Attributes {
			leaves[j] = attr.Value
		}
		t := merkle.NewMerkleTree(merkle.WithRawLeaves(leaves))
		roots[i] = t.Root()
	}

	// 2. Roots -> merkle tree -> final root (roots are already hashed)
	tree := merkle.NewMerkleTree(merkle.WithHashedLeaves(roots))
	return tree, tree.Root()
}

// eventRootBTIP48 preserves the two-level event structure introduced by
// BTIP-27 while applying BTIP-48 hashing at both tree boundaries.
func (ctx *TrxContext) eventRootBTIP48() (*merkle.MerkleTree, []byte) {
	if len(ctx.Events) == 0 {
		return nil, nil
	}

	roots := make([][]byte, len(ctx.Events))
	for i, evt := range ctx.Events {
		leaves := make([][]byte, len(evt.Attributes))
		for j, attr := range evt.Attributes {
			leaves[j] = attr.Value
		}
		tree := merkle.NewMerkleTree(merkle.WithRawLeaves(leaves), true)
		roots[i] = tree.Root()
	}

	// Event roots are raw leaves at this boundary, so the leaf prefix is
	// applied again even when there is only one event.
	tree := merkle.NewMerkleTree(merkle.WithRawLeaves(roots), true)
	return tree, tree.Root()
}

// EventRoot is used only for testing to avoid cyclic import.
func EventRoot(ctx *TrxContext) (*merkle.MerkleTree, []byte) {
	return ctx.eventRoot()
}

// EventRootEx is used only for testing to avoid cyclic import.
func EventRootEx(ctx *TrxContext) (*merkle.MerkleTree, []byte) {
	return ctx.eventRootBTIP27()
}
