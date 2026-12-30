package keeper

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"math/bits"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// Rechecks of unpaid orders (recheck_unpaid_orders).
//
// A recheck starts when the material of an audited order cannot be had: no
// bundle was registered in the upload window, or two seats of its panel reported
// the registered one unavailable. From then on the Worker's batches that may
// hold a candidate are not paid.
//
//	SEED_WAIT ─(two beacons after the trigger)─► SELECTING ─► HELD ─(the audit ends)─► AUDITING ─► gone
//
// The candidates are the orders of those batches that were not drawn, fixed at
// the trigger height. The seed orders them; the first ones not held yet are
// held, up to recheck_unpaid_orders. When the audit that started it ends without
// material, the first recheck_unpaid_orders held ones are audited after all
// (v1_recheck_order.go); in every other case they are released. Registering the
// material late ends the forced audits, not the holds.

const (
	rcSeedWait  = types.RecheckTriggerStatusV1_RECHECK_TRIGGER_STATUS_V1_SEED_WAIT
	rcSelecting = types.RecheckTriggerStatusV1_RECHECK_TRIGGER_STATUS_V1_SELECTING
	rcHeld      = types.RecheckTriggerStatusV1_RECHECK_TRIGGER_STATUS_V1_HELD
	rcAuditing  = types.RecheckTriggerStatusV1_RECHECK_TRIGGER_STATUS_V1_AUDITING

	rcReasonNotRegistered = types.RecheckReasonV1_RECHECK_REASON_V1_NOT_REGISTERED
	rcReasonUnreachable   = types.RecheckReasonV1_RECHECK_REASON_V1_UNREACHABLE
	rcReasonReference     = types.RecheckReasonV1_RECHECK_REASON_V1_REFERENCE_REPORTS

	rcCountNone          = types.RecheckCountReasonV1_RECHECK_COUNT_REASON_V1_UNSPECIFIED
	rcCountNotRegistered = types.RecheckCountReasonV1_RECHECK_COUNT_REASON_V1_NOT_REGISTERED
	rcCountReported      = types.RecheckCountReasonV1_RECHECK_COUNT_REASON_V1_REPORTED
	rcCountFailed        = types.RecheckCountReasonV1_RECHECK_COUNT_REASON_V1_RECHECK_FAILED

	// rcMinSeatReports is how many different panel seats must report the
	// material unavailable, rcMinCountReports how many different Verifiers must
	// report it for the recheck to count without a verdict.
	rcMinSeatReports  = 2
	rcMinCountReports = 3

	// Work per block.
	rcTriggersPerBlock     = 64
	rcVisitsPerTrigger     = 64
	rcVisitsPerBlock       = 512
	rcClosesPerTrigger     = 8
	rcClosesPerBlock       = 64
	rcBeaconsPerTrigger    = 8
	rcPeriodsPerTrigger    = 64
	rcOrderItemsPerBlock   = 64
	rcReleaseChecksPerStep = 16

	// A recheck that waits longer than this for its seed is reported, again and
	// again.
	rcSeedWaitAlertBlocks = uint64(1_000)
)

// v1RecheckReports is who reported the material of a task.
type v1RecheckReports struct {
	// seats and references are the different Verifiers whose BUILDER_UNAVAILABLE
	// report stands, all the different ones with any standing report. A Verifier
	// that reported from a seat is no second one from the reference group.
	seats, references, all uint32
}

// unreachable reports whether enough of them say that the material cannot be
// had: two seats, or with recheck_count_reference_reports one seat and any
// number of reference Verifiers.
func (r v1RecheckReports) unreachable(v types.VerificationParamsV1) bool {
	if r.seats >= rcMinSeatReports {
		return true
	}
	return v.RecheckCountReferenceReports != 0 && r.seats == rcMinSeatReports-1 && r.references > 0
}

// unseatedUnreachable is unreachable for an order whose panel has no seat, which
// only the reference group can report.
func (r v1RecheckReports) unseatedUnreachable(v types.VerificationParamsV1) bool {
	return v.RecheckUnseatedReferenceReports != 0 && r.references >= v.RecheckUnseatedReferenceReports
}

// v1PanelUnseated returns the panel of a task and whether it went to the reference
// group without having had a seat.
func (k Keeper) v1PanelUnseated(ctx context.Context, taskKey types.TaskKey) (types.V1PanelAssignmentState, bool, error) {
	panel, err := k.V1C3.Panel.Get(ctx, taskKey)
	if errIsNotFound(err) {
		return panel, false, nil
	}
	return panel, err == nil && panel.AwaitingReferenceArb && len(panel.PrimaryVerifiers) == 0, err
}

