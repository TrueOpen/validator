package keeper

import (
	"context"
	"fmt"

	"cosmossdk.io/collections"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// exportV1RecheckGenesis exports the recheck rows. The queues, the count of
// places and the order index are rebuilt at import.
func (k Keeper) exportV1RecheckGenesis(ctx context.Context, genesis *types.GenesisState) error {
	out := types.RecheckGenesisState{}
	if err := v1CollectMap(ctx, k.V1RC.Trigger, func(_ types.TaskKey, row types.RecheckTriggerState) error {
		out.Triggers = append(out.Triggers, row)
		return nil
	}); err != nil {
		return err
	}
	if err := v1CollectMap(ctx, k.V1RC.Hold, func(_ collections.Pair[types.Hash32Key, uint32], row types.RecheckHoldState) error {
		out.Holds = append(out.Holds, row)
		return nil
	}); err != nil {
		return err
	}
	if err := v1CollectMap(ctx, k.V1RC.Order, func(_ types.TaskKey, row types.RecheckOrderState) error {
		out.Orders = append(out.Orders, row)
		return nil
	}); err != nil {
		return err
	}
	if err := v1CollectMap(ctx, k.V1RC.MustAudit, func(_ types.AddrKey, row types.WorkerMustAuditState) error {
		out.MustAudits = append(out.MustAudits, row)
		return nil
	}); err != nil {
		return err
	}
	if len(out.Triggers)+len(out.Holds)+len(out.Orders)+len(out.MustAudits) != 0 {
		genesis.Recheck = &out
	}
	return nil
}

// v1RecheckBatchTotals is what the recheck rows say about one batch.
type v1RecheckBatchTotals struct {
	held      uint64
	orders    uint32
	selecting uint32
}

// initV1RecheckGenesis imports the recheck rows after the audit records, their
// material and the batches, and compares them.
func (k Keeper) initV1RecheckGenesis(ctx context.Context, genesis types.GenesisState) error {
	in := genesis.Recheck
	if in == nil {
		in = &types.RecheckGenesisState{}
	}
	if err := types.ValidateRecheckGenesis(*in); err != nil {
		return err
	}
	open := make(map[string]bool)
	for _, row := range in.Orders {
		open[string(row.TaskId)] = row.Status == rcOrderAuditing || row.Status == rcOrderQueued
	}
	for _, meta := range genesis.TaskAuditMetas {
		if meta.RecheckOpen != open[string(meta.TaskId)] {
			return fmt.Errorf("recheck_open of task %X disagrees with recheck.orders", meta.TaskId)
		}
		if meta.ForceClosedHeight != 0 || meta.Worker == "" {
			continue
		}
		taskKey := types.NewTaskKey(meta.TaskId)
		worker, err := k.v1WorkerKey(meta.Worker)
		if err != nil {
			return err
		}
		params, err := k.ParamsForTask(ctx, taskKey)
		if err != nil {
			return err
		}
		if err := k.v1NoteRecheckOrder(ctx, worker, meta.DispatchPeriod, meta.DispatchSeq, taskKey, params); err != nil {
			return err
		}
	}
	type batchKey struct {
		worker string
		period uint64
	}
	totals := make(map[batchKey]v1RecheckBatchTotals)
	audits := make(map[string]bool)
	for _, row := range in.Triggers {
		audits[string(row.TaskId)] = row.Status == rcAuditing
		if err := k.importRecheckTrigger(ctx, row); err != nil {
			return err
		}
		if row.Status == rcSeedWait || row.Status == rcSelecting {
			for _, period := range row.Periods {
				key := batchKey{row.Worker, period.Period}
				total := totals[key]
				total.selecting++
				totals[key] = total
			}
		}
	}
	for _, row := range in.Holds {
		if err := k.V1RC.Hold.Set(ctx, collections.Join(types.NewTaskKey(row.TriggerTaskId), row.Position), row); err != nil {
			return err
		}
		if audits[string(row.TriggerTaskId)] {
			if !open[string(row.TaskId)] {
				return fmt.Errorf("a recheck waits for the order %X, which is not audited", row.TaskId)
			}
			if err := k.Freeze.RecheckWaiting.Set(ctx, waitingHoldKey(row)); err != nil {
				return err
			}
		}
	}
	heldMembers := make(map[string]bool)
	for _, member := range genesis.WorkerBatchTasks {
		if member.PayStatus == payRecheckHeld {
			heldMembers[string(member.TaskId)] = true
		}
	}
	places := uint64(0)
	for _, row := range in.Orders {
		if err := k.importRecheckOrder(ctx, row); err != nil {
			return err
		}
		if row.HoldsPlace {
			places++
		}
		held := v1RecheckOrderOpen(row.Status)
		if genesis.Params.Verification.FreezeOn() {
			// An order can have lost its money while others of its batch still hold theirs.
			held = held && heldMembers[string(row.TaskId)]
		}
		if held {
			amount, err := shared.ParseAmount(row.HeldAmount)
			if err != nil {
				return err
			}
			key := batchKey{row.Worker, row.Period}
			total := totals[key]
			sum, overflow := checkedAddUint64(total.held, amount)
			if overflow {
				return fmt.Errorf("held earnings of the rechecked orders overflow")
			}
			total.held = sum
			total.orders++
			totals[key] = total
		}
	}
	if err := k.v1RecheckSetPlaces(ctx, places); err != nil {
		return err
	}
	for _, row := range in.MustAudits {
		key, err := k.v1WorkerKey(row.Worker)
		if err != nil {
			return err
		}
		if err := k.V1RC.MustAudit.Set(ctx, key, row); err != nil {
			return err
		}
	}
	for _, batch := range genesis.WorkerBatches {
		key := batchKey{batch.OperatorAddress, batch.Period}
		total := totals[key]
		delete(totals, key)
		held, err := v1OptionalAmount(batch.RecheckHeldAmount)
		if err != nil {
			return err
		}
		if _, err := v1OptionalAmount(batch.RecheckRefundedAmount); err != nil {
			return err
		}
		if batch.RecheckHeldCount == 0 {
			// Forfeited with the batch: its orders find nothing left.
			total.held, total.orders = 0, 0
		}
		if batch.RecheckHeldCount != total.orders || held != total.held || batch.RecheckSelectingCount != total.selecting {
			return fmt.Errorf("worker batch %s/%d disagrees with the recheck rows", batch.OperatorAddress, batch.Period)
		}
	}
	for key, total := range totals {
		if total.selecting != 0 {
			return fmt.Errorf("a recheck picks orders of the batch %s/%d, which is not imported", key.worker, key.period)
		}
	}
	return nil
}

func (k Keeper) importRecheckTrigger(ctx context.Context, row types.RecheckTriggerState) error {
	taskKey := types.NewTaskKey(row.TaskId)
	worker, err := k.v1WorkerKey(row.Worker)
	if err != nil {
		return err
	}
	if err := k.V1RC.Trigger.Set(ctx, taskKey, row); err != nil {
		return err
	}
	if err := k.V1RC.WorkerTrigger.Set(ctx, collections.Join(worker, taskKey)); err != nil {
		return err
	}
	due := types.NewDeadlineIndexKey(row.TriggerHeight, taskKey)
	switch {
	case row.Status == rcSeedWait || row.Status == rcSelecting:
		return k.V1RC.SelectQueue.Set(ctx, due)
	case row.Status == rcHeld && row.OriginClosed:
		return k.V1RC.CloseQueue.Set(ctx, due)
	default:
		return nil
	}
}

func (k Keeper) importRecheckOrder(ctx context.Context, row types.RecheckOrderState) error {
	taskKey := types.NewTaskKey(row.TaskId)
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil {
		return fmt.Errorf("rechecked order %X has no V1 audit record", row.TaskId)
	}
	if meta.Worker != row.Worker {
		return fmt.Errorf("rechecked order %X names another worker than its audit record", row.TaskId)
	}
	worker, err := k.v1WorkerKey(row.Worker)
	if err != nil {
		return err
	}
	if row.VerificationFeeRefundStatus == vfOwed {
		// The arrears are imported before.
		queued, err := k.V1.Arrears.Has(ctx, row.VerificationFeeArrearsSeq)
		if err != nil {
			return err
		}
		held, err := k.V1.ArrearsQuarantine.Has(ctx, row.VerificationFeeArrearsSeq)
		if err != nil {
			return err
		}
		if !queued && !held {
			return fmt.Errorf("the verification fee owed for order %X has no arrears row", row.TaskId)
		}
	}
	if err := k.V1RC.Order.Set(ctx, taskKey, row); err != nil {
		return err
	}
	if row.DueHeight != 0 {
		if err := k.V1RC.OrderDue.Set(ctx, types.NewDeadlineIndexKey(row.DueHeight, taskKey)); err != nil {
			return err
		}
	}
	switch row.Status {
	case rcOrderQueued:
		// Its life cap does not run while it waits for a place; the import of the
		// material rows started it.
		params, err := k.ParamsForTask(ctx, taskKey)
		if err != nil {
			return err
		}
		if end, overflow := checkedHeightAdd(meta.DrawHeight, params.Verification.MaxAuditLifecycleBlocks); !overflow {
			if err := k.V1C2.LifecycleCapDue.Remove(ctx, types.NewDeadlineIndexKey(end, taskKey)); err != nil {
				return err
			}
		}
		return k.V1RC.PlaceQueue.Set(ctx, types.NewDeadlineIndexKey(row.QueuedHeight, taskKey))
	case rcOrderReleaseWait:
		if err := k.V1RC.ReleaseWait.Set(ctx, collections.Join3(worker, row.Period, taskKey)); err != nil {
			return err
		}
		// Looked at once more after the import.
		return k.V1RC.ReleaseCheck.Set(ctx, collections.Join(worker, row.Period))
	default:
		return nil
	}
}
