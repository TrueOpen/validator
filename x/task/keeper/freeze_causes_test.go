package keeper

import (
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// Tests of what freezes the pay of a Worker and what closes it (freeze_causes.go,
// freeze_escalation.go, freeze_recheck.go).

const unavailable = types.AuditConclusionV1_AUDIT_CONCLUSION_V1_MATERIAL_UNAVAILABLE

func (f *rcFixture) causes(t *testing.T) map[types.FreezeCauseKindV1]int {
	t.Helper()
	out := make(map[types.FreezeCauseKindV1]int)
	if freeze, frozen := f.freeze(t); frozen {
		for _, cause := range freeze.Causes {
			out[cause.Kind]++
		}
	}
	return out
}

type causeCount = map[types.FreezeCauseKindV1]int

func (f *rcFixture) recheckGone(t *testing.T) {
	t.Helper()
	f.until(t, "the recheck did not end", func() bool { _, found := f.trigger(t); return !found })
}

// escalate concludes a hard reject and has every slot of its escalation drawn.
func (f *rcFixture) escalate(t *testing.T) types.MinerEscalationState {
	t.Helper()
	escalation := f.openEscalation(t, 1, 100)
	for i := uint32(0); i < escalation.TargetOrders; i++ {
		_, consumed := f.drawEscalated(t, 101)
		require.True(t, consumed)
	}
	escalation, _ = f.escalation(t)
	return escalation
}

// ends concludes an order of an escalation.
func (f *rcFixture) ends(t *testing.T, tag byte, height uint64, id uint64, conclusion types.AuditConclusionV1) {
	t.Helper()
	f.concludeSynth(t, height, f.synth(t, tag, 0x52, 101, escalTier, id, conclusion))
}

// ---- material --------------------------------------------------------------------------

// Material that turns up in time to be audited clears the Worker at once.
func TestFreezeMaterialWithdrawn(t *testing.T) {
	f := newFreezeFixture(t, 3, nil)
	f.triggered(t)
	require.Equal(t, causeCount{freezeMaterial: 1}, f.causes(t))
	f.held(t)
	f.passes(t, f.origin, c3Pass())
	require.Empty(t, f.causes(t))
	f.requireUntouched(t)
}

// Without it the recheck decides: when every order it audits is in order, the Worker is
// cleared, and paid after freeze_min_seconds.
func TestFreezeMaterialClearedByTheRecheck(t *testing.T) {
	f := newFreezeFixture(t, 3, nil)
	f.auditing(t, 3)
	freeze, _ := f.freeze(t)
	require.Len(t, freeze.Causes, 1)
	require.True(t, freeze.Causes[0].AwaitsRecheck)
	for _, id := range f.orders {
		require.Equal(t, 1, f.causes(t)[freezeMaterial])
		f.passes(t, id, c3Pass())
	}
	_, found := f.trigger(t)
	require.False(t, found)
	freeze, frozen := f.freeze(t)
	require.True(t, frozen)
	require.Empty(t, freeze.Causes)
	require.True(t, freeze.HadClearedCause)
	require.Zero(t, f.st.earnings[f.worker])
	f.moveClock(t, freeze.Terms.MinSeconds)
	f.settled(t)
	require.Equal(t, 3*v1WorkerNet, f.st.earnings[f.worker])
}

// One order without its material is enough to keep the cause.
func TestFreezeMaterialNotClearedByAFailedOrder(t *testing.T) {
	f := newFreezeFixture(t, 3, nil)
	f.auditing(t, 3)
	f.passes(t, f.orders[0], c3Pass())
	f.passes(t, f.orders[1], c3Pass())
	f.recheckGone(t)
	require.Equal(t, causeCount{freezeMaterial: 1}, f.causes(t))
	f.moveClock(t, types.RecommendedFreezeMinSeconds)
	f.run(t, f.last+5)
	_, frozen := f.freeze(t)
	require.True(t, frozen, "the shortest freeze ends nothing that is open")
	require.Zero(t, f.st.earnings[f.worker])
}

// A hard reject takes over the cause of its own order.
func TestFreezeMaterialBecomesAHardReject(t *testing.T) {
	f := newFreezeFixture(t, 3, nil)
	f.held(t)
	before, _ := f.freeze(t)
	f.passes(t, f.origin, c3Result{mean: 200_000, billing: types.BillingCheckVerdictV1_BILLING_CHECK_VERDICT_V1_PASSED, units: anchorOnlyGenerated})
	require.Equal(t, hardReject, f.meta(t).Conclusion)
	require.Equal(t, causeCount{freezeHardReject: 1}, f.causes(t))
	after, _ := f.freeze(t)
	require.Equal(t, before.FreezeId, after.FreezeId, "it is the same freeze")
	escalation, active := f.escalation(t)
	require.True(t, active)
	require.Equal(t, escalation.EscalationId, after.Causes[0].EscalationId)
}

// ---- two rechecks of the same orders -----------------------------------------------------

// secondRecheck starts a recheck of another order of the Worker, which picks the same
// orders, and ends its audit without the material.
func (f *rcFixture) secondRecheck(t *testing.T) types.TaskKey {
	t.Helper()
	return f.secondRecheckFor(t, rcReasonNotRegistered)
}

func (f *rcFixture) secondRecheckFor(t *testing.T, reason types.RecheckReasonV1) types.TaskKey {
	t.Helper()
	id := rcOrderID(90)
	key := types.NewTaskKey(id)
	f.cloneOrder(t, id)
	f.orders = f.orders[:len(f.orders)-1]
	meta, err := f.keeper.V1.AuditMeta.Get(f.ctx, key)
	require.NoError(t, err)
	meta.Sampled, meta.ReceiptHeight, meta.AnchorHeight, meta.DrawHeight, meta.DrawSeed = true, 10, 10, 13, bytes32(0x78)
	require.NoError(t, f.keeper.V1.AuditMeta.Set(f.ctx, key, meta))
	require.NoError(t, f.keeper.v1RecheckTrigger(f.at(int64(f.last)), key, reason, f.last))
	f.until(t, "the second recheck picked nothing", func() bool {
		row, err := f.keeper.V1RC.Trigger.Get(f.ctx, key)
		return err == nil && row.Status == rcHeld
	})
	return key
}

func (f *rcFixture) endSecondOrigin(t *testing.T, key types.TaskKey) {
	t.Helper()
	f.endSecondOriginFor(t, key, types.V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_NOT_REGISTERED)
}

func (f *rcFixture) endSecondOriginFor(t *testing.T, key types.TaskKey, reason types.V1MaterialUnavailableReasonV1) {
	t.Helper()
	meta, err := f.keeper.V1.AuditMeta.Get(f.ctx, key)
	require.NoError(t, err)
	meta.Conclusion, meta.ConclusionHeight = unavailable, f.last
	meta.UnavailableReason = reason
	require.NoError(t, f.keeper.V1.AuditMeta.Set(f.ctx, key, meta))
	require.NoError(t, f.keeper.v1RecheckOriginConcluded(f.at(int64(f.last)), meta, f.v1Params, f.last))
	f.run(t, f.last+1)
}

func (f *rcFixture) waiting(t *testing.T) int {
	t.Helper()
	return len(allKeys(t, f, f.keeper.Freeze.RecheckWaiting))
}

// The result of an order counts for every recheck that picked it.
func TestFreezeSharedOrdersClearBoth(t *testing.T) {
	f := newFreezeFixture(t, 3, nil)
	f.held(t)
	second := f.secondRecheck(t)
	require.Equal(t, causeCount{freezeMaterial: 2}, f.causes(t))
	f.auditing(t, 3)
	f.endSecondOrigin(t, second)
	require.Equal(t, 3, f.waiting(t), "they are audited once")
	row, err := f.keeper.V1RC.Trigger.Get(f.ctx, second)
	require.NoError(t, err)
	require.Equal(t, rcAuditing, row.Status)
	require.Zero(t, row.OpenOrders)

	f.passes(t, f.orders[0], c3Pass())
	require.Equal(t, 2, f.waiting(t))
	row, err = f.keeper.V1RC.Trigger.Get(f.ctx, second)
	require.NoError(t, err)
	require.Equal(t, uint32(1), row.EndedOrders)
	f.passes(t, f.orders[1], c3Pass())
	require.Equal(t, 2, f.causes(t)[freezeMaterial])
	f.passes(t, f.orders[2], c3Pass())
	require.Empty(t, f.causes(t))
	require.Zero(t, f.waiting(t))
	require.Empty(t, allValues(t, f, f.keeper.V1RC.Hold))
	has, err := f.keeper.V1RC.Trigger.Has(f.ctx, second)
	require.NoError(t, err)
	require.False(t, has)
}

// A failed one keeps both causes, also of a recheck that closes after it has ended.
func TestFreezeSharedOrdersThatFailed(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	f.held(t)
	second := f.secondRecheck(t)
	f.recheckGone(t)
	order, _ := f.order(t, f.orders[0])
	require.Equal(t, rcOrderRefunded, order.Status)
	require.Equal(t, uint32(1), order.Holds)
	f.endSecondOrigin(t, second)
	has, err := f.keeper.V1RC.Trigger.Has(f.ctx, second)
	require.NoError(t, err)
	require.False(t, has)
	require.Equal(t, causeCount{freezeMaterial: 2}, f.causes(t))
}

// What waits is rebuilt at import.
func TestFreezeSharedOrdersGenesis(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	f.held(t)
	second := f.secondRecheck(t)
	f.auditing(t, 2)
	f.endSecondOrigin(t, second)
	want := allKeys(t, f, f.keeper.Freeze.RecheckWaiting)
	require.Len(t, want, 2)
	genesis := f.freezeGenesis(t)
	require.NoError(t, f.keeper.exportV1RecheckGenesis(f.ctx, &genesis))
	require.NoError(t, types.ValidateRecheckGenesis(*genesis.Recheck))
	f.clearRecheck(t)
	require.NoError(t, f.keeper.Freeze.RecheckWaiting.Clear(f.ctx, nil))
	require.NoError(t, f.keeper.initV1RecheckGenesis(f.ctx, genesis))
	require.Equal(t, want, allKeys(t, f, f.keeper.Freeze.RecheckWaiting))
	f.requireFreezeRoundTrip(t, "two rechecks")

	genesis.Params.Verification.FreezeRule = 0
	require.Error(t, types.ValidateFreezeGenesis(genesis))
}

// ---- the escalation -----------------------------------------------------------------------

// Only PASS and GRAY count; the escalation closes the causes that belong to it.
func TestFreezeEscalationCountsVerdictsOnly(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	escalation := f.escalate(t)
	id, target := escalation.EscalationId, byte(escalation.TargetOrders)
	require.Equal(t, causeCount{freezeHardReject: 1}, f.causes(t))
	for i, conclusion := range []types.AuditConclusionV1{unverified, unavailable, expiredMat} {
		f.ends(t, byte(2+i), 110, id, conclusion)
	}
	escalation, _ = f.escalation(t)
	require.Zero(t, escalation.ResolvedOrders)
	require.Equal(t, uint32(target)-3, escalation.DrawnOrders)
	for i := 0; i < 3; i++ {
		_, consumed := f.drawEscalated(t, 111)
		require.True(t, consumed)
	}
	// Another hard reject of the same session belongs to it as well.
	f.concludeSynth(t, 112, f.synth(t, 5, 0x51, 101, randomTier, 0, hardReject))
	require.Equal(t, causeCount{freezeHardReject: 2}, f.causes(t))
	for i := byte(0); i < target; i++ {
		require.Equal(t, 2, f.causes(t)[freezeHardReject])
		conclusion := pass
		if i%2 == 1 {
			conclusion = gray
		}
		f.ends(t, 10+i, 120, id, conclusion)
	}
	_, active := f.escalation(t)
	require.False(t, active)
	require.Empty(t, f.causes(t))
	freeze, frozen := f.freeze(t)
	require.True(t, frozen)
	require.True(t, freeze.HadClearedCause)
	require.Len(t, f.hits(t), 1)
}

// A draining escalation that loses an order asks for more, and never settles for fewer.
func TestFreezeEscalationNeverSettlesForFewer(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	escalation := f.escalate(t)
	due := func() types.MinerEscalationState {
		row, _ := f.escalation(t)
		require.NotZero(t, row.PhaseDeadlineHeight)
		require.NoError(t, f.keeper.v1RunEscalationDue(f.at(int64(row.PhaseDeadlineHeight)), row.PhaseDeadlineHeight, 16))
		row, _ = f.escalation(t)
		return row
	}
	require.Equal(t, phaseDrain, due().Phase)
	f.ends(t, 2, escalation.PhaseDeadlineHeight+1, escalation.EscalationId, unverified)
	row, _ := f.escalation(t)
	require.Equal(t, phaseSupplement, row.Phase)
	require.Equal(t, uint32(1), row.Extensions)
	require.Equal(t, escalation.TargetOrders, row.TargetOrders)
	for i := uint32(1); i < escalation.ExtensionsMax; i++ {
		require.False(t, due().Incomplete)
	}
	row = due()
	require.True(t, row.Incomplete)
	require.Zero(t, row.PhaseDeadlineHeight)
	require.Equal(t, escalation.TargetOrders, row.TargetOrders)
	require.Equal(t, causeCount{freezeHardReject: 1}, f.causes(t))
	// It still takes orders and ends with them.
	_, consumed := f.drawEscalated(t, 101)
	require.True(t, consumed)
	for i := byte(0); i < byte(row.TargetOrders); i++ {
		f.ends(t, 10+i, 9_000, row.EscalationId, pass)
	}
	require.Empty(t, f.causes(t))
}

// A second, independent hard reject brings a penalty. The escalation stands still for it
// and goes on when it is withdrawn.
func TestFreezeEscalationStandsStillForAPenalty(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	escalation := f.escalate(t)
	target := byte(escalation.TargetOrders)
	f.last = 130
	f.concludeSynth(t, f.last, f.synth(t, 2, 0x53, 101, randomTier, 0, hardReject))
	require.Equal(t, causeCount{freezeHardReject: 2, freezePenalty: 1}, f.causes(t))
	row, active := f.escalation(t)
	require.True(t, active)
	require.True(t, row.Suspended)
	require.Zero(t, row.PhaseDeadlineHeight)
	require.Equal(t, escalation.PhaseDeadlineHeight-130, row.SuspendedPhaseBlocks)
	effects := f.pendingEffects(t)
	require.Len(t, effects, 1)
	require.Nil(t, effects[0].FixedAmount)

	for i := byte(0); i < target; i++ {
		f.ends(t, 10+i, 140, row.EscalationId, pass)
	}
	row, active = f.escalation(t)
	require.True(t, active, "it does not complete meanwhile")
	require.Equal(t, uint32(target), row.ResolvedOrders)
	genesis := f.escalationGenesis(t)
	genesis.V1Consequences.MinerEscalations[0].Suspended = false
	cache := f.at(140)
	require.Error(t, f.keeper.checkEscalations(cache, genesis))

	f.last = 150
	f.withdraw(t, effects[0])
	_, active = f.escalation(t)
	require.False(t, active)
	require.Empty(t, f.causes(t))
	freeze, frozen := f.freeze(t)
	require.True(t, frozen)
	require.True(t, freeze.HadClearedCause)
	require.Empty(t, f.pendingEffects(t))
}

func (f *rcFixture) escalationGenesis(t *testing.T) types.GenesisState {
	t.Helper()
	genesis := f.freezeGenesis(t)
	require.NoError(t, f.keeper.checkEscalations(f.ctx, genesis))
	return genesis
}

// ---- orders taken during a freeze ---------------------------------------------------------

func TestFreezeInflightCap(t *testing.T) {
	f := newFreezeFixture(t, 1, func(v *types.VerificationParamsV1) { v.FreezeInflightCap = 2 })
	require.False(t, f.meta(t).Watched)
	require.NoError(t, f.keeper.addFreezeCause(f.at(int64(f.last)), f.worker, hardRejectCause(f.orders[0]), f.last))
	watched := func() uint32 {
		row, err := f.keeper.Freeze.Watched.Get(f.ctx, f.workerKey(t))
		if errIsNotFound(err) {
			return 0
		}
		require.NoError(t, err)
		return row.OpenOrders
	}
	keys := []types.TaskKey{types.NewTaskKey(rcOrderID(70)), types.NewTaskKey(rcOrderID(71))}
	for _, id := range []int{70, 71} {
		f.cloneOrder(t, rcOrderID(id))
	}
	require.Equal(t, uint32(2), watched())
	_, err := f.keeper.watchDispatch(f.at(int64(f.last)), f.workerKey(t), f.worker, f.v1Params)
	var limit *freezeLimitError
	require.ErrorAs(t, err, &limit)
	code, business := dispatchRejectionCode(err)
	require.True(t, business)
	require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WORKER_FREEZE_LIMIT, code)

	// Audited whatever the draw says.
	meta, err := f.keeper.V1.AuditMeta.Get(f.ctx, keys[0])
	require.NoError(t, err)
	require.True(t, meta.Watched && meta.FreezeAuditRequired)
	f.requireFreezeRoundTrip(t, "watched")

	require.NoError(t, f.keeper.unwatchTask(f.ctx, keys[0]))
	require.NoError(t, f.keeper.unwatchTask(f.ctx, keys[0]))
	require.Equal(t, uint32(1), watched())
	taken, err := f.keeper.watchDispatch(f.at(int64(f.last)), f.workerKey(t), f.worker, f.v1Params)
	require.NoError(t, err)
	require.True(t, taken)
	require.Equal(t, uint32(2), watched())
}