// v1RecheckReported starts the recheck of an order once enough Verifiers report its
// material unavailable.
func (k Keeper) v1RecheckReported(ctx context.Context, taskKey types.TaskKey, params types.TaskParamsV1, height uint64) error {
	reports, err := k.v1CountRecheckReports(ctx, taskKey)
	if err != nil {
		return err
	}
	if reports.unreachable(params.Verification) {
		return k.v1RecheckTrigger(ctx, taskKey, rcReasonUnreachable, height)
	}
	if !reports.unseatedUnreachable(params.Verification) {
		return nil
	}
	if _, unseated, err := k.v1PanelUnseated(ctx, taskKey); err != nil || !unseated {
		return err
	}
	return k.v1RecheckTrigger(ctx, taskKey, rcReasonReference, height)
}

// v1RecheckNotStarted reports an order without panel seats that ended without its
// material, and that too few reference Verifiers reported for a recheck.
func (k Keeper) v1RecheckNotStarted(ctx context.Context, meta types.TaskAuditMetaState, params types.TaskParamsV1) error {
	required := params.Verification.RecheckUnseatedReferenceReports
	if required == 0 || meta.TriggerKind == types.AuditTriggerKindV1_AUDIT_TRIGGER_KIND_V1_RECHECK ||
		meta.Conclusion != types.AuditConclusionV1_AUDIT_CONCLUSION_V1_MATERIAL_UNAVAILABLE {
		return nil
	}
	taskKey := types.NewTaskKey(meta.TaskId)
	panel, unseated, err := k.v1PanelUnseated(ctx, taskKey)
	if err != nil || !unseated {
		return err
	}
	reports, err := k.v1CountRecheckReports(ctx, taskKey)
	if err != nil || reports.references >= required {
		return err
	}
	inService, err := k.v1CoveringReferences(ctx, panel.ModelId, panel.RequiredEnvClassId)
	if err != nil {
		return err
	}
	return emitTypedEvent(ctx, &types.EventRecheckNotStarted{
		TaskId: v1CloneBytes(taskKey), Worker: meta.Worker, ReferenceReports: reports.references,
		Required: required, InService: uint32(len(inService)),
	})
}

// v1CountRecheckReports counts the standing reports on a task's material. An
// accepted commit withdraws a seat's report. A report made during an outage says
// nothing about the Worker.
func (k Keeper) v1CountRecheckReports(ctx context.Context, taskKey types.TaskKey) (v1RecheckReports, error) {
	rows, _, err := k.v1TaskReports(ctx, taskKey)
	if err != nil {
		return v1RecheckReports{}, err
	}
	seats, references, all := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, report := range rows {
		if report.OutagePausedAtReport {
			continue
		}
		all[report.Reporter] = true
		if report.Reason != types.DataUnavailableReasonV1_DATA_UNAVAILABLE_REASON_V1_BUILDER_UNAVAILABLE {
			continue
		}
		if report.Stage == types.V1DataUnavailableStageV1_V1_DATA_UNAVAILABLE_STAGE_V1_PANEL {
			seats[report.Reporter] = true
		} else {
			references[report.Reporter] = true
		}
	}
	count := v1RecheckReports{seats: uint32(len(seats)), all: uint32(len(all))}
	for _, report := range rows {
		if references[report.Reporter] && !seats[report.Reporter] {
			count.references++
			delete(references, report.Reporter)
		}
	}
	return count, nil
}

// ---- trigger ----------------------------------------------------------------------

