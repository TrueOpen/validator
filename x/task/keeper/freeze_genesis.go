package keeper

import (
	"context"
	"fmt"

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
	}{{k.Freeze.NextID, &rows.NextFreezeId}, {k.Freeze.NextPay, &rows.NextPaySequence}} {
		if next, err := number.item.Get(ctx); err == nil {
			*number.out = next
		} else if !errIsNotFound(err) {
			return err
		}
	}
	if rows.Freezes, err = collectMapValues(ctx, k.Freeze.Row); err != nil {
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
	if err := k.Freeze.NextPay.Set(ctx, max(rows.NextPaySequence, 1)); err != nil {
		return err
	}
	for _, member := range genesis.WorkerBatchTasks {
		if member.PayStatus != payLateDue {
			continue
		}
		worker, err := k.v1WorkerKey(member.OperatorAddress)
		if err != nil {
			return err
		}
		if err := k.Freeze.LateDue.Set(ctx, collections.Join(worker, types.Hash32Key(member.TaskId))); err != nil {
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
		if err := k.Freeze.PayOrder.Set(ctx, collections.Join(row.Sequence, worker)); err != nil {
			return err
		}
		if err := k.Freeze.PayQueue.Set(ctx, worker, row); err != nil {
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
		for _, cause := range freeze.Causes {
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
	for _, cause := range row.Causes {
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
	// Looked at in the first block, which finds the next point in time itself.
	return k.setFreezeWake(ctx, worker, max(clock.RunMs, 1))
}

// checkPenaltiesFrozen checks that every pending penalty holds the pay of its Worker.
func (k Keeper) checkPenaltiesFrozen(ctx context.Context, genesis types.GenesisState) error {
	for _, effect := range genesis.GetV1Consequences().GetPendingCheatEffects() {
		worker, err := k.v1WorkerKey(effect.Worker)
		if err != nil {
			return err
		}
		freeze, frozen, err := k.workerFreeze(ctx, worker)
		if err != nil {
			return err
		}
		listed := freeze.CausesOverflowed
		for _, cause := range freeze.Causes {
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
	check := func(worker types.AddrKey) error {
		if held, err := k.workerPayHeld(ctx, worker); err != nil || held {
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
		return false, check(key.K1())
	}); err != nil {
		return err
	}
	return k.Freeze.LateDue.Walk(ctx, nil, func(key collections.Pair[types.AddrKey, types.Hash32Key]) (bool, error) {
		return false, check(key.K1())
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
		held := []*shared.Amount{batch.LateDueAmount, batch.RecheckHeldAmount}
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
