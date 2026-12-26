package app

import (
	errorsmod "cosmossdk.io/errors"
	abci "github.com/cometbft/cometbft/abci/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
)

// CheckTx shadows the BaseApp method promoted through *runtime.App, for the
// same reason and by the same dispatch as FinalizeBlock.
//
// BaseApp.Init gives the check state an empty header. Until this process has
// run InitChain or committed its first block, CheckTx therefore runs at height
// 0, which the ante chain takes for the genesis block, and answers wrongly:
//
//   - signatures are checked against account number 0, so every correctly
//     signed transaction of an account with another number is refused as
//     unauthorized (code 4), which clients take for a bad key and do not retry;
//   - an account whose number is 0 gets code 0 with the unlimited genesis gas
//     meter: GasWanted = int64(MaxUint64) = -1. On a chain whose block.max_gas
//     is not -1, CometBFT refuses that GasWanted after CheckTx: the transaction
//     is not kept and not gossiped, but the broadcast RPC still returns the
//     code 0, and the client waits for a transaction no node has.
//
// Until then a transaction is refused here instead. ErrMempoolIsFull is
// the SDK's "not now, the same transaction may pass later" answer, which
// clients already retry; the account sequence is not consumed.
//
// Not consensus: CheckTx only decides what this node's mempool takes.
func (app *App) CheckTx(req *abci.RequestCheckTx) (*abci.ResponseCheckTx, error) {
	if !app.checkStateReady.Load() {
		if app.GetContextForCheckTx(nil).BlockHeight() == 0 {
			return sdkerrors.ResponseCheckTxWithEvents(errorsmod.Wrap(sdkerrors.ErrMempoolIsFull,
				"the node has just started and takes transactions after its next block"), 0, 0, nil, false), nil
		}
		// The check state only moves forward from here.
		app.checkStateReady.Store(true)
	}
	return app.App.BaseApp.CheckTx(req)
}