// v1RecheckTrigger starts the recheck of an audited order whose material cannot
// be had, once per order. A later reason on the same order goes on with the same
// recheck and only has the Worker's orders audited again. The order of an
// admission check starts none.
func (k Keeper) v1RecheckTrigger(ctx context.Context, taskKey types.TaskKey, reason types.RecheckReasonV1, height uint64) error {
	params, err := k.ParamsForTask(ctx, taskKey)
	if err != nil || !params.Verification.RecheckOn() {
		return err
	}
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	if meta.RecheckOpen || !meta.Sampled || meta.Worker == "" || !v1AuditIsOpen(meta) {
		return nil
	}
	if check, err := k.isAdmissionCheckTask(ctx, taskKey); err != nil || check {
		return err
	}
	if clock, found, err := k.v1Clock(ctx); err != nil || (found && v1ClockPaused(clock)) {
		return err
	}
	trigger, err := k.V1RC.Trigger.Get(ctx, taskKey)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	// Reference reports alone have no new order audited.
	mustAudit := params.Verification.MustAuditOn() && reason != rcReasonReference
	found := err == nil
	if found && trigger.OriginClosed && params.Verification.FreezeOn() {
		// Cancelled, and not yet done with letting go: the order is still audited.
		if err := k.releaseCancelledRecheck(ctx, taskKey, trigger, params, height); err != nil {
			return err
		}
		found = false
	}
	if found {
		if trigger.OriginClosed || trigger.MustAuditActive {
			return nil
		}
		trigger.Reason, trigger.MustAuditActive = reason, mustAudit
		if trigger.MustAuditActive {
			if err := k.v1MustAuditRecheckActive(ctx, meta.Worker, true); err != nil {
				return err
			}
		}
		return k.V1RC.Trigger.Set(ctx, taskKey, trigger)
	}
	worker, err := k.v1WorkerKey(meta.Worker)
	if err != nil {
		return err
	}
	trigger = types.RecheckTriggerState{
		TaskId: v1CloneBytes(taskKey), Worker: meta.Worker, Reason: reason, Status: rcSeedWait,
		TriggerHeight: height, ReceiptHeightMax: meta.DrawHeight, MustAuditActive: mustAudit,
		SeedHeight: height + 1,
	}
	freezes := params.Verification.FreezeOn()
	open := k.WorkerOpenBatchIndex
	if freezes {
		// A paid batch can still have orders that wait for a payment of their own.
		open = k.Freeze.FundsBatch
	}
	if trigger.Periods, err = k.v1RecheckPeriods(ctx, worker, open); err != nil {
		return err
	}
	if v1RecheckCandidates(trigger) == 0 {
		trigger.Status, trigger.Periods = rcHeld, nil
	} else {
		if err := k.v1RecheckHoldPeriods(ctx, worker, trigger); err != nil {
			return err
		}
		if err := k.V1RC.SelectQueue.Set(ctx, types.NewDeadlineIndexKey(height, taskKey)); err != nil {
			return err
		}
	}
	if err := k.V1RC.Trigger.Set(ctx, taskKey, trigger); err != nil {
		return err
	}
	if err := k.V1RC.WorkerTrigger.Set(ctx, collections.Join(worker, types.Hash32Key(taskKey))); err != nil {
		return err
	}
	if trigger.MustAuditActive {
		if err := k.v1MustAuditRecheckActive(ctx, meta.Worker, true); err != nil {
			return err
		}
	}
	if freezes {
		if err := k.addFreezeCause(ctx, meta.Worker, types.FreezeCauseV1{Kind: freezeMaterial, TaskId: v1CloneBytes(taskKey)}, height); err != nil {
			return err
		}
	}
	return emitTypedEvent(ctx, &types.EventRecheckTriggered{
		TaskId: v1CloneBytes(taskKey), Worker: meta.Worker, Reason: reason, Candidates: v1RecheckCandidates(trigger),
	})
}

// v1RecheckPeriods lists the periods in open, whose batch is not over, the latest first
// if there were more than rcPeriodsPerTrigger, with the orders recorded so far.
func (k Keeper) v1RecheckPeriods(ctx context.Context, worker types.AddrKey, open collections.KeySet[collections.Pair[types.AddrKey, uint64]]) ([]types.RecheckPeriodV1, error) {
	iter, err := open.Iterate(ctx, collections.NewPrefixedPairRange[types.AddrKey, uint64](worker).Descending())
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	var periods []types.RecheckPeriodV1
	for ; iter.Valid() && len(periods) < rcPeriodsPerTrigger; iter.Next() {
		key, err := iter.Key()
		if err != nil {
			return nil, err
		}
		orders, err := k.V1.WorkerSeq.Get(ctx, v1ActorPeriodKey(worker, key.K2()))
		if errIsNotFound(err) || (err == nil && orders == 0) {
			continue
		}
		if err != nil {
			return nil, err
		}
		periods = append(periods, types.RecheckPeriodV1{Period: key.K2(), Orders: orders})
	}
	return periods, nil
}

func v1RecheckCandidates(trigger types.RecheckTriggerState) uint64 {
	total := uint64(0)
	for _, period := range trigger.Periods {
		total += period.Orders
	}
	return total
}

// v1RecheckHoldPeriods keeps the batches with candidates out of payment while
// the recheck picks its orders.
func (k Keeper) v1RecheckHoldPeriods(ctx context.Context, worker types.AddrKey, trigger types.RecheckTriggerState) error {
	for _, period := range trigger.Periods {
		key := collections.Join(worker, period.Period)
		batch, err := k.WorkerBatch.Get(ctx, key)
		if err != nil {
			return err
		}
		if err := k.unscheduleWorkerBatch(ctx, key, batch); err != nil {
			return err
		}
		if batch.Status == batchQueued {
			batch.Status, batch.QueuedHeight = batchClosing, 0
		}
		batch.RecheckSelectingCount++
		if err := k.WriteWorkerBatch(ctx, key, batch); err != nil {
			return err
		}
	}
	return nil
}

// v1RecheckLeaveSelection lets go of the batches once the orders are picked, or
// will not be.
func (k Keeper) v1RecheckLeaveSelection(ctx context.Context, taskKey types.TaskKey, trigger *types.RecheckTriggerState, height uint64) error {
	if trigger.Status != rcSeedWait && trigger.Status != rcSelecting {
		return nil
	}
	worker, err := k.v1WorkerKey(trigger.Worker)
	if err != nil {
		return err
	}
	if err := k.V1RC.SelectQueue.Remove(ctx, types.NewDeadlineIndexKey(trigger.TriggerHeight, taskKey)); err != nil {
		return err
	}
	trigger.Status = rcHeld
	for _, period := range trigger.Periods {
		key := collections.Join(worker, period.Period)
		batch, err := k.WorkerBatch.Get(ctx, key)
		if errIsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if batch.RecheckSelectingCount > 0 {
			batch.RecheckSelectingCount--
		}
		if err := k.v1QueueBatchIfPayable(ctx, key, &batch, height); err != nil {
			return err
		}
		if err := k.writePayableBatch(ctx, key, batch); err != nil {
			return err
		}
	}
	return nil
}

