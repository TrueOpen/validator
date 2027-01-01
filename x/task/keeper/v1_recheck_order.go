package keeper

import (
	"context"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"

	"github.com/TrueOpen/node/internal/blockstep"
	"github.com/TrueOpen/node/x/task/types"
)

// The audit of a held order. The order was settled as not drawn; its audit record
// is opened again (recheck_open) and runs through the material windows and the
// Verifier panel like any other. The settlement stands whatever comes out: only
// the held earnings move.
//
//	start ─► upload and late windows ─(registered)─► place ─► fresh draw seed ─► panel ─► conclusion
//
// The panel is drawn after the material is registered, from a seed and a Verifier
// pool of that time, as for a task drawn then.

// v1RecheckStartAudit opens the audit of a held order.
func (k Keeper) v1RecheckStartAudit(ctx context.Context, taskKey types.TaskKey, order types.RecheckOrderState, height uint64) error {
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	params, err := k.ParamsForTask(ctx, taskKey)
	if err != nil {
		return err
	}
	meta.RecheckOpen, meta.Sampled = true, true
	meta.Conclusion, meta.ConclusionHeight = types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSPECIFIED, 0
	meta.TriggerKind, meta.AuditRateBps, meta.EscalationId = types.AuditTriggerKindV1_AUDIT_TRIGGER_KIND_V1_RECHECK, types.BasisPointsMaximum, 0
	// The upload window and the life cap run from here. The draw seed is replaced
	// before a panel is drawn.
	meta.DrawHeight, meta.OutageExtUsed = height, 0
	if clock, found, err := k.v1Clock(ctx); err != nil {
		return err
	} else if found {
		meta.WindowStartPausedClock = clock.CumulativePausedBlocks
	}
	if err := k.V1.AuditMeta.Set(ctx, taskKey, meta); err != nil {
		return err
	}
	if err := k.v1NoteOpenAudit(ctx, meta.Worker, taskKey); err != nil {
		return err
	}
	uploadDeadline, err := k.v1OpenMaterialWindow(ctx, meta, k.v1PanelOf())
	if err != nil {
		return err
	}
	if err := k.v1C5OnTaskSampled(ctx, meta); err != nil {
		return err
	}
	order.Status, order.AuditHeight = rcOrderAuditing, height
	if err := k.v1RecheckSetDue(ctx, taskKey, &order, height, params); err != nil {
		return err
	}
	return emitTypedEvent(ctx, &types.EventTaskSampledForAudit{
		TaskId: v1CloneBytes(taskKey), Worker: meta.Worker, UploadDeadlineHeight: uploadDeadline, DispatchPeriod: meta.DispatchPeriod,
	})
}

// v1RecheckSetDue starts recheck_hold_max_blocks for the order's current step and
// stores the order.
func (k Keeper) v1RecheckSetDue(ctx context.Context, taskKey types.TaskKey, order *types.RecheckOrderState, height uint64, params types.TaskParamsV1) error {
	due, overflow := checkedHeightAdd(height, params.Verification.RecheckHoldMaxBlocks)
	if overflow {
		return errorsmod.Wrap(types.ErrInvariantBroken, "recheck deadline overflows")
	}
	if err := k.v1RecheckClearDue(ctx, taskKey, order); err != nil {
		return err
	}
	order.DueHeight = due
	if err := k.V1RC.OrderDue.Set(ctx, types.NewDeadlineIndexKey(due, taskKey)); err != nil {
		return err
	}
	return k.V1RC.Order.Set(ctx, taskKey, *order)
}

func (k Keeper) v1RecheckClearDue(ctx context.Context, taskKey types.TaskKey, order *types.RecheckOrderState) error {
	if order.DueHeight == 0 {
		return nil
	}
	due := order.DueHeight
	order.DueHeight = 0
	return k.V1RC.OrderDue.Remove(ctx, types.NewDeadlineIndexKey(due, taskKey))
}

