package app

import (
	"time"

	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
	"github.com/cosmos/cosmos-sdk/x/auth/ante"
)

// minMempoolTimeoutMargin is how far past the last block's time the timeout timestamp of a
// transaction must be for the mempool to take it. The next block's time is not known yet; a
// transaction that expires sooner may well have expired by then.
const minMempoolTimeoutMargin = 10 * time.Second

// nextBlockTimeoutDecorator is the SDK's TxTimeoutHeightDecorator, which also refuses, in
// CheckTx and ReCheckTx, a transaction that will have timed out in the next block. CheckTx runs
// at the last committed height, while the earliest block that can include the transaction is the
// one after it. Block execution and simulation are the SDK's, unchanged.
type nextBlockTimeoutDecorator struct{ stock ante.TxTimeoutHeightDecorator }

func newNextBlockTimeoutDecorator() nextBlockTimeoutDecorator {
	return nextBlockTimeoutDecorator{stock: ante.NewTxTimeoutHeightDecorator()}
}

func (d nextBlockTimeoutDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	timeoutTx, ok := tx.(ante.TxWithTimeoutHeight)
	if !ok || simulate || !ctx.IsCheckTx() {
		return d.stock.AnteHandle(ctx, tx, simulate, next)
	}
	// The log starts like the SDK's: clients read the committed height from it.
	if timeout := timeoutTx.GetTimeoutHeight(); timeout > 0 && uint64(ctx.BlockHeight()) >= timeout {
		return ctx, errorsmod.Wrapf(sdkerrors.ErrTxTimeoutHeight, "block height: %d, timeout height: %d, earliest block for this transaction: %d",
			ctx.BlockHeight(), timeout, ctx.BlockHeight()+1)
	}
	timeout, blockTime := timeoutTx.GetTimeoutTimeStamp(), ctx.BlockHeader().Time
	if !timeout.IsZero() && timeout.Unix() != 0 && timeout.Before(blockTime.Add(minMempoolTimeoutMargin)) {
		return ctx, errorsmod.Wrapf(sdkerrors.ErrTxTimeout, "block time: %s, timeout timestamp: %s, must be at least %s after the block time",
			blockTime, timeout, minMempoolTimeoutMargin)
	}
	return d.stock.AnteHandle(ctx, tx, simulate, next)
}
