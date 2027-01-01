package keeper

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"math/rand"
	"path/filepath"
	"strings"
	"testing"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// Tests that every way an order can be paid under freeze_rule 1 goes through the queue
// of the Workers (worker_pay.go, order_pay.go).

// Whatever credits earnings directly is on this list. What an order earned its Worker is
// credited by creditWorkerNet alone, and by the paths of freeze_rule 0.
func TestOnlyListedPathsCreditEarnings(t *testing.T) {
	want := map[string]int{
		// Under freeze_rule 1.
		"task/creditWorkerNet CreditTaskSettlementEarnings": 1,
		"task/payWorkerNet creditWorkerNet":                 1,
		// Under freeze_rule 0.
		"task/payWorkerBatch CreditTaskSettlementEarnings": 1,
		// Everybody else a settled order pays. What the Worker earned is left out when it is held.
		"task/applySettlementPlan CreditTaskSettlementEarnings": 1,
		// Gas of an order that failed, and the fees of the Verifiers.
		"task/applyPreVerificationFailure CreditTaskSettlementEarnings": 1,
		"task/v1PoolDisburse CreditTaskSettlementEarnings":              1,
		// The compensation a gateway owes, and what a penalty pays out.
		"hub/debitDispatchAccount CreditTaskSettlementEarnings": 1,
		"hub/ApplyV1WorkerPenalty CreditTaskSettlementEarnings": 1,
		// The token billing rules, which the mainnet genesis refuses.
		"task/ClaimPreDispatchTicket CreditTaskSettlementEarnings":               1,
		"task/SubmitMalformedOpeningPanelVote CreditTaskSettlementEarnings":      1,
		"task/SubmitMalformedOpeningVoteByOperator CreditTaskSettlementEarnings": 1,
		"task/unlockWorkerEpochPendingEarnings CreditTaskSettlementEarnings":     1,
	}
	got := make(map[string]int)
	for _, dir := range []string{"../../hub/keeper", "../../task/keeper"} {
		module := filepath.Base(filepath.Dir(dir))
		files, err := filepath.Glob(filepath.Join(dir, "*.go"))
		require.NoError(t, err)
		require.NotEmpty(t, files)
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			tree, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
			require.NoError(t, err)
			for _, decl := range tree.Decls {
				function, ok := decl.(*ast.FuncDecl)
				if !ok || function.Body == nil {
					continue
				}
				ast.Inspect(function.Body, func(node ast.Node) bool {
					if name, ok := node.(*ast.SelectorExpr); ok && (name.Sel.Name == "CreditTaskSettlementEarnings" || name.Sel.Name == "creditWorkerNet") {
						got[module+"/"+function.Name.Name+" "+name.Sel.Name]++
					}
					return true
				})
			}
		}
	}
	require.Equal(t, want, got)
}

// withdrawn ends the freeze as if it had never been.
func (f *rcFixture) withdrawn(t *testing.T) {
	t.Helper()
	f.closeCauses(t, freezeWithdrawn)
	_, frozen := f.freeze(t)
	require.False(t, frozen)
}

func (f *rcFixture) freezeNow(t *testing.T) {
	t.Helper()
	require.NoError(t, f.keeper.addFreezeCause(f.at(int64(f.last)), f.worker, hardRejectCause(bytes32(0xf1)), f.last))
}

