package keeper

import (
	"bytes"
	"context"

	"cosmossdk.io/collections"
	storetypes "cosmossdk.io/store/types"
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
// joins the group of its anchor, unless the group is past a limit already, which it
// reports. Nothing is set aside for orders in flight: the limit is applied again
// when they settle.
func (k Keeper) admitRenewal(ctx context.Context, admission dispatchOrderAdmission, state types.DispatchRecordState, basis types.TaskDispatchBasisState) (overLimit bool, err error) {
	if basis.Kind == types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_COMMERCIAL {
		return false, nil
	}
	now := blockSeconds(ctx)
	if basis.Kind == types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_DRAWN {
		return false, k.Econ.RenewalGroups.Set(ctx, types.NewTaskKey(admission.taskID[:]), types.RenewalGroupState{
			AnchorTaskId: bytes.Clone(admission.taskID[:]), WorkerAddress: state.Winner.OperatorAddress,
			ModelId: bytes.Clone(admission.core.ModelId), ProfileVersion: admission.core.ProfileVersion,
			PayerAddress: admission.core.UserAddress, SessionId: bytes.Clone(admission.core.SessionId),
			StartTime: now, Used: shared.NewAmount(0),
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
	group.RenewalCount++
	return false, k.Econ.RenewalGroups.Set(ctx, key, group)
}

// settleRenewal is called once for every final fee rule 5 task, with zero for a
// refunded one. It returns the part of compute that is within what the settled
// tasks of the group left of the amount limit, and adds it to them.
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
		// The anchor was admitted, but its group could not be written.
		return min(compute, limit), nil
	}
	if err != nil {
		return 0, err
	}
	used, err := shared.ParseAmount(group.Used)
	if err != nil {
		return 0, err
	}
	withinLimit = min(compute, limit-min(limit, used))
	group.Used = shared.NewAmount(shared.SaturatingAddUint64(used, withinLimit))
	return withinLimit, k.Econ.RenewalGroups.Set(ctx, key, group)
}

// removeFeeRule5Rows removes what a fee rule 5 task and the group it opened left.
// A task of another fee rule has no basis, and is not charged gas for the question:
// a chain on such a rule does not notice it.
func (k Keeper) removeFeeRule5Rows(ctx context.Context, key types.TaskKey) error {
	unmetered := sdk.UnwrapSDKContext(ctx).WithGasMeter(storetypes.NewInfiniteGasMeter())
	if has, err := k.Econ.DispatchBasis.Has(unmetered, key); err != nil || !has {
		return err
	}
	if err := k.removeRenewal(ctx, key); err != nil {
		return err
	}
	if err := k.Econ.DispatchBasis.Remove(ctx, key); err != nil {
		return err
	}
	return k.Econ.RenewalGroups.Remove(ctx, key)
}

// setDispatchBasis writes the basis of a task and keeps Renewals the same as the bases.
func (k Keeper) setDispatchBasis(ctx context.Context, basis types.TaskDispatchBasisState) error {
	key := types.NewTaskKey(basis.TaskId)
	if err := k.removeRenewal(ctx, key); err != nil {
		return err
	}
	if err := k.Econ.DispatchBasis.Set(ctx, key, basis); err != nil {
		return err
	}
	return k.addRenewal(ctx, basis)
}

func (k Keeper) addRenewal(ctx context.Context, basis types.TaskDispatchBasisState) error {
	if basis.Kind != types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_RENEWAL {
		return nil
	}
	return k.Econ.Renewals.Set(ctx, collections.Join(types.NewTaskKey(basis.AnchorTaskIdOrZero32), types.NewTaskKey(basis.TaskId)))
}

// removeRenewal takes a task off the renewals of the anchor its stored basis names.
func (k Keeper) removeRenewal(ctx context.Context, key types.TaskKey) error {
	basis, err := k.Econ.DispatchBasis.Get(ctx, key)
	if errIsNotFound(err) || err == nil && basis.Kind != types.DispatchBasisKindV1_DISPATCH_BASIS_KIND_V1_RENEWAL {
		return nil
	}
	if err != nil {
		return err
	}
	return k.Econ.Renewals.Remove(ctx, collections.Join(types.NewTaskKey(basis.AnchorTaskIdOrZero32), key))
}

// hasRenewals reports whether a task is the anchor of one that still has its rows. An
// anchor is not cleaned before its renewals: without the group each of them would have
// the whole limit to itself, however late it settles. Like removeFeeRule5Rows, it
// charges no gas for the question.
func (k Keeper) hasRenewals(ctx context.Context, anchor types.TaskKey) (bool, error) {
	unmetered := sdk.UnwrapSDKContext(ctx).WithGasMeter(storetypes.NewInfiniteGasMeter())
	iter, err := k.Econ.Renewals.Iterate(unmetered, collections.NewPrefixedPairRange[types.TaskKey, types.TaskKey](anchor))
	if err != nil {
		return false, err
	}
	defer iter.Close()
	return iter.Valid(), nil
}
