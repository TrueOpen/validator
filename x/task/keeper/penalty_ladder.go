package keeper

import (
	"context"
	"slices"

	"cosmossdk.io/collections"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// The faults a Worker proves against itself share the steps of the confirmed
// cheats: two outputs signed for one place, an acceptance and a rejection of one
// ticket, and later an accepted order without a result. Which of them do is
// objective_fault_ladder_kinds.
//
// A step is taken only by an act that comes after the last confirmation. Until a
// confirmation the Worker is not stopped and may repeat a mistake it does not know
// of, so everything it did up to then is one offence. The bond pays for an offence
// once, whichever of its faults is confirmed or executed first.

// penaltyDaysKept is how many UTC days penaltyDayOf looks back. Every window in
// which such a fault can be reported is much shorter.
const penaltyDaysKept = uint64(45)

type objectiveFault struct {
	kind            types.PendingCheatEffectKindV1
	worker          string
	taskID, modelID []byte
	period          uint64
	// behaviour is a height the act cannot be older than. Zero is unknown: such a
	// fault can be the first step only.
	behaviour uint64
	// rewardDay is the UTC day whose reward the fault costs; zero for none.
	rewardDay uint64
}

// v1RecordObjectiveFault confirms a fault as v1ConfirmCheat does a cheat, but leaves
// the settlement batch, the escalation and the brake of the model alone. A fault
// that is not newer than a confirmation is a part of that offence. When a fault with
// evidence of its own is in it already it changes nothing; when only cheats are, it is
// kept beside them at their step, as if it had been the first to be reported.
func (k Keeper) v1RecordObjectiveFault(ctx context.Context, params types.TaskParamsV1, fault objectiveFault, height uint64) error {
	worker, err := k.v1WorkerKey(fault.worker)
	if err != nil {
		return err
	}
	history, kept, err := k.v1CheatHistoryInWindow(ctx, worker, params, height)
	if err != nil {
		return err
	}
	step := v1LadderSteps(kept) + 1
	for i := len(kept) - 1; i >= 0; i-- {
		if fault.behaviour > kept[i].Height {
			continue
		}
		if kept[i].Kind.OwnLadderFault() {
			return nil
		}
		step = kept[i].Tier
	}
	effect := types.PendingCheatEffectState{
		Worker: fault.worker, ModelId: v1CloneBytes(fault.modelID), TriggerPeriod: fault.period, TriggerTaskId: v1CloneBytes(fault.taskID),
		ConfirmedHeight: height, EffectKind: fault.kind, KeepBatch: true, RewardDay: fault.rewardDay,
		ActHeight: fault.behaviour,
	}
	v1SetLadderStep(&effect, params.Verification, step, false)
	if err := k.v1TakeStepOnce(ctx, params.Verification, &effect, kept); err != nil {
		return err
	}
	id, err := k.v1CreatePendingEffect(ctx, params, worker, &effect, height)
	if err != nil {
		return err
	}
	if len(kept) >= types.V1HitEntriesMax {
		kept = kept[1:]
	}
	history.Worker = fault.worker
	history.Entries = append(kept, types.CheatHistoryEntryV1{EffectId: id, Height: height, Tier: effect.Tier, Kind: fault.kind})
	if err := k.V1C2.CheatHistory.Set(ctx, worker, history); err != nil {
		return err
	}
	return k.v1ScheduleFaultLedgerPrune(ctx, worker, height, params.Verification.CheatRollingWindowBlocks)
}

func (k Keeper) v1CheatHistoryInWindow(ctx context.Context, worker types.AddrKey, params types.TaskParamsV1, height uint64) (types.MinerCheatHistoryState, []types.CheatHistoryEntryV1, error) {
	history, err := k.V1C2.CheatHistory.Get(ctx, worker)
	if err != nil && !errIsNotFound(err) {
		return history, nil, err
	}
	window := params.Verification.CheatRollingWindowBlocks
	kept := make([]types.CheatHistoryEntryV1, 0, len(history.Entries)+1)
	for _, entry := range history.Entries {
		if window == 0 || height-min(height, entry.Height) < window {
			kept = append(kept, entry)
		}
	}
	return history, kept, nil
}

// v1SetLadderStep writes the consequence of a step of the ladder.
func v1SetLadderStep(effect *types.PendingCheatEffectState, v types.VerificationParamsV1, step uint32, certain bool) {
	switch {
	case certain || step >= 3:
		effect.SlashBps, effect.Tombstone, effect.Tier = v.TransitionCheatSlashTier3Bps, true, min(step, 3)
	case step == 2:
		effect.SlashBps, effect.JailBlocks, effect.Tier = v.TransitionCheatSlashTier2Bps, v.TransitionCheatJailTier2Blocks, 2
	default:
		effect.SlashBps, effect.JailBlocks, effect.Tier = v.TransitionCheatSlashTier1Bps, v.TransitionCheatJailTier1Blocks, 1
	}
	if v.FreezeOn() && step >= v.CheatTombstoneAt {
		// How often a Worker can cheat is set apart from what it costs.
		effect.Tombstone, effect.JailBlocks = true, 0
	}
}

// v1CountedBefore drops the faults with evidence of their own that a cheat with
// this behaviour height is not later than. The cheats stay: whether a hard reject
// belongs to the last one was decided before (v1OnHardReject).
func v1CountedBefore(entries []types.CheatHistoryEntryV1, behaviour uint64) []types.CheatHistoryEntryV1 {
	counted := make([]types.CheatHistoryEntryV1, 0, len(entries))
	for _, entry := range entries {
		if !entry.Kind.OwnLadderFault() || entry.Height < behaviour {
			counted = append(counted, entry)
		}
	}
	return counted
}

// v1LadderSteps is how many steps the entries took. Cheats alone take one each. Where
// both kinds of entries meet, an entry that was charged at a step that was taken before
// it belongs to the same offence.
func v1LadderSteps(entries []types.CheatHistoryEntryV1) uint32 {
	steps, highest, mixed := uint32(0), uint32(0), false
	for i, entry := range entries {
		mixed = mixed || entry.Kind.OwnLadderFault()
		if i == 0 || !mixed || entry.Tier > highest {
			steps++
		}
		highest = max(highest, entry.Tier)
	}
	return steps
}

// v1OneOffence reports two confirmations that are charged at one step for one offence:
// at least one of them has evidence of its own, and the act of the later one came no
// later than the confirmation of the earlier one.
func v1OneOffence(earlier types.CheatHistoryEntryV1, kind types.PendingCheatEffectKindV1, tier uint32, act uint64) bool {
	return earlier.Tier == tier && act <= earlier.Height && (earlier.Kind.OwnLadderFault() || kind.OwnLadderFault())
}

// v1TakeStepOnce takes what the bond paid for the offence already off a new effect. An
// entry without a pending effect was executed: a withdrawn one leaves the history.
func (k Keeper) v1TakeStepOnce(ctx context.Context, v types.VerificationParamsV1, effect *types.PendingCheatEffectState, kept []types.CheatHistoryEntryV1) error {
	for _, entry := range kept {
		if !v1OneOffence(entry, effect.EffectKind, effect.Tier, effect.ActHeight) {
			continue
		}
		if pending, err := k.V1C2.PendingEffect.Has(ctx, entry.EffectId); err != nil {
			return err
		} else if pending {
			continue
		}
		var paid types.PendingCheatEffectState
		v1SetLadderStep(&paid, v, entry.Tier, false)
		effect.SlashBps -= min(effect.SlashBps, paid.SlashBps)
		return nil
	}
	return nil
}

// v1OffencePaid takes what an executed effect took from the bond off the pending ones
// of the same offence. Their batch, their day's reward and their stop are left to them.
func (k Keeper) v1OffencePaid(ctx context.Context, worker types.AddrKey, paid types.PendingCheatEffectState, amount uint64) error {
	if paid.SlashBps == 0 || !v1OnLadder(paid.EffectKind) {
		return nil
	}
	var ids []uint64
	if err := k.V1C2.WorkerPendingIdx.Walk(ctx, collections.NewPrefixedPairRange[types.AddrKey, uint64](worker), func(at collections.Pair[types.AddrKey, uint64]) (bool, error) {
		ids = append(ids, at.K2())
		return false, nil
	}); err != nil {
		return err
	}
	for _, id := range ids {
		if id == paid.EffectId {
			continue
		}
		other, err := k.V1C2.PendingEffect.Get(ctx, id)
		if err != nil {
			return err
		}
		earlier, later := paid, other
		if other.EffectId < paid.EffectId {
			earlier, later = other, paid
		}
		if !v1OnLadder(other.EffectKind) || !v1OneOffence(types.CheatHistoryEntryV1{Height: earlier.ConfirmedHeight, Tier: earlier.Tier, Kind: earlier.EffectKind}, later.EffectKind, later.Tier, later.ActHeight) {
			continue
		}
		other.SlashBps -= min(other.SlashBps, paid.SlashBps)
		if other.FixedAmount != nil {
			fixed, err := shared.ParseAmount(*other.FixedAmount)
			if err != nil {
				return err
			}
			left := shared.NewAmount(fixed - min(fixed, amount))
			other.FixedAmount = &left
		}
		if err := k.V1C2.PendingEffect.Set(ctx, id, other); err != nil {
			return err
		}
	}
	return nil
}

func v1OnLadder(kind types.PendingCheatEffectKindV1) bool {
	return kind == types.PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_CHEAT || kind.OwnLadderFault()
}

// v1RecordHeight is the height a task was recorded at, or zero when the chain does
// not know the task.
func (k Keeper) v1RecordHeight(ctx context.Context, task types.TaskKey) (uint64, error) {
	if len(task) != types.Hash32Len {
		return 0, nil
	}
	assignment, err := k.ReadTaskAssignment(ctx, task)
	if errIsNotFound(err) {
		return 0, nil
	}
	return assignment.RecordHeight, err
}

// recordOutputEquivocation charges two outputs signed for one place of a recorded task.
func (k Keeper) recordOutputEquivocation(ctx context.Context, params types.TaskParamsV1, core types.TaskCoreState, worker string, height uint64) error {
	fault, err := k.recordedTaskFault(ctx, params, core, worker)
	if err != nil {
		return err
	}
	fault.kind = types.PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_OUTPUT_EQUIVOCATION
	return k.v1RecordObjectiveFault(ctx, params, fault, height)
}

func (k Keeper) recordedTaskFault(ctx context.Context, params types.TaskParamsV1, core types.TaskCoreState, worker string) (objectiveFault, error) {
	key := types.NewTaskKey(core.TaskId)
	fault := objectiveFault{worker: worker, taskID: core.TaskId, modelID: core.ModelId}
	var err error
	if fault.behaviour, err = k.v1RecordHeight(ctx, key); err != nil {
		return fault, err
	}
	if fault.period, _, err = k.taskSettlementPeriod(ctx, key, fault.behaviour, params); err != nil {
		return fault, err
	}
	budget, err := k.TaskBudget.Get(ctx, key)
	if err != nil && !errIsNotFound(err) {
		return fault, err
	}
	fault.rewardDay = budget.QuotaDay
	return fault, nil
}

// recordDispatchContradiction charges an acceptance and a rejection of one ticket. A
// rejection carries no height and the order's was chosen by the user, so the act has
// to be newer than the last confirmation by the height in the acceptance as well.
func (k Keeper) recordDispatchContradiction(ctx context.Context, params types.TaskParamsV1, claim types.DispatchCompensationClaimState, height uint64) error {
	period, _, err := k.periodOf(ctx, height, params)
	if err != nil {
		return err
	}
	fault := objectiveFault{
		kind:   types.PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_DISPATCH_CONTRADICTION,
		worker: claim.WorkerOperatorAddress, taskID: claim.TaskId, period: period,
		behaviour: min(max(claim.EarliestSubmitHeight, claim.BoundChangeHeight), claim.AcceptHeight),
	}
	budget, err := k.TaskBudget.Get(ctx, types.NewTaskKey(claim.TaskId))
	switch {
	case err == nil:
		fault.rewardDay = budget.QuotaDay
	case !errIsNotFound(err):
		return err
	default:
		accepted := claim.AcceptHeight
		if accepted == 0 {
			accepted = claim.EarliestSubmitHeight
		}
		if fault.rewardDay, err = k.penaltyDayOf(ctx, accepted); err != nil {
			return err
		}
	}
	return k.v1RecordObjectiveFault(ctx, params, fault, height)
}

// penaltyDayOf is the UTC day of a height, or zero when it is not known. Then no
// reward is taken: falling back to the day of the report would let its sender
// choose the day.
func (k Keeper) penaltyDayOf(ctx context.Context, height uint64) (day uint64, err error) {
	err = k.Penalty.DayStart.Walk(ctx, nil, func(at, start uint64) (bool, error) {
		if start > height {
			return true, nil
		}
		day = at
		return false, nil
	})
	return day, err
}

// notePenaltyDay keeps the first height of each UTC day while a fault may need it.
// While none does the rows are dropped, so that a height of the time in between is
// not dated by a row from before it.
func (k Keeper) notePenaltyDay(ctx context.Context, params types.TaskParamsV1, height uint64) error {
	if !params.Verification.FaultOnLadder(types.PendingCheatEffectKindV1_PENDING_CHEAT_EFFECT_KIND_V1_DISPATCH_CONTRADICTION) {
		return k.Penalty.DayStart.Clear(ctx, nil)
	}
	day := econDay(ctx)
	if known, err := k.Penalty.DayStart.Has(ctx, day); err != nil || known {
		return err
	}
	if day > penaltyDaysKept {
		if err := k.Penalty.DayStart.Clear(ctx, new(collections.Range[uint64]).EndInclusive(day-penaltyDaysKept)); err != nil {
			return err
		}
	}
	return k.Penalty.DayStart.Set(ctx, day, height)
}

// noteInferTimeout counts an accepted order without a result and stops new orders for
// a Worker that has too many of them. They have to come from two gateways at least.
func (k Keeper) noteInferTimeout(ctx context.Context, params types.TaskParamsV1, core types.TaskCoreState, operator string, height uint64) error {
	v := params.Verification
	rule := v.FaultPauseRule(types.FaultPauseKindV1_FAULT_PAUSE_KIND_V1_INFER_TIMEOUT)
	if v.InferTimeoutPauseBlocks == 0 && rule == nil {
		return nil
	}
	recorded, err := k.v1RecordHeight(ctx, types.NewTaskKey(core.TaskId))
	if err != nil {
		return err
	}
	if outage, err := k.v1OutageSince(ctx, recorded); err != nil || outage {
		return err
	}
	record, err := k.DispatchRecord.Get(ctx, types.NewTaskKey(core.TaskId))
	if errIsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	gateway, err := k.sessionAddressFromStore("builder_address", record.BuilderAddress)
	if err != nil {
		return err
	}
	if rule != nil {
		return k.noteFault(ctx, rule.Kind, operator, types.FaultPauseEntryV1{Height: height, TaskId: v1CloneBytes(core.TaskId), GatewayAddress: gateway}, nil)
	}
	worker, err := k.v1WorkerKey(operator)
	if err != nil {
		return err
	}
	state, err := k.Penalty.InferTimeouts.Get(ctx, worker)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	state.WorkerAddress = operator
	// The newest ones first: no more of one gateway than are needed.
	entries := append(state.Entries, types.InferTimeoutEntryV1{
		Height: height, GatewayAddress: gateway, TaskId: append([]byte(nil), core.TaskId...),
	})
	gateways := map[string]uint32{}
	kept := make([]types.InferTimeoutEntryV1, 0, len(entries))
	for i := len(entries) - 1; i >= 0; i-- {
		entry := entries[i]
		if height-min(height, entry.Height) >= v.InferTimeoutPauseWindowBlocks || gateways[entry.GatewayAddress] > v.InferTimeoutPauseFree {
			continue
		}
		gateways[entry.GatewayAddress]++
		kept = append(kept, entry)
	}
	if uint64(len(kept)) <= uint64(v.InferTimeoutPauseFree) || len(gateways) < 2 {
		slices.Reverse(kept)
		state.Entries = kept
		return k.Penalty.InferTimeouts.Set(ctx, worker, state)
	}
	until, overflow := shared.CheckedHeightAddV1(height, v.InferTimeoutPauseBlocks)
	if overflow {
		return nil
	}
	if state.PausedUntilHeight != 0 {
		if err := k.Penalty.InferPauseDue.Remove(ctx, collections.Join(state.PausedUntilHeight, worker)); err != nil {
			return err
		}
	}
	state.Entries, state.PausedUntilHeight = nil, max(until, state.PausedUntilHeight)
	if err := k.Penalty.InferTimeouts.Set(ctx, worker, state); err != nil {
		return err
	}
	if err := k.Penalty.InferPauseDue.Set(ctx, collections.Join(state.PausedUntilHeight, worker)); err != nil {
		return err
	}
	if err := k.refreshTimeoutPause(ctx, operator, worker, height); err != nil {
		return err
	}
	slices.Reverse(kept)
	return emitTypedEvent(ctx, &types.EventInferTimeoutPaused{
		WorkerAddress: operator, Height: height, PausedUntilHeight: state.PausedUntilHeight, Timeouts: kept,
	})
}

// refreshTimeoutPause keeps the timeout reason set exactly while one of the stops after
// faults of being late has not run out. Every one of them is asked: the end of one does
// not lift another.
func (k Keeper) refreshTimeoutPause(ctx context.Context, worker string, workerKey types.AddrKey, height uint64) error {
	paused, err := k.inferTimeoutPaused(withoutGas(ctx), workerKey, height)
	if err == nil && !paused {
		paused, err = k.materialPaused(withoutGas(ctx), workerKey, height)
	}
	if err == nil && !paused {
		paused, err = k.faultPaused(ctx, workerKey, false, height)
	}
	if err != nil {
		return err
	}
	return k.setDispatchPause(ctx, worker, hubtypes.WorkerPauseReasonTimeout, paused)
}

// inferTimeoutPaused reports a stop of noteInferTimeout that has not run out.
func (k Keeper) inferTimeoutPaused(ctx context.Context, worker types.AddrKey, height uint64) (bool, error) {
	state, err := k.Penalty.InferTimeouts.Get(ctx, worker)
	if errIsNotFound(err) {
		return false, nil
	}
	return err == nil && state.PausedUntilHeight > height, err
}

// endInferTimeoutPauses lifts the stops that ran out.
func (k Keeper) endInferTimeoutPauses(ctx context.Context, height uint64, limit int) error {
	return sweepDueRows(ctx, k, k.Penalty.InferPauseDue, dueBy(pairHeight[types.AddrKey], height), height, limit, func(ctx context.Context, key collections.Pair[uint64, types.AddrKey]) error {
		if err := k.Penalty.InferPauseDue.Remove(ctx, key); err != nil {
			return err
		}
		state, err := k.Penalty.InferTimeouts.Get(ctx, key.K2())
		if errIsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if state.PausedUntilHeight = 0; len(state.Entries) == 0 {
			err = k.Penalty.InferTimeouts.Remove(ctx, key.K2())
		} else {
			err = k.Penalty.InferTimeouts.Set(ctx, key.K2(), state)
		}
		if err != nil {
			return err
		}
		return k.refreshTimeoutPause(ctx, state.WorkerAddress, key.K2(), height)
	}, nil)
}
