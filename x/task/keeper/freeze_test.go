package keeper

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// Tests of freeze_rule 1 (freeze.go, freeze_clock.go, order_pay.go, worker_pay.go,
// freeze_genesis.go).

func freezeOn(v *types.VerificationParamsV1) {
	params := types.TaskParamsV1{Verification: *v}.WithRecommendedFreeze(v1TestAddress(0xab))
	*v = params.Verification
	v.CheatReviewAuthority = v1TestAddress(0xab)
}

// newFreezeFixture is the recheck fixture under freeze_rule 1. A block takes a second.
func newFreezeFixture(t *testing.T, n int, change func(*types.VerificationParamsV1)) *rcFixture {
	t.Helper()
	f := newRCFixture(t, n, func(v *types.VerificationParamsV1) {
		freezeOn(v)
		if change != nil {
			change(v)
		}
	})
	require.NotNil(t, f.batch(t).Created)
	return f
}

func (f *rcFixture) freeze(t *testing.T) (types.WorkerFreezeState, bool) {
	t.Helper()
	row, found, err := f.keeper.workerFreeze(f.ctx, f.workerKey(t))
	require.NoError(t, err)
	return row, found
}

func (f *rcFixture) pay(t *testing.T, id []byte) types.OrderPayStatusV1 {
	t.Helper()
	out, found, err := f.keeper.orderPay(f.ctx, types.NewTaskKey(id))
	require.NoError(t, err)
	require.True(t, found)
	return out.Status
}

func hardRejectCause(id []byte) types.FreezeCauseV1 {
	return types.FreezeCauseV1{Kind: freezeHardReject, TaskId: id}
}

func (f *rcFixture) closeCauses(t *testing.T, end types.FreezeCauseEndV1) {
	t.Helper()
	_, err := f.keeper.closeFreezeCauses(f.at(int64(f.last)), f.workerKey(t), func(types.FreezeCauseV1) bool { return true },
		freezeCauseClose{end: end}, f.last)
	require.NoError(t, err)
}

// moveClock moves the clock of the freezes by hand.
func (f *rcFixture) moveClock(t *testing.T, seconds uint64) {
	t.Helper()
	clock, err := f.keeper.Freeze.Clock.Get(f.ctx)
	if !errIsNotFound(err) {
		require.NoError(t, err)
	}
	clock.Reading.RunMs += seconds * freezeMillisecondsPerSecond
	require.NoError(t, f.keeper.Freeze.Clock.Set(f.ctx, clock))
}

// An order that nobody doubts is paid once, with its batch, through the queue of the
// Workers.
func TestFreezeRulePaysThroughTheQueue(t *testing.T) {
	f := newFreezeFixture(t, 3, nil)
	require.Equal(t, payBatchDue, f.pay(t, f.orders[0]))
	require.Equal(t, payOpen, f.pay(t, f.origin))
	f.passes(t, f.origin, c3Pass())
	f.settled(t)
	require.Equal(t, payPaid, f.pay(t, f.origin))
	require.Equal(t, 4*v1WorkerNet, f.st.earnings[f.worker])
	for _, set := range []collections.KeySet[collections.Pair[types.AddrKey, uint64]]{f.keeper.Freeze.QueuedBatch, f.keeper.Freeze.FundsBatch} {
		any, err := v1AnyRow(f.ctx, set, nil)
		require.NoError(t, err)
		require.False(t, any)
	}
	queued, err := f.keeper.Freeze.PayQueue.Has(f.ctx, f.workerKey(t))
	require.NoError(t, err)
	require.False(t, queued)
	any, err := v1AnyRow(f.ctx, f.keeper.WorkerBatchQueue, nil)
	require.NoError(t, err)
	require.False(t, any, "the queue of the batches is not used")
}

// Nothing is paid to a frozen Worker, and all of it once the freeze ends.
func TestFreezeHoldsEveryBatch(t *testing.T) {
	f := newFreezeFixture(t, 3, nil)
	f.passes(t, f.origin, c3Pass())
	require.NoError(t, f.keeper.addFreezeCause(f.at(int64(f.last)), f.worker, hardRejectCause(f.orders[0]), f.last))
	f.until(t, "the batch is not ready", func() bool { return f.batch(t).Status == batchQueued })
	f.run(t, f.last+50)
	require.Zero(t, f.st.earnings[f.worker])

	// A cause that was looked into holds the pay for freeze_min_seconds.
	f.closeCauses(t, freezeCleared)
	f.run(t, f.last+5)
	freeze, frozen := f.freeze(t)
	require.True(t, frozen)
	require.Empty(t, freeze.Causes)
	f.moveClock(t, freeze.Terms.MinSeconds)
	f.run(t, f.last+1)
	_, frozen = f.freeze(t)
	require.False(t, frozen)
	require.Equal(t, batchSettled, f.batch(t).Status, "paid in the block that ended the freeze")
	require.Equal(t, 4*v1WorkerNet, f.st.earnings[f.worker])
	any, err := f.keeper.Freeze.Carry.Has(f.ctx, f.workerKey(t))
	require.NoError(t, err)
	require.False(t, any, "nothing the freeze held is left")
}