// v1QueueBatchIfPayable queues a CLOSING batch that waits for nothing any more.
// The caller stores the batch.
func (k Keeper) v1QueueBatchIfPayable(ctx context.Context, key collections.Pair[types.AddrKey, uint64], batch *types.WorkerBatchState, height uint64) error {
	if batch.Status != batchClosing || !workerBatchPayable(*batch) {
		return nil
	}
	batch.Status, batch.QueuedHeight = batchQueued, height
	// Under freeze_rule 1 the Worker queues up, not the batch (writePayableBatch).
	if !freezeRuleBatch(*batch) {
		if err := k.WorkerBatchQueue.Set(ctx, collections.Join3(height, key.K1(), key.K2())); err != nil {
			return err
		}
	}
	return emitTypedEvent(ctx, &types.EventWorkerBatchQueued{
		OperatorAddress: batch.OperatorAddress, Period: batch.Period, WorkerDue: batch.WorkerDue,
	})
}

// v1RecheckEndMustAudit ends the forced audits a recheck asked for.
func (k Keeper) v1RecheckEndMustAudit(ctx context.Context, trigger *types.RecheckTriggerState) error {
	if !trigger.MustAuditActive {
		return nil
	}
	trigger.MustAuditActive = false
	return k.v1MustAuditRecheckActive(ctx, trigger.Worker, false)
}

// v1RecheckMaterialLocked runs when the material of an order is locked. The
// forced audits end with a late registration; the picked orders stay held until the
// audit has its result.
func (k Keeper) v1RecheckMaterialLocked(ctx context.Context, taskKey types.TaskKey) error {
	trigger, err := k.V1RC.Trigger.Get(ctx, taskKey)
	if errIsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := k.v1RecheckEndMustAudit(ctx, &trigger); err != nil {
		return err
	}
	return k.V1RC.Trigger.Set(ctx, taskKey, trigger)
}

// ---- end of the audit ---------------------------------------------------------------

// v1RecheckOriginConcluded settles what a recheck does once the audit that
// started it has ended. It runs before the material reports of the task are
// removed.
func (k Keeper) v1RecheckOriginConcluded(ctx context.Context, meta types.TaskAuditMetaState, params types.TaskParamsV1, height uint64) error {
	taskKey := types.NewTaskKey(meta.TaskId)
	trigger, err := k.V1RC.Trigger.Get(ctx, taskKey)
	if errIsNotFound(err) {
		return k.v1RecheckNotStarted(ctx, meta, params)
	}
	if err != nil {
		return err
	}
	unavailable := meta.Conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_MATERIAL_UNAVAILABLE
	reports, err := k.v1CountRecheckReports(ctx, taskKey)
	if err != nil {
		return err
	}
	// The reports are counted here and not read off the reason: a seat that
	// reports the content instead changes the reason, not the reports.
	audit, count := false, rcCountNone
	switch {
	case unavailable && meta.UnavailableReason == types.V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_NOT_REGISTERED:
		audit, count = true, rcCountNotRegistered
	case unavailable && reports.unreachable(params.Verification):
		audit = true
		if reports.seats >= rcMinSeatReports && reports.all >= rcMinCountReports {
			count = rcCountReported
		}
	case unavailable && trigger.Reason == rcReasonReference:
		// Never counts.
		audit = reports.unseatedUnreachable(params.Verification)
	}
	if err := k.v1RecheckCloseOrigin(ctx, taskKey, audit, count, reports, params, height); err != nil || !params.Verification.FreezeOn() {
		return err
	}
	return k.settleMaterialCause(ctx, meta, audit, height)
}

// v1RecheckCloseOrigin closes the recheck's origin: its orders are audited, or
// released.
func (k Keeper) v1RecheckCloseOrigin(ctx context.Context, taskKey types.TaskKey, audit bool, count types.RecheckCountReasonV1, reports v1RecheckReports,
	params types.TaskParamsV1, height uint64,
) error {
	trigger, err := k.V1RC.Trigger.Get(ctx, taskKey)
	if errIsNotFound(err) || (err == nil && trigger.OriginClosed) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := k.v1RecheckEndMustAudit(ctx, &trigger); err != nil {
		return err
	}
	trigger.OriginClosed, trigger.AuditOrders, trigger.CountReason = true, audit, count
	if !audit {
		if err := k.v1RecheckLeaveSelection(ctx, taskKey, &trigger, height); err != nil {
			return err
		}
	}
	if trigger.Status == rcHeld {
		if err := k.V1RC.CloseQueue.Set(ctx, types.NewDeadlineIndexKey(trigger.TriggerHeight, taskKey)); err != nil {
			return err
		}
	}
	if err := k.V1RC.Trigger.Set(ctx, taskKey, trigger); err != nil {
		return err
	}
	if count != rcCountNone {
		if err := k.v1CountMustAudit(ctx, trigger.Worker, taskKey, count, params, height); err != nil {
			return err
		}
	}
	return emitTypedEvent(ctx, &types.EventRecheckOriginClosed{
		TaskId: v1CloneBytes(taskKey), Worker: trigger.Worker, OrdersAudited: audit, CountReason: count,
		UnavailableReports: reports.seats, AllReports: reports.all,
	})
}