// v1RecheckOrderRegistered runs when the material of a rechecked order is locked:
// it takes a place under must_audit_network_max_open, or waits for one. The wait
// does not count towards the life cap of its audit.
func (k Keeper) v1RecheckOrderRegistered(ctx context.Context, taskKey types.TaskKey, meta types.TaskAuditMetaState, height uint64) error {
	order, err := k.V1RC.Order.Get(ctx, taskKey)
	if err != nil || order.Status != rcOrderAuditing {
		return errorsmod.Wrap(types.ErrInvariantBroken, "rechecked order has no open recheck row")
	}
	frozen, err := k.ParamsForTask(ctx, taskKey)
	if err != nil {
		return err
	}
	if cap := frozen.Verification.MaxAuditLifecycleBlocks; cap != 0 {
		if end, overflow := checkedHeightAdd(meta.DrawHeight, cap); !overflow {
			if err := k.V1C2.LifecycleCapDue.Remove(ctx, types.NewDeadlineIndexKey(end, taskKey)); err != nil {
				return err
			}
		}
	}
	order.Status, order.QueuedHeight = rcOrderQueued, height
	if err := k.V1RC.PlaceQueue.Set(ctx, types.NewDeadlineIndexKey(height, taskKey)); err != nil {
		return err
	}
	// The places are handed out at the end of the block, the longest wait first.
	return k.v1RecheckSetDue(ctx, taskKey, &order, height, frozen)
}

func (k Keeper) v1RecheckPlaces(ctx context.Context) (uint64, error) {
	places, err := k.V1RC.Places.Get(ctx)
	if errIsNotFound(err) {
		return 0, nil
	}
	return places, err
}

func (k Keeper) v1RecheckSetPlaces(ctx context.Context, places uint64) error {
	if places == 0 {
		return k.V1RC.Places.Remove(ctx)
	}
	return k.V1RC.Places.Set(ctx, places)
}

// v1RecheckPlaceFree reads the limit in force: it is one for the whole network.
func (k Keeper) v1RecheckPlaceFree(ctx context.Context, params types.TaskParamsV1) (bool, error) {
	limit := params.Verification.MustAuditNetworkMaxOpen
	if limit == 0 {
		return true, nil
	}
	places, err := k.v1RecheckPlaces(ctx)
	return places < uint64(limit), err
}

// v1RecheckTakePlace gives a waiting order its place and queues it for a draw
// seed of its own.
func (k Keeper) v1RecheckTakePlace(ctx context.Context, taskKey types.TaskKey, height uint64) error {
	order, err := k.V1RC.Order.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	if order.Status != rcOrderQueued || !meta.RecheckOpen {
		return errorsmod.Wrap(types.ErrInvariantBroken, "order in the place queue does not wait for a place")
	}
	params, err := k.ParamsForTask(ctx, taskKey)
	if err != nil {
		return err
	}
	if err := k.V1RC.PlaceQueue.Remove(ctx, types.NewDeadlineIndexKey(order.QueuedHeight, taskKey)); err != nil {
		return err
	}
	places, err := k.v1RecheckPlaces(ctx)
	if err != nil {
		return err
	}
	if err := k.v1RecheckSetPlaces(ctx, places+1); err != nil {
		return err
	}
	order.Status, order.QueuedHeight, order.HoldsPlace = rcOrderAuditing, 0, true
	if err := k.v1RecheckSetDue(ctx, taskKey, &order, height, params); err != nil {
		return err
	}
	// The panel is drawn from the pool as it stands before the seed exists.
	frozen, found, err := k.v1FrozenTaskEnv(ctx, taskKey)
	if err != nil {
		return err
	}
	if found {
		core, err := k.TaskCore.Get(ctx, taskKey)
		if err != nil {
			return err
		}
		if err := k.v1RefreshPoolSnapshot(ctx, core.ModelId, frozen.EnvClassId, params, height); err != nil {
			return err
		}
	}
	meta.DrawHeight = 0
	if err := k.v1EnqueueDraw(ctx, taskKey, &meta, height); err != nil {
		return err
	}
	return k.V1.AuditMeta.Set(ctx, taskKey, meta)
}

// v1RecheckDrawn runs once the order has its draw seed: the life cap of the audit
// starts and the panel is drawn.
func (k Keeper) v1RecheckDrawn(ctx context.Context, taskKey types.TaskKey, meta types.TaskAuditMetaState, params types.TaskParamsV1, height uint64) error {
	order, err := k.V1RC.Order.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	if cap := params.Verification.MaxAuditLifecycleBlocks; cap != 0 {
		end, overflow := checkedHeightAdd(height, cap)
		if overflow {
			return errorsmod.Wrap(types.ErrInvariantBroken, "audit life cap overflows")
		}
		if err := k.V1C2.LifecycleCapDue.Set(ctx, types.NewDeadlineIndexKey(end, taskKey)); err != nil {
			return err
		}
	}
	if err := k.v1RecheckSetDue(ctx, taskKey, &order, height, params); err != nil {
		return err
	}
	if err := k.v1C5OnTaskSampled(ctx, meta); err != nil {
		return err
	}
	return k.v1PanelOf().OnTaskSampled(ctx, meta)
}