// ---- dismissal --------------------------------------------------------------------------

func (f *rcFixture) dismiss(t *testing.T, kind types.FreezeCauseKindV1, task []byte, change func(*types.MsgDismissFreezeCause)) (*types.MsgDismissFreezeCauseResponse, error) {
	t.Helper()
	freeze, _ := f.freeze(t)
	msg := &types.MsgDismissFreezeCause{
		Authority: f.v1Params.Verification.CheatReviewAuthority, Worker: f.worker, FreezeId: freeze.FreezeId, Kind: kind, TaskId: task, Reason: "mistake",
	}
	if change != nil {
		change(msg)
	}
	return f.server.DismissFreezeCause(f.at(int64(f.last)), msg)
}

func TestFreezeDismissHardReject(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	f.openEscalation(t, 1, 100)
	f.concludeSynth(t, 101, f.synth(t, 2, 0x52, 99, randomTier, 0, hardReject))
	f.last = 120
	freeze, _ := f.freeze(t)
	require.Len(t, freeze.Causes, 2)
	first, other := freeze.Causes[0].TaskId, freeze.Causes[1].TaskId
	for name, change := range map[string]func(*types.MsgDismissFreezeCause){
		"another signer":  func(m *types.MsgDismissFreezeCause) { m.Authority = f.worker },
		"another freeze":  func(m *types.MsgDismissFreezeCause) { m.FreezeId++ },
		"another order":   func(m *types.MsgDismissFreezeCause) { m.TaskId = f.origin },
		"another kind":    func(m *types.MsgDismissFreezeCause) { m.Kind = freezeEquivocation },
		"a penalty":       func(m *types.MsgDismissFreezeCause) { m.Kind = freezePenalty },
		"no order at all": func(m *types.MsgDismissFreezeCause) { m.TaskId = nil },
	} {
		_, err := f.dismiss(t, freezeHardReject, first, change)
		require.Error(t, err, name)
	}
	out, err := f.dismiss(t, freezeHardReject, first, nil)
	require.NoError(t, err)
	require.Equal(t, uint32(1), out.OpenCauses)
	escalation, active := f.escalation(t)
	require.True(t, active, "the other hard reject needs it")
	require.Equal(t, other, escalation.OriginTaskId)
	require.Equal(t, bytes32(0x52), escalation.OriginSessionId)
	// Its session is the one that is known now.
	f.concludeSynth(t, 121, f.synth(t, 3, 0x52, 110, randomTier, 0, hardReject))
	require.Empty(t, f.pendingEffects(t))
	out, err = f.dismiss(t, freezeHardReject, f.synth(t, 3, 0x52, 110, randomTier, 0, hardReject).TaskId, nil)
	require.NoError(t, err)
	require.Equal(t, uint32(1), out.OpenCauses)
	out, err = f.dismiss(t, freezeHardReject, other, nil)
	require.NoError(t, err)
	require.True(t, out.Unfrozen)
	_, active = f.escalation(t)
	require.False(t, active)
	require.Empty(t, f.hits(t))
}