func TestFreezeWithdrawnEndsAtOnce(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	k := f.keeper
	add := func(cause types.FreezeCauseV1) { require.NoError(t, k.addFreezeCause(f.at(20), f.worker, cause, 20)) }
	add(hardRejectCause(f.orders[0]))
	add(hardRejectCause(f.orders[0]))
	freeze, _ := f.freeze(t)
	require.Len(t, freeze.Causes, 1, "one source counts once")
	require.Equal(t, uint64(1), freeze.FreezeId)
	add(types.FreezeCauseV1{Kind: freezeMaterial, TaskId: f.origin})
	closed, err := k.closeFreezeCauses(f.at(20), f.workerKey(t), func(cause types.FreezeCauseV1) bool { return cause.Kind == freezeMaterial },
		freezeCauseClose{end: freezeWithdrawn}, 20)
	require.NoError(t, err)
	require.Equal(t, 1, closed)
	_, frozen := f.freeze(t)
	require.True(t, frozen)
	f.closeCauses(t, freezeWithdrawn)
	_, frozen = f.freeze(t)
	require.False(t, frozen)
	add(hardRejectCause(f.orders[0]))
	freeze, _ = f.freeze(t)
	require.Equal(t, uint64(2), freeze.FreezeId)
}

// New orders stop before the limit, and go on when the freeze ends.
func TestFreezeStopsDispatchNearItsLimit(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	require.NoError(t, f.keeper.addFreezeCause(f.at(int64(f.last)), f.worker, hardRejectCause(f.origin), f.last))
	stopped := func() bool { return f.st.c2.pauses[f.worker]&hubtypes.WorkerPauseReasonFreezeEnding != 0 }
	f.moveClock(t, types.RecommendedFreezeMaxSeconds-types.RecommendedFreezeStopDispatchLeadSeconds-10)
	f.run(t, f.last+1)
	require.False(t, stopped())
	f.moveClock(t, 10)
	f.run(t, f.last+1)
	require.True(t, stopped())
	f.moveClock(t, types.RecommendedFreezeStopDispatchLeadSeconds)
	f.until(t, "the freeze did not end", func() bool { _, frozen := f.freeze(t); return !frozen })
	require.False(t, stopped())
	require.Zero(t, f.st.earnings[f.worker], "the limit alone pays nobody")
}

func TestFreezeCausesOverflow(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	for i := 0; i <= types.FreezeCausesMax; i++ {
		require.NoError(t, f.keeper.addFreezeCause(f.at(20), f.worker, hardRejectCause(bytes32(byte(i+1))), 20))
	}
	freeze, _ := f.freeze(t)
	require.Len(t, freeze.Causes, types.FreezeCausesMax)
	require.True(t, freeze.CausesOverflowed)
	f.closeCauses(t, freezeWithdrawn)
	_, frozen := f.freeze(t)
	require.True(t, frozen, "a cause that was not listed cannot be closed")
}

// A failed payment takes the Worker out of the queue for a while and pays nothing twice.
func TestFreezeRulePaymentRetry(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	f.passes(t, f.origin, c3Pass())
	f.until(t, "nearly there", func() bool { return f.batch(t).Status == batchPublishing })
	account := f.bank.module(shared.TaskChallengeEffectModuleName)
	f.bank.fund(shared.TaskChallengeEffectModuleName, -account)
	f.total -= account
	f.until(t, "the batch is not ready", func() bool { return f.batch(t).Status == batchQueued })
	at, err := f.keeper.Freeze.PayRetry.Get(f.ctx, f.workerKey(t))
	require.NoError(t, err)
	require.Greater(t, at, f.last)
	require.Zero(t, f.st.earnings[f.worker])
	f.bank.fund(shared.TaskChallengeEffectModuleName, account)
	f.total += account
	f.requireFreezeRoundTrip(t, "waiting for a retry")
	f.settled(t)
	require.Equal(t, 3*v1WorkerNet, f.st.earnings[f.worker])
	has, err := f.keeper.V1C2.DeadlineRetry.Has(f.ctx, payRetryKey(f.workerKey(t)))
	require.NoError(t, err)
	require.False(t, has)
}

