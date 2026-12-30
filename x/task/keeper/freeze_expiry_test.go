package keeper

import (
	"fmt"
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// Tests of the end of a freeze at its limit (freeze_expiry.go).

// beginExpiry has the freeze of the Worker reach its limit; no order is sorted yet.
func (f *rcFixture) beginExpiry(t *testing.T) {
	t.Helper()
	if _, frozen := f.freeze(t); !frozen {
		f.freezeNow(t)
	}
	f.moveClock(t, types.RecommendedFreezeMaxSeconds)
	freeze, _ := f.freeze(t)
	require.NoError(t, f.keeper.reviewFreeze(f.at(int64(f.last)), f.workerKey(t), freeze, f.last))
	freeze, _ = f.freeze(t)
	require.Equal(t, freezeExpiring, freeze.Phase)
}

// thaw waits for the end of the freeze. A fault found meanwhile has started the next one.
func (f *rcFixture) thaw(t *testing.T) {
	t.Helper()
	before, _ := f.freeze(t)
	f.until(t, "the freeze did not end", func() bool {
		freeze, frozen := f.freeze(t)
		return !frozen || freeze.FreezeId != before.FreezeId
	})
}

func (f *rcFixture) expire(t *testing.T) { t.Helper(); f.beginExpiry(t); f.thaw(t) }

func (f *rcFixture) review(t *testing.T, id uint64) types.SettlementReviewCaseState {
	t.Helper()
	review, err := f.keeper.Freeze.Review.Get(f.ctx, id)
	require.NoError(t, err)
	return review
}

func (f *rcFixture) reviewOrder(t *testing.T, id []byte) types.SettlementReviewOrderState {
	t.Helper()
	_, _, order, err := f.keeper.reviewOf(f.ctx, types.NewTaskKey(id))
	require.NoError(t, err)
	return order
}

func (f *rcFixture) noReview(t *testing.T) {
	t.Helper()
	any, err := v1AnyRow(f.ctx, f.keeper.Freeze.OpenReview, nil)
	require.NoError(t, err)
	require.False(t, any)
}

// changeMeta changes the audit record of an order by hand.
func (f *rcFixture) changeMeta(t *testing.T, id []byte, change func(*types.TaskAuditMetaState)) {
	t.Helper()
	meta, err := f.keeper.V1.AuditMeta.Get(f.ctx, types.NewTaskKey(id))
	require.NoError(t, err)
	change(&meta)
	require.NoError(t, f.keeper.V1.AuditMeta.Set(f.ctx, types.NewTaskKey(id), meta))
}

func hardFail() c3Result {
	return c3Result{mean: 200_000, billing: types.BillingCheckVerdictV1_BILLING_CHECK_VERDICT_V1_PASSED, units: anchorOnlyGenerated}
}

// An audited order is paid at the limit, the rest waits for the reviewers.
func TestExpirySortsTheOrders(t *testing.T) {
	f := newFreezeFixture(t, 3, nil)
	f.freezeNow(t)
	f.passes(t, f.origin, c3Pass())
	f.beginExpiry(t)
	f.requireFreezeRoundTrip(t, "expiring")
	f.thaw(t)
	f.run(t, f.last+3)
	require.Equal(t, payPaid, f.pay(t, f.origin))
	require.Equal(t, v1WorkerNet, f.st.earnings[f.worker])
	for _, id := range f.orders {
		require.Equal(t, payReviewHeld, f.pay(t, id))
		order := f.reviewOrder(t, id)
		require.Equal(t, reviewNotAudited, order.Reason)
		require.True(t, order.Settled)
	}
	review := f.review(t, 1)
	require.Equal(t, reviewOpen, review.Status)
	require.Equal(t, uint64(3), review.OpenSettled.Orders)
	require.Equal(t, shared.NewAmount(3*v1WorkerNet), review.OpenSettled.Amount)
	f.requireFreezeRoundTrip(t, "in review")
	f.until(t, "the batch goes on", func() bool { return f.batch(t).Status == batchSettled })
	require.Equal(t, v1WorkerNet, f.st.earnings[f.worker], "the batch does not pay what a review holds")
}

// Whatever finds an order before the sweep has it sorted first, and it is sorted once.
func TestExpirySortsAnOrderBeforeItChanges(t *testing.T) {
	for name, c := range map[string]struct {
		origin bool
		change func(t *testing.T, f *rcFixture, id []byte)
		want   types.OrderPayStatusV1
	}{
		"nothing": {change: func(*testing.T, *rcFixture, []byte) {}, want: payBatchDue},
		"two outputs": {
			change: func(t *testing.T, f *rcFixture, id []byte) { f.equivocate(t, id) },
			want:   payReviewHeld,
		},
		"two outputs, still audited": {
			origin: true,
			change: func(t *testing.T, f *rcFixture, id []byte) { f.equivocate(t, id) },
			want:   payOpenReview,
		},
		"asked for twice": {
			change: func(t *testing.T, f *rcFixture, id []byte) {
				for i := 0; i < 2; i++ {
					require.NoError(t, f.keeper.sortIfDue(f.at(int64(f.last)), types.NewTaskKey(id)))
				}
			},
			want: payReviewHeld,
		},
		"its audit is closed": {
			origin: true,
			change: func(t *testing.T, f *rcFixture, id []byte) {
				require.NoError(t, f.keeper.v1ForceCloseStuckAudit(f.at(int64(f.last)), types.NewTaskKey(id), f.last))
			},
			want: payRefunded,
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFreezeFixture(t, 2, nil)
			f.beginExpiry(t)
			id := f.orders[1]
			if c.origin {
				id = f.origin
			}
			c.change(t, f, id)
			require.Equal(t, c.want, f.pay(t, id))
			f.requireFreezeRoundTrip(t, name)
			f.thaw(t)
			f.run(t, f.last+5)
			f.requireSound(t)
			orders, err := f.keeper.reviewOrdersAfter(f.ctx, 1, nil, 10)
			require.NoError(t, err)
			require.Len(t, orders, 3)
			require.Zero(t, f.st.earnings[f.worker])
			if name == "nothing" || name == "asked for twice" {
				require.Equal(t, payReviewHeld, f.pay(t, id))
				return
			}
			order := f.reviewOrder(t, id)
			require.Equal(t, reviewRefund, order.Decision)
			require.Equal(t, reviewByAudit, order.Source)
			require.Equal(t, name != "two outputs, still audited", order.Executed, "one that is audited waits for the end of it")
		})
	}
}

