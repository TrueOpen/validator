package keeper

import (
	"fmt"
	"math/rand"
	"testing"

	"cosmossdk.io/collections"
	"github.com/stretchr/testify/require"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// Tests of the switch of a running chain to freeze_rule 1 (freeze_upgrade.go).

// newUpgradeFixture is the recheck fixture on a chain that has everything freeze_rule 1
// requires, and not the rule. Every order is bound to the parameters of now.
func newUpgradeFixture(t *testing.T, n int, change func(*types.VerificationParamsV1)) *rcFixture {
	t.Helper()
	f := newRCFixture(t, n, func(v *types.VerificationParamsV1) {
		freezeOn(v)
		*v = v.WithFreezeOf(types.VerificationParamsV1{})
		if change != nil {
			change(v)
		}
	})
	require.Nil(t, f.batch(t).Created)
	version, err := f.keeper.currentParamsVersion(f.ctx)
	require.NoError(t, err)
	for _, id := range append([][]byte{f.origin}, f.orders...) {
		require.NoError(t, f.keeper.TaskParamsVersion.Set(f.ctx, types.Hash32Key(id), version))
	}
	return f
}

// upgrade switches to the rule and checks that the new state is one a chain can export
// and import.
func (f *rcFixture) upgrade(t *testing.T) {
	t.Helper()
	next := f.v1Params.WithRecommendedFreeze(v1TestAddress(0xab))
	require.NoError(t, f.keeper.EnableFreezeRule(f.at(int64(f.last)), next))
	f.v1Params = next
	params, err := f.keeper.ParamsForTask(f.ctx, f.origin2key())
	require.NoError(t, err)
	require.True(t, params.Verification.FreezeOn(), "the rule holds for the orders of before")
	queued, err := v1AnyRow(f.ctx, f.keeper.WorkerBatchQueue, nil)
	require.NoError(t, err)
	require.False(t, queued)
	require.Zero(t, f.batch(t).PendingCheatHoldCount)
	f.requireSound(t)
	f.requireFreezeRoundTrip(t, "upgraded")
	require.NoError(t, f.keeper.EnableFreezeRule(f.at(int64(f.last)), next), "a second time changes nothing")
}

func (f *rcFixture) allFinal(t *testing.T) {
	t.Helper()
	f.until(t, "not every order came to its end", func() bool {
		for _, id := range append([][]byte{f.origin}, f.orders...) {
			if !types.OrderPayFinal(f.pay(t, id)) {
				return false
			}
		}
		return true
	})
	f.requireSound(t)
	f.requireFreezeRoundTrip(t, "at the end")
	require.Zero(t, f.bank.module(shared.TaskChallengeEffectModuleName))
}

// Whatever a batch waits for, its orders are paid once, and the same as without the
// upgrade.
func TestFreezeUpgradePaysEveryBatch(t *testing.T) {
	for name, before := range map[string]func(*testing.T, *rcFixture){
		"open": func(*testing.T, *rcFixture) {},
		"settled, not paid": func(t *testing.T, f *rcFixture) {
			f.passes(t, f.origin, c3Pass())
			require.NotEqual(t, batchSettled, f.batch(t).Status)
		},
		"queued": func(t *testing.T, f *rcFixture) {
			f.passes(t, f.origin, c3Pass())
			f.recheckGone(t)
			batch, key := f.batch(t), collections.Join(f.workerKey(t), uint64(0))
			batch.Status = batchClosing
			require.NoError(t, f.keeper.v1QueueBatchIfPayable(f.at(int64(f.last)), key, &batch, f.last))
			require.Equal(t, batchQueued, batch.Status)
			require.NoError(t, f.keeper.WriteWorkerBatch(f.ctx, key, batch))
		},
		"paid": func(t *testing.T, f *rcFixture) {
			f.passes(t, f.origin, c3Pass())
			f.settled(t)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newUpgradeFixture(t, 3, nil)
			before(t, f)
			f.upgrade(t)
			if meta := f.meta(t); meta.Conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSPECIFIED {
				f.passes(t, f.origin, c3Pass())
			}
			f.allFinal(t)
			require.Equal(t, 4*v1WorkerNet, f.st.earnings[f.worker])
		})
	}
}