func TestFreezeClock(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	start := time.Unix(1_800_000_000, 0)
	tick := func(at time.Duration) types.FreezeClockReadingV1 {
		require.NoError(t, f.keeper.tickFreezeClock(sdk.UnwrapSDKContext(f.ctx).WithBlockTime(start.Add(at))))
		clock, err := f.keeper.Freeze.Clock.Get(f.ctx)
		require.NoError(t, err)
		return clock.Reading
	}
	require.NoError(t, f.keeper.Freeze.Clock.Remove(f.ctx))
	require.Zero(t, tick(0))
	require.Equal(t, uint64(1_500), tick(1_500*time.Millisecond).RunMs)
	require.Equal(t, uint64(61_500), tick(61_500*time.Millisecond).RunMs)
	require.Equal(t, uint64(61_500), tick(122*time.Second).RunMs, "a halt does not count at all")
	require.Equal(t, uint64(61_500), tick(100*time.Second).RunMs, "the clock never goes back")
	require.Equal(t, uint64(62_500), tick(101*time.Second).RunMs)

	outage, _, err := f.keeper.v1Clock(f.ctx)
	require.NoError(t, err)
	outage.AutoOutageActive = true
	require.NoError(t, f.keeper.V1.OutageClock.Set(f.ctx, outage))
	require.Equal(t, types.FreezeClockReadingV1{RunMs: 72_500, OutageMs: 10_000}, tick(111*time.Second))

	from := types.FreezeClockReadingV1{RunMs: 1_000}
	to := types.FreezeClockReadingV1{RunMs: 101_000, OutageMs: 60_000}
	require.Equal(t, uint64(40_000), freezeClockSpan(from, to, 1_000))
	require.Equal(t, uint64(90_000), freezeClockSpan(from, to, 10), "only so much of an outage is credited")
}

// ---- export and import --------------------------------------------------------------------

// freezeRows is what the stores of the freeze hold, derived rows included.
func (f *rcFixture) freezeRows(t *testing.T) map[string]any {
	t.Helper()
	s, out := f.keeper.Freeze, make(map[string]any)
	numberWorker := func(set collections.KeySet[collections.Pair[uint64, types.AddrKey]]) any { return allKeys(t, f, set) }
	workerTask := func(set collections.KeySet[collections.Pair[types.AddrKey, types.Hash32Key]]) any {
		return allKeys(t, f, set)
	}
	workerPeriod := func(set collections.KeySet[collections.Pair[types.AddrKey, uint64]]) any { return allKeys(t, f, set) }
	out["freezes"] = allValues(t, f, s.Row)
	out["carry"] = allValues(t, f, s.Carry)
	out["watched"] = allValues(t, f, s.Watched)
	out["queue"] = allValues(t, f, s.PayQueue)
	out["order"] = numberWorker(s.PayOrder)
	out["retry"] = allValues(t, f, s.PayRetry)
	out["retry_due"] = numberWorker(s.PayRetryDue)
	out["held"] = allValues(t, f, s.HeldPay)
	out["held_by_worker"] = workerTask(s.HeldPayByWorker)
	out["late"] = workerTask(s.LateDue)
	out["funds"] = workerPeriod(s.FundsBatch)
	out["queued"] = workerPeriod(s.QueuedBatch)
	out["owed"] = allValues(t, f, s.RefundOwed)
	out["owed_due"] = allKeys(t, f, s.RefundOwedDue)
	out["released"] = workerTask(s.Released)
	out["pay_age"] = allKeys(t, f, s.PayAge)
	out["detached"] = allKeys(t, f, s.Detached)
	out["sweep_work"] = allKeys(t, f, s.SweepWork)
	out["reviews"] = allValues(t, f, s.Review)
	out["review_orders"] = allValues(t, f, s.ReviewOrder)
	out["review_worker"] = workerPeriod(s.WorkerReview)
	out["review_open"] = workerPeriod(s.OpenReview)
	out["review_wake"] = allKeys(t, f, s.ReviewWake)
	out["review_wake_at"] = allValues(t, f, s.ReviewWakeAt)
	out["review_due"] = allKeys(t, f, s.ReviewDue)
	out["forfeits"] = allValues(t, f, s.Forfeit)
	out["forfeited_through"] = allValues(t, f, s.ForfeitedThrough)
	return out
}

func allValues[K, V any](t *testing.T, f *rcFixture, m collections.Map[K, V]) []V {
	t.Helper()
	values, err := collectMapValues(f.ctx, m)
	require.NoError(t, err)
	return values
}