// An order that is settled while the Worker is frozen waits, whichever way it would have
// been paid, and is paid once afterwards.
func TestFreezeHoldsLatePayments(t *testing.T) {
	for name, c := range map[string]struct {
		stage  func(t *testing.T, f *rcFixture) []byte
		settle func(t *testing.T, f *rcFixture, id []byte)
	}{
		"settled after its batch was paid": {
			stage: func(t *testing.T, f *rcFixture) []byte {
				id := rcOrderID(80)
				f.cloneOrder(t, id)
				f.orders = f.orders[:len(f.orders)-1]
				require.NoError(t, f.keeper.detachOpenOrder(f.at(int64(f.last)), types.NewTaskKey(id), f.last))
				f.passes(t, f.origin, c3Pass())
				f.settled(t)
				return id
			},
			settle: func(t *testing.T, f *rcFixture, id []byte) {
				ctx, key := f.at(int64(f.last)), types.NewTaskKey(id)
				meta, err := f.keeper.V1.AuditMeta.Get(ctx, key)
				require.NoError(t, err)
				meta.ReceiptConfirmation = receiptConfirmed
				require.NoError(t, f.keeper.V1.AuditMeta.Set(ctx, key, meta))
				require.NoError(t, f.keeper.v1RejoinWorkerBatch(ctx, key))
				require.NoError(t, f.keeper.closeWorkerBatchTask(ctx, key, v1WorkerNet, true, types.WorkerBatchStatusV1_WORKER_BATCH_STATUS_V1_UNSPECIFIED, false, f.last))
				f.bank.fund(shared.TaskChallengeEffectModuleName, int64(v1WorkerNet))
				f.total = f.bank.total()
			},
		},
		"let go by a recheck after its batch was paid": {
			stage: func(t *testing.T, f *rcFixture) []byte {
				f.auditing(t, 2)
				_, err := f.dismiss(t, freezeMaterial, f.origin, nil)
				require.NoError(t, err)
				f.settled(t)
				return f.orders[0]
			},
			settle: func(t *testing.T, f *rcFixture, id []byte) { f.passes(t, id, c3Pass()) },
		},
		"in no batch": {
			stage: func(t *testing.T, f *rcFixture) []byte {
				_, batch, key, found, err := f.keeper.workerBatchOfTask(f.ctx, f.origin2key())
				require.NoError(t, err)
				require.True(t, found)
				require.NoError(t, f.keeper.WorkerBatchTask.Remove(f.ctx, f.origin2key()))
				batch.OpenTaskCount--
				require.NoError(t, f.keeper.WriteWorkerBatch(f.ctx, key, batch))
				return f.origin
			},
			settle: func(t *testing.T, f *rcFixture, id []byte) { f.passes(t, id, c3Pass()) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFreezeFixture(t, 2, nil)
			id := c.stage(t, f)
			paid := f.st.earnings[f.worker]
			f.freezeNow(t)
			c.settle(t, f, id)
			require.Equal(t, payLateDue, f.pay(t, id))
			f.run(t, f.last+5)
			require.Equal(t, payLateDue, f.pay(t, id))
			require.Equal(t, paid, f.st.earnings[f.worker])
			f.requireFreezeRoundTrip(t, name)
			f.withdrawn(t)
			f.run(t, f.last+1)
			require.Equal(t, payPaid, f.pay(t, id))
			require.Equal(t, paid+v1WorkerNet, f.st.earnings[f.worker])
			f.run(t, f.last+20)
			require.Equal(t, paid+v1WorkerNet, f.st.earnings[f.worker], "once")
		})
	}
}

// A billing check that comes late settles the order; that pays nothing by itself.
func TestFreezeHoldsALateBillingCheck(t *testing.T) {
	f := newV1FixtureUndispatched(t, false)
	freezeOn(&f.v1Params.Verification)
	require.NoError(t, f.v1Params.Validate())
	require.NoError(t, f.keeper.Params.Set(f.ctx, f.v1Params))
	held := f.heldTask(t)
	require.NoError(t, f.keeper.addFreezeCause(f.at(int64(held)), f.worker, hardRejectCause(bytes32(1)), held))
	before := f.balances()
	meta := f.meta(t)
	require.NoError(t, f.keeper.v1ReleaseBillingHold(f.at(int64(held+10)), f.taskKey, &meta, 4, held+10))
	pay, found, err := f.keeper.orderPay(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, payBatchDue, pay.Status)
	require.Zero(t, f.st.earnings[f.worker])
	require.Positive(t, f.balances().held-before.held)
	f.requireConserved(t)
}

// What an order earns in a block is not paid in it when the same block finds a fault
// later on: the queue is served last.
func TestFreezeFaultInTheBlockOfThePayment(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	f.passes(t, f.origin, c3Pass())
	f.until(t, "nearly there", func() bool { return f.batch(t).Status == batchPublishing })
	key := collections.Join(f.workerKey(t), uint64(0))
	batch := f.batch(t)
	ctx := f.at(int64(f.last))
	batch.Status, batch.QueuedHeight = batchQueued, f.last
	require.NoError(t, f.keeper.writePayableBatch(ctx, key, batch))
	queued, err := f.keeper.Freeze.PayQueue.Has(ctx, key.K1())
	require.NoError(t, err)
	require.True(t, queued)
	f.freezeNow(t)
	require.NoError(t, f.keeper.processWorkerPay(ctx, f.last, 16))
	require.Zero(t, f.st.earnings[f.worker])
	require.ErrorContains(t, f.keeper.payFrozenRuleBatch(ctx, key, f.last), "pay of the Worker is held")
	f.withdrawn(t)
	require.NoError(t, f.keeper.processWorkerPay(ctx, f.last, 16))
	require.Equal(t, 2*v1WorkerNet, f.st.earnings[f.worker])
}

