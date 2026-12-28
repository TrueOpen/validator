package keeper

import (
	"bytes"
	"context"
	"encoding/hex"
	"slices"
	"strconv"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

const (
	// unreportedPerBlock bounds the orders one EndBlock reports again.
	unreportedPerBlock = 16
	// unreportedRetryBlocks is how long an order waits between two attempts.
	unreportedRetryBlocks = uint64(600)
	// unreportedKeepSeconds ends the attempts, so that a fault nobody repairs does not
	// keep the rows of a task for ever: 28 days after the first one.
	unreportedKeepSeconds = uint64(28 * 24 * 60 * 60)
)

// queueUnreported keeps an order that could not be written to the day ledger, so that
// EndBlock can do it later. The payment is done and stays as it is.
func (k Keeper) queueUnreported(ctx context.Context, taskID []byte, units, compute uint64, fees []V1VerifierFee) {
	_ = k.runEconHook(ctx, "queue_unreported_order", taskID, func(ctx context.Context) error {
		height, err := currentBlockHeight(ctx)
		if err != nil {
			return err
		}
		row := types.UnreportedOrderState{
			TaskId: bytes.Clone(taskID), ComputeAmount: shared.NewAmount(compute), OutputTokens: units,
			NextAttemptHeight: height + unreportedRetryBlocks, FailedAttempts: 1, FirstFailedTime: blockSeconds(ctx),
		}
		for _, fee := range fees {
			if fee.Gross != 0 {
				row.CheckerFees = append(row.CheckerFees, types.UnreportedCheckerFeeV1{CheckerAddress: fee.Verifier, Amount: shared.NewAmount(fee.Gross)})
			}
		}
		return k.setUnreported(ctx, row)
	})
}

func (k Keeper) setUnreported(ctx context.Context, row types.UnreportedOrderState) error {
	key := types.NewTaskKey(row.TaskId)
	if err := k.Econ.UnreportedOrders.Set(ctx, key, row); err != nil {
		return err
	}
	return k.Econ.UnreportedDue.Set(ctx, collections.Join(row.NextAttemptHeight, key))
}

func (k Keeper) removeUnreported(ctx context.Context, row types.UnreportedOrderState) error {
	key := types.NewTaskKey(row.TaskId)
	if err := k.Econ.UnreportedOrders.Remove(ctx, key); err != nil {
		return err
	}
	return k.Econ.UnreportedDue.Remove(ctx, collections.Join(row.NextAttemptHeight, key))
}

// hasUnreported reports whether the order of the task still waits for the day ledger. It
// needs the rows of the task.
func (k Keeper) hasUnreported(ctx context.Context, task types.TaskKey) (bool, error) {
	return k.Econ.UnreportedOrders.Has(ctx, task)
}

// processUnreported is the EndBlock step that writes waiting orders to the day ledger.
// One that fails again waits again.
func (k Keeper) processUnreported(ctx context.Context, height uint64) error {
	iter, err := k.Econ.UnreportedDue.Iterate(ctx, collections.NewPrefixUntilPairRange[uint64, types.TaskKey](height))
	if err != nil {
		return err
	}
	due := make([]types.TaskKey, 0, unreportedPerBlock)
	for ; iter.Valid() && len(due) < unreportedPerBlock; iter.Next() {
		entry, err := iter.Key()
		if err != nil {
			_ = iter.Close()
			return err
		}
		due = append(due, types.TaskKey(bytes.Clone(entry.K2())))
	}
	if err := iter.Close(); err != nil {
		return err
	}
	for _, key := range due {
		row, err := k.Econ.UnreportedOrders.Get(ctx, key)
		if err != nil {
			return err
		}
		if err := k.removeUnreported(ctx, row); err != nil {
			return err
		}
		if k.runEconHook(ctx, "late_order_final", row.TaskId, func(ctx context.Context) error { return k.reportLate(ctx, row) }) == nil {
			continue
		}
		row.FailedAttempts++
		if blockSeconds(ctx) >= row.FirstFailedTime+unreportedKeepSeconds {
			sdkContextFrom(ctx).Logger().Error("an order was never written to the day ledger", "task_id", hex.EncodeToString(row.TaskId))
			sdkContextFrom(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeOrderReportGivenUp,
				sdk.NewAttribute(types.AttributeKeyEconHookTask, hex.EncodeToString(row.TaskId))))
			continue
		}
		row.NextAttemptHeight = height + unreportedRetryBlocks
		if err := k.setUnreported(ctx, row); err != nil {
			return err
		}
	}
	return nil
}

