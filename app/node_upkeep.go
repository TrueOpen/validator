package app

import (
	"context"

	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
)

// nodeUpkeepState is what x/hub knows of the messages a node keeps its own standing with.
type nodeUpkeepState interface {
	ModelSupportRenewalDue(ctx context.Context, msg *hubtypes.MsgBatchConfirmModelSupport) bool
	ModelSupportWithdrawalDue(ctx context.Context, windows hubtypes.TaskSafetyWindowProvider, msg *hubtypes.MsgWithdrawModelSupport) bool
	VerifierReactivationDue(ctx context.Context, windows hubtypes.TaskSafetyWindowProvider, msg *hubtypes.MsgReactivateVerifier) bool
}

// isUpkeepMsg names the messages a node keeps its own standing with: the renewal and the
// withdrawal of its model support, and a Checker's return after a suspension.
func isUpkeepMsg(msg sdk.Msg) bool {
	switch msg.(type) {
	case *hubtypes.MsgBatchConfirmModelSupport, *hubtypes.MsgWithdrawModelSupport, *hubtypes.MsgReactivateVerifier:
		return true
	}
	return false
}

// upkeepDue reports whether the chain would carry out an upkeep message now and it would change
// something. Only then does it go without a fee. It runs the message in a cache with the gas the
// transaction has left, so it costs a node no more than the message itself.
func upkeepDue(ctx sdk.Context, windows hubtypes.TaskSafetyWindowProvider, node nodeUpkeepState, msg sdk.Msg) (due bool) {
	defer func() {
		if failure := recover(); failure != nil {
			if _, outOfGas := failure.(storetypes.ErrorOutOfGas); !outOfGas {
				panic(failure)
			}
			due = false
		}
	}()
	at := policyContext(ctx).WithGasMeter(storetypes.NewGasMeter(ctx.GasMeter().GasRemaining()))
	// What it changes in the cache does not count for the transaction.
	at = shared.WithTxOutcome(at, &shared.TxOutcome{})
	switch msg := msg.(type) {
	case *hubtypes.MsgBatchConfirmModelSupport:
		return node.ModelSupportRenewalDue(at, msg)
	case *hubtypes.MsgWithdrawModelSupport:
		return node.ModelSupportWithdrawalDue(at, windows, msg)
	case *hubtypes.MsgReactivateVerifier:
		return node.VerifierReactivationDue(at, windows, msg)
	}
	return false
}

// upkeepCheck is what remains to be decided about an upkeep message without a fee once its
// signature is verified. It travels in the context from the fee rules to upkeepDecorator.
type upkeepCheck struct {
	node    nodeUpkeepState
	windows hubtypes.TaskSafetyWindowProvider
	// holder is the node, as this node's mempool counts it.
	holder string
	// refusal is the answer to a message that is not due.
	refusal error
}

type upkeepCheckKey struct{}

func withUpkeepCheck(ctx sdk.Context, check upkeepCheck) sdk.Context {
	return ctx.WithValue(upkeepCheckKey{}, check)
}

// upkeepDecorator refuses an upkeep message without a fee that is not due. It comes after the
// signatures. What the transaction took from an allowance and its place in the mempool go back
// with the refusal.
type upkeepDecorator struct{ pool *txPolicyPool }

func (d upkeepDecorator) AnteHandle(ctx sdk.Context, tx sdk.Tx, simulate bool, next sdk.AnteHandler) (sdk.Context, error) {
	check, ok := ctx.Value(upkeepCheckKey{}).(upkeepCheck)
	if !ok || simulate {
		return next(ctx, tx, simulate)
	}
	// What was in the mempool already is checked once more after each block, in any number.
	counted := ctx.IsCheckTx() && !ctx.IsReCheckTx()
	if counted {
		if err := d.pool.upkeepAllowed(ctx, check.holder); err != nil {
			return ctx, err
		}
	}
	if !upkeepDue(ctx, check.windows, check.node, tx.GetMsgs()[0]) {
		if counted {
			d.pool.upkeepRefused(ctx, check.holder)
		}
		return ctx, check.refusal
	}
	return next(ctx, tx, simulate)
}