// v1RecheckOrderDue ends an order whose step outlived recheck_hold_max_blocks as
// its life cap would: refunded if nothing was registered or a report stands,
// released if only the Verifiers, or a place, are missing.
func (k Keeper) v1RecheckOrderDue(ctx context.Context, due types.DeadlineIndexKey) error {
	taskKey := types.NewTaskKey(due.K2())
	order, err := k.V1RC.Order.Get(ctx, taskKey)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	if err != nil || order.DueHeight != due.K1() {
		return k.V1RC.OrderDue.Remove(ctx, due)
	}
	outcome := k.v1NoMaterialOutcome(ctx, taskKey)
	lock, err := k.V1C2.MaterialLock.Get(ctx, taskKey)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	if err == nil && lock.Phase == types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_LOCKED {
		if outcome, _, err = k.v1UnresolvedOutcome(ctx, taskKey); err != nil {
			return err
		}
	}
	return k.v1ApplyConclusion(ctx, taskKey, outcome)
}

// v1RecheckRefunds reports whether a rechecked order that ends with conclusion is
// refunded to its user. Every other order is released to the Worker.
func v1RecheckRefunds(conclusion types.AuditConclusionV1) (bool, error) {
	switch conclusion {
	case types.AuditConclusionV1_AUDIT_CONCLUSION_V1_PASS,
		types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT:
		return false, nil
	case types.AuditConclusionV1_AUDIT_CONCLUSION_V1_GRAY,
		types.AuditConclusionV1_AUDIT_CONCLUSION_V1_HARD_REJECT,
		types.AuditConclusionV1_AUDIT_CONCLUSION_V1_MATERIAL_UNAVAILABLE:
		return true, nil
	default:
		// UNSELECTED_PASS and RECEIPT_UNCONFIRMED end no audit, and
		// WORKER_MATERIAL_EXPIRED does not exist under material_lock_rule 1.
		return false, errorsmod.Wrap(types.ErrInvalidAuditConclusion, "conclusion does not end a rechecked order")
	}
}