// An audit that is running at the limit goes on, and its verdict decides.
func TestExpiryWhileAudited(t *testing.T) {
	for name, c := range map[string]struct {
		result c3Result
		want   types.OrderPayStatusV1
	}{
		"passes": {c3Pass(), payPaid},
		"fails":  {hardFail(), payRefunded},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFreezeFixture(t, 1, nil)
			require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
			f.expire(t)
			require.Equal(t, payOpenReview, f.pay(t, f.origin))
			require.Equal(t, uint64(1), f.review(t, 1).OpenAudits)
			require.Zero(t, f.batch(t).OpenTaskCount, "the batch does not wait for it")
			f.requireFreezeRoundTrip(t, "audited in review")
			f.judged(t, f.origin, c.result)
			f.run(t, f.last+5)
			require.Equal(t, c.want, f.pay(t, f.origin))
			require.True(t, f.reviewOrder(t, f.origin).Executed)
			require.Equal(t, reviewByAudit, f.reviewOrder(t, f.origin).Source)
			f.requireFreezeRoundTrip(t, "audited")
			require.Equal(t, payReviewHeld, f.pay(t, f.orders[0]))
		})
	}
}

// An audited order whose material never came is refunded, whatever the reviewers say.
func TestExpiryWithoutMaterial(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	f.beginExpiry(t)
	lock := f.lock(t)
	lock.Phase, lock.DueHeight = types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_AWAITING_LATE, f.last
	require.NoError(t, f.keeper.V1C2.MaterialLock.Set(f.ctx, f.taskKey, lock))
	require.NoError(t, f.keeper.sortIfDue(f.at(int64(f.last)), f.taskKey))
	order := f.reviewOrder(t, f.origin)
	require.Equal(t, reviewRefund, order.Decision)
	require.Equal(t, reviewByAudit, order.Source)
	freeze, _ := f.freeze(t)
	require.Equal(t, uint64(1), freeze.SortedRefunded.Orders)
}