// reportLate reports a waiting order as one of today and writes the result into its
// settlement. The rules apply as they are now: an order whose dispatch was overturned
// meanwhile earns nothing.
func (k Keeper) reportLate(ctx context.Context, row types.UnreportedOrderState) error {
	key := types.NewTaskKey(row.TaskId)
	core, err := k.TaskCore.Get(ctx, key)
	if err != nil {
		return err
	}
	budget, err := k.TaskBudget.Get(ctx, key)
	if err != nil {
		return err
	}
	assignment, err := k.ReadTaskAssignment(ctx, key)
	if err != nil {
		return err
	}
	compute, err := shared.ParseAmount(row.ComputeAmount)
	if err != nil {
		return err
	}
	fees := make([]V1VerifierFee, len(row.CheckerFees))
	for i, fee := range row.CheckerFees {
		if fees[i].Gross, err = shared.ParseAmount(fee.Amount); err != nil {
			return err
		}
		fees[i].Verifier = fee.CheckerAddress
	}
	settlement, err := k.ReadTaskSettlement(ctx, key)
	if err != nil {
		return err
	}
	counted, reason, day, err := k.writeFlow(ctx, core, budget, assignment.WinnerWorker, row.OutputTokens, compute, fees, settlement.GatewayFeeToSecurityFund)
	if err != nil {
		return err
	}
	settlement.EmissionAmount, settlement.EmissionExclusionReason, settlement.EmissionDay = shared.NewAmount(counted), reason, day
	if err := k.WriteTaskSettlement(ctx, key, settlement); err != nil {
		return err
	}
	sdkContextFrom(ctx).EventManager().EmitEvent(sdk.NewEvent(types.EventTypeOrderReportedLate,
		sdk.NewAttribute(types.AttributeKeyEconHookTask, hex.EncodeToString(row.TaskId)),
		sdk.NewAttribute(types.AttributeKeyRevokedDay, strconv.FormatUint(day, 10)),
		sdk.NewAttribute(types.AttributeKeyRevokedAmount, strconv.FormatUint(counted, 10))))
	return nil
}

// forfeitUnreported takes what a cheating operator would still get for a task out of the
// waiting row: the order for its Worker, its own fee for a Checker. It reports whether
// there was a row.
func (k Keeper) forfeitUnreported(ctx context.Context, task types.TaskKey, operator string, checker bool) (bool, error) {
	row, err := k.Econ.UnreportedOrders.Get(ctx, task)
	if errIsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if checker {
		row.CheckerFees = slices.DeleteFunc(row.CheckerFees, func(fee types.UnreportedCheckerFeeV1) bool { return fee.CheckerAddress == operator })
	} else {
		row.ComputeAmount = shared.NewAmount(0)
	}
	return true, k.setUnreported(ctx, row)
}

// importUnreported stores the rows of a genesis file. No row waits longer than the first
// attempt of a new one: the heights of the old chain mean nothing here.
func (k Keeper) importUnreported(ctx context.Context, rows []types.UnreportedOrderState) error {
	height := uint64(max(sdkContextFrom(ctx).BlockHeight(), 0))
	for _, row := range rows {
		row.NextAttemptHeight = min(row.NextAttemptHeight, height+unreportedRetryBlocks)
		if err := k.setUnreported(ctx, row); err != nil {
			return err
		}
	}
	return nil
}