// v1RecheckCancel ends a recheck whose window was given back by a back-dated
// outage, or whose order was closed without a conclusion: nothing is audited and
// nothing counts.
func (k Keeper) v1RecheckCancel(ctx context.Context, taskKey types.TaskKey, height uint64) error {
	has, err := k.V1RC.Trigger.Has(ctx, taskKey)
	if err != nil || !has {
		return err
	}
	params, err := k.ParamsForTask(ctx, taskKey)
	if err != nil {
		return err
	}
	if err := k.v1RecheckCloseOrigin(ctx, taskKey, false, rcCountNone, v1RecheckReports{}, params, height); err != nil || !params.Verification.FreezeOn() {
		return err
	}
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	return k.settleMaterialCause(ctx, meta, false, height)
}

// ---- seed and selection --------------------------------------------------------------

// v1RecheckEndBlock runs after the conclusions of the block. Per block it visits
// at most rcTriggersPerBlock rechecks picking orders (rcVisitsPerBlock
// candidates), rcTriggersPerBlock closing ones (rcClosesPerBlock holds),
// rcOrderItemsPerBlock due orders, as many waiting for a place, and
// rcReleaseChecksPerStep batches with orders to release.
func (k Keeper) v1RecheckEndBlock(ctx context.Context, height uint64, params types.TaskParamsV1) {
	any := func(types.DeadlineIndexKey) bool { return true }
	k.v1Step(ctx, "recheck_select", func(c context.Context) error {
		budget := rcVisitsPerBlock
		return sweepDueRows(c, k, k.V1RC.SelectQueue, any, height, rcTriggersPerBlock, func(cc context.Context, key types.DeadlineIndexKey) error {
			return k.v1RecheckSelect(cc, key.K2(), height, &budget)
		}, nil)
	})
	k.v1Step(ctx, "recheck_close", func(c context.Context) error {
		budget := rcClosesPerBlock
		return sweepDueRows(c, k, k.V1RC.CloseQueue, any, height, rcTriggersPerBlock, func(cc context.Context, key types.DeadlineIndexKey) error {
			return k.v1RecheckCloseHolds(cc, key, height, &budget)
		}, nil)
	})
	k.v1Step(ctx, "recheck_due", func(c context.Context) error {
		return sweepDueRows(c, k, k.V1RC.OrderDue, dueBy(pairHeight[types.Hash32Key], height), height, rcOrderItemsPerBlock,
			func(cc context.Context, key types.DeadlineIndexKey) error { return k.v1RecheckOrderDue(cc, key) }, nil)
	})
	k.v1Step(ctx, "recheck_places", func(c context.Context) error {
		return sweepDueRows(c, k, k.V1RC.PlaceQueue, any, height, rcOrderItemsPerBlock, func(cc context.Context, key types.DeadlineIndexKey) error {
			free, err := k.v1RecheckPlaceFree(cc, params)
			if err != nil || !free {
				return err
			}
			return k.v1RecheckTakePlace(cc, key.K2(), height)
		}, nil)
	})
	k.v1Step(ctx, "recheck_releases", func(c context.Context) error {
		return sweepDueRows(c, k, k.V1RC.ReleaseCheck, func(collections.Pair[types.AddrKey, uint64]) bool { return true }, height, rcReleaseChecksPerStep,
			func(cc context.Context, key collections.Pair[types.AddrKey, uint64]) error {
				return k.v1RecheckReleaseWaiting(cc, key, height)
			}, nil)
	})
}

// v1RecheckSelect moves one recheck forward: it looks for its beacons and, once
// it has a seed, walks its candidates.
func (k Keeper) v1RecheckSelect(ctx context.Context, taskKey types.TaskKey, height uint64, budget *int) error {
	trigger, err := k.V1RC.Trigger.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	if trigger.Status == rcSeedWait {
		ready, err := k.v1RecheckSeed(ctx, taskKey, &trigger, height)
		if err != nil {
			return err
		}
		if !ready {
			return k.v1RecheckSeedMissing(ctx, taskKey, trigger, height)
		}
		trigger.Status = rcSelecting
	}
	params, err := k.ParamsForTask(ctx, taskKey)
	if err != nil {
		return err
	}
	worker, err := k.v1WorkerKey(trigger.Worker)
	if err != nil {
		return err
	}
	total := v1RecheckCandidates(trigger)
	want := params.Verification.RecheckUnpaidOrders
	order := newRecheckOrder(trigger.Seed, total)
	for visits := 0; visits < rcVisitsPerTrigger && *budget > 0 && trigger.Cursor < total && trigger.NewlyHeldOrders < want; visits++ {
		*budget--
		index := order.at(trigger.Cursor)
		trigger.Cursor++
		if err := k.v1RecheckVisit(ctx, taskKey, worker, &trigger, index); err != nil {
			return err
		}
	}
	if trigger.Cursor >= total || trigger.NewlyHeldOrders >= want {
		return k.v1RecheckSelected(ctx, taskKey, trigger, height)
	}
	return k.V1RC.Trigger.Set(ctx, taskKey, trigger)
}