// A penalty goes first: the orders wait until it is withdrawn.
func TestExpiryWaitsForAPenalty(t *testing.T) {
	t.Run("before the limit", func(t *testing.T) {
		f := newFreezeFixture(t, 2, nil)
		f.freezeNow(t)
		effect := f.cheat(t, f.orders[0])
		f.moveClock(t, types.RecommendedFreezeMaxSeconds)
		f.run(t, f.last+3)
		freeze, _ := f.freeze(t)
		require.Equal(t, freezeHolding, freeze.Phase)
		f.requireFreezeRoundTrip(t, "held by a penalty")
		f.withdraw(t, effect)
		freeze, frozen := f.freeze(t)
		require.True(t, frozen, "the other cause is open")
		require.Equal(t, freezeExpiring, freeze.Phase)
		f.thaw(t)
		require.Equal(t, uint64(2), f.review(t, 1).OpenSettled.Orders)
	})
	t.Run("with a full list of causes", func(t *testing.T) {
		f := newFreezeFixture(t, 1, nil)
		for i := 0; i < types.FreezeCausesMax; i++ {
			require.NoError(t, f.keeper.addFreezeCause(f.at(int64(f.last)), f.worker, hardRejectCause(bytes32(byte(i+1))), f.last))
		}
		effect := f.cheat(t, f.orders[0])
		f.moveClock(t, types.RecommendedFreezeMaxSeconds)
		f.run(t, f.last+3)
		f.withdraw(t, effect)
		freeze, _ := f.freeze(t)
		require.Equal(t, freezeExpiring, freeze.Phase)
	})
	t.Run("while sorting", func(t *testing.T) {
		f := newFreezeFixture(t, 2, nil)
		f.beginExpiry(t)
		effect := f.cheat(t, f.orders[0])
		f.run(t, f.last+5)
		for _, id := range f.orders {
			require.Equal(t, payBatchDue, f.pay(t, id))
		}
		f.requireFreezeRoundTrip(t, "a penalty stops the sweep")
		f.withdraw(t, effect)
		f.thaw(t)
		require.Equal(t, uint64(2), f.review(t, 1).OpenSettled.Orders)
	})
}

// A fault found while the orders are sorted starts the next freeze.
func TestExpiryThenTheNextFreeze(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	f.beginExpiry(t)
	first, _ := f.freeze(t)
	require.NoError(t, f.keeper.addFreezeCause(f.at(int64(f.last)), f.worker, hardRejectCause(bytes32(0xf2)), f.last))
	freeze, _ := f.freeze(t)
	require.Len(t, freeze.NextCauses, 1)
	f.requireFreezeRoundTrip(t, "a cause for the next")
	f.until(t, "no next freeze", func() bool { freeze, _ := f.freeze(t); return freeze.FreezeId == first.FreezeId+1 })
	freeze, _ = f.freeze(t)
	require.Equal(t, freezeHolding, freeze.Phase)
	require.Len(t, freeze.Causes, 1)
	require.Equal(t, bytes32(0xf2), freeze.Causes[0].TaskId)
	require.Equal(t, reviewOpen, f.review(t, 1).Status)
}

// Closing the last cause while the orders are sorted does not end the freeze before.
func TestExpiryGoesOnWithoutACause(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	f.beginExpiry(t)
	f.closeCauses(t, freezeWithdrawn)
	freeze, frozen := f.freeze(t)
	require.True(t, frozen)
	require.Equal(t, freezeExpiring, freeze.Phase)
	f.thaw(t)
	require.Equal(t, uint64(2), f.review(t, 1).OpenSettled.Orders)
}

