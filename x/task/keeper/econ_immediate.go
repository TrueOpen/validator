package keeper

import (
	"context"

	"github.com/TrueOpen/node/x/task/types"
)

// payAtFinality is the call point of settlement at finality (TaskFeeParamsV1
// fields 14-15). It is asked for every fee rule 5 task that belongs to a Worker
// batch, before any money moves. True pays the Worker's net with the task; the
// batch then records nothing due for it, so a later forfeiture of the period has
// to take the amount back from the bond (Econ.ImmediatePaid). It runs inside
// runEconHook, and a failure leaves the net to the batch.
//
// No task is paid early yet, whatever the parameter says.
func (k Keeper) payAtFinality(_ context.Context, _ settlementInputs, _ types.SettlementPlanV1) (bool, error) {
	return false, nil
}