// A freeze holds the batches of a Worker in whatever state they are.
func TestFreezeHoldsBatchesInEveryState(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	f.freezeNow(t)
	worker := f.workerKey(t)
	for i, status := range []types.WorkerBatchStatusV1{batchOpen, batchClosing, batchPublishing, batchQueued} {
		f.addBatch(t, f.worker, uint64(i+1), status)
	}
	require.NoError(t, f.keeper.enterPayQueue(f.ctx, worker))
	require.NoError(t, f.keeper.processWorkerPay(f.ctx, f.last, 16))
	require.Zero(t, f.st.earnings[f.worker])
	f.withdrawn(t)
	require.NoError(t, f.keeper.processWorkerPay(f.ctx, f.last, 16))
	require.Equal(t, uint64(100), f.st.earnings[f.worker], "only the one that was ready")
}

// addBatch gives a Worker a batch that owes it 100.
func (f *rcFixture) addBatch(t *testing.T, address string, period uint64, status types.WorkerBatchStatusV1) {
	t.Helper()
	worker, err := f.keeper.v1WorkerKey(address)
	require.NoError(t, err)
	batch := f.batch(t)
	batch.OperatorAddress, batch.Period, batch.Status = address, period, status
	batch.OpenTaskCount, batch.WorkerDue, batch.MemberNetTotal = 0, shared.NewAmount(100), v1AmountPointer(100)
	require.NoError(t, f.keeper.writePayableBatch(f.ctx, collections.Join(worker, period), batch))
	f.bank.fund(shared.TaskChallengeEffectModuleName, 100)
	f.total = f.bank.total()
}

// A Worker that is let go with a thousand batches keeps nobody waiting.
func TestFreezeBacklogDoesNotBlockOthers(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	other := v1TestAddress(0x7a)
	f.freezeNow(t)
	for period := uint64(1); period <= 1_000; period++ {
		f.addBatch(t, f.worker, period, batchQueued)
	}
	f.addBatch(t, other, 1, batchQueued)
	require.NoError(t, f.keeper.processWorkerPay(f.ctx, f.last, 16))
	require.Equal(t, uint64(100), f.st.earnings[other])
	require.Zero(t, f.st.earnings[f.worker])

	f.withdrawn(t)
	f.addBatch(t, other, 2, batchQueued)
	require.NoError(t, f.keeper.processWorkerPay(f.ctx, f.last, 16))
	require.Equal(t, uint64(200), f.st.earnings[other], "in the same block")
	require.Equal(t, uint64(15*100), f.st.earnings[f.worker])
	for i := 0; i < 63; i++ {
		require.NoError(t, f.keeper.processWorkerPay(f.ctx, f.last, 16))
	}
	require.Equal(t, uint64(1_000*100), f.st.earnings[f.worker])
}

// An order that was refunded is not picked by a recheck: the others would pay for it.
func TestFreezeRefundedOrderIsNotHeld(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	f.equivocate(t, f.orders[0])
	require.Equal(t, payRefunded, f.pay(t, f.orders[0]))
	due := f.batch(t).WorkerDue
	member, batch, key, _, err := f.keeper.workerBatchOfTask(f.ctx, types.NewTaskKey(f.orders[0]))
	require.NoError(t, err)
	held, _, err := f.keeper.holdOrderForRecheck(f.ctx, key, member, batch)
	require.NoError(t, err)
	require.False(t, held)
	require.Equal(t, due, f.batch(t).WorkerDue)
}