// A dismissed material cause lets go of the orders its recheck holds, and of the stop.
func TestFreezeDismissMaterial(t *testing.T) {
	for name, when := range map[string]func(*rcFixture){
		"before its audit ended": func(f *rcFixture) { f.held(t) },
		"while it audits":        func(f *rcFixture) { f.auditing(t, 3) },
	} {
		t.Run(name, func(t *testing.T) {
			f := newFreezeFixture(t, 3, nil)
			when(f)
			require.NoError(t, f.keeper.noteLateMaterial(f.at(int64(f.last)), f.v1Params, f.meta(t), true, f.last))
			paused, err := f.keeper.materialPaused(f.ctx, f.workerKey(t), f.last)
			require.NoError(t, err)
			require.True(t, paused)
			rows := types.PenaltyRulesGenesisState{MaterialPauses: allValues(t, f, f.keeper.Penalty.MaterialPauses)}
			require.NoError(t, rows.Validate())
			// The window can be made shorter between two stops.
			rows.MaterialPauses[0].PreviousPauseBlocks = 1
			rows.MaterialPauses[0].PreviousRepeatUntilHeight = rows.MaterialPauses[0].RepeatUntilHeight + 1
			require.NoError(t, rows.Validate())
			rows.MaterialPauses[0].PausedHeight = 0
			require.Error(t, rows.Validate())
			out, err := f.dismiss(t, freezeMaterial, f.origin, nil)
			require.NoError(t, err)
			require.True(t, out.Unfrozen)
			paused, err = f.keeper.materialPaused(f.ctx, f.workerKey(t), f.last)
			require.NoError(t, err)
			require.False(t, paused)
			f.run(t, f.last+2)
			require.Empty(t, allValues(t, f, f.keeper.V1RC.Hold))
			require.Empty(t, f.with(t, rcOrderHeld))
		})
	}
}

