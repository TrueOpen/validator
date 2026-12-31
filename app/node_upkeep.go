package app

import (
	"context"

	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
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