// What was held by two freezes for the limit in all is sorted while the second goes on.
func TestExpiryOfOrdersHeldBefore(t *testing.T) {
	const day = 86_400
	f := newFreezeFixture(t, 2, nil)
	f.freezeNow(t)
	f.moveClock(t, 5*day)
	f.closeCauses(t, freezeCleared)
	f.run(t, f.last+1)
	_, frozen := f.freeze(t)
	require.False(t, frozen)
	f.freezeNow(t)
	second, _ := f.freeze(t)
	f.moveClock(t, 2*day-3_600)
	f.run(t, f.last+3)
	require.Equal(t, payBatchDue, f.pay(t, f.orders[0]))
	f.requireFreezeRoundTrip(t, "held before")
	f.moveClock(t, 3_600)
	require.NoError(t, f.keeper.reviewFreeze(f.at(int64(f.last)), f.workerKey(t), second, f.last))
	sorting, _ := f.freeze(t)
	require.NotNil(t, sorting.CarriedCursor)
	f.requireFreezeRoundTrip(t, "sorting what was held before")
	f.until(t, "the old orders are not sorted", func() bool { return f.pay(t, f.orders[0]) == payReviewHeld })
	f.run(t, f.last+3)
	freeze, frozen := f.freeze(t)
	require.True(t, frozen)
	require.Equal(t, second.FreezeId, freeze.FreezeId)
	require.Nil(t, freeze.CarriedCursor)
	require.Equal(t, reviewOpen, f.review(t, 1).Status)
	f.requireFreezeRoundTrip(t, "sorted ahead")

	f.moveClock(t, 5*day)
	f.thaw(t)
	orders, err := f.keeper.reviewOrdersAfter(f.ctx, 1, nil, 10)
	require.NoError(t, err)
	seen := len(orders)
	if has, err := f.keeper.Freeze.Review.Has(f.ctx, 2); err == nil && has {
		orders, err = f.keeper.reviewOrdersAfter(f.ctx, 2, nil, 10)
		require.NoError(t, err)
		seen += len(orders)
	}
	require.Equal(t, 3, seen, "every order once")
}

// An order that cannot be sorted keeps the freeze from ending and holds up no other.
func TestExpiryOfAnOrderThatCannotBeSorted(t *testing.T) {
	f := newFreezeFixture(t, 3, nil)
	key := types.NewTaskKey(f.orders[1])
	member, err := f.keeper.WorkerBatchTask.Get(f.ctx, key)
	require.NoError(t, err)
	f.beginExpiry(t)
	broken := member
	broken.WorkerNet = shared.NewAmount(1 << 50)
	require.NoError(t, f.keeper.WorkerBatchTask.Set(f.ctx, key, broken))
	for i := 0; i < 10; i++ {
		f.last++
		require.NoError(t, f.keeper.sweepFrozenOrders(f.at(int64(f.last)), f.last, 100))
	}
	freeze, frozen := f.freeze(t)
	require.True(t, frozen)
	require.Equal(t, sweepDone, freeze.Cursor.Stage)
	require.Equal(t, payReviewHeld, f.pay(t, f.orders[0]))
	require.Equal(t, payReviewHeld, f.pay(t, f.orders[2]))
	require.Equal(t, reviewBuilding, f.review(t, 1).Status)
	require.NoError(t, f.keeper.WorkerBatchTask.Set(f.ctx, key, member))

	// An import begins the sweep again; what is sorted stays as it is.
	genesis := f.freezeGenesis(t)
	require.Equal(t, sweepBatches, genesis.Freeze.Freezes[0].Cursor.Stage)
	require.NoError(t, types.ValidateFreezeGenesis(genesis))

	f.thaw(t)
	require.Equal(t, payReviewHeld, f.pay(t, f.orders[1]))
	require.Equal(t, reviewOpen, f.review(t, 1).Status)
}

// An order whose evidence went before the rule was switched on is paid.
func TestExpiryOfAnOrderWithoutEvidence(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	require.NoError(t, f.keeper.V1.AuditMeta.Remove(f.ctx, types.NewTaskKey(f.orders[0])))
	f.expire(t)
	f.run(t, f.last+3)
	require.Equal(t, payPaid, f.pay(t, f.orders[0]))
	require.Equal(t, payReviewHeld, f.pay(t, f.orders[1]))
	require.Equal(t, v1WorkerNet, f.st.earnings[f.worker])
}