func allDispatchFreezes(t *testing.T, f *dispatchFixture) []types.WorkerFreezeState {
	t.Helper()
	rows, err := collectMapValues(f.ctx, f.keeper.Freeze.Row)
	require.NoError(t, err)
	return rows
}

// newWatchedDispatchFixture is a fixture whose Worker is frozen, with freeze_inflight_cap
// open orders.
func newWatchedDispatchFixture(t *testing.T) (*dispatchFixture, types.AddrKey, types.WorkerWatchedOrdersState) {
	t.Helper()
	f := newDispatchFixtureAtHeight(t, 121, func(p *types.TaskParamsV1) {
		*p = p.WithV1Recommended(1)
		freezeOn(&p.Verification)
	})
	_, modelID := useRealSettlementHub(t, f)
	requireV1Wired(t, f.keeper)
	coverWorkerEnvClass(t, f, modelID)
	params, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	require.NoError(t, f.keeper.v1EnsurePeriodSchedule(f.ctx, params))
	worker, err := f.keeper.v1WorkerKey(f.worker)
	require.NoError(t, err)
	require.NoError(t, f.keeper.addFreezeCause(f.ctx, f.worker, types.FreezeCauseV1{Kind: freezeDispatch, TaskId: bytes32(9)}, 121))
	open := types.WorkerWatchedOrdersState{Worker: f.worker, OpenOrders: params.Verification.FreezeInflightCap}
	require.NoError(t, f.keeper.Freeze.Watched.Set(f.ctx, worker, open))
	return f, worker, open
}

