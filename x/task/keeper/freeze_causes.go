package keeper

import (
	"bytes"
	"context"
	"fmt"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/task/types"
)

// What freezes the pay of a Worker under freeze_rule 1, and what closes it:
//
//	HARD_REJECT, OUTPUT_EQUIVOCATION  the escalation they belong to completes
//	DISPATCH_CONTRADICTION            freeze_min_seconds are over (reviewFreeze)
//	MATERIAL                          the audit of the order, or its recheck, ends
//	PENDING_PENALTY                   the penalty is withdrawn
//	any of them                       a penalty of the Worker is executed (forfeit.go)
//
// The authority of the cheat reviews can dismiss any of them but the last. A cause that
// follows from another one is added before that is closed: the freeze stays the same.

func (k Keeper) closeCauses(ctx context.Context, worker types.AddrKey, end types.FreezeCauseEndV1, height uint64, match func(types.FreezeCauseV1) bool) error {
	_, err := k.closeFreezeCauses(ctx, worker, match, freezeCauseClose{end: end}, height)
	return err
}

func materialCauseOf(taskKey types.TaskKey) func(types.FreezeCauseV1) bool {
	return func(cause types.FreezeCauseV1) bool {
		return cause.Kind == freezeMaterial && bytes.Equal(cause.TaskId, taskKey)
	}
}

func escalatedCause(cause types.FreezeCauseV1) bool {
	return cause.Kind == freezeHardReject || cause.Kind == freezeEquivocation
}

// ---- hard rejects and two outputs --------------------------------------------------------

// freezeForHardFault adds the cause of a hard reject, or of two signed outputs, to the
// escalation that is open now.
func (k Keeper) freezeForHardFault(ctx context.Context, worker types.AddrKey, meta types.TaskAuditMetaState, kind types.FreezeCauseKindV1, height uint64) error {
	escalation, active, err := k.v1Escalation(ctx, worker)
	if err != nil {
		return err
	}
	if !active {
		return errorsmod.Wrap(types.ErrInvariantBroken, "a hard fault left no escalation")
	}
	return k.addFreezeCause(ctx, meta.Worker, types.FreezeCauseV1{
		Kind: kind, TaskId: v1CloneBytes(meta.TaskId), EscalationId: escalation.EscalationId,
	}, height)
}

// recordEquivocation takes accepted evidence of two signed outputs: the order pays the
// Worker nothing, and it counts as one hard reject.
func (k Keeper) recordEquivocation(ctx context.Context, params types.TaskParamsV1, taskKey types.TaskKey, height uint64) error {
	if err := k.sortIfDue(ctx, taskKey); err != nil {
		return err
	}
	if err := k.refundEquivocalOrder(ctx, taskKey, height); err != nil {
		return err
	}
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	worker, err := k.v1WorkerKey(meta.Worker)
	if err != nil {
		return err
	}
	sessionID, modelID, err := k.v1TaskFacts(ctx, taskKey)
	if err != nil {
		return err
	}
	escalation, active, err := k.v1Escalation(ctx, worker)
	if err != nil {
		return err
	}
	return k.v1OnHardFault(ctx, params, worker, meta, sessionID, modelID, escalation, active, freezeEquivocation, height)
}

// ---- material ----------------------------------------------------------------------------

// freezeForMaterial adds the cause of missing material to the order a recheck began with.
func (k Keeper) freezeForMaterial(ctx context.Context, trigger types.RecheckTriggerState, awaits bool, height uint64) error {
	return k.addFreezeCause(ctx, trigger.Worker, types.FreezeCauseV1{
		Kind: freezeMaterial, TaskId: v1CloneBytes(trigger.TaskId), AwaitsRecheck: awaits,
	}, height)
}

// freezeForRecheck freezes a Worker that seats could not get registered material from,
// once a second order ends without it. Whatever was not registered froze it before, and a
// recheck that was dismissed or stopped finds nothing any more.
func (k Keeper) freezeForRecheck(ctx context.Context, trigger types.RecheckTriggerState, height uint64) error {
	if trigger.Reason == rcReasonNotRegistered || !trigger.AuditOrders {
		return nil
	}
	return k.freezeForMaterial(ctx, trigger, true, height)
}

