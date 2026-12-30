package keeper

import (
	"context"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// Switching a running chain to freeze_rule 1. Only a software upgrade does it; nothing
// goes back. The rule then holds for everything that is not at its end, also for orders
// and sessions whose parameters are older (underFreezeRule):
//
//   - every batch and order gets the state it would have under the rule. What is paid,
//     refunded or forfeited stays so; an order that ends in a batch forfeited before is
//     forfeited as well;
//   - a pending penalty, an open escalation and a recheck whose order is not concluded
//     freeze the pay of their Worker from the upgrade on. A recheck past that point only
//     finishes: it holds the orders it audits, and one that fails brings its own cause;
//   - released orders of a paid batch that waited for a penalty wait in the payment
//     queue of the Worker instead.

// EnableFreezeRule puts params, which switch to freeze_rule 1, in force and converts the
// state. It does nothing on a chain that has the rule.
func (k Keeper) EnableFreezeRule(ctx context.Context, params types.TaskParamsV1) error {
	current, err := k.Params.Get(ctx)
	if err != nil || current.Verification.FreezeOn() {
		return err
	}
	if !params.Verification.FreezeOn() {
		return errorsmod.Wrap(types.ErrInvariantBroken, "the parameters of the upgrade leave freeze_rule at 0")
	}
	if !current.Verification.V1ProtocolEnabled {
		return errorsmod.Wrap(types.ErrInvariantBroken, "freeze_rule 1 needs a chain that runs the V1 protocol already")
	}
	if err := params.Validate(); err != nil {
		return err
	}
	meta, err := k.GetTaskParamsMeta(ctx)
	if err != nil {
		return err
	}
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return err
	}
	if err := k.v1OnParamsUpdate(ctx, current, params, height); err != nil {
		return err
	}
	if err := k.writeParamsVersion(ctx, meta, current, params); err != nil {
		return err
	}
	if err := k.Freeze.NextID.Set(ctx, 1); err != nil {
		return err
	}
	if err := k.Freeze.NextPay.Set(ctx, 1); err != nil {
		return err
	}
	for _, step := range []func(context.Context, types.TaskParamsV1, uint64) error{
		k.convertBatches, k.convertEscalations, k.convertHits, k.convertPenalties, k.convertRechecks, k.convertWaitingReleases,
	} {
		if err := step(ctx, params, height); err != nil {
			return err
		}
	}
	return nil
}

// underFreezeRule gives the parameters of an older task or session the fields of
// freeze_rule 1 once the chain has it. The number of the next freeze is there from the
// first block under the rule; reading it is free, so that nothing changes under the
// other one.
func (k Keeper) underFreezeRule(ctx context.Context, params types.TaskParamsV1) (types.TaskParamsV1, error) {
	if params.Verification.FreezeOn() {
		return params, nil
	}
	free := withoutGas(ctx)
	if on, err := k.Freeze.NextID.Has(free); err != nil || !on {
		return params, err
	}
	current, err := k.Params.Get(free)
	if err != nil {
		return params, err
	}
	params.Verification = params.Verification.WithFreezeOf(current.Verification)
	return params, nil
}