// Two Workers with many orders take turns within the limit of a block, and the pay of a
// third goes on.
func TestExpiryTakesTurns(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	others := []string{v1TestAddress(0x7a), v1TestAddress(0x7b)}
	third := v1TestAddress(0x7c)
	const batches = 400
	for _, address := range others {
		for period := uint64(1); period <= batches; period++ {
			f.addBatch(t, address, period, batchQueued)
		}
		require.NoError(t, f.keeper.addFreezeCause(f.at(int64(f.last)), address, hardRejectCause(bytes32(0xf1)), f.last))
	}
	f.moveClock(t, types.RecommendedFreezeMaxSeconds)
	require.NoError(t, f.keeper.wakeFreezes(f.at(int64(f.last)), f.last, 100))
	at := func(address string) uint64 {
		worker, err := f.keeper.v1WorkerKey(address)
		require.NoError(t, err)
		freeze, err := f.keeper.Freeze.Row.Get(f.ctx, worker)
		require.NoError(t, err)
		return freeze.Cursor.Period
	}
	const limit = 40
	before := [2]uint64{}
	for i := 0; i < 8; i++ {
		f.last++
		f.addBatch(t, third, uint64(i+1), batchQueued)
		require.NoError(t, f.keeper.sweepFrozenOrders(f.at(int64(f.last)), f.last, limit))
		require.NoError(t, f.keeper.processWorkerPay(f.at(int64(f.last)), f.last, 16))
		require.Equal(t, uint64(100*(i+1)), f.st.earnings[third], "in the same block")
		now, moved := [2]uint64{at(others[0]), at(others[1])}, uint64(0)
		for j := range now {
			require.Greater(t, now[j], before[j], fmt.Sprint(i, j))
			require.LessOrEqual(t, now[j]-before[j], uint64(limit/4+1))
			moved += now[j] - before[j]
		}
		require.LessOrEqual(t, moved, uint64(limit))
		before = now
	}
}

// Released orders are paid in spite of a later freeze, but not in spite of a penalty.
func TestExpiryReleasedOrders(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	f.freezeNow(t)
	f.passes(t, f.origin, c3Pass())
	f.beginExpiry(t)
	require.NoError(t, f.keeper.sortIfDue(f.at(int64(f.last)), f.taskKey))
	require.Equal(t, payReleased, f.pay(t, f.origin))
	effect := f.cheat(t, f.orders[0])
	f.run(t, f.last+3)
	require.Equal(t, payReleased, f.pay(t, f.origin))
	require.Zero(t, f.st.earnings[f.worker])
	f.requireFreezeRoundTrip(t, "released, a penalty")
	f.withdraw(t, effect)
	f.run(t, f.last+1)
	require.Equal(t, payPaid, f.pay(t, f.origin))
	require.Equal(t, v1WorkerNet, f.st.earnings[f.worker])
}

// An escalation is closed at the limit. When its hit confirms a cheat, nothing is sorted.
func TestExpiryEndsTheEscalation(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	f.openEscalation(t, 1, 100)
	f.moveClock(t, types.RecommendedFreezeMaxSeconds)
	f.run(t, f.last+1)
	_, active := f.escalation(t)
	require.False(t, active)
	require.Len(t, f.hits(t), 1)
	f.thaw(t)
	require.Equal(t, payReviewHeld, f.pay(t, f.orders[0]))
}

