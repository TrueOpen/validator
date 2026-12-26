package keeper

import (
	"context"

	"github.com/TrueOpen/node/x/task/types"
)

// The two functions below are the call points of the renewal group limits
// (TaskFeeParamsV1 fields 12-13). No limit is applied yet: every renewal counts
// whole. Both run inside runEconHook, so an error never fails a task.

// admitRenewal is called once for every admitted fee rule 5 task, drawn anchors
// included, after its basis is known. It reports whether the group of a renewal
// was already past a limit.
func (k Keeper) admitRenewal(_ context.Context, _ dispatchOrderAdmission, _ types.DispatchRecordState, _ types.TaskDispatchBasisState) (overLimit bool, err error) {
	return false, nil
}

// settleRenewal is called once for every final fee rule 5 task, with zero for a
// refunded one, so a group can replace the largest amount it counted at admission
// by the actual one. It returns the part of compute within the group's amount
// limit.
func (k Keeper) settleRenewal(_ context.Context, _ types.TaskDispatchBasisState, compute uint64) (withinLimit uint64, err error) {
	return compute, nil
}