// convertBatches brings the batches and their orders under the rule. The clock stands at
// zero, so every batch counts as created now.
func (k Keeper) convertBatches(ctx context.Context, params types.TaskParamsV1, height uint64) error {
	members, err := collectMapValues(ctx, k.WorkerBatchTask)
	if err != nil {
		return err
	}
	for _, member := range members {
		_, batch, _, found, err := k.workerBatchOfTask(ctx, types.NewTaskKey(member.TaskId))
		if err != nil {
			return err
		}
		if member.PayStatus, err = k.convertedPayStatus(ctx, member, batch, found); err != nil {
			return err
		}
		if err := k.WorkerBatchTask.Set(ctx, types.NewTaskKey(member.TaskId), member); err != nil {
			return err
		}
		if err := k.indexDetached(ctx, member); err != nil {
			return err
		}
	}
	batches, err := collectMapValues(ctx, k.WorkerBatch)
	if err != nil {
		return err
	}
	for _, batch := range batches {
		worker, err := k.v1WorkerKey(batch.OperatorAddress)
		if err != nil {
			return err
		}
		key := collections.Join(worker, batch.Period)
		if err := k.unscheduleWorkerBatch(ctx, key, batch); err != nil {
			return err
		}
		batch.Created, batch.PublicationWindowBlocks = &types.FreezeClockReadingV1{}, params.Verification.BatchPublicationWindowBlocks
		batch.PendingCheatHoldCount = 0
		if !workerBatchForfeited(batch.Status) {
			batch.ForfeitingTaskId = nil
		}
		total := uint64(0)
		for _, amount := range []*shared.Amount{&batch.WorkerDue, batch.RecheckHeldAmount, batch.RecheckRefundedAmount, &batch.ForfeitedAmount} {
			value, err := v1OptionalAmount(amount)
			if err != nil {
				return err
			}
			var overflow bool
			if total, overflow = checkedAddUint64(total, value); overflow {
				return errorsmod.Wrap(types.ErrInvariantBroken, "worker batch amount overflows")
			}
		}
		batch.MemberNetTotal = v1AmountPointer(total)
		// What only the penalty of this batch held is ready now; the penalty holds the
		// Worker instead.
		if err := k.v1QueueBatchIfPayable(ctx, key, &batch, height); err != nil {
			return err
		}
		if err := k.writePayableBatch(ctx, key, batch); err != nil {
			return err
		}
	}
	return nil
}

func (k Keeper) convertedPayStatus(ctx context.Context, member types.WorkerBatchTaskState, batch types.WorkerBatchState, found bool) (types.OrderPayStatusV1, error) {
	if !member.Final {
		return payOpen, nil
	}
	taskKey := types.NewTaskKey(member.TaskId)
	net, err := shared.ParseAmount(member.WorkerNet)
	if err != nil {
		return payUnset, err
	}
	if net == 0 {
		// Final and not settled: its receipt waits outside the batch. One that the
		// quarantine closed is refunded, whatever its receipt waited for.
		meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
		if err != nil && !errIsNotFound(err) {
			return payUnset, err
		}
		if err != nil || meta.ForceClosedHeight != 0 {
			return payRefunded, nil
		}
		if meta.ReceiptConfirmation == receiptPending {
			return payOpen, nil
		}
		if meta.ReceiptConfirmation == receiptConfirmed {
			// It joins the batch again when it is settled.
			if settled, err := k.TaskSettlement.Has(ctx, taskKey); err != nil || !settled {
				return payOpen, err
			}
		}
		return payRefunded, nil
	}
	order, err := k.V1RC.Order.Get(ctx, taskKey)
	if err != nil && !errIsNotFound(err) {
		return payUnset, err
	}
	if err == nil {
		switch {
		case order.Status == rcOrderRefunded:
			return payRefunded, nil
		case order.Status == rcOrderForfeited:
			return payForfeited, nil
		case !v1RecheckOrderOpen(order.Status):
		case found && batch.RecheckHeldCount != 0:
			return payRecheckHeld, nil
		default:
			// Taken with the batch; the recheck has not noticed yet.
			return payForfeited, nil
		}
	}
	if found && workerBatchForfeited(batch.Status) {
		return payForfeited, nil
	}
	return payBatchDue, nil
}

func (k Keeper) convertEscalations(ctx context.Context, params types.TaskParamsV1, height uint64) error {
	escalations, err := collectMapValues(ctx, k.V1C2.Escalation)
	if err != nil {
		return err
	}
	for _, escalation := range escalations {
		if !escalation.Active {
			continue
		}
		worker, err := k.v1WorkerKey(escalation.Worker)
		if err != nil {
			return err
		}
		if err := k.V1C2.Escalation.Set(ctx, worker, withFreezeTerms(escalation, params.Verification)); err != nil {
			return err
		}
		if err := k.addFreezeCause(ctx, escalation.Worker, types.FreezeCauseV1{
			Kind: freezeHardReject, TaskId: v1CloneBytes(escalation.OriginTaskId), EscalationId: escalation.EscalationId,
		}, height); err != nil {
			return err
		}
	}
	return nil
}

