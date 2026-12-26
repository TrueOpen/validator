package keeper

import (
	"bytes"
	"context"

	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// A renewal group is one drawn task, its anchor, and the tasks that kept its
// Worker by reference to it. Together they earn emission for at most
// TaskFeeParamsV1.renewal_max_amount, and a renewal only within
// renewal_window_seconds after the anchor was recorded. What is above a limit
// settles as usual.
//
// Both functions run inside runEconHook, so an error never fails a task.

// renewalLimits reads the limits a task froze at admission. Fee rule 5 parameters
// always have both; a limit of zero belongs to another fee rule and limits
// nothing.
func (k Keeper) renewalLimits(ctx context.Context, key types.TaskKey) (window, amount uint64, err error) {
	params, err := k.ParamsForTask(ctx, key)
	if err != nil {
		return 0, 0, err
	}
	return params.Fee.RenewalWindowSeconds, mustAmount(params.Fee.RenewalMaxAmount), nil
}

// admitRenewal is called once for every admitted fee rule 5 task, drawn anchors
// included, after its basis is known. A drawn task opens its group. A renewal
// joins the group of its anchor with its largest amount, unless the group was
// already past a limit, which it reports.
func (k Keeper) admitRenewal(ctx context.Context, admission dispatchOrderAdmission, state types.DispatchRecordState, basis types.TaskDispatchBasisState) (overLimit bool, err error) {
	if basis.Kind == types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL {
		return false, nil
	}
	now := uint64(max(sdk.UnwrapSDKContext(ctx).BlockTime().Unix(), 0))
	largest, err := shared.ParseAmount(admission.core.OrderValue)
	if err != nil {
		return false, err
	}
	if basis.Kind == types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_DRAWN {
		return false, k.Econ.RenewalGroups.Set(ctx, types.NewTaskKey(admission.taskID[:]), types.RenewalGroupState{
			AnchorTaskId: bytes.Clone(admission.taskID[:]), WorkerAddress: state.Winner.OperatorAddress,
			ModelId: bytes.Clone(admission.core.ModelId), ProfileVersion: admission.core.ProfileVersion,
			PayerAddress: admission.core.UserAddress, SessionId: bytes.Clone(admission.core.SessionId),
			StartTime: now, Used: shared.NewAmount(largest),
		})
	}
	window, limit, err := k.renewalLimits(ctx, types.NewTaskKey(admission.taskID[:]))
	if err != nil || limit == 0 {
		return false, err
	}
	key := types.NewTaskKey(basis.AnchorTaskIdOrZero32)
	group, err := k.Econ.RenewalGroups.Get(ctx, key)
	if errIsNotFound(err) {
		// The anchor was admitted, but its group could not be written.
		return false, nil
	}
	if err != nil {
		return false, err
	}
	used, err := shared.ParseAmount(group.Used)
	if err != nil {
		return false, err
	}
	if now > shared.SaturatingAddUint64(group.StartTime, window) || used >= limit {
		return true, nil
	}
	group.Used = shared.NewAmount(shared.SaturatingAddUint64(used, largest))
	group.RenewalCount++
	return false, k.Econ.RenewalGroups.Set(ctx, key, group)
}

// settleRenewal is called once for every final fee rule 5 task, with zero for a
// refunded one. It replaces the largest amount the group counted at admission by
// what the task counts for, and returns that: the part of compute the rest of the
// group leaves within the amount limit. The group never counts for more than the
// limit, and an order loses nothing to the part of another one that is not
// counted either.
func (k Keeper) settleRenewal(ctx context.Context, basis types.TaskDispatchBasisState, compute uint64) (withinLimit uint64, err error) {
	anchor := basis.AnchorTaskIdOrZero32
	switch {
	case basis.Kind == types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL:
		return compute, nil // excluded as COMMERCIAL
	case basis.RenewalOverLimit:
		return 0, nil
	case basis.Kind == types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_DRAWN:
		anchor = basis.TaskId
	}
	task := types.NewTaskKey(basis.TaskId)
	_, limit, err := k.renewalLimits(ctx, task)
	if err != nil || limit == 0 {
		return compute, err
	}
	key := types.NewTaskKey(anchor)
	group, err := k.Econ.RenewalGroups.Get(ctx, key)
	if errIsNotFound(err) {
		// The group went with its anchor, long after the window.
		return min(compute, limit), nil
	}
	if err != nil {
		return 0, err
	}
	used, err := shared.ParseAmount(group.Used)
	if err != nil {
		return 0, err
	}
	core, err := k.TaskCore.Get(ctx, task)
	if err != nil {
		return 0, err
	}
	others := used - min(used, mustAmount(core.OrderValue))
	withinLimit = min(compute, limit-min(limit, others))
	group.Used = shared.NewAmount(shared.SaturatingAddUint64(others, withinLimit))
	return withinLimit, k.Econ.RenewalGroups.Set(ctx, key, group)
}