// v1ApplyRecheckConclusion applies the conclusion of a rechecked order. The task
// is settled already: only its held earnings move, and the audit pool pays the
// Verifiers. A cheat found this way goes through the same steps as any other.
func (k Keeper) v1ApplyRecheckConclusion(ctx context.Context, taskKey types.TaskKey, meta types.TaskAuditMetaState, outcome V1AuditOutcome, height uint64) error {
	refund, err := v1RecheckRefunds(outcome.Conclusion)
	if err != nil {
		return err
	}
	if outcome.Conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_MATERIAL_UNAVAILABLE &&
		(len(outcome.Fees) != 0 || outcome.UnavailableReason == types.V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_UNSPECIFIED) {
		return errorsmod.Wrap(types.ErrInvalidAuditConclusion, "MATERIAL_UNAVAILABLE carries a reason and pays no Verifier")
	}
	order, err := k.V1RC.Order.Get(ctx, taskKey)
	if err != nil || (order.Status != rcOrderAuditing && order.Status != rcOrderQueued) {
		return errorsmod.Wrap(types.ErrInvariantBroken, "rechecked order has no open recheck row")
	}
	params, err := k.ParamsForTask(ctx, taskKey)
	if err != nil {
		return err
	}
	core, err := k.TaskCore.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	budget, err := k.TaskBudget.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	// Read before the hooks remove them.
	reports, err := k.v1CountRecheckReports(ctx, taskKey)
	if err != nil {
		return err
	}
	if meta.DrawHeight == 0 {
		// It ended while it waited for its draw seed.
		if err := k.V1.PendingDraw.Remove(ctx, types.NewDeadlineIndexKey(meta.AnchorHeight, taskKey)); err != nil {
			return err
		}
		if err := k.v1LeaveDrawHeight(ctx, meta.AnchorHeight); err != nil {
			return err
		}
		if err := k.v1LeaveTaskQueue(ctx, taskKey, &meta, types.V1QueueKindV1_V1_QUEUE_KIND_V1_DRAW); err != nil {
			return err
		}
		meta.DrawHeight = height
	}
	meta.RecheckOpen = false
	meta.Conclusion, meta.ConclusionHeight, meta.UnavailableReason = outcome.Conclusion, height, outcome.UnavailableReason
	if meta.Conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT {
		if err := k.v1TakeBackRevenue(ctx, &meta); err != nil {
			return err
		}
	}
	if err := k.V1.AuditMeta.Set(ctx, taskKey, meta); err != nil {
		return err
	}
	if err := k.v1RecheckLeaveAudit(ctx, taskKey, &order); err != nil {
		return err
	}
	var waiting []types.RecheckHoldState
	if params.Verification.FreezeOn() {
		if waiting, err = k.takeWaitingHolds(ctx, taskKey, &order); err != nil {
			return err
		}
	}
	// Before the pay moves: an order that a review forfeits pays the audit pool back.
	if err := k.v1RecordAuditSubsidy(ctx, meta, outcome.Fees, 0); err != nil {
		return err
	}
	if refund {
		err = k.v1RecheckRefund(ctx, taskKey, order)
	} else {
		err = k.v1RecheckRelease(ctx, taskKey, order, height)
	}
	if err != nil {
		return err
	}
	if err := k.v1PoolPayFees(ctx, taskKey, core.SessionId, outcome.Fees, budget.MaintenanceRateBpsSnapshot, height); err != nil {
		return err
	}
	if err := emitTypedEvent(ctx, &types.EventTaskAuditConcluded{
		TaskId: v1CloneBytes(taskKey), Worker: meta.Worker, Conclusion: meta.Conclusion, SettledUnits: meta.SettledUnits,
	}); err != nil {
		return err
	}
	if err := k.v1Hooks().OnAuditConcluded(ctx, meta); err != nil {
		return err
	}
	failed := outcome.Conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_HARD_REJECT ||
		(outcome.Conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_MATERIAL_UNAVAILABLE &&
			(outcome.UnavailableReason == types.V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_NOT_REGISTERED ||
				reports.seats >= rcMinSeatReports))
	if err := k.countWaitingHolds(ctx, waiting, meta.Conclusion, failed, height); err != nil {
		return err
	}
	return k.v1RecheckOrderDone(ctx, types.NewTaskKey(order.TriggerTaskId), meta, failed, params, height)
}

// v1RecheckLeaveAudit takes the order out of the queues of its audit.
func (k Keeper) v1RecheckLeaveAudit(ctx context.Context, taskKey types.TaskKey, order *types.RecheckOrderState) error {
	if err := k.v1RecheckClearDue(ctx, taskKey, order); err != nil {
		return err
	}
	if order.QueuedHeight != 0 {
		if err := k.V1RC.PlaceQueue.Remove(ctx, types.NewDeadlineIndexKey(order.QueuedHeight, taskKey)); err != nil {
			return err
		}
		order.QueuedHeight = 0
	}
	if !order.HoldsPlace {
		return nil
	}
	order.HoldsPlace = false
	places, err := k.v1RecheckPlaces(ctx)
	if err != nil {
		return err
	}
	return k.v1RecheckSetPlaces(ctx, places-min(places, 1))
}

// v1RecheckOrderDone counts an ended order with the recheck that audited it. A
// recheck counts once, whatever number of its orders fail.
func (k Keeper) v1RecheckOrderDone(ctx context.Context, triggerKey types.TaskKey, meta types.TaskAuditMetaState, failed bool, params types.TaskParamsV1, height uint64) error {
	trigger, err := k.V1RC.Trigger.Get(ctx, triggerKey)
	if err != nil {
		return errorsmod.Wrap(types.ErrInvariantBroken, "rechecked order names no recheck")
	}
	if trigger.OpenOrders > 0 {
		trigger.OpenOrders--
	}
	if failed && trigger.CountReason == rcCountNone {
		trigger.CountReason = rcCountFailed
		if err := k.v1CountMustAudit(ctx, meta.Worker, triggerKey, rcCountFailed, params, height); err != nil {
			return err
		}
	}
	freezes := params.Verification.FreezeOn()
	if freezes {
		if err := k.countEndedOrder(ctx, &trigger, meta.Conclusion, failed, height); err != nil {
			return err
		}
	}
	return k.v1RecheckSaveTrigger(ctx, triggerKey, trigger, freezes)
}