// Orders held by a recheck go to the review with their audit running.
func TestExpiryDuringARecheck(t *testing.T) {
	for name, c := range map[string]struct {
		result c3Result
		want   types.OrderPayStatusV1
	}{
		"passes": {c3Pass(), payPaid},
		"fails":  {hardFail(), payRefunded},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFreezeFixture(t, 2, nil)
			f.auditing(t, 2)
			id := f.orders[0]
			require.Equal(t, payRecheckHeld, f.pay(t, id))
			f.expire(t)
			require.Equal(t, payReviewHeld, f.pay(t, id))
			require.Equal(t, reviewAuditOpen, f.reviewOrder(t, id).Reason)
			require.Zero(t, f.batch(t).RecheckHeldCount)
			f.requireFreezeRoundTrip(t, "a recheck in review")
			f.passes(t, id, c.result)
			f.run(t, f.last+5)
			if c.want == payPaid {
				f.until(t, "not paid", func() bool { return f.pay(t, id) == payPaid })
			}
			require.Equal(t, c.want, f.pay(t, id))
			f.recheckGone(t)
		})
	}
}

// The rows of a sweep go with it.
func TestExpiryLeavesNothingBehind(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	f.expire(t)
	f.run(t, f.last+5)
	for name, any := range map[string]func() (bool, error){
		"work":   func() (bool, error) { return v1AnyRow(f.ctx, f.keeper.Freeze.SweepWork, nil) },
		"failed": func() (bool, error) { return v1AnyRow(f.ctx, f.keeper.Freeze.SortFailed, nil) },
		"wake":   func() (bool, error) { return v1AnyRow(f.ctx, f.keeper.Freeze.Wake, nil) },
		"due": func() (bool, error) {
			return v1AnyRow(f.ctx, f.keeper.Freeze.ReviewDue, collections.NewPrefixedTripleRange[types.AddrKey, uint64, types.Hash32Key](f.workerKey(t)))
		},
	} {
		left, err := any()
		require.NoError(t, err)
		require.False(t, left, name)
	}
}

// Evidence that waits for the end of a recheck decides the order when a case takes it.
func TestExpiryOfAnEquivocalOrderInARecheck(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	f.auditing(t, 2)
	id := f.orders[0]
	f.equivocate(t, id)
	require.Equal(t, payRecheckHeld, f.pay(t, id))
	f.beginExpiry(t)
	require.NoError(t, f.keeper.sortIfDue(f.at(int64(f.last)), types.NewTaskKey(id)))
	freeze, _ := f.freeze(t)
	require.Equal(t, uint64(1), freeze.SortedRefunded.Orders)
	f.thaw(t)
	_, err := f.tryResolve(nil, reviewPay, id)
	require.Error(t, err)
	f.requireFreezeRoundTrip(t, "decided by the evidence")
	f.passes(t, id, c3Pass())
	f.run(t, f.last+3)
	require.Equal(t, payRefunded, f.pay(t, id))
}

// A penalty stops the sweep, but not the sorting of an order that is about to change.
func TestExpirySortsAChangedOrderUnderAPenalty(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	f.beginExpiry(t)
	f.cheat(t, f.orders[0])
	require.NoError(t, f.keeper.sortIfDue(f.at(int64(f.last)), types.NewTaskKey(f.orders[1])))
	require.Equal(t, payReviewHeld, f.pay(t, f.orders[1]))
	require.Equal(t, payBatchDue, f.pay(t, f.orders[0]))
	f.requireFreezeRoundTrip(t, "one is sorted")
}

// A window for the material that was open at the limit is not over because the sweep
// comes later.
func TestExpiryWithTheMaterialWindowOpen(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	f.beginExpiry(t)
	freeze, _ := f.freeze(t)
	lock := f.lock(t)
	lock.Phase, lock.DueHeight = types.V1MaterialPhaseV1_V1_MATERIAL_PHASE_V1_AWAITING_LATE, freeze.ExpiredHeight+1
	require.NoError(t, f.keeper.V1C2.MaterialLock.Set(f.ctx, f.taskKey, lock))
	require.NoError(t, f.keeper.sortIfDue(f.at(int64(freeze.ExpiredHeight+5)), f.taskKey))
	require.Equal(t, reviewUndecided, f.reviewOrder(t, f.origin).Decision)
}