// A recheck whose order is not concluded freezes the Worker, one past that point does
// not. Both come to their end.
func TestFreezeUpgradeDuringARecheck(t *testing.T) {
	t.Run("holding", func(t *testing.T) {
		f := newUpgradeFixture(t, 3, nil)
		f.held(t)
		f.upgrade(t)
		require.Equal(t, causeCount{freezeMaterial: 1}, f.causes(t))
		require.Equal(t, payRecheckHeld, f.pay(t, f.orders[0]))
		f.passes(t, f.origin, c3Pass())
		_, frozen := f.freeze(t)
		require.False(t, frozen, "the material turned up")
		f.allFinal(t)
		require.Equal(t, 4*v1WorkerNet, f.st.earnings[f.worker])
	})
	t.Run("auditing", func(t *testing.T) {
		f := newUpgradeFixture(t, 3, nil)
		f.auditing(t, 3)
		f.upgrade(t)
		_, frozen := f.freeze(t)
		require.False(t, frozen)
		for _, id := range f.orders {
			f.passes(t, id, c3Pass())
		}
		f.recheckGone(t)
		f.allFinal(t)
		require.Equal(t, 3*v1WorkerNet, f.st.earnings[f.worker])
	})
}

// An escalation goes on under the rule and holds the pay until it is complete.
func TestFreezeUpgradeDuringAnEscalation(t *testing.T) {
	f := newUpgradeFixture(t, 2, nil)
	f.passes(t, f.origin, c3Pass())
	escalation := f.escalate(t)
	require.False(t, freezeRuleEscalation(escalation))
	f.upgrade(t)
	escalation, _ = f.escalation(t)
	require.True(t, freezeRuleEscalation(escalation))
	require.Equal(t, causeCount{freezeHardReject: 1}, f.causes(t))
	earned := f.st.earnings[f.worker]
	for i := uint32(0); i < escalation.TargetOrders; i++ {
		f.ends(t, byte(0x60+i), 102, escalation.EscalationId, pass)
	}
	require.Empty(t, f.causes(t))
	require.Equal(t, earned, f.st.earnings[f.worker])
	f.moveClock(t, types.RecommendedFreezeMinSeconds)
	f.run(t, f.last+2)
	_, frozen := f.freeze(t)
	require.False(t, frozen)
}

// A pending penalty holds the Worker instead of its batch.
func TestFreezeUpgradeWithAPendingPenalty(t *testing.T) {
	t.Run("batch not paid", func(t *testing.T) {
		f := newUpgradeFixture(t, 2, nil)
		f.passes(t, f.origin, c3Pass())
		require.True(t, f.cheat(t, f.orders[0]).BatchHoldApplied)
		f.upgrade(t)
		effect := f.pendingEffects(t)[0]
		require.False(t, effect.BatchHoldApplied)
		require.Equal(t, causeCount{freezePenalty: 1}, f.causes(t))
		f.run(t, effect.ExecuteAtHeight+1)
		require.Empty(t, f.pendingEffects(t), "it is executed as one of the rule")
		f.allFinal(t)
		require.Zero(t, f.st.earnings[f.worker])
		require.Equal(t, 3*v1WorkerNet, f.batchForfeited(t))
	})
	t.Run("orders of a paid batch wait for it", func(t *testing.T) {
		f := newUpgradeFixture(t, 3, func(v *types.VerificationParamsV1) { v.RecheckUnpaidOrders = 2 })
		f.auditing(t, 2)
		f.settled(t)
		effect := f.cheat(t, f.origin)
		for _, id := range f.with(t, rcOrderAuditing) {
			f.passes(t, id, c3Pass())
		}
		waiting := f.with(t, rcOrderReleaseWait)
		require.Len(t, waiting, 2)
		f.upgrade(t)
		for _, id := range waiting {
			require.Equal(t, payLateDue, f.pay(t, id))
		}
		f.run(t, f.last+2)
		require.Equal(t, v1WorkerNet, f.st.earnings[f.worker])
		f.withdraw(t, effect)
		f.allFinal(t)
		require.Equal(t, 3*v1WorkerNet, f.st.earnings[f.worker])
	})
}

// A hit of before that came of a hard reject is hard evidence.
func TestFreezeUpgradeOfTheHits(t *testing.T) {
	f := newUpgradeFixture(t, 2, nil)
	f.hit(t, 1, f.orders[0], nil, true)
	require.False(t, f.hits(t)[0].HardEvidence)
	f.upgrade(t)
	require.True(t, f.hits(t)[0].HardEvidence)
	f.hit(t, 2, nil, nil, false)
	require.Len(t, f.pendingEffects(t), 1)
}

