package keeper

import (
	"bytes"
	"context"

	"cosmossdk.io/collections"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// The stop of a Worker after audit material that came late or not at all, under
// timeout_fault_rule 1. It takes no money and leaves nothing behind but the row, which
// goes with its window.

// noteLateMaterial stops new orders for the Worker of a task. What falls due while it is
// stopped belongs to the same trouble and changes nothing. An outage needs no check
// here: it has moved the deadline already. The check of a registration has its own
// outcome and stops nothing.
func (k Keeper) noteLateMaterial(ctx context.Context, params types.TaskParamsV1, meta types.TaskAuditMetaState, undelivered bool, height uint64) error {
	v := params.Verification
	if !v.TimeoutFaultsRecordedOnly() || v.MaterialPauseBlocks == 0 {
		return nil
	}
	if check, err := k.isAdmissionCheckTask(ctx, meta.TaskId); err != nil || check {
		return err
	}
	worker, err := k.v1WorkerKey(meta.Worker)
	if err != nil {
		return err
	}
	last, err := k.Penalty.MaterialPauses.Get(ctx, worker)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	if last.PausedUntilHeight > height {
		return nil
	}
	blocks := v.MaterialPauseBlocks
	if last.RepeatUntilHeight >= height {
		blocks = min(max(blocks, 2*last.LastPauseBlocks), v.MaterialPauseMaxBlocks)
	}
	until, overflow := shared.CheckedHeightAddV1(height, blocks)
	if overflow {
		return nil
	}
	repeat, overflow := shared.CheckedHeightAddV1(until, v.MaterialPauseWindowBlocks)
	if overflow {
		return nil
	}
	if due := materialPauseDue(last); due != 0 {
		if err := k.Penalty.MaterialPauseDue.Remove(ctx, collections.Join(due, worker)); err != nil {
			return err
		}
	}
	next := types.MaterialPauseState{WorkerAddress: meta.Worker, PausedUntilHeight: until, LastPauseBlocks: blocks, RepeatUntilHeight: repeat}
	if v.FreezeOn() || len(v.FaultPauseRules) != 0 {
		next.TaskId, next.PausedHeight = v1CloneBytes(meta.TaskId), height
		next.PreviousPauseBlocks, next.PreviousRepeatUntilHeight = last.LastPauseBlocks, last.RepeatUntilHeight
	}
	if err := k.setMaterialPause(ctx, worker, next); err != nil {
		return err
	}
	if err := k.refreshTimeoutPause(ctx, meta.Worker, worker, height); err != nil {
		return err
	}
	return emitTypedEvent(ctx, &types.EventMaterialPaused{
		WorkerAddress: meta.Worker, TaskId: append([]byte(nil), meta.TaskId...), Height: height, PausedUntilHeight: until, Undelivered: undelivered,
	})
}

// undoMaterialPause takes the last stop back when it came from taskKey. The next one is
// as long as if it had never been.
func (k Keeper) undoMaterialPause(ctx context.Context, worker types.AddrKey, taskKey types.TaskKey, end types.FaultPauseEndV1, height uint64) error {
	row, err := k.Penalty.MaterialPauses.Get(ctx, worker)
	if errIsNotFound(err) || (err == nil && !bytes.Equal(row.TaskId, taskKey)) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := k.Penalty.MaterialPauseDue.Remove(ctx, collections.Join(materialPauseDue(row), worker)); err != nil {
		return err
	}
	before := types.MaterialPauseState{
		WorkerAddress: row.WorkerAddress, LastPauseBlocks: row.PreviousPauseBlocks, RepeatUntilHeight: row.PreviousRepeatUntilHeight,
	}
	if before.RepeatUntilHeight < height {
		err = k.Penalty.MaterialPauses.Remove(ctx, worker)
	} else {
		err = k.setMaterialPause(ctx, worker, before)
	}
	if err != nil {
		return err
	}
	if err := k.refreshTimeoutPause(ctx, row.WorkerAddress, worker, height); err != nil || row.PausedUntilHeight == 0 {
		return err
	}
	// The kinds of field 252 do not name this pause.
	return emitTypedEvent(ctx, &types.EventFaultPauseEnded{OperatorAddress: row.WorkerAddress, Height: height, End: end})
}

// excuseLateMaterial undoes the last stop if it came from an order whose window ran out in
// an outage that is only declared now.
func (k Keeper) excuseLateMaterial(ctx context.Context, taskKey types.TaskKey, height uint64) error {
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if errIsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	worker, err := k.v1WorkerKey(meta.Worker)
	if err != nil {
		return err
	}
	return k.undoMaterialPause(ctx, worker, taskKey, types.FaultPauseEndV1_FAULT_PAUSE_END_V1_OUTAGE, height)
}

// excuseFreezeOfLateMaterial ends, under freeze_rule 1, the recheck and the freeze that such
// an order brought, when its material has come since. One that is still missing keeps them
// until its window is given back, and reports that it cannot be had stand for themselves.
func (k Keeper) excuseFreezeOfLateMaterial(ctx context.Context, taskKey types.TaskKey, height uint64) error {
	params, err := k.ParamsForTask(ctx, taskKey)
	if err != nil || !params.Verification.FreezeOn() {
		return err
	}
	trigger, err := k.V1RC.Trigger.Get(ctx, taskKey)
	if errIsNotFound(err) || (err == nil && (trigger.OriginClosed || trigger.Reason != rcReasonNotRegistered)) {
		return nil
	}
	if err != nil {
		return err
	}
	return k.v1RecheckCancel(ctx, taskKey, height)
}

// materialPauseDue is the height the row is looked at next: the end of the stop, then
// the first height at which a further stop is a first one again.
func materialPauseDue(row types.MaterialPauseState) uint64 {
	if row.PausedUntilHeight != 0 {
		return row.PausedUntilHeight
	}
	if row.RepeatUntilHeight != 0 {
		return row.RepeatUntilHeight + 1
	}
	return 0
}

func (k Keeper) setMaterialPause(ctx context.Context, worker types.AddrKey, row types.MaterialPauseState) error {
	if err := k.Penalty.MaterialPauses.Set(ctx, worker, row); err != nil {
		return err
	}
	return k.Penalty.MaterialPauseDue.Set(ctx, collections.Join(materialPauseDue(row), worker))
}

// materialPaused reports a stop of noteLateMaterial that has not run out.
func (k Keeper) materialPaused(ctx context.Context, worker types.AddrKey, height uint64) (bool, error) {
	row, err := k.Penalty.MaterialPauses.Get(ctx, worker)
	if errIsNotFound(err) {
		return false, nil
	}
	return err == nil && row.PausedUntilHeight > height, err
}

// endMaterialPauses lifts the stops that ran out and drops the rows whose window did.
func (k Keeper) endMaterialPauses(ctx context.Context, height uint64, limit int) error {
	return sweepDueRows(ctx, k, k.Penalty.MaterialPauseDue, dueBy(pairHeight[types.AddrKey], height), height, limit, func(ctx context.Context, key collections.Pair[uint64, types.AddrKey]) error {
		if err := k.Penalty.MaterialPauseDue.Remove(ctx, key); err != nil {
			return err
		}
		row, err := k.Penalty.MaterialPauses.Get(ctx, key.K2())
		if errIsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if row.PausedUntilHeight == 0 {
			return k.Penalty.MaterialPauses.Remove(ctx, key.K2())
		}
		row.PausedUntilHeight = 0
		if err := k.setMaterialPause(ctx, key.K2(), row); err != nil {
			return err
		}
		return k.refreshTimeoutPause(ctx, row.WorkerAddress, key.K2(), height)
	}, nil)
}
