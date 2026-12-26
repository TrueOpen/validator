package keeper

import (
	"context"
	"encoding/hex"

	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/internal/blockstep"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// EventTypeQuarantineRefundSettled announces the refund of a task that was
// closed in quarantine without one.
const EventTypeQuarantineRefundSettled = "task_quarantine_refund_settled"

// holdUnrefundedTask lists a closed task whose refund failed and counts that as
// its first attempt.
func (k Keeper) holdUnrefundedTask(ctx context.Context, taskKey types.TaskKey, height uint64, cause error) error {
	row := types.NewDeadlineIndexKey(height, taskKey)
	if err := k.Sweep.UnrefundedTasks.Set(ctx, row); err != nil {
		return err
	}
	ref, _, err := sweepRow(ctx, k, k.Sweep.UnrefundedTasks, row, height)
	if err != nil {
		return err
	}
	return k.holdSweepRow(ctx, ref, height, cause)
}

// v1RetryRefunds settles the refunds that are due again. The user's money is
// not left behind a record that was unreadable once: the task is settled as
// v1CloseQuarantinedTask would have, with nothing for the Worker.
func (k Keeper) v1RetryRefunds(ctx context.Context, height uint64, limit uint32) error {
	var last *types.DeadlineIndexKey
	for range limit {
		row, ref, found, err := nextSweepRow(ctx, k, k.Sweep.UnrefundedTasks, last, pairHeight[[]byte], height)
		if err != nil || !found {
			return err
		}
		last = &row
		if err := blockstep.Run(ctx, func(c context.Context) error { return k.v1RetryRefund(c, row, ref, height) }); err != nil {
			if err := k.holdSweepRow(ctx, ref, height, err); err != nil {
				return err
			}
		}
	}
	return nil
}

func (k Keeper) v1RetryRefund(ctx context.Context, row types.DeadlineIndexKey, ref sweepRowRef, height uint64) error {
	taskKey := types.TaskKey(row.K2())
	waiting, err := k.v1RefundIsOpen(ctx, taskKey)
	if err != nil {
		return err
	}
	if waiting {
		meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
		if err != nil {
			return err
		}
		if err := k.v1SettleTask(ctx, taskKey, &meta, false, 0, nil, height); err != nil {
			return err
		}
		sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(EventTypeQuarantineRefundSettled,
			sdk.NewAttribute("task_id", hex.EncodeToString(taskKey)),
		))
	}
	if err := k.Sweep.RowHolds.Remove(ctx, ref.holdKey()); err != nil {
		return err
	}
	return k.Sweep.UnrefundedTasks.Remove(ctx, row)
}

// v1RefundIsOpen tells whether the task was not settled yet.
func (k Keeper) v1RefundIsOpen(ctx context.Context, taskKey types.TaskKey) (bool, error) {
	core, err := k.TaskCore.Get(ctx, taskKey)
	if errIsNotFound(err) {
		return false, nil
	}
	return err == nil && core.FinalityStatus != shared.TaskFinalityStatusV1_TASK_FINALITY_STATUS_V1_FINAL, err
}

// QueueUnrefundedTasks lists every task that was closed in quarantine and is not
// settled. A genesis import calls it, and so must the upgrade that brings the
// list to a running chain.
func (k Keeper) QueueUnrefundedTasks(ctx context.Context) error {
	var rows []types.DeadlineIndexKey
	if err := k.V1.AuditMeta.Walk(ctx, nil, func(taskKey types.TaskKey, meta types.TaskAuditMetaState) (bool, error) {
		if meta.ForceClosedHeight == 0 {
			return false, nil
		}
		open, err := k.v1RefundIsOpen(ctx, taskKey)
		if open {
			rows = append(rows, types.NewDeadlineIndexKey(meta.ForceClosedHeight, taskKey))
		}
		return false, err
	}); err != nil {
		return err
	}
	for _, row := range rows {
		if err := k.Sweep.UnrefundedTasks.Set(ctx, row); err != nil {
			return err
		}
	}
	return nil
}
