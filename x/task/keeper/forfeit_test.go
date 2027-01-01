package keeper

import (
	"fmt"
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// Tests of the execution of a penalty under freeze_rule 1 (forfeit.go).

func (f *rcFixture) forfeit(t *testing.T) (types.WorkerForfeitState, bool) {
	t.Helper()
	row, err := f.keeper.Freeze.Forfeit.Get(f.ctx, f.workerKey(t))
	if errIsNotFound(err) {
		return row, false
	}
	require.NoError(t, err)
	return row, true
}

// starts runs up to the block that starts the execution of a penalty.
func (f *rcFixture) starts(t *testing.T, effect types.PendingCheatEffectState) {
	t.Helper()
	f.run(t, effect.ExecuteAtHeight-1)
	_, found := f.forfeit(t)
	require.False(t, found)
	f.until(t, "the penalty did not start", func() bool {
		f.run(t, f.last+1)
		_, found := f.forfeit(t)
		return found || len(f.pendingEffects(t)) == 0
	})
}

// rush has a penalty begin with the next block.
func (f *rcFixture) rush(t *testing.T, effect types.PendingCheatEffectState) types.PendingCheatEffectState {
	t.Helper()
	require.NoError(t, f.keeper.V1C2.PendingEffectDue.Remove(f.ctx, collections.Join(penaltyDueAt(effect), effect.EffectId)))
	effect.ExecuteAtHeight, effect.NextAttemptHeight = f.last+1, 0
	require.NoError(t, f.keeper.V1C2.PendingEffect.Set(f.ctx, effect.EffectId, effect))
	require.NoError(t, f.keeper.V1C2.PendingEffectDue.Set(f.ctx, collections.Join(effect.ExecuteAtHeight, effect.EffectId)))
	return effect
}

// executed runs until no penalty is pending. Every state on the way is one that a chain can
// export and import.
func (f *rcFixture) executed(t *testing.T) {
	t.Helper()
	for i := 0; len(f.pendingEffects(t)) != 0; i++ {
		require.Less(t, i, 2_000, "the penalty was not executed")
		f.requireFreezeRoundTrip(t, fmt.Sprint("height ", f.last))
		f.run(t, f.last+1)
	}
	f.requireFreezeRoundTrip(t, "executed")
}

func (f *rcFixture) resolvePenalty(id uint64, action types.PendingCheatResolutionActionV1) error {
	return f.resolvePenaltyAt(id, action, f.last)
}

func (f *rcFixture) resolvePenaltyAt(id uint64, action types.PendingCheatResolutionActionV1, height uint64) error {
	_, err := f.server.ResolvePendingCheatEffect(f.at(int64(height)), &types.MsgResolvePendingCheatEffect{
		EffectIds: []uint64{id}, Action: action, Reason: "review", Authority: f.authority,
	})
	return err
}

// advance records what the audit pool paid for the audits of a period.
func (f *rcFixture) advance(t *testing.T, period, amount uint64) {
	t.Helper()
	require.NoError(t, f.keeper.V1C2.AuditSubsidy.Set(f.ctx, collections.Join(f.workerKey(t), period), types.WorkerPeriodAuditSubsidyState{
		Worker: f.worker, Period: period, PoolSubsidyPaid: shared.NewAmount(amount), PoolSubsidyReimbursed: shared.NewAmount(0),
	}))
}

func (f *rcFixture) stillOwed(t *testing.T, period uint64) uint64 {
	t.Helper()
	_, owed, err := f.keeper.openAdvances(f.ctx, f.workerKey(t), period, period)
	require.NoError(t, err)
	return owed
}

// poolWorth is what the audit pool holds, less the fees it still owes.
func (f *rcFixture) poolWorth(t *testing.T) int64 {
	t.Helper()
	_, balance, arrears, err := f.keeper.v1PoolLedger(f.ctx)
	require.NoError(t, err)
	require.Equal(t, int64(balance), f.bank.module(types.AuditPoolModuleName))
	return int64(balance) - int64(arrears)
}

func slowSweep(v *types.VerificationParamsV1) { v.FreezeSweepOrdersPerBlock = 4 }

// Every unpaid order is forfeited, the pool is repaid first, then the bond is slashed.
func TestPenaltyForfeitsEveryOrder(t *testing.T) {
	f := newFreezeFixture(t, 6, slowSweep)
	f.passes(t, f.origin, c3Pass())
	f.advance(t, 0, v1WorkerNet+v1WorkerNet/2)
	pool, fund := f.poolWorth(t), f.st.c2.securityFund
	effect := f.cheat(t, f.orders[0])
	require.ErrorContains(t, f.resolvePenalty(effect.EffectId, types.PendingCheatResolutionActionV1_PENDING_CHEAT_RESOLUTION_ACTION_V1_APPLY), "not due before")

	f.starts(t, effect)
	row, found := f.forfeit(t)
	require.True(t, found, "a block does four orders")
	require.Equal(t, effect.EffectId, row.EffectId)
	require.True(t, f.st.c2.tombstoned[f.worker], "the Worker is out from the start")
	require.Empty(t, f.st.c2.penalties, "the bond comes last")
	_, frozen := f.freeze(t)
	require.False(t, frozen)
	for _, action := range []types.PendingCheatResolutionActionV1{1, 2, 3, 4} {
		require.Error(t, f.resolvePenalty(effect.EffectId, action), "%s", action)
	}
	f.executed(t)
	for _, id := range append([][]byte{f.origin}, f.orders...) {
		require.Equal(t, payForfeited, f.pay(t, id))
	}
	require.Zero(t, f.st.earnings[f.worker])
	require.Zero(t, f.stillOwed(t, 0))
	require.Equal(t, int64(v1WorkerNet+v1WorkerNet/2), f.poolWorth(t)-pool, "the pool pays the fees it owes with what it is repaid")
	require.Len(t, f.st.c2.penalties, 1)
	require.GreaterOrEqual(t, f.st.c2.securityFund-fund, 5*v1WorkerNet+v1WorkerNet/2)
	require.Zero(t, f.bank.module(shared.TaskChallengeEffectModuleName))
	out, err := NewQueryServerImpl(f.keeper).WorkerFreeze(f.ctx, &types.QueryWorkerFreezeRequest{Worker: f.worker})
	require.NoError(t, err)
	require.Nil(t, out.Forfeit)
	require.Equal(t, effect.ConfirmedHeight, out.ForfeitedThroughHeight)
	f.run(t, f.last+300)
	require.Zero(t, f.st.earnings[f.worker])
}

// An order that is audited when the penalty starts is refunded when it is bad, and
// forfeited otherwise.
func TestPenaltyWaitsForAnAudit(t *testing.T) {
	for name, test := range map[string]struct {
		found c3Result
		want  types.OrderPayStatusV1
	}{"good": {c3Pass(), payForfeited}, "bad": {hardFail(), payRefunded}} {
		t.Run(name, func(t *testing.T) {
			f := newFreezeFixture(t, 2, nil)
			f.on(f.origin, func() { require.Equal(t, applied, f.attest(t, f.last, 0xa1, false)) })
			effect := f.cheat(t, f.orders[0])
			effect.ExecuteAtHeight = f.last + 1
			require.NoError(t, f.keeper.V1C2.PendingEffect.Set(f.ctx, effect.EffectId, effect))
			require.NoError(t, f.keeper.V1C2.PendingEffectDue.Set(f.ctx, collections.Join(effect.ExecuteAtHeight, effect.EffectId)))
			f.starts(t, effect)
			require.Equal(t, payOpen, f.pay(t, f.origin))
			require.Equal(t, payForfeited, f.pay(t, f.orders[1]))
			f.judged(t, f.origin, test.found)
			require.Equal(t, test.want, f.pay(t, f.origin))
			f.executed(t)
			require.Zero(t, f.st.earnings[f.worker])
			require.Zero(t, f.bank.module(shared.TaskChallengeEffectModuleName))
		})
	}
}

// Only what was dispatched up to the confirmation is covered.
func TestPenaltyLeavesLaterOrders(t *testing.T) {
	f := newFreezeFixture(t, 3, func(v *types.VerificationParamsV1) { v.CheatTombstoneAt = 3 })
	f.passes(t, f.origin, c3Pass())
	effect := f.cheat(t, f.orders[0])
	f.changeMeta(t, f.orders[2], func(meta *types.TaskAuditMetaState) { meta.RecordHeight = effect.ConfirmedHeight + 1 })
	f.starts(t, effect)
	require.False(t, f.st.c2.tombstoned[f.worker])
	f.executed(t)
	require.Equal(t, payForfeited, f.pay(t, f.orders[1]))
	f.allFinal(t)
	require.Equal(t, payPaid, f.pay(t, f.orders[2]))
	require.Equal(t, v1WorkerNet, f.st.earnings[f.worker])
}

// The orders of a review case go with the penalty, unless they are decided and carried out
// or nobody but the Worker says what they cost.
func TestPenaltyTakesOverAReview(t *testing.T) {
	f := newFreezeFixture(t, 4, slowSweep)
	f.freezeNow(t)
	f.passes(t, f.origin, c3Pass())
	f.expire(t)
	f.decide(t, reviewPay, f.orders[0])
	f.until(t, "not paid", func() bool { return f.pay(t, f.orders[0]) == payPaid })
	f.decide(t, reviewRefund, f.orders[1])
	f.run(t, f.last+3)
	effect := f.cheat(t, f.orders[2])
	f.starts(t, effect)
	require.Equal(t, effect.EffectId, f.review(t, 1).PenaltyEffectId)
	_, err := f.tryResolve(nil, reviewPay, f.orders[3])
	require.Error(t, err, "the reviewers decide nothing more")
	f.executed(t)
	require.Equal(t, payPaid, f.pay(t, f.orders[0]))
	require.Equal(t, payRefunded, f.pay(t, f.orders[1]))
	require.Equal(t, payForfeited, f.pay(t, f.orders[2]))
	require.Equal(t, payForfeited, f.pay(t, f.orders[3]))
	require.Equal(t, reviewClosed, f.review(t, 1).Status)
	require.Equal(t, reviewByPenalty, f.reviewOrder(t, f.orders[3]).Source)
}

func TestPenaltyTakesOverADecisionOnTheRest(t *testing.T) {
	for decision, want := range map[types.SettlementReviewDecisionV1]types.OrderPayStatusV1{
		reviewPay: payForfeited, reviewRefund: payRefunded, reviewForfeit: payForfeited,
	} {
		t.Run(decision.String(), func(t *testing.T) {
			f := newFreezeFixture(t, 3, slowSweep)
			f.freezeNow(t)
			f.expire(t)
			effect := f.cheat(t, f.orders[0])
			f.run(t, effect.ExecuteAtHeight-1)
			f.decide(t, decision)
			require.NoError(t, f.keeper.duePenalty(f.at(int64(f.last)), f.pendingEffects(t)[0], f.v1Params, f.last))
			require.NoError(t, f.keeper.duePenalty(f.at(int64(f.last)), f.pendingEffects(t)[0], f.v1Params, f.last), "a second look changes nothing")
			f.requireFreezeRoundTrip(t, "taken over")
			f.executed(t)
			require.Equal(t, want, f.pay(t, f.orders[2]))
		})
	}
}

// An unsettled order that only waits for the billing check is refunded.
func TestPenaltyRefundsAnUnprovenOrder(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	f.freezeNow(t)
	f.expire(t)
	f.unproven(t, f.origin)
	f.auditTimesOut(t)
	f.starts(t, f.cheat(t, f.orders[0]))
	f.executed(t)
	require.Equal(t, payForfeited, f.pay(t, f.orders[1]))
	require.True(t, types.OrderPayFinal(f.pay(t, f.origin)))
	require.NotEqual(t, payPaid, f.pay(t, f.origin))
	require.Zero(t, f.bank.module(shared.TaskChallengeEffectModuleName))
}

// Orders that a recheck holds are forfeited, but for the one it is auditing.
func TestPenaltyDuringARecheck(t *testing.T) {
	f := newFreezeFixture(t, 3, func(v *types.VerificationParamsV1) { v.RecheckUnpaidOrders = 2 })
	f.auditing(t, 2)
	audited := f.with(t, rcOrderAuditing)
	effect := f.cheat(t, f.orders[0])
	require.NoError(t, f.keeper.V1C2.PendingEffectDue.Remove(f.ctx, collections.Join(effect.ExecuteAtHeight, effect.EffectId)))
	require.NoError(t, f.keeper.duePenalty(f.at(int64(f.last)), effect, f.v1Params, f.last))
	f.requireFreezeRoundTrip(t, "started")
	f.passes(t, audited[0], hardFail())
	f.passes(t, audited[1], c3Pass())
	f.executed(t)
	f.until(t, "the recheck did not end", func() bool { _, found := f.trigger(t); return !found && len(f.with(t, rcOrderAuditing)) == 0 })
	f.allFinal(t)
	require.Equal(t, payRefunded, f.pay(t, audited[0]))
	require.Equal(t, payForfeited, f.pay(t, audited[1]))
	require.Zero(t, f.st.earnings[f.worker])
}

// A second penalty that is confirmed while the first one is executed has its turn after it,
// and an order that both cover is forfeited once.
func TestTwoPenaltiesOfAWorker(t *testing.T) {
	f := newFreezeFixture(t, 6, func(v *types.VerificationParamsV1) { slowSweep(v); v.CheatTombstoneAt = 3 })
	f.passes(t, f.origin, c3Pass())
	first := f.cheat(t, f.orders[0])
	f.starts(t, first)
	require.NoError(t, f.keeper.v1ConfirmCheat(f.at(int64(f.last)), f.v1Params, f.worker, f.modelID, 0, types.NewTaskKey(f.orders[1]), f.last))
	second := f.pendingEffects(t)[1]
	require.Equal(t, uint32(2), second.Tier)
	require.NoError(t, f.keeper.V1C2.PendingEffectDue.Remove(f.ctx, collections.Join(second.ExecuteAtHeight, second.EffectId)))
	require.NoError(t, f.keeper.duePenalty(f.at(int64(f.last)), second, f.v1Params, f.last))
	row, _ := f.forfeit(t)
	require.Equal(t, first.EffectId, row.EffectId, "one at a time")
	f.executed(t)
	require.Len(t, f.st.c2.penalties, 2)
	require.Equal(t, 7*v1WorkerNet, f.batchForfeited(t))
	require.Zero(t, f.bank.module(shared.TaskChallengeEffectModuleName))
	through, err := f.keeper.Freeze.ForfeitedThrough.Get(f.ctx, f.workerKey(t))
	require.NoError(t, err)
	require.Len(t, through.Ranges, 2)
}

// A slash that fails is tried again; when the time of the penalty is over, the bond is let
// go of and what was forfeited stays so.
func TestPenaltyWhoseSlashFails(t *testing.T) {
	account := int64(0)
	bond := func(f *rcFixture, sign int64) {
		if sign < 0 {
			account = f.bank.module(hubtypes.ServiceBondModuleName)
			require.NotZero(t, account)
		}
		f.bank.fund(hubtypes.ServiceBondModuleName, sign*account)
		f.total += sign * account
	}
	for _, repaired := range []bool{true, false} {
		t.Run(fmt.Sprint("repaired ", repaired), func(t *testing.T) {
			f := newFreezeFixture(t, 2, nil)
			f.passes(t, f.origin, c3Pass())
			effect := f.cheat(t, f.orders[0])
			f.run(t, effect.ExecuteAtHeight-1)
			bond(f, -1)
			f.until(t, "the slash did not fail", func() bool {
				effects := f.pendingEffects(t)
				return len(effects) == 1 && effects[0].ExecutionFailures != 0
			})
			require.Equal(t, payForfeited, f.pay(t, f.orders[1]))
			f.requireFreezeRoundTrip(t, "failed")
			if repaired {
				bond(f, 1)
				f.executed(t)
				require.Len(t, f.st.c2.penalties, 1)
				return
			}
			failed := f.pendingEffects(t)[0]
			end := v1WaitEnd(failed, f.v1Params.Verification)
			require.NoError(t, f.keeper.endPenaltyWait(f.at(int64(end)), failed, end))
			require.Empty(t, f.pendingEffects(t))
			require.Empty(t, f.st.c2.penalties)
			_, running := f.forfeit(t)
			require.False(t, running)
			bond(f, 1)
			f.requireFreezeRoundTrip(t, "given up")
		})
	}
}

// A penalty that the brake or a failure keeps from its execution is withdrawn in the end.
func TestPenaltyThatDoesNotStartIsWithdrawn(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	f.passes(t, f.origin, c3Pass())
	effect := f.cheat(t, f.orders[0])
	require.NoError(t, f.keeper.penaltyFailed(f.at(int64(f.last)), f.v1Params.Verification, effect, f.last))
	waiting := f.pendingEffects(t)[0]
	require.Error(t, f.resolvePenalty(effect.EffectId, types.PendingCheatResolutionActionV1_PENDING_CHEAT_RESOLUTION_ACTION_V1_EXTEND), "only a hold can be extended")
	end := v1WaitEnd(waiting, f.v1Params.Verification)
	require.Equal(t, f.last+f.v1Params.Verification.PenaltyLockMaxBlocks, end)
	require.NoError(t, f.keeper.endPenaltyWait(f.at(int64(end)), waiting, end))
	require.Empty(t, f.pendingEffects(t))
	f.allFinal(t)
	require.Equal(t, 3*v1WorkerNet, f.st.earnings[f.worker])
}

// An order that keeps failing holds the bond up no longer than penalty_lock_max_blocks. It
// stays covered and is forfeited when it can be, also after an import.
func TestPenaltyWithAnOrderThatFails(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	f.passes(t, f.origin, c3Pass())
	effect := f.cheat(t, f.orders[0])
	f.run(t, effect.ExecuteAtHeight-1)
	key := types.NewTaskKey(f.orders[1])
	member, err := f.keeper.WorkerBatchTask.Get(f.ctx, key)
	require.NoError(t, err)
	broken := member
	broken.WorkerNet = shared.NewAmount(1 << 50)
	require.NoError(t, f.keeper.WorkerBatchTask.Set(f.ctx, key, broken))
	for i := 0; i < 20; i++ {
		f.last++
		ctx := f.at(int64(f.last))
		if _, running := f.forfeit(t); !running {
			require.NoError(t, f.keeper.duePenalty(ctx, f.pendingEffects(t)[0], f.v1Params, f.last))
		}
		require.NoError(t, f.keeper.sweepFrozenOrders(ctx, f.last, 100))
	}
	row, running := f.forfeit(t)
	require.True(t, running)
	require.Equal(t, forfeitOrders, row.Phase, "the bond waits for the order")
	require.Equal(t, sweepCaseOrders, row.Cursor.Stage)
	require.Equal(t, payForfeited, f.pay(t, f.orders[0]))

	waiting := f.pendingEffects(t)[0]
	end := v1WaitEnd(waiting, f.v1Params.Verification)
	require.NoError(t, f.keeper.endPenaltyWait(f.at(int64(end)), waiting, end))
	require.Empty(t, f.pendingEffects(t), "it does not wait for the order any longer")
	require.Len(t, f.st.c2.penalties, 1, "and the bond is slashed")
	require.True(t, f.st.c2.penalties[0].KeepEarnings)
	require.NoError(t, f.keeper.WorkerBatchTask.Set(f.ctx, key, member))
	failed := func() bool {
		any, err := f.keeper.sortFailures(f.ctx, f.workerKey(t), forfeitSweep)
		require.NoError(t, err)
		return any
	}
	require.True(t, failed())
	require.NoError(t, f.keeper.Freeze.SortFailed.Clear(f.ctx, nil))
	f.requireFreezeRoundTrip(t, "given up")
	require.True(t, failed(), "the import finds it again")
	f.allFinal(t)
	require.False(t, failed())
	require.Equal(t, payForfeited, f.pay(t, f.orders[1]))
	require.Zero(t, f.st.earnings[f.worker])
}

// An order that a recheck holds, and that two outputs were shown for, is refunded.
func TestPenaltyRefundsAnEquivocalOrderInARecheck(t *testing.T) {
	f := newFreezeFixture(t, 3, nil)
	f.held(t)
	effect := f.cheat(t, f.origin)
	id := f.orders[0]
	f.equivocate(t, id)
	require.Equal(t, payRecheckHeld, f.pay(t, id))
	require.NoError(t, f.keeper.V1C2.PendingEffectDue.Clear(f.ctx, nil))
	require.NoError(t, f.keeper.duePenalty(f.at(int64(f.last)), effect, f.v1Params, f.last))
	require.NoError(t, f.keeper.sweepFrozenOrders(f.at(int64(f.last)), f.last, 100))
	require.Equal(t, payRefunded, f.pay(t, id))
	require.Equal(t, payForfeited, f.pay(t, f.orders[1]))
	f.executed(t)
	f.passes(t, f.origin, c3Pass())
	f.recheckGone(t)
	f.allFinal(t)
	require.Zero(t, f.st.earnings[f.worker])
}

// What the pool advanced stays on record while an order that repays it can still end.
func TestAdvancesStayForLaterOrders(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	f.on(f.origin, func() { require.Equal(t, applied, f.attest(t, f.last, 0xa1, false)) })
	f.advance(t, 0, 10*v1WorkerNet)
	f.starts(t, f.rush(t, f.cheat(t, f.orders[0])))
	f.executed(t)
	inUse := func() bool {
		used, err := f.keeper.advancesInUse(f.ctx, f.workerKey(t), 0)
		require.NoError(t, err)
		return used
	}
	require.NotZero(t, f.stillOwed(t, 0))
	require.True(t, inUse(), "the audited order is not at its end")
	fund := f.st.c2.securityFund
	f.judged(t, f.origin, c3Pass())
	require.Equal(t, payForfeited, f.pay(t, f.origin))
	require.Equal(t, fund, f.st.c2.securityFund, "all of it is for the pool")
	f.until(t, "the batch was not closed", func() bool { return !inUse() })
}

// A Worker that is out for good gets no gray review from an audit that still ran.
func TestNoGrayWindowAfterATombstone(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	f.passes(t, f.origin, c3Pass())
	key := v1ModelPair(f.workerKey(t), f.modelID)
	note := func() bool {
		require.NoError(t, f.keeper.v1GrayWindowNote(f.at(int64(f.last)), f.v1Params, f.workerKey(t), f.worker, f.modelID, true, f.last))
		has, err := f.keeper.V1C2.GrayWindow.Has(f.ctx, key)
		require.NoError(t, err)
		return has
	}
	require.True(t, note())
	f.starts(t, f.cheat(t, f.orders[0]))
	has, err := f.keeper.V1C2.GrayWindow.Has(f.ctx, key)
	require.NoError(t, err)
	require.False(t, has)
	require.False(t, note())
}

// The pool is repaid from the first act on: a probe, the first of two hard rejects.
func TestPenaltyRepaysFromTheFirstAct(t *testing.T) {
	at := func(t *testing.T) (*rcFixture, uint64) {
		f := newFreezeFixture(t, 2, nil)
		return f, 5 * f.v1Params.Verification.BatchSettlementPeriodBlocks
	}
	first := func(t *testing.T, f *rcFixture, effect types.PendingCheatEffectState, height uint64) uint64 {
		period, last, err := f.keeper.offencePeriods(f.ctx, f.workerKey(t), effect, f.v1Params, height)
		require.NoError(t, err)
		require.GreaterOrEqual(t, last, period)
		return period
	}
	t.Run("a probe", func(t *testing.T) {
		f, height := at(t)
		f.last = height
		f.hit(t, 1, nil, nil, false)
		now, _, err := f.keeper.periodOf(f.ctx, height, f.v1Params)
		require.NoError(t, err)
		require.NotZero(t, now)
		effect := types.PendingCheatEffectState{TriggerPeriod: now + 1, IncidentIds: []uint64{1}, ConfirmedHeight: height}
		require.Equal(t, now, first(t, f, effect, height), "a hit has the period of its height")
		f.hit(t, 1, nil, [][]byte{f.orders[0]}, false)
		f.changeMeta(t, f.orders[0], func(meta *types.TaskAuditMetaState) { meta.DispatchPeriod = now - 1 })
		require.Equal(t, now-1, first(t, f, effect, height), "or of the first probe")
		effect.IncidentIds = nil
		require.Equal(t, now+1, first(t, f, effect, height))
	})
	t.Run("the first hard reject", func(t *testing.T) {
		f, height := at(t)
		f.passes(t, f.origin, c3Pass())
		escalation := f.escalate(t)
		effect := types.PendingCheatEffectState{TriggerPeriod: escalation.TriggerPeriod + 1, ConfirmedHeight: escalation.StartedHeight}
		require.Equal(t, escalation.TriggerPeriod, first(t, f, effect, height))
		effect.ConfirmedHeight--
		require.Equal(t, escalation.TriggerPeriod+1, first(t, f, effect, height), "one that began after it is not part of it")
	})
}

// What is repaid is paid with the periods it takes, however many are owed for.
func TestAdvancesAreRepaidInOrder(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	for period := uint64(0); period < 5; period++ {
		f.advance(t, period, 10)
	}
	rows, _, err := f.keeper.openAdvancesUpTo(f.ctx, f.workerKey(t), 0, 4, 25)
	require.NoError(t, err)
	require.Len(t, rows, 3, "no more rows are read than it takes")
	booked, next, err := f.keeper.repayAdvances(f.ctx, f.workerKey(t), 0, 4, 20)
	require.NoError(t, err)
	require.Equal(t, []uint64{20, 2}, []uint64{booked, next})
	booked, next, err = f.keeper.repayAdvances(f.ctx, f.workerKey(t), next, 4, 100)
	require.NoError(t, err)
	require.Equal(t, []uint64{30, 5}, []uint64{booked, next})
}

// APPLY goes before the brake, and does not give a penalty that only fails more time.
func TestApplyingAPenalty(t *testing.T) {
	const apply = types.PendingCheatResolutionActionV1_PENDING_CHEAT_RESOLUTION_ACTION_V1_APPLY
	f := newFreezeFixture(t, 2, nil)
	f.passes(t, f.origin, c3Pass())
	effect := f.cheat(t, f.orders[0])
	effect.BrakePeriod, effect.BrakeWithheld = 7, true
	require.NoError(t, f.keeper.V1C2.PendingEffect.Set(f.ctx, effect.EffectId, effect))
	require.NoError(t, f.keeper.V1C2.PendingByBrake.Set(f.ctx, collections.Join3(types.Hash32Key(f.modelID), uint64(7), effect.EffectId)))
	require.NoError(t, f.keeper.applyPenalty(f.at(int64(f.last)), effect, f.last))
	resolved, err := f.keeper.v1ResolveBrakeEffects(f.at(int64(f.last)), f.modelID, 7, false, f.last, 10)
	require.NoError(t, err)
	require.Zero(t, resolved)
	require.Len(t, f.pendingEffects(t), 1, "the brake does not withdraw it")

	require.NoError(t, f.keeper.V1C2.PendingEffectDue.Clear(f.ctx, nil))
	require.NoError(t, f.keeper.penaltyFailed(f.at(int64(f.last)), f.v1Params.Verification, f.pendingEffects(t)[0], f.last))
	since := f.pendingEffects(t)[0].WaitingSinceHeight
	require.Equal(t, f.last, since)
	require.NoError(t, f.keeper.applyPenalty(f.at(int64(f.last+50)), f.pendingEffects(t)[0], f.last+50))
	require.Equal(t, since, f.pendingEffects(t)[0].WaitingSinceHeight)
	require.NoError(t, f.resolvePenaltyAt(effect.EffectId, apply, effect.ExecuteAtHeight))
	require.Equal(t, since, f.pendingEffects(t)[0].WaitingSinceHeight)
}

// The ranges are not joined because cheat_tombstone_at was lowered.
func TestForfeitedRangesOutliveTheParameter(t *testing.T) {
	f := newFreezeFixture(t, 1, func(v *types.VerificationParamsV1) { v.CheatTombstoneAt = 1 })
	for i := uint64(1); i <= 4; i++ {
		_, _, err := f.keeper.coverOrders(f.ctx, f.workerKey(t), types.PendingCheatEffectState{Worker: f.worker, ConfirmedHeight: 100 * i}, i, i)
		require.NoError(t, err)
		through, err := f.keeper.Freeze.ForfeitedThrough.Get(f.ctx, f.workerKey(t))
		require.NoError(t, err)
		require.Len(t, through.Ranges, min(int(i), types.ForfeitedRangesMax))
	}
}

// ---- sporadic hits and conviction cases --------------------------------------------------------

func (f *rcFixture) hit(t *testing.T, incident uint64, origin []byte, probes [][]byte, hard bool) {
	t.Helper()
	require.NoError(t, f.keeper.V1C2.Seq.Set(f.ctx, types.V1ConsequenceSeqState{
		NextIncidentSeq: 100, NextEscalationSeq: 100, NextPendingCheatSeq: max(f.nextPenalty(t), 1), NextProbeRootSeq: 1, NextReviewSeq: 100,
	}))
	require.NoError(t, f.keeper.v1RecordSporadicHit(f.at(int64(f.last)), f.v1Params, f.worker, types.SporadicHitEntryV1{
		IncidentId: incident, OriginTaskId: origin, ModelId: f.modelID, ProbeTaskIds: probes, HardEvidence: hard,
	}, f.last))
}

func (f *rcFixture) nextPenalty(t *testing.T) uint64 {
	t.Helper()
	seq, err := f.keeper.v1Seq(f.ctx)
	require.NoError(t, err)
	return seq.NextPendingCheatSeq
}

func (f *rcFixture) convict(decision types.ConvictionReviewDecisionV1) (*types.MsgResolveConvictionReviewResponse, error) {
	return f.server.ResolveConvictionReview(f.at(int64(f.last)), &types.MsgResolveConvictionReview{
		Authority: f.v1Params.Verification.CheatReviewAuthority, CaseId: 1, Decision: decision, Reason: "looked into",
	})
}

func (f *rcFixture) uses(t *testing.T, id []byte) []types.EvidenceUseV1 {
	t.Helper()
	out, err := NewQueryServerImpl(f.keeper).EvidenceUse(f.ctx, &types.QueryEvidenceUseRequest{TaskId: id})
	require.NoError(t, err)
	return out.Uses
}

// A hard reject among the hits confirms the cheat; the incidents go into the penalty.
func TestHitsWithHardEvidenceConvict(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	f.hit(t, 1, nil, [][]byte{f.orders[1]}, false)
	require.Empty(t, f.pendingEffects(t))
	require.Contains(t, f.uses(t, f.orders[1]), evidencePenalty)
	f.hit(t, 2, f.orders[0], nil, true)
	effects := f.pendingEffects(t)
	require.Len(t, effects, 1)
	require.Equal(t, []uint64{1, 2}, effects[0].IncidentIds)
	require.Contains(t, f.uses(t, f.orders[1]), evidencePenalty, "also when the hit is used up")
	require.NoError(t, f.keeper.v1RehomeSporadicHit(f.at(int64(f.last)), f.workerKey(t), f.orders[0], 7, true))
	require.Equal(t, []uint64{1, 7}, f.pendingEffects(t)[0].IncidentIds)
	f.withdraw(t, f.pendingEffects(t)[0])
	require.NotContains(t, f.uses(t, f.orders[1]), evidencePenalty)
}

// Two records of an incident are one hit with the evidence of both.
func TestRecordsOfAnIncidentAreMerged(t *testing.T) {
	f := newFreezeFixture(t, 3, nil)
	f.hit(t, 1, nil, [][]byte{f.orders[1]}, false)
	f.hit(t, 1, f.orders[0], [][]byte{f.orders[2]}, true)
	hits := f.hits(t)
	require.Len(t, hits, 1)
	require.Equal(t, f.orders[0], hits[0].OriginTaskId)
	require.True(t, hits[0].HardEvidence)
	require.Len(t, hits[0].ProbeTaskIds, 2)
}

// A full ledger gives up the oldest hit that nothing is about.
func TestFullLedgerKeepsTheHitsInUse(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	f.hit(t, 1, nil, nil, false)
	f.hit(t, 2, nil, nil, false)
	require.Equal(t, []uint64{1, 2}, f.review(t, 1).IncidentIds)
	fill := func(first uint64) {
		state, err := f.keeper.V1C2.SporadicHits.Get(f.ctx, f.workerKey(t))
		require.NoError(t, err)
		state.Hits = state.Hits[:2]
		for id := first; len(state.Hits) < types.V1HitEntriesMax; id++ {
			state.Hits = append(state.Hits, types.SporadicHitEntryV1{IncidentId: id, ModelId: f.modelID, Height: f.last, Consumed: true})
		}
		require.NoError(t, f.keeper.V1C2.SporadicHits.Set(f.ctx, f.workerKey(t), state))
	}
	fill(10)
	f.hit(t, 90, nil, nil, false)
	hits := f.hits(t)
	require.Len(t, hits, types.V1HitEntriesMax)
	require.Equal(t, []uint64{1, 2, 11}, []uint64{hits[0].IncidentId, hits[1].IncidentId, hits[2].IncidentId})

	review := f.review(t, 1)
	fill(10)
	for _, hit := range f.hits(t)[2:] {
		review.IncidentIds = append(review.IncidentIds, hit.IncidentId)
	}
	require.NoError(t, f.keeper.Freeze.Review.Set(f.ctx, 1, review))
	f.hit(t, 90, nil, nil, false)
	require.Len(t, f.hits(t), types.V1HitEntriesMax+1)
}

func TestGrayHitsOpenAConvictionCase(t *testing.T) {
	open := func(t *testing.T) *rcFixture {
		f := newFreezeFixture(t, 3, nil)
		f.hit(t, 1, nil, [][]byte{f.orders[1]}, false)
		f.hit(t, 2, nil, [][]byte{f.orders[2]}, false)
		require.Empty(t, f.pendingEffects(t))
		review := f.review(t, 1)
		require.Equal(t, convictionReview, review.Kind)
		require.Equal(t, reviewOpen, review.Status)
		require.Equal(t, []uint64{1, 2}, review.IncidentIds)
		_, frozen := f.freeze(t)
		require.False(t, frozen)
		watched, err := f.keeper.watchDispatch(f.at(int64(f.last)), f.workerKey(t), f.worker, f.v1Params)
		require.NoError(t, err)
		require.True(t, watched, "every new order is audited")
		require.NoError(t, f.keeper.Freeze.Watched.Remove(f.ctx, f.workerKey(t)))
		f.requireFreezeRoundTrip(t, "open")
		_, err = f.tryResolve(nil, reviewPay)
		require.Error(t, err, "it has no orders to decide")
		return f
	}
	window := func(f *rcFixture) uint64 { return f.last + f.v1Params.Verification.CheatRollingWindowBlocks }
	prune := func(t *testing.T, f *rcFixture, height uint64) {
		require.NoError(t, f.keeper.v1PruneFaultLedgers(f.at(int64(height)), height, 100, f.v1Params))
	}
	t.Run("convicted", func(t *testing.T) {
		f := open(t)
		prune(t, f, window(f))
		require.Len(t, f.hits(t), 2, "an open case keeps its hits")
		out, err := f.convict(convict)
		require.NoError(t, err)
		effect := f.pendingEffects(t)[0]
		require.Equal(t, effect.EffectId, out.EffectId)
		require.Equal(t, []uint64{1, 2}, effect.IncidentIds)
		require.Equal(t, reviewClosed, f.review(t, 1).Status)
		_, err = f.convict(dismiss)
		require.Error(t, err)
		f.requireFreezeRoundTrip(t, "convicted")
		f.passes(t, f.origin, c3Pass())
		f.starts(t, effect)
		f.executed(t)
		require.Zero(t, f.st.earnings[f.worker])
	})
	t.Run("dismissed", func(t *testing.T) {
		f := open(t)
		_, err := f.convict(dismiss)
		require.NoError(t, err)
		require.Empty(t, f.pendingEffects(t))
		f.hit(t, 3, nil, nil, false)
		require.Empty(t, f.pendingEffects(t))
		f.noReview(t)
		f.requireFreezeRoundTrip(t, "dismissed")
		prune(t, f, window(f))
		has, err := f.keeper.Freeze.Review.Has(f.ctx, 1)
		require.NoError(t, err)
		require.False(t, has, "it goes with its hits")
	})
	t.Run("nobody decides", func(t *testing.T) {
		f := open(t)
		for i, day := range []uint64{7, 14, 9} {
			require.Equal(t, uint32(i), f.review(t, 1).WarningsSent)
			f.moveClock(t, day*reviewDay)
			f.run(t, f.last+1)
		}
		review := f.review(t, 1)
		require.Equal(t, reviewClosed, review.Status)
		require.Equal(t, dismiss, review.Conviction)
		require.Empty(t, f.pendingEffects(t))
	})
	t.Run("shown with its orders", func(t *testing.T) {
		f := open(t)
		f.hit(t, 3, nil, [][]byte{f.orders[0]}, false)
		require.Len(t, f.hits(t), 3)
		shown := func() []types.SporadicHitEntryV1 {
			out, err := NewQueryServerImpl(f.keeper).SettlementReview(f.ctx, &types.QuerySettlementReviewRequest{CaseId: 1})
			require.NoError(t, err)
			return out.Hits
		}
		require.Equal(t, f.hits(t)[:2], shown(), "not the hit that came later")
		require.Equal(t, [][]byte{f.orders[1]}, shown()[0].ProbeTaskIds)
		require.Equal(t, [][]byte{f.orders[2]}, shown()[1].ProbeTaskIds)
		_, err := f.convict(dismiss)
		require.NoError(t, err)
		require.Len(t, shown(), 2, "also after the decision")
	})
	t.Run("the Worker is out", func(t *testing.T) {
		f := open(t)
		f.passes(t, f.origin, c3Pass())
		f.starts(t, f.cheat(t, f.orders[0]))
		require.Equal(t, dismiss, f.review(t, 1).Conviction)
		f.executed(t)
	})
	t.Run("refused", func(t *testing.T) {
		f := open(t)
		for _, change := range []func(*types.MsgResolveConvictionReview){
			func(m *types.MsgResolveConvictionReview) { m.Authority = f.worker },
			func(m *types.MsgResolveConvictionReview) { m.CaseId = 9 },
			func(m *types.MsgResolveConvictionReview) { m.Decision = 0 },
			func(m *types.MsgResolveConvictionReview) {
				m.Reason = string(make([]byte, types.V1CheatReviewReasonMaxBytes+1))
			},
		} {
			req := &types.MsgResolveConvictionReview{Authority: f.v1Params.Verification.CheatReviewAuthority, CaseId: 1, Decision: dismiss}
			change(req)
			_, err := f.server.ResolveConvictionReview(f.at(int64(f.last)), req)
			require.Error(t, err)
		}
	})
}

// ---- evidence -----------------------------------------------------------------------------------

// The rows of an order stay as long as something uses them, and a retention time longer.
func TestEvidenceIsKeptAfterItsLastUse(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	require.Equal(t, []types.EvidenceUseV1{evidenceUnpaid}, f.uses(t, f.orders[0]))
	f.passes(t, f.origin, c3Pass())
	f.settled(t)
	require.Equal(t, []types.EvidenceUseV1{evidenceRetention}, f.uses(t, f.orders[0]))
	key := types.NewTaskKey(f.orders[0])
	keeps := func(height uint64) bool {
		kept, err := f.keeper.freezeKeepsTask(f.at(int64(height)), key)
		require.NoError(t, err)
		return kept
	}
	core, err := f.keeper.TaskCore.Get(f.ctx, key)
	require.NoError(t, err)
	core.EvidenceRetentionBlocksSnapshot = 500
	require.NoError(t, f.keeper.TaskCore.Set(f.ctx, key, core))
	require.True(t, keeps(f.last))
	require.True(t, keeps(f.last+499))
	require.False(t, keeps(f.last+500))
	f.hit(t, 1, f.orders[0], nil, true)
	require.True(t, keeps(f.last+500), "a new use")
	require.NoError(t, f.keeper.V1C2.SporadicHits.Clear(f.ctx, nil))
	require.True(t, keeps(f.last+501))
	require.False(t, keeps(f.last+1_001))
	require.Empty(t, f.uses(t, bytes32(0x99)), "an order the chain does not know")
}

func TestEvidenceIsKeptForAnEscalation(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	f.passes(t, f.origin, c3Pass())
	f.escalate(t)
	escalation, active := f.escalation(t)
	require.True(t, active)
	uses := func() bool {
		used, err := f.keeper.penaltyUses(f.ctx, f.workerKey(t), types.NewTaskKey(escalation.OriginTaskId))
		require.NoError(t, err)
		return used
	}
	require.True(t, uses())
	require.NoError(t, f.keeper.v1ClearEscalation(f.ctx, f.workerKey(t)))
	require.False(t, uses())
}

// An order that is paid is kept as long as another one of its batch is not at its end.
func TestEvidenceIsKeptForTheBatch(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	f.freezeNow(t)
	f.passes(t, f.origin, c3Pass())
	f.expire(t)
	f.until(t, "not paid", func() bool { return f.pay(t, f.origin) == payPaid })
	f.run(t, f.last+3)
	require.Equal(t, payReviewHeld, f.pay(t, f.orders[0]))
	require.Contains(t, f.uses(t, f.origin), evidenceUnpaid)
	f.decide(t, reviewPay, f.orders...)
	f.allFinal(t)
	f.settled(t)
	require.NotContains(t, f.uses(t, f.origin), evidenceUnpaid)
}

func (f *rcFixture) batchForfeited(t *testing.T) uint64 {
	t.Helper()
	amount := f.batch(t).ForfeitedAmount
	return rcAmount(t, &amount)
}