// So is every order behind it in its Session, whatever code it is refused with. Without a
// full count they are only refused.
func TestFreezeInflightCapExcludesTheOrdersBehind(t *testing.T) {
	for _, tc := range []struct{ full, apart bool }{{full: true}, {full: true, apart: true}, {}, {apart: true}} {
		full, code := tc.full, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_CONFLICT
		if tc.apart {
			code = types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_STICKY_MISMATCH
		}
		f, worker, open := newWatchedDispatchFixture(t)
		if !full {
			open.OpenOrders--
			require.NoError(t, f.keeper.Freeze.Watched.Set(f.ctx, worker, open))
		}
		entries, results := f.recordRun(t, 3, !full, tc.apart)
		if full {
			require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WORKER_FREEZE_LIMIT, results[0].RejectCode)
		}
		for i := 1; i < len(entries); i++ {
			require.Equal(t, code, results[i].RejectCode)
			row, err := f.keeper.DispatchWinnerIneligible.Get(f.ctx, entries[i].Accept.DispatchTicketHash)
			if !full {
				require.ErrorIs(t, err, collections.ErrNotFound)
				continue
			}
			require.NoError(t, err)
			require.EqualValues(t, types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_FREEZE_LIMIT, row.Reason)
		}
		require.Empty(t, f.hub.roleFaults)
		watched, err := f.keeper.Freeze.Watched.Get(f.ctx, worker)
		require.NoError(t, err)
		require.Equal(t, open, watched)
		require.NoError(t, f.keeper.EnsureDispatchInvariant(f.ctx))
	}
}