// v1RecheckSeedMissing keeps a recheck waiting for its seed, for at most
// recheck_hold_max_blocks from its start. After that it picks nothing: the
// batches it kept out of payment go on as they were. Its origin counts as before.
func (k Keeper) v1RecheckSeedMissing(ctx context.Context, taskKey types.TaskKey, trigger types.RecheckTriggerState, height uint64) error {
	params, err := k.ParamsForTask(ctx, taskKey)
	if err != nil {
		return err
	}
	waited := height - min(height, trigger.TriggerHeight)
	givenUp := waited >= params.Verification.RecheckHoldMaxBlocks
	if givenUp || (waited != 0 && waited%rcSeedWaitAlertBlocks == 0) {
		if err := emitTypedEvent(ctx, &types.EventRecheckSeedWaiting{
			TaskId: v1CloneBytes(taskKey), Worker: trigger.Worker, TriggerHeight: trigger.TriggerHeight, GivenUp: givenUp,
		}); err != nil {
			return err
		}
	}
	if !givenUp {
		return k.V1RC.Trigger.Set(ctx, taskKey, trigger)
	}
	return k.v1RecheckSelected(ctx, taskKey, trigger, height)
}

// v1RecheckSelected ends the selection with the orders picked so far.
func (k Keeper) v1RecheckSelected(ctx context.Context, taskKey types.TaskKey, trigger types.RecheckTriggerState, height uint64) error {
	if err := k.v1RecheckLeaveSelection(ctx, taskKey, &trigger, height); err != nil {
		return err
	}
	if trigger.OriginClosed {
		if err := k.V1RC.CloseQueue.Set(ctx, types.NewDeadlineIndexKey(trigger.TriggerHeight, taskKey)); err != nil {
			return err
		}
	}
	return k.V1RC.Trigger.Set(ctx, taskKey, trigger)
}

// v1RecheckSeed offers the recheck the beacons it has not seen, from
// trigger_height + 2 on. The seed takes the first beacons of two different
// proposers; it never settles for one while more than one validator is bonded
// (v1RecheckSeedMissing ends the wait).
func (k Keeper) v1RecheckSeed(ctx context.Context, taskKey types.TaskKey, trigger *types.RecheckTriggerState, height uint64) (bool, error) {
	hub, ok := k.v1Hub()
	if !ok {
		return false, nil
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return false, err
	}
	distinct := k.v1EffectiveDistinctProposers(ctx, params)
	chainID := []byte(sdk.UnwrapSDKContext(ctx).ChainID())
	seed := func(h2 uint64, proposer2 string, rand2 []byte) {
		trigger.Seed = v1SeedHash(types.V1RecheckSeedDomain, chainID, taskKey, shared.Uint64BE(trigger.TriggerHeight),
			shared.Uint64BE(trigger.H1), []byte(trigger.Proposer1), trigger.Rand1, shared.Uint64BE(h2), []byte(proposer2), rand2)
	}
	for reads := 0; reads < rcBeaconsPerTrigger && trigger.SeedHeight < height; reads++ {
		at := trigger.SeedHeight + 1
		proposer, randomness, valid := k.v1VerifiedBeacon(ctx, hub, at)
		trigger.SeedHeight = at
		switch {
		case !valid:
		case trigger.H1 == 0:
			trigger.H1, trigger.Proposer1, trigger.Rand1 = at, proposer, v1CloneBytes(randomness)
			if distinct == 1 {
				// A single validator: its one beacon stands for both.
				seed(at, proposer, randomness)
				return true, nil
			}
		case proposer != trigger.Proposer1:
			seed(at, proposer, randomness)
			return true, nil
		}
	}
	return false, nil
}

// recheckOrder is the order the seed puts the candidates 0..n-1 in: a four-round
// Feistel permutation of the smallest even-width range that holds them, walked
// until it lands inside.
type recheckOrder struct {
	seed []byte
	n    uint64
	half uint
}

func newRecheckOrder(seed []byte, n uint64) recheckOrder {
	width := uint(bits.Len64(max(n, 2) - 1))
	return recheckOrder{seed: seed, n: n, half: (width + 1) / 2}
}