// A batch that was forfeited stays so, with the orders that end in it later.
func TestFreezeUpgradeAfterAForfeiture(t *testing.T) {
	f := newUpgradeFixture(t, 3, nil)
	f.auditing(t, 3)
	bad := f.orders[0]
	f.passes(t, bad, c3Result{mean: 200_000, billing: types.BillingCheckVerdictV1_BILLING_CHECK_VERDICT_V1_PASSED, units: anchorOnlyGenerated})
	f.cheat(t, bad)
	f.until(t, "the penalty was not executed", func() bool { return workerBatchForfeited(f.batch(t).Status) })
	batch, key, late := f.batch(t), collections.Join(f.workerKey(t), uint64(0)), types.NewTaskKey(bytes32(0x99))
	batch.OpenTaskCount++
	batch.TaskCount++
	require.NoError(t, f.keeper.WriteWorkerBatch(f.ctx, key, batch))
	require.NoError(t, f.keeper.WorkerBatchTask.Set(f.ctx, late, types.WorkerBatchTaskState{TaskId: late, OperatorAddress: f.worker, WorkerNet: shared.NewAmount(0)}))
	f.upgrade(t)
	require.Equal(t, payRefunded, f.pay(t, bad))
	require.Equal(t, payForfeited, f.pay(t, f.orders[1]))
	require.Equal(t, payOpen, f.pay(t, late))

	fund := f.bank.module(hubtypes.SecurityFundModuleName)
	f.bank.fund(shared.TaskChallengeEffectModuleName, int64(v1WorkerNet))
	f.total = f.bank.total()
	require.NoError(t, f.keeper.closeWorkerBatchTask(f.at(int64(f.last)), late, v1WorkerNet, false, types.WorkerBatchStatusV1_WORKER_BATCH_STATUS_V1_UNSPECIFIED, false, f.last))
	require.Equal(t, payForfeited, f.pay(t, late))
	require.EqualValues(t, uint64(fund)+v1WorkerNet, f.bank.module(hubtypes.SecurityFundModuleName))
	f.recheckGone(t)
	f.requireSound(t)
	require.Zero(t, f.st.earnings[f.worker])
	require.NoError(t, types.ValidateFreezeGenesis(f.freezeGenesis(t)))
}

// An order whose receipt was confirmed and that waits for its draw is paid once.
func TestFreezeUpgradeOfAConfirmedReceipt(t *testing.T) {
	f := newUpgradeFixture(t, 2, nil)
	id := rcOrderID(80)
	key := types.NewTaskKey(id)
	f.cloneOrder(t, id)
	f.orders = f.orders[:len(f.orders)-1]
	none := types.WorkerBatchStatusV1_WORKER_BATCH_STATUS_V1_UNSPECIFIED
	require.NoError(t, f.keeper.closeWorkerBatchTask(f.at(int64(f.last)), key, 0, false, none, false, f.last))
	meta, err := f.keeper.V1.AuditMeta.Get(f.ctx, key)
	require.NoError(t, err)
	meta.ReceiptConfirmation = receiptConfirmed
	require.NoError(t, f.keeper.V1.AuditMeta.Set(f.ctx, key, meta))
	require.NoError(t, f.keeper.TaskSettlement.Remove(f.ctx, key))
	f.upgrade(t)
	require.Equal(t, payOpen, f.pay(t, id))
	require.NoError(t, f.keeper.v1RejoinWorkerBatch(f.at(int64(f.last)), key))
	require.NoError(t, f.keeper.closeWorkerBatchTask(f.ctx, key, v1WorkerNet, true, none, false, f.last))
	f.bank.fund(shared.TaskChallengeEffectModuleName, int64(v1WorkerNet))
	f.total = f.bank.total()
	f.orders = append(f.orders, id)
	f.passes(t, f.origin, c3Pass())
	f.allFinal(t)
	require.Equal(t, 4*v1WorkerNet, f.st.earnings[f.worker])
}

// What a recheck took from an unpaid batch is known at the upgrade however long ago it was.
func TestFreezeUpgradeAfterAnOldRefund(t *testing.T) {
	f := newUpgradeFixture(t, 3, nil)
	f.auditing(t, 3)
	id := f.orders[0]
	f.passes(t, id, c3Result{mean: 200_000, billing: types.BillingCheckVerdictV1_BILLING_CHECK_VERDICT_V1_PASSED, units: anchorOnlyGenerated})
	order, found := f.order(t, id)
	require.True(t, found)
	require.Equal(t, rcOrderRefunded, order.Status)
	keeps := func() bool {
		keeps, err := f.keeper.v1RecheckKeepsTask(f.ctx, types.NewTaskKey(id))
		require.NoError(t, err)
		return keeps
	}
	require.False(t, workerBatchEnded(f.batch(t).Status))
	require.True(t, keeps())
	batch := f.batch(t)
	paid := batch
	paid.Status = batchSettled
	require.NoError(t, f.keeper.WorkerBatch.Set(f.ctx, collections.Join(f.workerKey(t), uint64(0)), paid))
	order.Holds = 0
	require.NoError(t, f.keeper.V1RC.Order.Set(f.ctx, types.NewTaskKey(id), order))
	require.False(t, keeps(), "its batch is paid")
	require.NoError(t, f.keeper.WorkerBatch.Set(f.ctx, collections.Join(f.workerKey(t), uint64(0)), batch))
	require.True(t, keeps(), "no recheck holds it, its batch is not paid")
}