// settleMaterialCause does what the conclusion of an audit means for the cause its
// material brought. A hard reject takes it over afterwards (v1OnConclusion).
func (k Keeper) settleMaterialCause(ctx context.Context, meta types.TaskAuditMetaState, audit bool, height uint64) error {
	worker, err := k.v1WorkerKey(meta.Worker)
	if err != nil {
		return err
	}
	mine := materialCauseOf(types.NewTaskKey(meta.TaskId))
	if !audit {
		if meta.Conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_HARD_REJECT {
			return nil
		}
		return k.closeCauses(ctx, worker, freezeWithdrawn, height, func(cause types.FreezeCauseV1) bool {
			return mine(cause) && !cause.AwaitsRecheck
		})
	}
	freeze, frozen, err := k.workerFreeze(ctx, worker)
	if err != nil || !frozen {
		return err
	}
	for _, causes := range [][]types.FreezeCauseV1{freeze.Causes, freeze.NextCauses} {
		for i, cause := range causes {
			if mine(cause) {
				causes[i].AwaitsRecheck = true
				return k.Freeze.Row.Set(ctx, worker, freeze)
			}
		}
	}
	return nil
}

// recheckCleared closes the material cause of a recheck that has ended, if it audited at
// least one order, and none of them was hard rejected or ended without its material.
// Otherwise nothing speaks for the Worker and the freeze goes on.
func (k Keeper) recheckCleared(ctx context.Context, worker types.AddrKey, trigger types.RecheckTriggerState) error {
	if !trigger.AuditOrders || trigger.EndedOrders == 0 || trigger.FailedOrders != 0 {
		return nil
	}
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return err
	}
	return k.closeCauses(ctx, worker, freezeCleared, height, materialCauseOf(types.NewTaskKey(trigger.TaskId)))
}

// ---- orders taken during a freeze ----------------------------------------------------------

// watchDispatch reports whether a new order is taken during a freeze of its Worker, or
// while a review case of it is not closed. Such an order is audited whatever its draw
// says, and only freeze_inflight_cap of them can be open.
func (k Keeper) watchDispatch(ctx context.Context, worker types.AddrKey, address string, params types.TaskParamsV1) (bool, error) {
	if !params.Verification.FreezeOn() {
		return false, nil
	}
	if _, frozen, err := k.workerFreeze(ctx, worker); err != nil {
		return false, err
	} else if !frozen {
		if review, err := v1AnyRow(ctx, k.Freeze.OpenReview, collections.NewPrefixedPairRange[types.AddrKey, uint64](worker)); err != nil || !review {
			return false, err
		}
	}
	row, err := k.Freeze.Watched.Get(ctx, worker)
	if err != nil && !errIsNotFound(err) {
		return false, err
	}
	if row.OpenOrders >= params.Verification.FreezeInflightCap {
		return false, &freezeLimitError{open: row.OpenOrders}
	}
	row.Worker = address
	row.OpenOrders++
	return true, k.Freeze.Watched.Set(ctx, worker, row)
}

// unwatchOrder takes an order that has its result, or will have none, out of the count.
// The caller stores meta.
func (k Keeper) unwatchOrder(ctx context.Context, meta *types.TaskAuditMetaState) error {
	if !meta.Watched {
		return nil
	}
	worker, err := k.v1WorkerKey(meta.Worker)
	if err != nil {
		return err
	}
	row, err := k.Freeze.Watched.Get(ctx, worker)
	if err != nil || row.OpenOrders == 0 {
		return errorsmod.Wrap(types.ErrInvariantBroken, "a watched order is not counted")
	}
	meta.Watched = false
	if row.OpenOrders--; row.OpenOrders == 0 {
		return k.Freeze.Watched.Remove(ctx, worker)
	}
	return k.Freeze.Watched.Set(ctx, worker, row)
}