// convertPenalties also has a penalty that waits do so anew: the rule knows other limits,
// and tries one that failed again itself.
func (k Keeper) convertPenalties(ctx context.Context, params types.TaskParamsV1, height uint64) error {
	if err := k.Penalty.WaitDue.Clear(ctx, nil); err != nil {
		return err
	}
	effects, err := collectMapValues(ctx, k.V1C2.PendingEffect)
	if err != nil {
		return err
	}
	for _, effect := range effects {
		effect.BatchHoldApplied, effect.ExecutionFailed = false, false
		effect.FixedAmount, effect.LockReduced, effect.LockReleased = nil, false, false
		if effect.WaitingSinceHeight != 0 {
			effect.WaitingSinceHeight = height
		}
		if end := v1WaitEnd(effect, params.Verification); end != 0 {
			if err := k.Penalty.WaitDue.Set(ctx, collections.Join(end, effect.EffectId)); err != nil {
				return err
			}
		}
		if err := k.V1C2.PendingEffectDue.Set(ctx, collections.Join(penaltyDueAt(effect), effect.EffectId)); err != nil {
			return err
		}
		if err := k.V1C2.PendingEffect.Set(ctx, effect.EffectId, effect); err != nil {
			return err
		}
		if err := k.addFreezeCause(ctx, effect.Worker, types.FreezeCauseV1{Kind: freezePenalty, EffectId: effect.EffectId}, height); err != nil {
			return err
		}
		worker, err := k.v1WorkerKey(effect.Worker)
		if err != nil {
			return err
		}
		if err := k.suspendEscalation(ctx, worker, height); err != nil {
			return err
		}
	}
	return nil
}

// convertHits marks the hits that came of a hard reject.
func (k Keeper) convertHits(ctx context.Context, _ types.TaskParamsV1, _ uint64) error {
	states, err := collectMapValues(ctx, k.V1C2.SporadicHits)
	if err != nil {
		return err
	}
	for _, state := range states {
		worker, err := k.v1WorkerKey(state.Worker)
		if err != nil {
			return err
		}
		for i := range state.Hits {
			// Only an escalation, which begins with a hard reject, names its order.
			state.Hits[i].HardEvidence = len(state.Hits[i].OriginTaskId) != 0
		}
		if err := k.V1C2.SporadicHits.Set(ctx, worker, state); err != nil {
			return err
		}
	}
	return nil
}

func (k Keeper) convertRechecks(ctx context.Context, _ types.TaskParamsV1, height uint64) error {
	triggers, err := collectMapValues(ctx, k.V1RC.Trigger)
	if err != nil {
		return err
	}
	for _, trigger := range triggers {
		if trigger.OriginClosed {
			continue
		}
		if err := k.addFreezeCause(ctx, trigger.Worker, types.FreezeCauseV1{Kind: freezeMaterial, TaskId: v1CloneBytes(trigger.TaskId)}, height); err != nil {
			return err
		}
	}
	return nil
}

// convertWaitingReleases ends the wait of released orders for the penalty of their paid
// batch.
func (k Keeper) convertWaitingReleases(ctx context.Context, _ types.TaskParamsV1, _ uint64) error {
	orders, err := collectMapValues(ctx, k.V1RC.Order)
	if err != nil {
		return err
	}
	for _, order := range orders {
		if order.Status != rcOrderReleaseWait {
			continue
		}
		worker, err := k.v1WorkerKey(order.Worker)
		if err != nil {
			return err
		}
		taskKey := types.NewTaskKey(order.TaskId)
		if err := k.V1RC.ReleaseWait.Remove(ctx, collections.Join3(worker, order.Period, types.Hash32Key(taskKey))); err != nil {
			return err
		}
		if err := k.V1RC.ReleaseCheck.Remove(ctx, collections.Join(worker, order.Period)); err != nil {
			return err
		}
		if err := k.v1RecheckRelease(ctx, taskKey, order, uint64(sdk.UnwrapSDKContext(ctx).BlockHeight())); err != nil {
			return err
		}
	}
	return nil
}