func allKeys[K any](t *testing.T, f *rcFixture, set collections.KeySet[K]) []string {
	t.Helper()
	var out []string
	require.NoError(t, set.Walk(f.ctx, nil, func(key K) (bool, error) {
		out = append(out, set.KeyCodec().Stringify(key))
		return false, nil
	}))
	return out
}

func (f *rcFixture) freezeGenesis(t *testing.T) types.GenesisState {
	t.Helper()
	genesis := types.GenesisState{Params: f.v1Params, V1Consequences: &types.V1ConsequenceGenesisState{}}
	require.NoError(t, f.keeper.exportFreezeGenesis(f.ctx, &genesis))
	var err error
	genesis.WorkerBatches = allValues(t, f, f.keeper.WorkerBatch)
	genesis.WorkerBatchTasks = allValues(t, f, f.keeper.WorkerBatchTask)
	genesis.TaskAuditMetas = allValues(t, f, f.keeper.V1.AuditMeta)
	genesis.V1Consequences.MinerEscalations = allValues(t, f, f.keeper.V1C2.Escalation)
	genesis.V1Consequences.MinerSporadicHits = allValues(t, f, f.keeper.V1C2.SporadicHits)
	genesis.V1Consequences.PendingCheatEffects, err = collectMapValues(f.ctx, f.keeper.V1C2.PendingEffect)
	require.NoError(t, err)
	return genesis
}

func (f *rcFixture) clearFreeze(t *testing.T) {
	t.Helper()
	s := f.keeper.Freeze
	require.NoError(t, s.Clock.Remove(f.ctx))
	require.NoError(t, s.NextID.Remove(f.ctx))
	require.NoError(t, s.NextPay.Remove(f.ctx))
	for _, store := range []interface {
		Clear(context.Context, collections.Ranger[types.AddrKey]) error
	}{s.Row, s.Carry, s.WakeAt, s.Watched, s.PayQueue, s.Forfeit, s.ForfeitedThrough} {
		require.NoError(t, store.Clear(f.ctx, nil))
	}
	require.NoError(t, s.Wake.Clear(f.ctx, nil))
	require.NoError(t, s.PayOrder.Clear(f.ctx, nil))
	require.NoError(t, s.HeldPay.Clear(f.ctx, nil))
	require.NoError(t, s.HeldPayByWorker.Clear(f.ctx, nil))
	require.NoError(t, s.LateDue.Clear(f.ctx, nil))
	require.NoError(t, s.RefundOwed.Clear(f.ctx, nil))
	require.NoError(t, s.RefundOwedDue.Clear(f.ctx, nil))
	require.NoError(t, s.LastSwept.Remove(f.ctx))
	require.NoError(t, s.NextCase.Remove(f.ctx))
	for _, clear := range []func() error{
		func() error { return s.Released.Clear(f.ctx, nil) }, func() error { return s.PayAge.Clear(f.ctx, nil) },
		func() error { return s.Detached.Clear(f.ctx, nil) }, func() error { return s.SweepWork.Clear(f.ctx, nil) },
		func() error { return s.Review.Clear(f.ctx, nil) }, func() error { return s.ReviewOrder.Clear(f.ctx, nil) },
		func() error { return s.WorkerReview.Clear(f.ctx, nil) }, func() error { return s.OpenReview.Clear(f.ctx, nil) },
		func() error { return s.ReviewWake.Clear(f.ctx, nil) }, func() error { return s.ReviewWakeAt.Clear(f.ctx, nil) },
		func() error { return s.ReviewDue.Clear(f.ctx, nil) },
	} {
		require.NoError(t, clear())
	}
}

// requireFreezeRoundTrip exports the freeze, imports it into emptied stores and
// compares every row.
func (f *rcFixture) requireFreezeRoundTrip(t *testing.T, step string) types.GenesisState {
	t.Helper()
	genesis, want := f.freezeGenesis(t), f.freezeRows(t)
	require.NoError(t, f.keeper.exportV1RecheckGenesis(f.ctx, &genesis), step)
	// Orders made up by a test are not listed by their number.
	listed := func() []string {
		return slices.DeleteFunc(f.recheckIndexes(t), func(row string) bool { return strings.HasPrefix(row, "seq ") })
	}
	rechecks := listed()
	f.clearRecheck(t)
	require.NoError(t, f.keeper.initV1RecheckGenesis(f.ctx, genesis), step)
	require.Equal(t, rechecks, listed(), step)
	require.NoError(t, types.ValidateFreezeGenesis(genesis), step)
	f.clearFreeze(t)
	require.NoError(t, f.keeper.initFreezeGenesis(f.ctx, genesis), step)
	require.Equal(t, want, f.freezeRows(t), step)
	return genesis
}

