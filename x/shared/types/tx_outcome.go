package types

import (
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"
)

// TxOutcome counts what the messages of one transaction changed. A transaction
// that took gas from an allowance gets it back in this proportion.
type TxOutcome struct {
	// Messages is how many messages reported, Applied and Total their items.
	Messages, Applied, Total int
}

type txOutcomeKey struct{}

// WithTxOutcome makes the messages that run under the returned context report to
// outcome.
func WithTxOutcome(ctx sdk.Context, outcome *TxOutcome) sdk.Context {
	return ctx.WithValue(txOutcomeKey{}, outcome)
}

// NoteTxOutcome reports a message that ran without an error: how many of its
// items changed the state. It does nothing where nobody counts.
func NoteTxOutcome(ctx context.Context, applied, total int) {
	if outcome, ok := sdk.UnwrapSDKContext(ctx).Value(txOutcomeKey{}).(*TxOutcome); ok {
		outcome.Messages++
		outcome.Applied += applied
		outcome.Total += total
	}
}

// NoteTxMutation reports a message with a single result.
func NoteTxMutation(ctx context.Context, status MutationStatusV1) {
	applied := 0
	if status == MutationStatusV1_MUTATION_STATUS_V1_APPLIED {
		applied = 1
	}
	NoteTxOutcome(ctx, applied, 1)
}
