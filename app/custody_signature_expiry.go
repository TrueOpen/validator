package app

import (
	"strings"
	"time"

	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"
	sdkerrors "github.com/cosmos/cosmos-sdk/types/errors"
)

const (
	custodyMessagePrefix = "/custody.v1."
	// signatureExpiryPrefix starts the memo of a custody transaction whose signature ends,
	// for example "valid until 2027-01-08T08:30:00Z".
	signatureExpiryPrefix = "valid until "
	signatureExpiryLayout = "2006-01-02T15:04:05Z"
)

// custodySignatureExpiryDecorator refuses a custody transaction after the time in its memo.
// The typed data of a wallet has no field for a timeout, but it has the memo, so nobody can
// take the time out of a signature that somebody else held back. A memo that does not start
// like this stays free text.
type custodySignatureExpiryDecorator struct{}

func (custodySignatureExpiryDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	withMemo, ok := tx.(sdk.TxWithMemo)
	if !ok || !hasCustodyMessage(tx) {
		return next(ctx, tx, simulate)
	}
	value, limited := strings.CutPrefix(withMemo.GetMemo(), signatureExpiryPrefix)
	if !limited {
		return next(ctx, tx, simulate)
	}
	until, err := time.Parse(signatureExpiryLayout, value)
	// Parse also takes fractions of a second, which would be a second spelling.
	if err != nil || until.Format(signatureExpiryLayout) != value {
		return ctx, errorsmod.Wrapf(sdkerrors.ErrInvalidRequest, "memo: %q is not a UTC time like %s", value, signatureExpiryLayout)
	}
	if now := ctx.BlockTime(); !now.Before(until) {
		return ctx, errorsmod.Wrapf(sdkerrors.ErrTxTimeout, "block time: %s, the signature was valid until %s", now.UTC().Format(signatureExpiryLayout), value)
	}
	return next(ctx, tx, simulate)
}

func hasCustodyMessage(tx sdk.Tx) bool {
	for _, msg := range tx.GetMsgs() {
		if strings.HasPrefix(sdk.MsgTypeURL(msg), custodyMessagePrefix) {
			return true
		}
	}
	return false
}