// One cause that was looked into is enough for the shortest freeze, also when the rest
// were mistakes, and the terms of a freeze are those it began with.
func TestFreezeKeepsItsTerms(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	f.freezeNow(t)
	require.NoError(t, f.keeper.addFreezeCause(f.at(int64(f.last)), f.worker, types.FreezeCauseV1{Kind: freezeMaterial, TaskId: f.origin}, f.last))
	before, _ := f.freeze(t)
	f.v1Params.Verification.FreezeMinSeconds /= 2
	f.v1Params.Verification.FreezeMaxSeconds += 1_000
	require.NoError(t, f.keeper.Params.Set(f.ctx, f.v1Params))
	require.NoError(t, f.keeper.closeCauses(f.ctx, f.workerKey(t), freezeCleared, f.last, func(c types.FreezeCauseV1) bool { return c.Kind == freezeHardReject }))
	f.closeCauses(t, freezeWithdrawn)
	freeze, frozen := f.freeze(t)
	require.True(t, frozen)
	require.Equal(t, before.Terms, freeze.Terms)
	f.moveClock(t, before.Terms.MinSeconds-1)
	f.run(t, f.last)
	require.NoError(t, f.keeper.reviewFreeze(f.ctx, f.workerKey(t), freeze, f.last))
	_, frozen = f.freeze(t)
	require.True(t, frozen)
	f.moveClock(t, 1)
	f.run(t, f.last+1)
	_, frozen = f.freeze(t)
	require.False(t, frozen)
	f.freezeNow(t)
	freeze, _ = f.freeze(t)
	require.Equal(t, f.v1Params.Verification.FreezeMinSeconds, freeze.Terms.MinSeconds)
}

// An order taken during a freeze is audited, also when it is drawn after the end of it.
func TestFreezeOrdersAreAuditedAfterItEnds(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	f.freezeNow(t)
	id := rcOrderID(81)
	f.cloneOrder(t, id)
	f.withdrawn(t)
	meta, err := f.keeper.V1.AuditMeta.Get(f.ctx, types.NewTaskKey(id))
	require.NoError(t, err)
	decision, err := f.keeper.v1DecideDraw(f.ctx, meta, types.DrawHeightSeedState{}, bytes32(0xff), f.v1Params)
	require.NoError(t, err)
	require.True(t, decision.sampled)
	require.Equal(t, types.AuditTriggerKindV1_AUDIT_TRIGGER_KIND_V1_MUST_AUDIT, decision.trigger)
	require.Zero(t, f.must(t).Remaining)
	// It can have a slot of an escalation as well.
	escalation := f.openEscalation(t, 1, f.last+1)
	meta.RecordHeight = escalation.StartedHeight
	decision, err = f.keeper.v1DecideDraw(f.ctx, meta, types.DrawHeightSeedState{}, bytes32(0xff), f.v1Params)
	require.NoError(t, err)
	require.Equal(t, types.AuditTriggerKindV1_AUDIT_TRIGGER_KIND_V1_MUST_AUDIT, decision.trigger)
	require.Equal(t, escalation.EscalationId, decision.escalationID)
}

// Random freezes, ends, faults, settlements, outages and imports. After every step the
// sums of the batches, the derived rows and the account agree, and a frozen Worker is
// paid nothing.
func TestFreezeRandomSteps(t *testing.T) {
	for seed := int64(1); seed <= 4; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			random := rand.New(rand.NewSource(seed))
			f := newFreezeFixture(t, 4, nil)
			f.passes(t, f.origin, c3Pass())
			f.randomFreezeSteps(t, random, 2_500, false)
		})
	}
}

// The same steps with penalties that are executed: at the end every order is paid, refunded
// or forfeited once, and nothing is left behind.
func TestPenaltyRandomSteps(t *testing.T) {
	executed := make([]bool, 6)
	t.Run("seeds", func(t *testing.T) {
		for seed := range executed {
			t.Run(fmt.Sprint(seed), func(t *testing.T) {
				t.Parallel()
				f := newFreezeFixture(t, 4, func(v *types.VerificationParamsV1) { v.CheatTombstoneAt = 3; slowSweep(v) })
				f.passes(t, f.origin, c3Pass())
				f.randomFreezeSteps(t, rand.New(rand.NewSource(int64(seed))), 1_500, true)
				executed[seed] = len(f.st.c2.penalties) != 0 && f.batchForfeited(t) != 0
			})
		}
	})
	require.Contains(t, executed, true)
}