// With both sweeps running, one that does not cover an order leaves it to the other.
func TestExpiryWithBothSweeps(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	f.beginExpiry(t)
	freeze, _ := f.freeze(t)
	key := types.NewTaskKey(f.orders[0])
	meta, err := f.keeper.V1.AuditMeta.Get(f.ctx, key)
	require.NoError(t, err)
	freeze.CarriedCursor, freeze.CarriedExpiredHeight = &types.SettlementSweepCursorV1{Stage: sweepBatches}, meta.ReceiptHeight-1
	freeze.CarriedSortedPaid, freeze.CarriedSortedRefunded, freeze.CarriedSortedReviewed = noOrders(), noOrders(), noOrders()
	require.NoError(t, f.keeper.Freeze.Row.Set(f.ctx, f.workerKey(t), freeze))
	require.NoError(t, f.keeper.Freeze.Carry.Set(f.ctx, f.workerKey(t), types.WorkerFreezeCarryState{
		Worker: f.worker, FrozenMs: types.RecommendedFreezeMaxSeconds * freezeMillisecondsPerSecond, Ended: freeze.Started,
	}))
	require.NoError(t, f.keeper.sortIfDue(f.at(int64(f.last)), key))
	require.Equal(t, payReviewHeld, f.pay(t, f.orders[0]))
}

// An import does not take an order in review that no case has.
func TestExpiryImportWithoutTheCase(t *testing.T) {
	f := newFreezeFixture(t, 0, nil)
	require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
	f.expire(t)
	genesis := f.requireFreezeRoundTrip(t, "in review")
	genesis.Freeze.ReviewCases, genesis.Freeze.ReviewOrders = nil, nil
	f.clearFreeze(t)
	require.ErrorContains(t, f.keeper.initFreezeGenesis(f.ctx, genesis), "is not settled")
}

// What a review holds does not make the next freeze of new orders shorter.
func TestExpiryLeavesNothingToCarry(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
	f.expire(t)
	require.Equal(t, payReviewHeld, f.pay(t, f.orders[0]))
	carried := func() bool {
		has, err := f.keeper.Freeze.Carry.Has(f.ctx, f.workerKey(t))
		require.NoError(t, err)
		return has
	}
	require.False(t, carried())
	f.freezeNow(t)
	f.closeCauses(t, freezeWithdrawn)
	_, frozen := f.freeze(t)
	require.False(t, frozen)
	require.False(t, carried())
}

// An order whose billing hold sits in quarantine is taken into review, and the end of the
// quarantine does not refund it after that.
func TestExpiryTakesAnOrderOutOfTheQuarantine(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
	f.unproven(t, f.origin)
	f.changeMeta(t, f.origin, func(meta *types.TaskAuditMetaState) {
		meta.TriggerKind = types.AuditTriggerKindV1_AUDIT_TRIGGER_KIND_V1_BILLING_PENDING
	})
	f.auditTimesOut(t)
	f.beginExpiry(t)
	meta := f.meta(t)
	require.True(t, meta.SettlementHeldForBilling)
	const queue = types.V1QueueKindV1_V1_QUEUE_KIND_V1_BILLING_HOLD
	require.NoError(t, f.keeper.V1.BillingHoldDue.Remove(f.ctx, types.NewDeadlineIndexKey(meta.HoldExpireHeight, f.taskKey)))
	meta.QuarantinedQueue, meta.FirstQuarantinedHeight, meta.QuarantineRetryHeight = queue, f.last, f.last
	require.NoError(t, f.keeper.V1.AuditMeta.Set(f.ctx, f.taskKey, meta))
	require.NoError(t, f.keeper.V1.Quarantine.Set(f.ctx, v1QuarantineKey(f.last, queue, f.taskKey)))
	require.NoError(t, f.keeper.v1CloseQuarantinedTask(f.at(int64(f.last)), f.taskKey, meta, f.last))
	require.False(t, f.quarantined(t, queue))
	require.Zero(t, f.meta(t).ForceClosedHeight)
	require.Equal(t, reviewUndecided, f.reviewOrder(t, f.origin).Decision)
	f.thaw(t)
	require.Equal(t, payOpenReview, f.pay(t, f.origin))
	f.requireFreezeRoundTrip(t, "out of the quarantine")
}