// unwatchTask is unwatchOrder for a task that ends without an audit. The read is free:
// under the other rule nothing of the transaction changes.
func (k Keeper) unwatchTask(ctx context.Context, taskKey types.TaskKey) error {
	meta, err := k.V1.AuditMeta.Get(withoutGas(ctx), taskKey)
	if errIsNotFound(err) || (err == nil && !meta.Watched) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := k.unwatchOrder(ctx, &meta); err != nil {
		return err
	}
	return k.V1.AuditMeta.Set(ctx, taskKey, meta)
}

// freezeLimitError refuses a record above freeze_inflight_cap. It is nobody's fault; the
// ticket is only marked as one that no compensation is owed for.
type freezeLimitError struct{ open uint32 }

func (e *freezeLimitError) Error() string {
	return fmt.Sprintf("the Worker has %d open orders of its freeze", e.open)
}

func (e *freezeLimitError) Unwrap() error {
	return rejectDispatch(types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WORKER_FREEZE_LIMIT, fmt.Errorf("freeze_inflight_cap is reached"))
}

// ---- dismissal ---------------------------------------------------------------------------

// DismissFreezeCause closes a cause as a mistake, with the escalation, the recheck and
// the stop for late material that it brought. No sporadic hit is left.
func (m msgServer) DismissFreezeCause(ctx context.Context, req *types.MsgDismissFreezeCause) (*types.MsgDismissFreezeCauseResponse, error) {
	if req == nil || len(req.TaskId) != types.Hash32Len {
		return nil, status.Error(codes.InvalidArgument, "the task_id of a cause is required")
	}
	if len(req.Reason) > types.V1CheatReviewReasonMaxBytes {
		return nil, status.Error(codes.InvalidArgument, "reason is too long")
	}
	if _, err := m.k.addressCodec.StringToBytes(req.Authority); err != nil {
		return nil, status.Error(codes.InvalidArgument, "authority is not an address")
	}
	params, err := m.k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	if !params.Verification.FreezeOn() {
		return nil, status.Error(codes.FailedPrecondition, "the pay of a Worker is never frozen under freeze_rule 0")
	}
	if review := params.Verification.CheatReviewAuthority; review == "" || review != req.Authority {
		return nil, status.Error(codes.PermissionDenied, "signer is not the cheat review authority")
	}
	if req.Kind == freezePenalty {
		return nil, status.Error(codes.FailedPrecondition, "a pending penalty is withdrawn with MsgResolvePendingCheatEffect")
	}
	worker, err := m.k.v1WorkerKey(req.Worker)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "worker is not an address")
	}
	freeze, frozen, err := m.k.workerFreeze(ctx, worker)
	if err != nil {
		return nil, err
	}
	if !frozen || freeze.FreezeId != req.FreezeId {
		return nil, status.Error(codes.FailedPrecondition, "the Worker is not in that freeze")
	}
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return nil, err
	}
	named := func(cause types.FreezeCauseV1) bool {
		return cause.Kind == req.Kind && bytes.Equal(cause.TaskId, req.TaskId)
	}
	var dismissed *types.FreezeCauseV1
	for _, cause := range allFreezeCauses(freeze) {
		if named(cause) {
			dismissed = &cause
		}
	}
	if dismissed == nil {
		return nil, status.Error(codes.NotFound, "the freeze has no such open cause")
	}
	switch {
	case escalatedCause(*dismissed):
		err = m.k.dismissEscalation(ctx, worker, freeze, *dismissed)
	case dismissed.Kind == freezeMaterial:
		err = m.k.dismissMaterial(ctx, worker, types.NewTaskKey(req.TaskId), height)
	}
	if err != nil {
		return nil, err
	}
	if _, err := m.k.closeFreezeCauses(ctx, worker, named, freezeCauseClose{end: freezeWithdrawn, authority: req.Authority, reason: req.Reason}, height); err != nil {
		return nil, err
	}
	left, frozen, err := m.k.workerFreeze(ctx, worker)
	if err != nil {
		return nil, err
	}
	return &types.MsgDismissFreezeCauseResponse{OpenCauses: uint32(len(allFreezeCauses(left))), Unfrozen: !frozen}, nil
}