// The same for one that starts a run of its own and comes too early in its Session.
func TestFreezeInflightCapExcludesAnOrderOutOfTurn(t *testing.T) {
	f, _, _ := newWatchedDispatchFixture(t)
	entry := f.entry(t, f.signedOrder(t, 1, f.delegateKey), f.hub.builders[0])
	require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_SEQUENCE_NOT_NEXT, f.recordOne(t, entry).RejectCode)
	row, err := f.keeper.DispatchWinnerIneligible.Get(f.ctx, entry.Accept.DispatchTicketHash)
	require.NoError(t, err)
	require.EqualValues(t, types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_FREEZE_LIMIT, row.Reason)
}

// A record above the cap is refused. Nobody is at fault and nobody is owed anything.
func TestFreezeInflightCapRefusesARecord(t *testing.T) {
	f, worker, open := newWatchedDispatchFixture(t)
	limit := open.OpenOrders
	entry := f.entry(t, f.signedOrder(t, 0, f.delegateKey), f.hub.builders[0])
	result := f.recordOne(t, entry)
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_REJECTED, result.Status)
	require.Equal(t, types.DispatchRejectCodeV1_DISPATCH_REJECT_CODE_V1_WORKER_FREEZE_LIMIT, result.RejectCode)
	require.Empty(t, f.hub.roleFaults)
	row, err := f.keeper.DispatchWinnerIneligible.Get(f.ctx, entry.Accept.DispatchTicketHash)
	require.NoError(t, err)
	require.Equal(t, int32(types.DispatchWinnerIneligibleReasonV1_DISPATCH_WINNER_INELIGIBLE_REASON_V1_FREEZE_LIMIT), row.Reason)
	has, err := f.keeper.TaskCore.Has(f.ctx, entry.Record.TaskId)
	require.NoError(t, err)
	require.False(t, has)
	require.NoError(t, f.keeper.EnsureDispatchInvariant(f.ctx))

	open.OpenOrders--
	require.NoError(t, f.keeper.Freeze.Watched.Set(f.ctx, worker, open))
	require.Equal(t, shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED, f.recordOne(t, entry).Status)
	open, err = f.keeper.Freeze.Watched.Get(f.ctx, worker)
	require.NoError(t, err)
	require.Equal(t, limit, open.OpenOrders)
}

// ---- two signed outputs ---------------------------------------------------------------------

// equivocate accepts evidence of two outputs for an order, as the message does once it
// has checked the signatures.
func (f *rcFixture) equivocate(t *testing.T, id []byte) {
	t.Helper()
	key, ctx := types.NewTaskKey(id), f.at(int64(f.last))
	require.NoError(t, f.keeper.recordEquivocation(ctx, f.v1Params, key, f.last))
	kind := types.WorkerEvidenceKindV1_WORKER_EVIDENCE_KIND_V1_OUTPUT_CHUNK_EQUIVOCATION
	require.NoError(t, f.keeper.WriteWorkerEvidenceReceipt(ctx, types.NewWorkerEvidenceReceiptKey(key, f.worker, kind, 0), types.WorkerEvidenceReceiptState{
		SchemaVersion: types.WorkerEvidenceSchemaVersionV1, TaskId: id, WorkerOperatorAddress: f.worker, EvidenceKind: kind,
		AcceptedInferReceiptHash: bytes32(1), EvidenceDigest: bytes32(2), FaultId: bytes32(3), AcceptedHeight: f.last,
	}))
}

