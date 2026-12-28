package keeper

import (
	"context"
	"encoding/hex"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// EventTypeQuarantineRefundSettled announces the refund of a task that was
// closed in quarantine without one.
const EventTypeQuarantineRefundSettled = "task_quarantine_refund_settled"

// holdUnrefundedTask lists a task closed at closeHeight whose refund failed at
// height and counts that as its first attempt.
func (k Keeper) holdUnrefundedTask(ctx context.Context, taskKey types.TaskKey, closeHeight, height uint64, cause error) error {
	row := types.NewDeadlineIndexKey(closeHeight, taskKey)
	if err := k.Sweep.UnrefundedTasks.Set(ctx, row); err != nil {
		return err
	}
	ref, _, err := sweepRow(ctx, k, collections.Map[types.DeadlineIndexKey, collections.NoValue](k.Sweep.UnrefundedTasks), row, height)
	if err != nil {
		return err
	}
	return k.holdSweepRow(ctx, ref, height, cause)
}

// v1RetryRefunds settles the refunds that are due again. The user's money is
// not left behind a record that was unreadable once: the task is settled as
// v1CloseQuarantinedTask would have, with nothing for the Worker.
func (k Keeper) v1RetryRefunds(ctx context.Context, height uint64, limit uint32) error {
	return sweepDueRows(ctx, k, k.Sweep.UnrefundedTasks, dueBy(pairHeight[[]byte], height), height, int(limit),
		func(ctx context.Context, row types.DeadlineIndexKey) error { return k.v1RetryRefund(ctx, row, height) }, nil)
}

// v1RetryRefund settles one listed task. A task that is settled already, or that
// was listed only because its audit record could not be read and turns out not to
// be closed, is taken off the list.
func (k Keeper) v1RetryRefund(ctx context.Context, row types.DeadlineIndexKey, height uint64) error {
	taskKey := types.TaskKey(row.K2())
	meta, metaErr := k.V1.AuditMeta.Get(ctx, taskKey)
	if metaErr != nil && !errIsNotFound(metaErr) {
		return metaErr
	}
	waiting, err := k.v1RefundIsOpen(ctx, taskKey)
	if err != nil {
		return err
	}
	if waiting {
		if metaErr != nil {
			return metaErr
		}
		if meta.ForceClosedHeight != 0 {
			if err := k.v1SettleTask(ctx, taskKey, &meta, false, 0, height); err != nil {
				return err
			}
			sdk.UnwrapSDKContext(ctx).EventManager().EmitEvent(sdk.NewEvent(EventTypeQuarantineRefundSettled,
				sdk.NewAttribute("task_id", hex.EncodeToString(taskKey)),
			))
		}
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
//
// A task whose records cannot be read is listed as well, as a refund that failed
// once: v1RetryRefund decides about it when they can be read.
func (k Keeper) QueueUnrefundedTasks(ctx context.Context) error {
	height := uint64(sdk.UnwrapSDKContext(ctx).BlockHeight())
	type unrefundedTask struct {
		taskKey     types.TaskKey
		closeHeight uint64
		cause       error
	}
	var tasks []unrefundedTask
	records, err := k.V1.AuditMeta.Iterate(ctx, nil)
	if err != nil {
		return err
	}
	defer records.Close()
	for ; records.Valid(); records.Next() {
		taskKey, err := records.Key()
		if err != nil {
			return err
		}
		meta, err := records.Value()
		if err != nil {
			tasks = append(tasks, unrefundedTask{taskKey, height, err})
			continue
		}
		if meta.ForceClosedHeight == 0 {
			continue
		}
		if open, err := k.v1RefundIsOpen(ctx, taskKey); open || err != nil {
			tasks = append(tasks, unrefundedTask{taskKey, meta.ForceClosedHeight, err})
		}
	}
	for _, task := range tasks {
		if task.cause == nil {
			err = k.Sweep.UnrefundedTasks.Set(ctx, types.NewDeadlineIndexKey(task.closeHeight, task.taskKey))
		} else {
			err = k.holdUnrefundedTask(ctx, task.taskKey, task.closeHeight, height, task.cause)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