func (o recheckOrder) at(i uint64) uint64 {
	mask := uint64(1)<<o.half - 1
	for {
		left, right := i>>o.half, i&mask
		for round := byte(0); round < 4; round++ {
			var block [41]byte
			copy(block[:32], o.seed)
			block[32] = round
			binary.BigEndian.PutUint64(block[33:], right)
			sum := sha256.Sum256(block[:])
			left, right = right, (left^binary.BigEndian.Uint64(sum[:8]))&mask
		}
		if i = left<<o.half | right; i < o.n {
			return i
		}
	}
}

// v1RecheckVisit looks at one candidate and holds the order if it qualifies.
func (k Keeper) v1RecheckVisit(ctx context.Context, trigger types.TaskKey, worker types.AddrKey, state *types.RecheckTriggerState, index uint64) error {
	period := uint64(0)
	for _, row := range state.Periods {
		if index < row.Orders {
			period = row.Period
			break
		}
		index -= row.Orders
	}
	taskID, err := k.V1RC.OrderSeq.Get(ctx, collections.Join3(worker, period, index+1))
	if errIsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	taskKey := types.NewTaskKey(taskID)
	order, err := k.V1RC.Order.Get(ctx, taskKey)
	known := err == nil
	if err != nil && !errIsNotFound(err) {
		return err
	}
	if known && order.Status != rcOrderHeld {
		// It was audited by another recheck, or is.
		return nil
	}
	if ok, err := k.v1RecheckQualifies(ctx, taskKey, *state); err != nil || !ok {
		return err
	}
	if !known {
		held, amount, err := k.v1RecheckHoldEarnings(ctx, taskKey)
		if err != nil || !held {
			return err
		}
		order = types.RecheckOrderState{
			TaskId: v1CloneBytes(taskKey), Worker: state.Worker, Period: period, HeldAmount: shared.NewAmount(amount), Status: rcOrderHeld,
		}
		state.NewlyHeldOrders++
		if err := emitTypedEvent(ctx, &types.EventRecheckOrderHeld{
			TaskId: v1CloneBytes(taskKey), TriggerTaskId: v1CloneBytes(trigger), Worker: state.Worker, Amount: shared.NewAmount(amount),
		}); err != nil {
			return err
		}
	}
	order.Holds++
	state.HeldOrders++
	if err := k.V1RC.Order.Set(ctx, taskKey, order); err != nil {
		return err
	}
	return k.V1RC.Hold.Set(ctx, collections.Join(types.Hash32Key(trigger), state.HeldOrders), types.RecheckHoldState{
		TriggerTaskId: v1CloneBytes(trigger), Position: state.HeldOrders, TaskId: v1CloneBytes(taskKey),
	})
}

// v1RecheckQualifies reads the conditions on a candidate as of the trigger
// height: settled as not drawn by then, its receipt not younger than the draw of
// the order that started the recheck, and not older than the age limit.
func (k Keeper) v1RecheckQualifies(ctx context.Context, taskKey types.TaskKey, trigger types.RecheckTriggerState) (bool, error) {
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if errIsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if meta.Sampled || meta.ForceClosedHeight != 0 || meta.Conclusion != types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSELECTED_PASS ||
		meta.ConclusionHeight == 0 || meta.ConclusionHeight > trigger.TriggerHeight || meta.ReceiptHeight > trigger.ReceiptHeightMax {
		return false, nil
	}
	params, err := k.ParamsForTask(ctx, taskKey)
	if err != nil {
		return false, err
	}
	if params.Verification.FreezeOn() {
		// The orders of the Worker are being sorted: none is picked any more.
		worker, err := k.v1WorkerKey(trigger.Worker)
		if err != nil {
			return false, err
		}
		if freeze, frozen, err := k.workerFreeze(ctx, worker); err != nil || frozen && (freeze.Phase == freezeExpiring || freeze.CarriedCursor != nil) {
			return false, err
		}
	}
	return params.Verification.RecheckOn() &&
		trigger.TriggerHeight-min(trigger.TriggerHeight, meta.ReceiptHeight) <= params.Verification.RecheckMaxOrderAgeBlocks, nil
}

// v1RecheckPossible reports whether a recheck can still audit an order that is not
// sampled, or holds it already (query only): what tells the Worker to keep the
// material. It asks less than v1RecheckQualifies: an order is reported until its
// batch is over, whatever its age.
func (k Keeper) v1RecheckPossible(ctx context.Context, taskKey types.TaskKey, meta types.TaskAuditMetaState) (bool, error) {
	if meta.Sampled {
		return false, nil // it is audited now, or was
	}
	order, err := k.V1RC.Order.Get(ctx, taskKey)
	if err == nil {
		// Only an order of a paid batch waits to be released: nothing picks it again.
		return v1RecheckOrderOpen(order.Status) && order.Status != rcOrderReleaseWait, nil
	}
	if !errIsNotFound(err) {
		return false, err
	}
	params, err := k.ParamsForTask(ctx, taskKey)
	if err != nil || !params.Verification.RecheckOn() || meta.ForceClosedHeight != 0 {
		return false, err
	}
	switch meta.Conclusion {
	case types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSPECIFIED: // not drawn yet
		return true, nil
	case types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSELECTED_PASS:
		member, batch, _, found, err := k.workerBatchOfTask(ctx, taskKey)
		if err == nil && found && freezeRuleBatch(batch) {
			return !types.OrderPayFinal(orderPayStatus(member, batch)), nil
		}
		return err == nil && found && !workerBatchEnded(batch.Status), err
	default:
		return false, nil
	}
}