// An order that was closed while its receipt waited is at its end.
func TestFreezeUpgradeOfAClosedReceipt(t *testing.T) {
	f := newUpgradeFixture(t, 1, nil)
	for i, waits := range []types.ReceiptConfirmationV1{receiptPending, receiptConfirmed} {
		id := rcOrderID(80 + i)
		key := types.NewTaskKey(id)
		f.cloneOrder(t, id)
		require.NoError(t, f.keeper.closeWorkerBatchTask(f.at(int64(f.last)), key, 0, false,
			types.WorkerBatchStatusV1_WORKER_BATCH_STATUS_V1_UNSPECIFIED, false, f.last))
		meta, err := f.keeper.V1.AuditMeta.Get(f.ctx, key)
		require.NoError(t, err)
		meta.ReceiptConfirmation, meta.ForceClosedHeight = waits, f.last
		require.NoError(t, f.keeper.V1.AuditMeta.Set(f.ctx, key, meta))
		require.NoError(t, f.keeper.TaskSettlement.Remove(f.ctx, key))
	}
	f.upgrade(t)
	require.Equal(t, payRefunded, f.pay(t, rcOrderID(80)))
	require.Equal(t, payRefunded, f.pay(t, rcOrderID(81)))
	f.passes(t, f.origin, c3Pass())
	f.allFinal(t)
}

// One order of a paid batch lost its money before the upgrade while its recheck went on,
// another one is held after it.
func TestFreezeUpgradeWithAnOldAndANewHold(t *testing.T) {
	f := newUpgradeFixture(t, 3, func(v *types.VerificationParamsV1) { v.RecheckUnpaidOrders = 2 })
	f.auditing(t, 2)
	f.settled(t)
	lost := f.with(t, rcOrderAuditing)
	f.cheat(t, f.origin)
	f.until(t, "the penalty was not executed", func() bool { return f.batch(t).RecheckHeldCount == 0 })
	require.Equal(t, batchSettled, f.batch(t).Status)
	f.upgrade(t)
	require.Equal(t, payForfeited, f.pay(t, lost[0]))
	member, batch, key, _, err := f.keeper.workerBatchOfTask(f.ctx, types.NewTaskKey(lost[1]))
	require.NoError(t, err)
	member.PayStatus = payRecheckHeld
	require.NoError(t, f.keeper.WorkerBatchTask.Set(f.ctx, types.NewTaskKey(lost[1]), member))
	batch.RecheckHeldCount, batch.RecheckHeldAmount = 1, v1AmountPointer(v1WorkerNet)
	batch.MemberNetTotal = v1AmountPointer(v1WorkerNet + mustAmount(*batch.MemberNetTotal))
	require.NoError(t, f.keeper.WriteWorkerBatch(f.ctx, key, batch))
	f.bank.fund(shared.TaskChallengeEffectModuleName, int64(v1WorkerNet))
	f.total = f.bank.total()
	f.requireFreezeRoundTrip(t, "one lost, one held")
}

// Only an upgrade switches the rule, and only on a chain that is ready for it.
func TestFreezeUpgradeRefused(t *testing.T) {
	f := newUpgradeFixture(t, 1, nil)
	require.Error(t, f.keeper.EnableFreezeRule(f.ctx, f.v1Params), "the rule is not in the parameters")
	next := f.v1Params.WithRecommendedFreeze(v1TestAddress(0xab))
	require.Error(t, types.CheckFreezeRuleChange(f.v1Params.Verification, next.Verification))
	next.Verification.FreezeInflightCap = 0
	require.Error(t, f.keeper.EnableFreezeRule(f.ctx, next))
	for name, rows := range f.freezeRows(t) {
		require.Empty(t, rows, name)
	}
}

// The steps of TestFreezeRandomSteps after an upgrade at a random point of random steps
// under freeze_rule 0.
func TestFreezeUpgradeRandomSteps(t *testing.T) {
	for seed := int64(1); seed <= 6; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			random := rand.New(rand.NewSource(seed))
			f := newUpgradeFixture(t, 4, nil)
			if seed%2 == 0 {
				f.passes(t, f.origin, c3Pass())
			} else {
				f.auditing(t, 4)
			}
			for step := random.Intn(60); step > 0; step-- {
				switch random.Intn(6) {
				case 0:
					if effects := f.pendingEffects(t); len(effects) != 0 {
						f.withdraw(t, effects[0])
					} else {
						f.cheat(t, f.orders[0])
					}
				case 1:
					if open := f.with(t, rcOrderAuditing); len(open) != 0 {
						f.passes(t, open[0], c3Pass())
					}
				default:
					f.run(t, f.last+1+uint64(random.Intn(100)))
				}
				f.requireSound(t)
			}
			f.upgrade(t)
			f.randomFreezeSteps(t, random, 600, true)
		})
	}
}