// The order pays the Worker nothing, in whatever state the evidence finds it, unless it
// is paid already.
func TestFreezeEquivocalOrderIsNeverPaid(t *testing.T) {
	for name, c := range map[string]struct {
		until func(t *testing.T, f *rcFixture) []byte
		after func(t *testing.T, f *rcFixture, id []byte)
		want  types.OrderPayStatusV1
	}{
		"still audited": {
			until: func(_ *testing.T, f *rcFixture) []byte { return f.origin },
			after: func(t *testing.T, f *rcFixture, id []byte) { f.passes(t, id, c3Pass()) },
			want:  payRefunded,
		},
		"in its batch": {
			until: func(_ *testing.T, f *rcFixture) []byte { return f.orders[0] },
			want:  payRefunded,
		},
		"held by a recheck": {
			until: func(t *testing.T, f *rcFixture) []byte { f.auditing(t, 2); return f.orders[0] },
			after: func(t *testing.T, f *rcFixture, id []byte) {
				require.Equal(t, payRecheckHeld, f.pay(t, id))
				f.passes(t, id, c3Pass())
			},
			want: payRefunded,
		},
		"paid": {
			until: func(t *testing.T, f *rcFixture) []byte {
				f.passes(t, f.origin, c3Pass())
				f.settled(t)
				return f.orders[0]
			},
			want: payPaid,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFreezeFixture(t, 2, nil)
			id := c.until(t, f)
			earned := f.st.earnings[f.worker]
			f.equivocate(t, id)
			require.Equal(t, 1, f.causes(t)[freezeEquivocation])
			escalation, active := f.escalation(t)
			require.True(t, active)
			require.Equal(t, id, escalation.OriginTaskId)
			if c.after != nil {
				c.after(t, f, id)
			}
			require.Equal(t, c.want, f.pay(t, id))
			require.Equal(t, earned, f.st.earnings[f.worker])
			f.run(t, f.last+1)
		})
	}
}

// Two outputs of an order that is hard rejected as well are one offence, not two.
func TestFreezeEquivocationAndHardRejectOfOneOrder(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	f.equivocate(t, f.origin)
	f.passes(t, f.origin, c3Result{mean: 200_000, billing: types.BillingCheckVerdictV1_BILLING_CHECK_VERDICT_V1_PASSED, units: anchorOnlyGenerated})
	require.Equal(t, hardReject, f.meta(t).Conclusion)
	require.Equal(t, causeCount{freezeEquivocation: 1, freezeHardReject: 1}, f.causes(t))
	require.Empty(t, f.pendingEffects(t))
}

// A hard reject of an order older than the confirmed cheat adds no cause, but gives back
// the slot it had: the escalation could not complete once the penalty is withdrawn.
func TestFreezeEscalationGetsTheSlotOfAnOldHardRejectBack(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	escalation := f.escalate(t)
	f.last = 130
	f.concludeSynth(t, f.last, f.synth(t, 2, 0x53, 125, randomTier, 0, hardReject))
	effects := f.pendingEffects(t)
	require.Len(t, effects, 1)
	f.concludeSynth(t, 131, f.synth(t, 3, 0x54, 101, escalTier, escalation.EscalationId, hardReject))
	require.Len(t, f.pendingEffects(t), 1)
	require.Equal(t, 2, f.causes(t)[freezeHardReject])
	f.withdraw(t, effects[0])
	row, active := f.escalation(t)
	require.True(t, active)
	require.Equal(t, escalation.TargetOrders-1, row.DrawnOrders)
	_, consumed := f.drawEscalated(t, 132)
	require.True(t, consumed)
	for i := byte(0); i < byte(escalation.TargetOrders); i++ {
		f.ends(t, 10+i, 140, escalation.EscalationId, pass)
	}
	require.Empty(t, f.causes(t))
}

// An order with two signed outputs does not count for the Worker, whatever its audit says.
func TestFreezeEscalationDoesNotCountAnEquivocalOrder(t *testing.T) {
	for _, conclusion := range []types.AuditConclusionV1{pass, gray} {
		f := newFreezeFixture(t, 1, nil)
		escalation := f.escalate(t)
		f.last = 110
		meta := f.synth(t, 2, 0x51, 101, escalTier, escalation.EscalationId, conclusion)
		f.equivocate(t, meta.TaskId)
		f.concludeSynth(t, 111, meta)
		row, active := f.escalation(t)
		require.True(t, active)
		require.Zero(t, row.ResolvedOrders)
		require.Equal(t, escalation.TargetOrders-1, row.DrawnOrders)
	}
}

// The terms of an escalation are those of the day it opens.
func TestFreezeEscalationTakesTheTermsOfTheDay(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	order := f.synth(t, 1, 0x51, 90, randomTier, 0, hardReject)
	require.NoError(t, f.keeper.PinTaskParams(f.ctx, types.NewTaskKey(order.TaskId)))
	before, err := f.keeper.Params.Get(f.ctx)
	require.NoError(t, err)
	version, err := f.keeper.GetTaskParamsMeta(f.ctx)
	require.NoError(t, err)
	params := before
	params.Verification.EscalationWindowBlocks += 7
	params.Verification.EscalationExtensionsMax++
	require.NoError(t, f.keeper.writeParamsVersion(f.at(95), version, before, params))
	pinned, err := f.keeper.ParamsForTask(f.ctx, types.NewTaskKey(order.TaskId))
	require.NoError(t, err)
	require.Equal(t, before.Verification.EscalationWindowBlocks, pinned.Verification.EscalationWindowBlocks)
	f.concludeSynth(t, 100, order)
	escalation, _ := f.escalation(t)
	require.Equal(t, 100+params.Verification.EscalationWindowBlocks, escalation.PhaseDeadlineHeight)
	require.Equal(t, params.Verification.EscalationExtensionsMax, escalation.ExtensionsMax)
}