func TestFreezeGenesis(t *testing.T) {
	f := newFreezeFixture(t, 3, nil)
	f.requireFreezeRoundTrip(t, "open")
	require.NoError(t, f.keeper.addFreezeCause(f.at(int64(f.last)), f.worker, hardRejectCause(f.origin), f.last))
	f.moveClock(t, types.RecommendedFreezeMaxSeconds-types.RecommendedFreezeStopDispatchLeadSeconds)
	f.run(t, f.last+1)
	genesis := f.requireFreezeRoundTrip(t, "frozen, no new orders")

	bad := func(name string, change func(*types.GenesisState)) {
		t.Helper()
		copied := genesis
		rows := *genesis.Freeze
		rows.Freezes = append([]types.WorkerFreezeState(nil), rows.Freezes...)
		copied.Freeze = &rows
		copied.WorkerBatches = append([]types.WorkerBatchState(nil), genesis.WorkerBatches...)
		copied.WorkerBatchTasks = append([]types.WorkerBatchTaskState(nil), genesis.WorkerBatchTasks...)
		change(&copied)
		if types.ValidateFreezeGenesis(copied) != nil {
			return
		}
		cache, _ := sdk.UnwrapSDKContext(f.ctx).CacheContext()
		require.Error(t, f.keeper.initFreezeGenesis(cache, copied), name)
	}
	bad("the rule is off", func(gs *types.GenesisState) { gs.Params.Verification.FreezeRule = 0 })
	bad("a number is used twice", func(gs *types.GenesisState) { gs.Freeze.NextFreezeId = 1 })
	bad("no cause", func(gs *types.GenesisState) { gs.Freeze.Freezes[0].Causes = nil })
	bad("the stop of dispatch", func(gs *types.GenesisState) { gs.Freeze.Freezes[0].DispatchStopped = false })
	bad("frozen and queued", func(gs *types.GenesisState) {
		gs.Freeze.PayQueue, gs.Freeze.NextPaySequence = []types.WorkerPayQueueState{{Worker: f.worker, Sequence: 1}}, 2
	})
	bad("it sorts orders without an end", func(gs *types.GenesisState) {
		gs.Freeze.Freezes[0].Phase = types.FreezePhaseV1_FREEZE_PHASE_V1_EXPIRING
	})
	bad("a review without orders", func(gs *types.GenesisState) {
		gs.Freeze.NextCaseId, gs.Freeze.ReviewCases = 2, []types.SettlementReviewCaseState{{CaseId: 1, Kind: settlementReview, Worker: f.worker, Status: reviewOpen}}
	})
	bad("the sum of a batch", func(gs *types.GenesisState) { gs.WorkerBatches[0].WorkerDue = shared.NewAmount(1) })
	bad("a batch of the other rule", func(gs *types.GenesisState) { gs.WorkerBatches[0].Created = nil })
	bad("an order of the other rule", func(gs *types.GenesisState) { gs.WorkerBatchTasks[0].PayStatus = payUnset })
	bad("an owed refund without funds", func(gs *types.GenesisState) {
		gs.Freeze.RefundsOwed = []types.RefundOwedState{{
			TaskId: f.origin, SessionId: bytes32(1), Amount: shared.NewAmount(1 << 50), Failures: 1, NextAttemptHeight: 1,
			RefundTarget: types.SessionRefundTargetV1{
				Kind: types.SessionRefundKindV1_SESSION_REFUND_KIND_V1_ACCOUNT, Destination: &types.SessionRefundTargetV1_AccountAddress{AccountAddress: f.worker},
			},
		}}
	})

	f.closeCauses(t, freezeWithdrawn)
	f.passes(t, f.origin, c3Pass())
	f.requireFreezeRoundTrip(t, "let go")
	f.settled(t)
	f.requireFreezeRoundTrip(t, "paid")
}

// A chain under freeze_rule 0 has no row of the other rule.
func TestFreezeOffWritesNothing(t *testing.T) {
	f := newRCFixture(t, 2, nil)
	f.passes(t, f.origin, c3Pass())
	f.settled(t)
	require.Nil(t, f.batch(t).Created)
	for name, rows := range f.freezeRows(t) {
		require.Empty(t, rows, name)
	}
	genesis := f.freezeGenesis(t)
	require.Nil(t, genesis.Freeze)
	require.NoError(t, types.ValidateFreezeGenesis(genesis))
	has, err := f.keeper.Freeze.Clock.Has(f.ctx)
	require.NoError(t, err)
	require.False(t, has)
}