// dismissEscalation ends the escalation of a cause that no other cause belongs to. One
// that goes on is about the oldest cause that is left.
func (k Keeper) dismissEscalation(ctx context.Context, worker types.AddrKey, freeze types.WorkerFreezeState, dismissed types.FreezeCauseV1) error {
	escalation, active, err := k.v1Escalation(ctx, worker)
	if err != nil || !active || escalation.EscalationId != dismissed.EscalationId {
		return err
	}
	var left []byte
	for _, cause := range allFreezeCauses(freeze) {
		same := cause.Kind == dismissed.Kind && bytes.Equal(cause.TaskId, dismissed.TaskId)
		if !escalatedCause(cause) || cause.EscalationId != dismissed.EscalationId || same {
			continue
		}
		if bytes.Equal(cause.TaskId, escalation.OriginTaskId) {
			return nil
		}
		if left == nil {
			left = cause.TaskId
		}
	}
	if left != nil && bytes.Equal(dismissed.TaskId, escalation.OriginTaskId) {
		return k.moveEscalationOrigin(ctx, worker, escalation, types.NewTaskKey(left))
	}
	if left != nil || freeze.CausesOverflowed || freeze.NextCausesOverflowed {
		return nil
	}
	if err := k.v1ClearEscalation(ctx, worker); err != nil {
		return err
	}
	return emitTypedEvent(ctx, &types.EventMinerEscalationClosed{
		Worker: escalation.Worker, EscalationId: escalation.EscalationId, ResolvedOrders: escalation.ResolvedOrders,
	})
}

// moveEscalationOrigin has an escalation be about another order. Its session decides
// which hard reject is a second, independent one.
func (k Keeper) moveEscalationOrigin(ctx context.Context, worker types.AddrKey, escalation types.MinerEscalationState, taskKey types.TaskKey) error {
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	sessionID, modelID, err := k.v1TaskFacts(ctx, taskKey)
	if err != nil {
		return err
	}
	escalation.OriginTaskId, escalation.OriginSessionId = v1CloneBytes(taskKey), v1CloneBytes(sessionID)
	escalation.ModelId, escalation.TriggerPeriod = v1CloneBytes(modelID), meta.DispatchPeriod
	return k.V1C2.Escalation.Set(ctx, worker, escalation)
}

// dismissMaterial has the recheck of an order let go of what it holds. An audit it has
// started goes on: the order can be bad for itself.
func (k Keeper) dismissMaterial(ctx context.Context, worker types.AddrKey, taskKey types.TaskKey, height uint64) error {
	if err := k.stopRecheck(ctx, taskKey, height); err != nil {
		return err
	}
	return k.undoMaterialPause(ctx, worker, taskKey, types.FaultPauseEndV1_FAULT_PAUSE_END_V1_WITHDRAWN, height)
}

func (k Keeper) stopRecheck(ctx context.Context, taskKey types.TaskKey, height uint64) error {
	trigger, err := k.V1RC.Trigger.Get(ctx, taskKey)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	switch {
	case err != nil:
	case !trigger.OriginClosed:
		params, err := k.ParamsForTask(ctx, taskKey)
		if err != nil {
			return err
		}
		return k.v1RecheckCloseOrigin(ctx, taskKey, false, rcCountNone, v1RecheckReports{}, params, height)
	case trigger.AuditOrders:
		trigger.AuditOrders = false
		if err := k.v1RecheckLeaveSelection(ctx, taskKey, &trigger, height); err != nil {
			return err
		}
		trigger.Status = rcHeld
		if err := k.V1RC.CloseQueue.Set(ctx, types.NewDeadlineIndexKey(trigger.TriggerHeight, taskKey)); err != nil {
			return err
		}
		return k.V1RC.Trigger.Set(ctx, taskKey, trigger)
	}
	return nil
}