// v1RecheckForceClose is the last resort of a rechecked order whose audit cannot be
// ended the normal way: the Worker keeps its earnings.
func (k Keeper) v1RecheckForceClose(ctx context.Context, taskKey types.TaskKey) error {
	return blockstep.Run(ctx, func(ctx context.Context) error {
		return k.v1ApplyConclusion(ctx, taskKey, V1AuditOutcome{Conclusion: types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT})
	})
}

// v1RecheckKeepsTask reports whether a recheck still reads the rows of a task.
func (k Keeper) v1RecheckKeepsTask(ctx context.Context, taskKey types.TaskKey) (bool, error) {
	params, err := k.ParamsForTask(ctx, taskKey)
	if err != nil {
		if errIsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	if !params.Verification.RecheckOn() {
		return false, nil
	}
	if has, err := k.V1RC.Trigger.Has(ctx, taskKey); err != nil || has {
		return has, err
	}
	order, err := k.V1RC.Order.Get(ctx, taskKey)
	if errIsNotFound(err) {
		return false, nil
	}
	// Another recheck may still have to take its hold back.
	if err != nil || v1RecheckOrderOpen(order.Status) || order.Holds != 0 {
		return err == nil, err
	}
	if order.Status != rcOrderRefunded && order.Status != rcOrderForfeited {
		return false, nil
	}
	// Nothing else tells that its batch does not owe it any more (convertedPayStatus).
	_, batch, _, found, err := k.workerBatchOfTask(ctx, taskKey)
	return err == nil && found && !workerBatchEnded(batch.Status), err
}

// v1RecheckOrderOpen reports an order whose earnings are still held.
func v1RecheckOrderOpen(status types.RecheckOrderStatusV1) bool {
	switch status {
	case rcOrderHeld, rcOrderAuditing, rcOrderQueued, rcOrderReleaseWait:
		return true
	default:
		return false
	}
}

// v1NoteRecheckOrder enters a new order among the ones a later recheck can pick.
func (k Keeper) v1NoteRecheckOrder(ctx context.Context, worker types.AddrKey, period, seq uint64, taskKey types.TaskKey, params types.TaskParamsV1) error {
	if !params.Verification.RecheckOn() {
		return nil
	}
	return k.V1RC.OrderSeq.Set(ctx, collections.Join3(worker, period, seq), v1CloneBytes(taskKey))
}

// v1ForgetRecheckOrder removes what the rechecks keep of a task, with the task.
func (k Keeper) v1ForgetRecheckOrder(ctx context.Context, taskKey types.TaskKey, meta types.TaskAuditMetaState) error {
	params, err := k.ParamsForTask(ctx, taskKey)
	if err != nil || !params.Verification.RecheckOn() || meta.Worker == "" {
		if errIsNotFound(err) {
			return nil
		}
		return err
	}
	worker, err := k.v1WorkerKey(meta.Worker)
	if err != nil {
		return err
	}
	if err := k.V1RC.OrderSeq.Remove(ctx, collections.Join3(worker, meta.DispatchPeriod, meta.DispatchSeq)); err != nil {
		return err
	}
	order, err := k.V1RC.Order.Get(ctx, taskKey)
	if errIsNotFound(err) || (err == nil && v1RecheckOrderOpen(order.Status)) {
		return nil
	}
	if err != nil {
		return err
	}
	return k.V1RC.Order.Remove(ctx, taskKey)
}

// v1WorkerHasRecheck reports whether a recheck of the Worker is not over. An order
// waiting to be released is no reason to keep the bond: its earnings are in the
// module account, and the pending effect it waits for keeps the bond itself. The
// read is free, so that it changes no transaction while rechecks are off.
func (k Keeper) v1WorkerHasRecheck(ctx context.Context, worker types.AddrKey) (bool, error) {
	return v1AnyRow(withoutGas(ctx), k.V1RC.WorkerTrigger, collections.NewPrefixedPairRange[types.AddrKey, types.Hash32Key](worker))
}