func (f *rcFixture) randomFreezeSteps(t *testing.T, random *rand.Rand, steps int, execute bool) {
	t.Helper()
	kinds := []types.FreezeCauseKindV1{freezeHardReject, freezeMaterial, freezeDispatch, freezeEquivocation}
	next, settled := byte(100), 0
	for step := 0; step < steps; step++ {
		freeze, frozen := f.freeze(t)
		earned, before := f.st.earnings[f.worker], f.payStatuses(t)
		held, sorted := f.stillHeld(t), f.batch(t).SortedFreezeId
		ran := false
		switch random.Intn(13) {
		case 0:
			cause := types.FreezeCauseV1{Kind: kinds[random.Intn(len(kinds))], TaskId: bytes32(byte(random.Intn(20) + 1))}
			require.NoError(t, f.keeper.addFreezeCause(f.at(int64(f.last)), f.worker, cause, f.last))
		case 1, 2:
			end := []types.FreezeCauseEndV1{freezeCleared, freezeWithdrawn}[random.Intn(2)]
			kind := kinds[random.Intn(len(kinds))]
			require.NoError(t, f.keeper.closeCauses(f.at(int64(f.last)), f.workerKey(t), end, f.last, func(c types.FreezeCauseV1) bool { return c.Kind == kind }))
		case 3:
			f.moveClock(t, uint64(random.Intn(100_000)))
		case 4:
			if _, running := f.forfeit(t); running {
				require.Error(t, f.resolvePenalty(f.pendingEffects(t)[0].EffectId, types.PendingCheatResolutionActionV1_PENDING_CHEAT_RESOLUTION_ACTION_V1_CANCEL))
			} else if effects := f.pendingEffects(t); len(effects) != 0 && execute && random.Intn(3) != 0 {
				f.rush(t, effects[0])
			} else if len(effects) != 0 {
				f.withdraw(t, effects[0])
			} else if random.Intn(4) == 0 {
				f.cheat(t, f.orders[0])
			}
		case 5:
			if settled < 60 {
				settled++
				next++
				f.settleLate(t, []byte{next, byte(settled)})
			}
		case 6:
			id := f.orders[random.Intn(len(f.orders))]
			if status := f.pay(t, id); random.Intn(8) == 0 && (status == payBatchDue || status == payLateDue) {
				require.NoError(t, f.keeper.refundEquivocalOrder(f.at(int64(f.last)), types.NewTaskKey(id), f.last))
			}
		case 7:
			if step%10 == 0 {
				f.requireFreezeRoundTrip(t, fmt.Sprint("step ", step))
			}
		case 8:
			f.randomDecision(t, random)
		default:
			ran = true
			f.run(t, f.last+1)
		}
		if !ran {
			require.Equal(t, earned, f.st.earnings[f.worker], "step %d", step)
		} else if (frozen || held) && f.stillHeld(t) {
			// A block can begin a sweep, end it and pay what it released.
			now, _ := f.freeze(t)
			sorting := func(freeze types.WorkerFreezeState) bool {
				return freeze.Phase == freezeExpiring || freeze.CarriedCursor != nil
			}
			swept := sorting(freeze) || sorting(now) || f.batch(t).SortedFreezeId != sorted
			for id, status := range f.payStatuses(t) {
				if status == payPaid && before[id] != payPaid && !swept {
					require.Equal(t, payReleased, before[id], "step %d", step)
				}
			}
		}
		require.NoError(t, types.ValidateFreezeGenesis(f.freezeGenesis(t)), "step %d", step)
		f.requireSound(t)
	}
	if _, running := f.forfeit(t); running {
		f.executed(t)
	}
	for _, effect := range f.pendingEffects(t) {
		f.withdraw(t, effect)
	}
	require.NoError(t, f.keeper.closeCauses(f.at(int64(f.last)), f.workerKey(t), freezeCleared, f.last, func(types.FreezeCauseV1) bool { return true }))
	f.moveClock(t, types.RecommendedFreezeMinSeconds)
	f.run(t, f.last+200)
	f.moveClock(t, types.RecommendedSettlementReviewSeconds)
	f.until(t, "not everything was paid", func() bool {
		for _, id := range f.orders {
			if !types.OrderPayFinal(f.pay(t, id)) {
				return false
			}
		}
		return true
	})
	paid := uint64(0)
	for _, id := range append([][]byte{f.origin}, f.orders...) {
		if f.pay(t, id) == payPaid {
			paid += v1WorkerNet
		}
	}
	require.Equal(t, paid, f.st.earnings[f.worker])
	require.Zero(t, f.bank.module(shared.TaskChallengeEffectModuleName))
}

