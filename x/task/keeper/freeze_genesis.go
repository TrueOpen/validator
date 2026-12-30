package keeper

import (
	"context"
	"fmt"
	"math"

	"cosmossdk.io/collections"
	sdkmath "cosmossdk.io/math"
	sdk "github.com/cosmos/cosmos-sdk/types"
	authtypes "github.com/cosmos/cosmos-sdk/x/auth/types"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

func (k Keeper) exportFreezeGenesis(ctx context.Context, genesis *types.GenesisState) error {
	if !genesis.Params.Verification.FreezeOn() {
		return nil
	}
	rows := types.FreezeGenesisState{NextFreezeId: 1, NextCaseId: 1, NextPaySequence: 1}
	var err error
	if rows.Clock, err = k.Freeze.Clock.Get(ctx); err != nil && !errIsNotFound(err) {
		return err
	}
	for _, number := range []struct {
		item collections.Item[uint64]
		out  *uint64
	}{{k.Freeze.NextID, &rows.NextFreezeId}, {k.Freeze.NextCase, &rows.NextCaseId}, {k.Freeze.NextPay, &rows.NextPaySequence}} {
		if next, err := number.item.Get(ctx); err == nil {
			*number.out = next
		} else if !errIsNotFound(err) {
			return err
		}
	}
	if rows.Freezes, err = collectMapValues(ctx, k.Freeze.Row); err != nil {
		return err
	}
	if err := k.exportUnsorted(ctx, genesis, rows.Freezes); err != nil {
		return err
	}
	if rows.Forfeits, err = collectMapValues(ctx, k.Freeze.Forfeit); err != nil {
		return err
	}
	for i := range rows.Forfeits {
		// As exportUnsorted: what is forfeited stays so.
		worker, err := k.v1WorkerKey(rows.Forfeits[i].Worker)
		if err != nil {
			return err
		}
		if failed, err := k.sortFailures(ctx, worker, forfeitSweep); err != nil {
			return err
		} else if failed {
			rows.Forfeits[i].Cursor = types.SettlementSweepCursorV1{Stage: sweepBatches}
		}
	}
	if rows.ForfeitedThrough, err = collectMapValues(ctx, k.Freeze.ForfeitedThrough); err != nil {
		return err
	}
	if rows.ReviewCases, err = collectMapValues(ctx, k.Freeze.Review); err != nil {
		return err
	}
	if rows.ReviewOrders, err = collectMapValues(ctx, k.Freeze.ReviewOrder); err != nil {
		return err
	}
	if last, err := k.Freeze.LastSwept.Get(ctx); err == nil {
		if rows.LastSweptWorker, err = k.v1Address(last); err != nil {
			return err
		}
	} else if !errIsNotFound(err) {
		return err
	}
	if rows.FreezeCarries, err = collectMapValues(ctx, k.Freeze.Carry); err != nil {
		return err
	}
	if rows.PayQueue, err = collectMapValues(ctx, k.Freeze.PayQueue); err != nil {
		return err
	}
	if rows.HeldOrderPays, err = collectMapValues(ctx, k.Freeze.HeldPay); err != nil {
		return err
	}
	if rows.RefundsOwed, err = collectMapValues(ctx, k.Freeze.RefundOwed); err != nil {
		return err
	}
	if rows.WatchedOrders, err = collectMapValues(ctx, k.Freeze.Watched); err != nil {
		return err
	}
	genesis.Freeze = &rows
	return nil
}

// exportUnsorted has the sweeps begin again that have orders to try again: which ones is
// not exported, and an order that is sorted stays as it is.
func (k Keeper) exportUnsorted(ctx context.Context, genesis *types.GenesisState, freezes []types.WorkerFreezeState) error {
	for i := range freezes {
		worker, err := k.v1WorkerKey(freezes[i].Worker)
		if err != nil {
			return err
		}
		for _, sweep := range []freezeSweep{mainSweep, carriedSweep} {
			cursor, _, runs := sweepOf(&freezes[i], sweep)
			if !runs {
				continue
			}
			if failed, err := k.sortFailures(ctx, worker, sweep); err != nil {
				return err
			} else if !failed {
				continue
			}
			*cursor = types.SettlementSweepCursorV1{Stage: sweepBatches}
			for j := range genesis.WorkerBatches {
				if batch := &genesis.WorkerBatches[j]; batch.OperatorAddress == freezes[i].Worker && batch.SortedFreezeId == freezes[i].FreezeId {
					batch.SortedFreezeId = 0
				}
			}
		}
	}
	return nil
}

// indexDetached enters a member that is open and left the count of its batch, and has its
// batch looked for as one that is not at its end.
func (k Keeper) indexDetached(ctx context.Context, member types.WorkerBatchTaskState) error {
	if member.PayStatus != payOpen || !member.Final {
		return nil
	}
	worker, err := k.v1WorkerKey(member.OperatorAddress)
	if err != nil {
		return err
	}
	if err := k.Freeze.Detached.Set(ctx, collections.Join3(worker, member.Period, types.Hash32Key(member.TaskId))); err != nil {
		return err
	}
	return k.Freeze.FundsBatch.Set(ctx, collections.Join(worker, member.Period))
}

// initFreezeGenesis imports the rows of freeze_rule 1 and rebuilds what is derived from
// them. Batches, audits, rechecks and penalties are there already; types.GenesisState has
// checked everything that needs no store.
func (k Keeper) initFreezeGenesis(ctx context.Context, genesis types.GenesisState) error {
	if !genesis.Params.Verification.FreezeOn() {
		return nil
	}
	rows := genesis.Freeze
	if rows == nil {
		rows = &types.FreezeGenesisState{}
	}
	if rows.Clock != (types.FreezeClockState{}) {
		if err := k.Freeze.Clock.Set(ctx, rows.Clock); err != nil {
			return err
		}
	}
	if err := k.Freeze.NextID.Set(ctx, max(rows.NextFreezeId, 1)); err != nil {
		return err
	}
	if err := k.Freeze.NextCase.Set(ctx, max(rows.NextCaseId, 1)); err != nil {
		return err
	}
	if err := k.Freeze.NextPay.Set(ctx, max(rows.NextPaySequence, 1)); err != nil {
		return err
	}
	for _, member := range genesis.WorkerBatchTasks {
		if err := k.indexDetached(ctx, member); err != nil {
			return err
		}
		index := k.Freeze.LateDue
		switch member.PayStatus {
		case payLateDue:
		case payReleased:
			index = k.Freeze.Released
		default:
			continue
		}
		worker, err := k.v1WorkerKey(member.OperatorAddress)
		if err != nil {
			return err
		}
		if err := index.Set(ctx, collections.Join(worker, types.Hash32Key(member.TaskId))); err != nil {
			return err
		}
	}
	for _, row := range rows.HeldOrderPays {
		worker, err := k.v1WorkerKey(row.Worker)
		if err != nil {
			return err
		}
		if err := k.setHeldPay(ctx, worker, row); err != nil {
			return err
		}
	}
	for _, row := range rows.RefundsOwed {
		if err := k.setRefundOwed(ctx, row); err != nil {
			return err
		}
	}
	for _, row := range rows.FreezeCarries {
		worker, err := k.v1WorkerKey(row.Worker)
		if err != nil {
			return err
		}
		if err := k.Freeze.Carry.Set(ctx, worker, row); err != nil {
			return err
		}
	}
	for _, row := range rows.WatchedOrders {
		worker, err := k.v1WorkerKey(row.Worker)
		if err != nil {
			return err
		}
		if err := k.Freeze.Watched.Set(ctx, worker, row); err != nil {
			return err
		}
	}
	for _, row := range rows.Freezes {
		if err := k.importFreeze(ctx, row, rows.Clock.Reading); err != nil {
			return err
		}
	}
	for _, row := range rows.PayQueue {
		worker, err := k.v1WorkerKey(row.Worker)
		if err != nil {
			return err
		}
		if waits, err := k.Freeze.PayRetry.Has(ctx, worker); err != nil || waits {
			return fmt.Errorf("the Worker %s is in the payment queue and waits for a retry: %w", row.Worker, err)
		}
		if penalty, err := k.hasPendingPenalty(ctx, worker); err != nil || penalty {
			return fmt.Errorf("the Worker %s is in the payment queue and a penalty holds its pay: %w", row.Worker, err)
		}
		if err := k.Freeze.PayOrder.Set(ctx, collections.Join(row.Sequence, worker)); err != nil {
			return err
		}
		if err := k.Freeze.PayQueue.Set(ctx, worker, row); err != nil {
			return err
		}
	}
	if err := k.importReviews(ctx, genesis, *rows); err != nil {
		return err
	}
	for _, row := range rows.ForfeitedThrough {
		worker, err := k.v1WorkerKey(row.Worker)
		if err != nil {
			return err
		}
		if err := k.Freeze.ForfeitedThrough.Set(ctx, worker, row); err != nil {
			return err
		}
	}
	for _, row := range rows.Forfeits {
		worker, err := k.v1WorkerKey(row.Worker)
		if err != nil {
			return err
		}
		if err := k.Freeze.Forfeit.Set(ctx, worker, row); err != nil {
			return err
		}
		if err := k.noteSweepWork(ctx, worker); err != nil {
			return err
		}
	}
	for _, row := range rows.ForfeitedThrough {
		if err := k.importUnforfeited(ctx, row); err != nil {
			return err
		}
	}
	if err := k.checkPenaltiesFrozen(ctx, genesis); err != nil {
		return err
	}
	if err := k.checkPayQueued(ctx); err != nil {
		return err
	}
	if err := k.checkEscalations(ctx, genesis); err != nil {
		return err
	}
	return k.checkHeldFunds(ctx, genesis, *rows)
}

// checkEscalations checks that an escalation stands still as long as a penalty of its
// Worker is pending, and that the causes that wait for one name the one there is.
func (k Keeper) checkEscalations(ctx context.Context, genesis types.GenesisState) error {
	ids := make(map[string]uint64)
	for _, escalation := range genesis.GetV1Consequences().GetMinerEscalations() {
		if !escalation.Active {
			continue
		}
		ids[escalation.Worker] = escalation.EscalationId
		worker, err := k.v1WorkerKey(escalation.Worker)
		if err != nil {
			return err
		}
		pending, err := k.hasPendingPenalty(ctx, worker)
		if err != nil {
			return err
		}
		if !freezeRuleEscalation(escalation) || escalation.Suspended != pending {
			return fmt.Errorf("the escalation %d disagrees with freeze_rule 1 or with the penalties of its Worker", escalation.EscalationId)
		}
		if (escalation.Suspended && escalation.PhaseDeadlineHeight != 0) || (!escalation.Suspended && escalation.SuspendedPhaseBlocks != 0) {
			return fmt.Errorf("the escalation %d stands still and runs at once", escalation.EscalationId)
		}
	}
	for _, freeze := range genesis.GetFreeze().GetFreezes() {
		for _, cause := range allFreezeCauses(freeze) {
			if cause.EscalationId != 0 && (!escalatedCause(cause) || cause.EscalationId != ids[freeze.Worker]) {
				return fmt.Errorf("a cause of the freeze of %s names the escalation %d, which is not open", freeze.Worker, cause.EscalationId)
			}
		}
	}
	return nil
}

func (k Keeper) importFreeze(ctx context.Context, row types.WorkerFreezeState, clock types.FreezeClockReadingV1) error {
	worker, err := k.v1WorkerKey(row.Worker)
	if err != nil {
		return err
	}
	if err := k.Freeze.Row.Set(ctx, worker, row); err != nil {
		return err
	}
	for _, cause := range allFreezeCauses(row) {
		if cause.Kind != freezePenalty {
			continue
		}
		if has, err := k.V1C2.WorkerPendingIdx.Has(ctx, collections.Join(worker, cause.EffectId)); err != nil {
			return err
		} else if !has {
			return fmt.Errorf("the freeze of %s waits for the penalty %d, which is not imported", row.Worker, cause.EffectId)
		}
	}
	if _, changed, err := k.hubKeeper.SetWorkerDispatchPause(ctx, row.Worker, hubtypes.WorkerPauseReasonFreezeEnding, row.DispatchStopped); err != nil {
		return err
	} else if changed {
		return fmt.Errorf("the freeze of %s and its service bond disagree on the stop of its dispatch", row.Worker)
	}
	// A freeze can also carry what the one before it left to sort.
	if err := k.noteSweepWork(ctx, worker); err != nil || row.Phase == freezeExpiring {
		return err
	}
	// Looked at in the first block, which finds the next point in time itself.
	return k.setFreezeWake(ctx, worker, max(clock.RunMs, 1))
}

// importUnforfeited lists the orders that failed to be forfeited, when the penalty that
// covers them is over. While one is executed its sweep begins again and finds them.
func (k Keeper) importUnforfeited(ctx context.Context, row types.WorkerForfeitedThroughState) error {
	worker, err := k.v1WorkerKey(row.Worker)
	if err != nil {
		return err
	}
	if running, err := k.Freeze.Forfeit.Has(ctx, worker); err != nil || running {
		return err
	}
	var tasks []types.TaskKey
	periods, err := firstPairSuffixes(ctx, k.Freeze.FundsBatch, worker, math.MaxInt)
	if err != nil {
		return err
	}
	for _, period := range periods {
		if err := k.WorkerBatchTaskIndex.Walk(ctx, collections.NewSuperPrefixedTripleRange[types.AddrKey, uint64, types.TaskKey](worker, period),
			func(key collections.Triple[types.AddrKey, uint64, types.TaskKey]) (bool, error) {
				tasks = append(tasks, v1CloneBytes(key.K3()))
				return false, nil
			}); err != nil {
			return err
		}
	}
	held, err := k.heldPayAfter(ctx, worker, nil, math.MaxInt)
	if err != nil {
		return err
	}
	for _, pay := range held {
		tasks = append(tasks, types.NewTaskKey(pay.TaskId))
	}
	for _, taskKey := range tasks {
		money, found, err := k.orderMoneyOf(ctx, taskKey)
		if err != nil {
			return err
		}
		if !found || (money.status != payBatchDue && money.status != payLateDue && money.status != payReleased) {
			continue
		}
		recorded, err := k.orderMoneyRecordHeight(ctx, money)
		if err != nil {
			return err
		}
		if _, covered, err := k.forfeitedRange(ctx, worker, recorded); err != nil || !covered {
			if err != nil {
				return err
			}
			continue
		}
		if err := k.Freeze.SortFailed.Set(ctx, collections.Join3(worker, uint32(forfeitSweep), types.Hash32Key(taskKey))); err != nil {
			return err
		}
	}
	return nil
}

// importReviews stores the review cases and rebuilds their derived rows. Every order that a
// case has not carried out has to be where the case says, and no other order is held for
// one.
func (k Keeper) importReviews(ctx context.Context, genesis types.GenesisState, rows types.FreezeGenesisState) error {
	if rows.LastSweptWorker != "" {
		last, err := k.v1WorkerKey(rows.LastSweptWorker)
		if err != nil {
			return err
		}
		if err := k.Freeze.LastSwept.Set(ctx, last); err != nil {
			return err
		}
	}
	for _, review := range rows.ReviewCases {
		if err := k.Freeze.Review.Set(ctx, review.CaseId, review); err != nil {
			return err
		}
	}
	waiting := make(map[string]struct{})
	for _, order := range rows.ReviewOrders {
		if err := k.importReviewOrder(ctx, order); err != nil {
			return err
		}
		if !order.Executed {
			waiting[string(order.TaskId)] = struct{}{}
		}
	}
	for _, review := range rows.ReviewCases {
		worker, err := k.v1WorkerKey(review.Worker)
		if err != nil {
			return err
		}
		if err := k.Freeze.WorkerReview.Set(ctx, collections.Join(worker, review.CaseId)); err != nil {
			return err
		}
		if err := k.indexReview(ctx, worker, review); err != nil {
			return err
		}
	}
	held := func(taskID []byte, status types.OrderPayStatusV1) error {
		if _, found := waiting[string(taskID)]; !found && status == payReviewHeld {
			return fmt.Errorf("the pay of the order %X is held for a review case that does not have it", taskID)
		}
		return nil
	}
	for _, member := range genesis.WorkerBatchTasks {
		if err := held(member.TaskId, member.PayStatus); err != nil {
			return err
		}
		if member.PayStatus != payOpenReview {
			continue
		}
		taskKey := types.NewTaskKey(member.TaskId)
		meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
		if err != nil || meta.ReviewCaseId == 0 || meta.Worker != member.OperatorAddress {
			return fmt.Errorf("the order %X is in review and its audit record names no case of its Worker: %w", member.TaskId, err)
		}
		// The row in the case goes before that of the member, but never before the order is settled.
		if has, err := k.Freeze.ReviewOrder.Has(ctx, collections.Join(meta.ReviewCaseId, types.Hash32Key(taskKey))); err != nil {
			return err
		} else if has {
			continue
		}
		if open, err := k.v1RefundIsOpen(ctx, taskKey); err != nil || open {
			return fmt.Errorf("the order %X is in review, is not settled, and the case %d does not have it: %w", member.TaskId, meta.ReviewCaseId, err)
		}
	}
	for _, row := range rows.HeldOrderPays {
		if err := held(row.TaskId, row.Status); err != nil {
			return err
		}
	}
	return nil
}

func (k Keeper) importReviewOrder(ctx context.Context, order types.SettlementReviewOrderState) error {
	taskKey := types.NewTaskKey(order.TaskId)
	review, err := k.Freeze.Review.Get(ctx, order.CaseId)
	if err != nil {
		return err
	}
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil {
		return fmt.Errorf("the order %X of the review case %d has no audit record: %w", order.TaskId, order.CaseId, err)
	}
	if meta.ReviewCaseId != order.CaseId || meta.Worker != review.Worker {
		return fmt.Errorf("the order %X and the review case %d disagree", order.TaskId, order.CaseId)
	}
	if err := k.Freeze.ReviewOrder.Set(ctx, collections.Join(order.CaseId, types.Hash32Key(taskKey)), order); err != nil || order.Executed {
		return err
	}
	money, found, err := k.orderMoneyOf(ctx, taskKey)
	if err != nil {
		return err
	}
	auditing, status := false, payOpenReview
	if order.Settled {
		status = payReviewHeld
		if recheck, err := k.V1RC.Order.Get(ctx, taskKey); err == nil {
			auditing = v1RecheckOrderOpen(recheck.Status)
		} else if !errIsNotFound(err) {
			return err
		}
	} else {
		auditing = meta.Conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSPECIFIED && meta.ForceClosedHeight == 0
	}
	if !found || money.status != status || (order.Settled && money.amount != order.Amount) || auditing != (order.Reason == reviewAuditOpen) {
		return fmt.Errorf("the order %X is not as the review case %d has it", order.TaskId, order.CaseId)
	}
	if !reviewOrderDue(order) {
		return nil
	}
	worker, err := k.v1WorkerKey(review.Worker)
	if err != nil {
		return err
	}
	return k.Freeze.ReviewDue.Set(ctx, collections.Join3(worker, order.CaseId, types.Hash32Key(taskKey)))
}

// checkPenaltiesFrozen checks that every pending penalty holds the pay of its Worker. One
// that is executed has ended the freeze.
func (k Keeper) checkPenaltiesFrozen(ctx context.Context, genesis types.GenesisState) error {
	for _, effect := range genesis.GetV1Consequences().GetPendingCheatEffects() {
		if effect.Executing {
			continue
		}
		worker, err := k.v1WorkerKey(effect.Worker)
		if err != nil {
			return err
		}
		freeze, frozen, err := k.workerFreeze(ctx, worker)
		if err != nil {
			return err
		}
		listed := freeze.CausesOverflowed || freeze.NextCausesOverflowed
		for _, cause := range allFreezeCauses(freeze) {
			listed = listed || (cause.Kind == freezePenalty && cause.EffectId == effect.EffectId)
		}
		if !frozen || !listed {
			return fmt.Errorf("the penalty %d does not hold the pay of its Worker", effect.EffectId)
		}
	}
	return nil
}

// checkPayQueued checks that a Worker with something ready is on its way to be paid.
func (k Keeper) checkPayQueued(ctx context.Context) error {
	check := func(worker types.AddrKey, released bool) error {
		if frozen, penalty, err := k.workerPayHeld(ctx, worker); err != nil || penalty || (frozen && !released) {
			return err
		}
		queued, err := k.Freeze.PayQueue.Has(ctx, worker)
		if err != nil || queued {
			return err
		}
		if waits, err := k.Freeze.PayRetry.Has(ctx, worker); err != nil || waits {
			return err
		}
		return fmt.Errorf("the Worker %X has something to be paid and is not in the payment queue", []byte(worker))
	}
	if err := k.Freeze.QueuedBatch.Walk(ctx, nil, func(key collections.Pair[types.AddrKey, uint64]) (bool, error) {
		return false, check(key.K1(), false)
	}); err != nil {
		return err
	}
	if err := k.Freeze.Released.Walk(ctx, nil, func(key collections.Pair[types.AddrKey, types.Hash32Key]) (bool, error) {
		return false, check(key.K1(), true)
	}); err != nil {
		return err
	}
	return k.Freeze.LateDue.Walk(ctx, nil, func(key collections.Pair[types.AddrKey, types.Hash32Key]) (bool, error) {
		return false, check(key.K1(), false)
	})
}

// checkHeldFunds checks that the account of the batches covers what is in it. It holds
// the deposits of challenges as well.
func (k Keeper) checkHeldFunds(ctx context.Context, genesis types.GenesisState, rows types.FreezeGenesisState) error {
	total := sdkmath.ZeroInt()
	add := func(amount *shared.Amount) error {
		value, err := v1OptionalAmount(amount)
		total = total.Add(sdkmath.NewIntFromUint64(value))
		return err
	}
	for i := range genesis.WorkerBatches {
		batch := &genesis.WorkerBatches[i]
		held := []*shared.Amount{batch.LateDueAmount, batch.RecheckHeldAmount, batch.ReviewHeldAmount}
		if batch.Status != batchSettled {
			held = append(held, &batch.WorkerDue)
		}
		for _, amount := range held {
			if err := add(amount); err != nil {
				return err
			}
		}
	}
	for i := range rows.HeldOrderPays {
		if !types.OrderPayFinal(rows.HeldOrderPays[i].Status) {
			if err := add(&rows.HeldOrderPays[i].Amount); err != nil {
				return err
			}
		}
	}
	for i := range rows.RefundsOwed {
		if err := add(&rows.RefundsOwed[i].Amount); err != nil {
			return err
		}
	}
	if total.IsZero() {
		return nil
	}
	denom := k.hubKeeper.GetHubParams(sdk.UnwrapSDKContext(ctx)).BusinessDenom
	balance := k.bankKeeper.GetBalance(ctx, authtypes.NewModuleAddress(shared.TaskChallengeEffectModuleName), denom).Amount
	if balance.IsNil() || balance.LT(total) {
		return fmt.Errorf("the account of the batches holds %s and owes %s", balance, total)
	}
	return nil
}