// A recheck that an outage cancelled begins again when the material is missing once more,
// also while the first one still lets go of its orders.
func TestFreezeMaterialMissingAgainAfterACancel(t *testing.T) {
	f := newFreezeFixture(t, 10, func(v *types.VerificationParamsV1) { v.RecheckUnpaidOrders = 10 })
	f.held(t)
	require.Len(t, f.with(t, rcOrderHeld), 10)
	require.NoError(t, f.keeper.v1RecheckCancel(f.at(int64(f.last)), f.origin2key(), f.last))
	require.Empty(t, f.causes(t))
	f.keeper.v1RecheckEndBlock(f.at(int64(f.last)), f.last, f.v1Params)
	_, found := f.trigger(t)
	require.True(t, found)
	require.NoError(t, f.keeper.v1RecheckTrigger(f.at(int64(f.last)), f.origin2key(), rcReasonNotRegistered, f.last))
	require.Equal(t, causeCount{freezeMaterial: 1}, f.causes(t))
	row, _ := f.trigger(t)
	require.False(t, row.OriginClosed)
	f.held(t)
	require.Len(t, f.with(t, rcOrderHeld), 10)
}

// More shared orders than one block looks at.
func TestFreezeManySharedOrders(t *testing.T) {
	f := newFreezeFixture(t, 20, func(v *types.VerificationParamsV1) { v.RecheckUnpaidOrders = 20 })
	f.held(t)
	second := f.secondRecheck(t)
	f.auditing(t, 20)
	f.endSecondOrigin(t, second)
	require.Equal(t, 8, f.waiting(t))
	f.run(t, f.last+1)
	require.Equal(t, 16, f.waiting(t))
	f.run(t, f.last+1)
	require.Equal(t, 20, f.waiting(t))
	row, err := f.keeper.V1RC.Trigger.Get(f.ctx, second)
	require.NoError(t, err)
	require.Equal(t, rcAuditing, row.Status)
	// Dismissed, it lets go of all of them from the first one on.
	_, err = f.dismiss(t, freezeMaterial, second, nil)
	require.NoError(t, err)
	f.run(t, f.last+3)
	require.Zero(t, f.waiting(t))
	require.Empty(t, allValues(t, f, f.keeper.V1RC.Hold))
	has, err := f.keeper.V1RC.Trigger.Has(f.ctx, second)
	require.NoError(t, err)
	require.False(t, has)
}

// A Worker can be frozen before the chain has recorded an order.
func TestFreezeEndsWithoutAnOutageClock(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	f.last = 20
	require.NoError(t, f.keeper.addFreezeCause(f.at(20), f.worker, types.FreezeCauseV1{Kind: freezeDispatch, TaskId: f.origin}, 20))
	require.NoError(t, f.keeper.V1.OutageClock.Remove(f.ctx))
	f.moveClock(t, f.v1Params.Verification.FreezeMinSeconds)
	require.NoError(t, f.keeper.v1EndBlock(f.at(21)))
	_, frozen := f.freeze(t)
	require.False(t, frozen)
}

// The material was late because of an outage that is only declared once it is there: the
// freeze goes with the recheck, unless reports say that the material cannot be had.
func TestOutageEndsTheFreezeOfMaterialThatCame(t *testing.T) {
	for _, reported := range []bool{false, true} {
		f := newFreezeFixture(t, 10, nil)
		opened := f.triggered(t).TriggerHeight
		require.Equal(t, causeCount{freezeMaterial: 1}, f.causes(t))
		lock, err := f.keeper.V1C2.MaterialLock.Get(f.ctx, f.origin2key())
		require.NoError(t, err)
		require.Equal(t, opened, lock.LateOpenedHeight)
		old := lock.DueHeight
		lock.Phase, lock.DueHeight = types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_LOCKED, 0
		require.NoError(t, f.keeper.v1SetMaterial(f.ctx, f.origin2key(), lock, old))
		if reported {
			row, _ := f.trigger(t)
			row.Reason = rcReasonUnreachable
			require.NoError(t, f.keeper.V1RC.Trigger.Set(f.ctx, f.origin2key(), row))
		}
		require.NoError(t, f.keeper.v1OnRetroactiveOutage(f.at(int64(opened+2)), opened, opened+2, 2))
		_, frozen := f.freeze(t)
		require.Equal(t, reported, frozen)
		row, _ := f.trigger(t)
		require.Equal(t, !reported, row.OriginClosed)
		require.False(t, row.AuditOrders)
	}
}