// ---- closing ------------------------------------------------------------------------

// v1RecheckCloseHolds settles the holds of a recheck whose origin has ended, in
// the order they were picked: the first recheck_unpaid_orders orders no other
// recheck audits are audited, the rest let go.
func (k Keeper) v1RecheckCloseHolds(ctx context.Context, due types.DeadlineIndexKey, height uint64, budget *int) error {
	taskKey := types.NewTaskKey(due.K2())
	trigger, err := k.V1RC.Trigger.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	params, err := k.ParamsForTask(ctx, taskKey)
	if err != nil {
		return err
	}
	freezes := params.Verification.FreezeOn()
	if freezes {
		return k.closeSharedHolds(ctx, due, trigger, params, height, budget)
	}
	for visits := 0; visits < rcClosesPerTrigger && *budget > 0; visits++ {
		hold, found, err := k.v1RecheckFirstHold(ctx, taskKey)
		if err != nil {
			return err
		}
		if !found {
			break
		}
		*budget--
		if err := k.v1RecheckCloseHold(ctx, taskKey, &trigger, hold, params.Verification.RecheckUnpaidOrders, height); err != nil {
			return err
		}
	}
	if _, found, err := k.v1RecheckFirstHold(ctx, taskKey); err != nil {
		return err
	} else if found {
		return k.V1RC.Trigger.Set(ctx, taskKey, trigger)
	}
	if err := k.V1RC.CloseQueue.Remove(ctx, due); err != nil {
		return err
	}
	trigger.Status = rcAuditing
	return k.v1RecheckSaveTrigger(ctx, taskKey, trigger, freezes)
}

// v1RecheckSaveTrigger stores a recheck, or removes one with nothing left to do.
func (k Keeper) v1RecheckSaveTrigger(ctx context.Context, taskKey types.TaskKey, trigger types.RecheckTriggerState, freezes bool) error {
	if trigger.Status != rcAuditing || trigger.OpenOrders != 0 {
		return k.V1RC.Trigger.Set(ctx, taskKey, trigger)
	}
	worker, err := k.v1WorkerKey(trigger.Worker)
	if err != nil {
		return err
	}
	if freezes {
		if _, waits, err := k.v1RecheckFirstHold(ctx, taskKey); err != nil {
			return err
		} else if waits {
			return k.V1RC.Trigger.Set(ctx, taskKey, trigger)
		}
		if err := k.recheckCleared(ctx, worker, trigger); err != nil {
			return err
		}
	}
	if err := k.V1RC.WorkerTrigger.Remove(ctx, collections.Join(worker, types.Hash32Key(taskKey))); err != nil {
		return err
	}
	return k.V1RC.Trigger.Remove(ctx, taskKey)
}

func (k Keeper) v1RecheckFirstHold(ctx context.Context, trigger types.TaskKey) (types.RecheckHoldState, bool, error) {
	iter, err := k.V1RC.Hold.Iterate(ctx, collections.NewPrefixedPairRange[types.Hash32Key, uint32](types.Hash32Key(trigger)))
	if err != nil {
		return types.RecheckHoldState{}, false, err
	}
	defer iter.Close()
	if !iter.Valid() {
		return types.RecheckHoldState{}, false, nil
	}
	hold, err := iter.Value()
	return hold, err == nil, err
}

func (k Keeper) v1RecheckCloseHold(ctx context.Context, taskKey types.TaskKey, trigger *types.RecheckTriggerState, hold types.RecheckHoldState, limit uint32, height uint64) error {
	if err := k.V1RC.Hold.Remove(ctx, collections.Join(types.Hash32Key(taskKey), hold.Position)); err != nil {
		return err
	}
	orderKey := types.NewTaskKey(hold.TaskId)
	order, err := k.V1RC.Order.Get(ctx, orderKey)
	if err != nil {
		return errorsmod.Wrap(types.ErrInvariantBroken, "held order has no recheck row")
	}
	if order.Holds > 0 {
		order.Holds--
	}
	if order.Status != rcOrderHeld {
		return k.V1RC.Order.Set(ctx, orderKey, order)
	}
	if trigger.AuditOrders && trigger.AuditedOrders < limit {
		live, err := k.v1RecheckHoldingLive(ctx, order)
		if err != nil {
			return err
		}
		if live {
			trigger.AuditedOrders++
			trigger.OpenOrders++
			order.TriggerTaskId = v1CloneBytes(taskKey)
			return k.v1RecheckStartAudit(ctx, orderKey, order, height)
		}
	}
	if order.Holds != 0 {
		return k.V1RC.Order.Set(ctx, orderKey, order)
	}
	return k.v1RecheckRelease(ctx, orderKey, order, height)
}