func (f *rcFixture) payStatuses(t *testing.T) map[string]types.OrderPayStatusV1 {
	t.Helper()
	out := make(map[string]types.OrderPayStatusV1)
	for _, id := range append([][]byte{f.origin}, f.orders...) {
		out[string(id)] = f.pay(t, id)
	}
	return out
}

// randomDecision decides a few orders of an open review case, or all that are left.
func (f *rcFixture) randomDecision(t *testing.T, random *rand.Rand) {
	t.Helper()
	ids, err := f.keeper.openReviewsOf(f.ctx, f.workerKey(t))
	require.NoError(t, err)
	if len(ids) == 0 {
		return
	}
	id := ids[random.Intn(len(ids))]
	req := &types.MsgResolveSettlementReview{
		Authority: f.v1Params.Verification.SettlementReviewAuthority, CaseId: id, Reason: "random",
		Decision: []types.SettlementReviewDecisionV1{reviewPay, reviewRefund, reviewForfeit}[random.Intn(3)],
	}
	if random.Intn(3) != 0 {
		orders, err := f.keeper.reviewOrdersAfter(f.ctx, id, nil, 100)
		require.NoError(t, err)
		for _, order := range orders {
			if order.Decision == reviewUndecided && len(req.TaskIds) < 2 {
				req.TaskIds = append(req.TaskIds, order.TaskId)
			}
		}
	}
	cache, write := sdk.UnwrapSDKContext(f.at(int64(f.last))).CacheContext()
	if _, err := f.server.ResolveSettlementReview(cache, req); err == nil {
		write()
	}
}

func (f *rcFixture) stillHeld(t *testing.T) bool {
	t.Helper()
	frozen, penalty, err := f.keeper.workerPayHeld(f.ctx, f.workerKey(t))
	require.NoError(t, err)
	return frozen || penalty
}

// settleLate gives the Worker one more settled order of the period.
func (f *rcFixture) settleLate(t *testing.T, tag []byte) {
	t.Helper()
	id := bytes32(tag[0])
	id[0], id[1] = 0xcd, tag[1]
	ctx, key := f.at(int64(f.last)), types.NewTaskKey(id)
	core, err := f.keeper.TaskCore.Get(ctx, f.origin2key())
	require.NoError(t, err)
	core.TaskId = id
	require.NoError(t, f.keeper.TaskCore.Set(ctx, key, core))
	batchKey := collections.Join(f.workerKey(t), uint64(0))
	batch := f.batch(t)
	batch.OpenTaskCount++
	batch.TaskCount++
	require.NoError(t, f.keeper.WriteWorkerBatch(ctx, batchKey, batch))
	meta, err := f.keeper.V1.AuditMeta.Get(ctx, types.NewTaskKey(f.orders[0]))
	require.NoError(t, err)
	meta.RecheckOpen, meta.Sampled = false, false
	meta.Conclusion = types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSELECTED_PASS
	meta.TaskId, meta.ReviewCaseId, meta.RecordHeight, meta.ReceiptHeight, meta.ConclusionHeight = id, 0, f.last, f.last, f.last
	require.NoError(t, f.keeper.V1.AuditMeta.Set(ctx, key, meta))
	require.NoError(t, f.keeper.WorkerBatchTaskIndex.Set(ctx, collections.Join3(f.workerKey(t), uint64(0), key)))
	require.NoError(t, f.keeper.WorkerBatchTask.Set(ctx, key, types.WorkerBatchTaskState{
		TaskId: id, OperatorAddress: f.worker, WorkerNet: shared.NewAmount(0), PayStatus: payOpen,
	}))
	require.NoError(t, f.keeper.closeWorkerBatchTask(ctx, key, v1WorkerNet, false, types.WorkerBatchStatusV1_WORKER_BATCH_STATUS_V1_UNSPECIFIED, false, f.last))
	f.bank.fund(shared.TaskChallengeEffectModuleName, int64(v1WorkerNet))
	f.total = f.bank.total()
	f.orders = append(f.orders, id)
}
