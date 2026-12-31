package keeper

import (
	"testing"

	"cosmossdk.io/collections"
	storetypes "cosmossdk.io/store/types"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	hubtypes "github.com/TrueOpen/node/x/hub/types"
	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// Tests of the review of what a freeze left undecided (review_case.go, settlement_review.go).

const reviewDay = 86_400

// tryResolve sends a decision; a refused one leaves nothing behind.
func (f *rcFixture) tryResolve(change func(*types.MsgResolveSettlementReview), decision types.SettlementReviewDecisionV1, ids ...[]byte) (*types.MsgResolveSettlementReviewResponse, error) {
	req := &types.MsgResolveSettlementReview{
		Authority: f.v1Params.Verification.SettlementReviewAuthority, CaseId: 1, Decision: decision, TaskIds: ids, Reason: "looked into",
	}
	if change != nil {
		change(req)
	}
	cache, write := sdk.UnwrapSDKContext(f.at(int64(f.last))).CacheContext()
	response, err := f.server.ResolveSettlementReview(cache, req)
	if err == nil {
		write()
	}
	return response, err
}

func (f *rcFixture) decide(t *testing.T, decision types.SettlementReviewDecisionV1, ids ...[]byte) *types.MsgResolveSettlementReviewResponse {
	t.Helper()
	response, err := f.tryResolve(nil, decision, ids...)
	require.NoError(t, err)
	return response
}

// unproven takes the billing check of an order away.
func (f *rcFixture) unproven(t *testing.T, id []byte) {
	t.Helper()
	f.changeMeta(t, id, func(meta *types.TaskAuditMetaState) { meta.HasBuilderAttestation, meta.AttestedBillingUnits = false, 0 })
}

// prove has the Task Builder confirm the quantity of the fixture's order, which is in review.
func (f *rcFixture) prove(t *testing.T) {
	t.Helper()
	f.changeMeta(t, f.origin, func(meta *types.TaskAuditMetaState) {
		meta.HasBuilderAttestation, meta.AttestedBillingUnits = true, anchorOnlyGenerated
	})
	require.NoError(t, f.keeper.attestReviewed(f.at(int64(f.last)), f.taskKey, f.meta(t), f.last))
}

// auditTimesOut ends the audit of the fixture's order without a verdict.
func (f *rcFixture) auditTimesOut(t *testing.T) {
	t.Helper()
	require.NoError(t, f.conclude(t, f.last, V1AuditOutcome{Conclusion: types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT}))
}

func TestReviewDecisions(t *testing.T) {
	f := newFreezeFixture(t, 4, nil)
	f.freezeNow(t)
	f.passes(t, f.origin, c3Pass())
	f.expire(t)
	response := f.decide(t, reviewPay, f.orders[0])
	require.Equal(t, uint64(1), response.DecidedOrders)
	require.Equal(t, uint64(3), response.OpenOrders)
	f.decide(t, reviewRefund, f.orders[1])
	f.requireFreezeRoundTrip(t, "decided")
	f.run(t, f.last+3)
	require.Equal(t, payPaid, f.pay(t, f.orders[0]))
	require.Equal(t, payRefunded, f.pay(t, f.orders[1]))
	require.Equal(t, 2*v1WorkerNet, f.st.earnings[f.worker])
	response = f.decide(t, reviewForfeit)
	require.Equal(t, uint64(2), response.DecidedOrders)
	require.Equal(t, reviewExecuting, f.review(t, 1).Status)
	f.requireFreezeRoundTrip(t, "the rest is decided")
	f.run(t, f.last+3)
	require.Equal(t, payForfeited, f.pay(t, f.orders[2]))
	require.Equal(t, payForfeited, f.pay(t, f.orders[3]))
	require.Equal(t, shared.NewAmount(2*v1WorkerNet), f.batch(t).ForfeitedAmount)
	require.Zero(t, f.bank.module(shared.TaskChallengeEffectModuleName))
	require.Equal(t, 2*v1WorkerNet, f.st.earnings[f.worker])
	require.Equal(t, reviewClosed, f.review(t, 1).Status)
	f.noReview(t)
	f.requireFreezeRoundTrip(t, "closed")
	f.allFinal(t)
}

// A message is accepted as a whole or not at all.
func TestReviewRefusesDecisions(t *testing.T) {
	f := newFreezeFixture(t, 3, nil)
	f.expire(t)
	f.decide(t, reviewRefund, f.orders[0])
	want := f.freezeRows(t)
	for name, c := range map[string]struct {
		change func(*types.MsgResolveSettlementReview)
		ids    [][]byte
		code   codes.Code
	}{
		"another signer":  {func(m *types.MsgResolveSettlementReview) { m.Authority = f.worker }, nil, codes.PermissionDenied},
		"no such case":    {func(m *types.MsgResolveSettlementReview) { m.CaseId = 9 }, nil, codes.NotFound},
		"no decision":     {func(m *types.MsgResolveSettlementReview) { m.Decision = 0 }, nil, codes.InvalidArgument},
		"not in order":    {nil, [][]byte{f.orders[2], f.orders[1]}, codes.InvalidArgument},
		"twice":           {nil, [][]byte{f.orders[1], f.orders[1]}, codes.InvalidArgument},
		"one is decided":  {nil, [][]byte{f.orders[0], f.orders[1]}, codes.FailedPrecondition},
		"one is unknown":  {nil, [][]byte{f.orders[1], bytes32(0xff)}, codes.NotFound},
		"one is not a id": {nil, [][]byte{{1}}, codes.InvalidArgument},
	} {
		_, err := f.tryResolve(c.change, reviewPay, c.ids...)
		require.Equal(t, c.code, status.Code(err), "%s: %v", name, err)
		require.Equal(t, want, f.freezeRows(t), name)
	}
}

// A decision on an order that is still audited stands, and is carried out when the audit
// ends.
func TestReviewDecidesBeforeTheAudit(t *testing.T) {
	for name, c := range map[string]struct {
		decision types.SettlementReviewDecisionV1
		result   c3Result
		want     types.OrderPayStatusV1
	}{
		"pay, then it passes":    {reviewPay, c3Pass(), payPaid},
		"pay, then it fails":     {reviewPay, hardFail(), payPaid},
		"refund, then it passes": {reviewRefund, c3Pass(), payRefunded},
		"take, then it passes":   {reviewForfeit, c3Pass(), payForfeited},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFreezeFixture(t, 1, nil)
			require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
			f.expire(t)
			f.decide(t, c.decision, f.origin)
			f.run(t, f.last+3)
			require.Equal(t, payOpenReview, f.pay(t, f.origin), "no money moves before the audit ends")
			f.requireFreezeRoundTrip(t, name)
			f.changeMeta(t, f.origin, func(meta *types.TaskAuditMetaState) { meta.ReceiptGrossAmount = shared.NewAmount(100_000_000) })
			f.judged(t, f.origin, c.result)
			fee, _, err := f.keeper.v1UnpaidRoutingFee(f.ctx, f.taskKey)
			require.NoError(t, err)
			require.Zero(t, fee, "the settlement has paid the gateway")
			require.Equal(t, c.result == hardFail(), f.causes(t)[freezeHardReject] == 1, "a failure freezes all the same")
			if c.result == hardFail() {
				f.run(t, f.last+3)
				f.withdrawn(t)
			}
			f.run(t, f.last+5)
			require.Equal(t, c.want, f.pay(t, f.origin))
			f.requireFreezeRoundTrip(t, name+", carried out")
		})
	}
}

// Two warnings, and then what is undecided is paid.
func TestReviewTimeLimitPays(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	f.freezeNow(t)
	f.passes(t, f.origin, c3Pass())
	f.expire(t)
	f.moveClock(t, 7*reviewDay)
	f.run(t, f.last+1)
	require.Equal(t, uint32(1), f.review(t, 1).WarningsSent)
	f.requireFreezeRoundTrip(t, "warned once")
	f.moveClock(t, 14*reviewDay)
	f.run(t, f.last+3)
	require.Equal(t, uint32(2), f.review(t, 1).WarningsSent)
	require.Equal(t, reviewOpen, f.review(t, 1).Status)
	require.Equal(t, v1WorkerNet, f.st.earnings[f.worker])
	f.moveClock(t, types.RecommendedSettlementReviewSeconds-21*reviewDay)
	f.run(t, f.last+3)
	require.Equal(t, reviewClosed, f.review(t, 1).Status)
	require.Equal(t, 3*v1WorkerNet, f.st.earnings[f.worker])
	require.Equal(t, reviewByExpiry, f.reviewOrder(t, f.orders[0]).Source)
	f.allFinal(t)
}

// The time limit does not decide an audit that is running: one warning, nothing more, and
// its end closes the case.
func TestReviewTimeLimitWaitsForAnAudit(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
	f.expire(t)
	f.moveClock(t, types.RecommendedSettlementReviewSeconds)
	f.run(t, f.last+3)
	review := f.review(t, 1)
	require.True(t, reviewTimeOver(review))
	require.Equal(t, reviewOpen, review.Status)
	require.Equal(t, uint64(1), undecidedOrders(review))
	require.Equal(t, payPaid, f.pay(t, f.orders[0]))
	wakes, err := v1AnyRow(f.ctx, f.keeper.Freeze.ReviewWake, nil)
	require.NoError(t, err)
	require.False(t, wakes)
	f.requireFreezeRoundTrip(t, "the time is over")
	_, err = f.tryResolve(nil, reviewRefund, f.origin)
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	f.auditTimesOut(t)
	f.run(t, f.last+3)
	require.Equal(t, payPaid, f.pay(t, f.origin))
	require.Equal(t, reviewClosed, f.review(t, 1).Status)
}

// An order that only the Worker says the price of can be refunded and nothing else.
func TestReviewOfAnUnprovenOrder(t *testing.T) {
	start := func(t *testing.T) *rcFixture {
		f := newFreezeFixture(t, 1, nil)
		require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
		f.unproven(t, f.origin)
		f.expire(t)
		require.True(t, f.reviewOrder(t, f.origin).BillingUnproven)
		require.Equal(t, uint64(1), f.review(t, 1).OpenUnproven.Orders)
		return f
	}
	t.Run("named", func(t *testing.T) {
		f := start(t)
		for _, decision := range []types.SettlementReviewDecisionV1{reviewPay, reviewForfeit} {
			_, err := f.tryResolve(nil, decision, f.origin)
			require.Equal(t, codes.FailedPrecondition, status.Code(err))
		}
		f.decide(t, reviewRefund, f.origin)
		f.auditTimesOut(t)
		f.run(t, f.last+3)
		require.Equal(t, payRefunded, f.pay(t, f.origin))
	})
	t.Run("the rest is paid without it", func(t *testing.T) {
		for _, before := range []bool{true, false} {
			f := start(t)
			f.auditTimesOut(t)
			response := f.decide(t, reviewPay)
			require.Equal(t, uint64(1), response.DecidedOrders)
			require.Equal(t, uint64(1), response.OpenOrders)
			if before {
				f.prove(t)
				f.requireFreezeRoundTrip(t, "proven while the rest is carried out")
			}
			f.run(t, f.last+3)
			if !before {
				f.prove(t)
			}
			f.run(t, f.last+3)
			require.Equal(t, payPaid, f.pay(t, f.orders[0]))
			require.Equal(t, payOpenReview, f.pay(t, f.origin), "left out, whenever the check came")
			require.Equal(t, uint64(1), f.decide(t, reviewPay).DecidedOrders)
			f.run(t, f.last+3)
			require.Equal(t, payPaid, f.pay(t, f.origin))
			require.Equal(t, reviewClosed, f.review(t, 1).Status)
		}
	})
	t.Run("nothing else is left", func(t *testing.T) {
		f := start(t)
		f.decide(t, reviewPay, f.orders[0])
		_, err := f.tryResolve(nil, reviewPay)
		require.Equal(t, codes.FailedPrecondition, status.Code(err))
	})
	t.Run("the time limit refunds it", func(t *testing.T) {
		f := start(t)
		f.auditTimesOut(t)
		f.moveClock(t, types.RecommendedSettlementReviewSeconds)
		require.NoError(t, f.keeper.wakeReviews(f.at(int64(f.last)), f.last, 10))
		f.prove(t)
		f.run(t, f.last+3)
		require.Equal(t, payPaid, f.pay(t, f.orders[0]))
		require.Equal(t, payRefunded, f.pay(t, f.origin))
		require.Equal(t, reviewClosed, f.review(t, 1).Status)
	})
}

// A case whose orders are all decided by their audits closes without having been open.
func TestReviewDecidedWhileItIsBuilt(t *testing.T) {
	f := newFreezeFixture(t, 0, nil)
	require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
	f.until(t, "no panel", func() bool { return f.hasPanel(t) && len(f.panel(t).PrimaryVerifiers) != 0 })
	f.beginExpiry(t)
	require.NoError(t, f.keeper.sortIfDue(f.at(int64(f.last)), f.taskKey))
	require.Equal(t, reviewBuilding, f.review(t, 1).Status)
	f.requireFreezeRoundTrip(t, "building")
	_, err := f.tryResolve(nil, reviewPay)
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	f.equivocate(t, f.origin)
	f.auditTimesOut(t)
	f.run(t, f.last+5)
	require.Equal(t, payRefunded, f.pay(t, f.origin))
	require.Equal(t, reviewClosed, f.review(t, 1).Status)
}

// An order of a case whose audit is closed by the quarantine ends as decided, or is
// refunded.
func TestReviewOfAnAuditThatIsClosed(t *testing.T) {
	for name, want := range map[string]types.OrderPayStatusV1{"undecided": payRefunded, "to be paid": payPaid} {
		t.Run(name, func(t *testing.T) {
			f := newFreezeFixture(t, 0, nil)
			require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
			f.expire(t)
			if want == payPaid {
				f.decide(t, reviewPay, f.origin)
			}
			require.NoError(t, f.keeper.v1ForceCloseStuckAudit(f.at(int64(f.last)), f.taskKey, f.last))
			f.run(t, f.last+3)
			require.Equal(t, want, f.pay(t, f.origin))
			require.Equal(t, reviewClosed, f.review(t, 1).Status)
			f.requireFreezeRoundTrip(t, name)
		})
	}
}

// A refund that cannot be settled now does not keep the case open, and is paid once.
func TestReviewRefundThatFails(t *testing.T) {
	f := newFreezeFixture(t, 0, nil)
	require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
	f.unproven(t, f.origin)
	f.expire(t)
	f.auditTimesOut(t)
	budget, err := f.keeper.TaskBudget.Get(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.NoError(t, f.keeper.TaskBudget.Remove(f.ctx, f.taskKey))
	f.decide(t, reviewRefund, f.origin)
	f.run(t, f.last+3)
	require.Equal(t, reviewClosed, f.review(t, 1).Status)
	require.NoError(t, f.keeper.TaskBudget.Set(f.ctx, f.taskKey, budget))
	free, _ := f.sessionBalance(t)
	f.until(t, "not refunded", func() bool { _, frozen := f.sessionBalance(t); return frozen == 0 })
	after, _ := f.sessionBalance(t)
	f.run(t, f.last+100)
	again, _ := f.sessionBalance(t)
	require.Equal(t, after, again, "once")
	require.GreaterOrEqual(t, after, free)
	require.Equal(t, payRefunded, f.pay(t, f.origin))
}

// A decision that fails is tried again and holds up no other.
func TestReviewDecisionThatFails(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	f.expire(t)
	key := types.NewTaskKey(f.orders[0])
	member, err := f.keeper.WorkerBatchTask.Get(f.ctx, key)
	require.NoError(t, err)
	f.decide(t, reviewPay)
	broken := member
	broken.PayStatus = payBatchDue
	require.NoError(t, f.keeper.WorkerBatchTask.Set(f.ctx, key, broken))
	for i := 0; i < 3; i++ {
		f.last++
		require.NoError(t, f.keeper.sweepFrozenOrders(f.at(int64(f.last)), f.last, 100))
	}
	require.Equal(t, payLateDue, f.pay(t, f.orders[1]))
	failed, err := v1AnyRow(f.ctx, f.keeper.Freeze.ReviewFailed, nil)
	require.NoError(t, err)
	require.True(t, failed)
	require.Equal(t, reviewExecuting, f.review(t, 1).Status)
	require.NoError(t, f.keeper.WorkerBatchTask.Set(f.ctx, key, member))
	f.until(t, "not carried out", func() bool { return f.pay(t, f.orders[0]) == payPaid })
}

// The rows of a closed case go with the evidence of its orders.
func TestReviewIsRemovedWithItsOrders(t *testing.T) {
	f := newFreezeFixture(t, 2, nil)
	f.expire(t)
	for i, id := range f.orders {
		_, err := f.keeper.forgetReviewOrder(f.ctx, 1, types.NewTaskKey(id))
		require.Error(t, err, "it is open")
		if i == 0 {
			f.decide(t, reviewRefund, id)
			f.run(t, f.last+2)
		}
	}
	f.auditTimesOut(t)
	f.decide(t, reviewRefund)
	f.run(t, f.last+3)
	require.Equal(t, reviewClosed, f.review(t, 1).Status)
	for _, id := range append([][]byte{f.origin}, f.orders...) {
		removed, err := f.keeper.forgetReviewOrder(f.ctx, 1, types.NewTaskKey(id))
		require.NoError(t, err)
		require.True(t, removed)
	}
	has, err := f.keeper.Freeze.Review.Has(f.ctx, 1)
	require.NoError(t, err)
	require.False(t, has)
	left, err := v1AnyRow(f.ctx, f.keeper.Freeze.WorkerReview, collections.NewPrefixedPairRange[types.AddrKey, uint64](f.workerKey(t)))
	require.NoError(t, err)
	require.False(t, left)
}

func TestReviewQueries(t *testing.T) {
	f := newFreezeFixture(t, 3, nil)
	f.expire(t)
	q := &queryServer{k: f.keeper}
	one, err := q.SettlementReview(f.ctx, &types.QuerySettlementReviewRequest{CaseId: 1})
	require.NoError(t, err)
	require.Positive(t, one.RemainingMs)
	require.Empty(t, one.Hits, "a settlement case is about orders")
	require.LessOrEqual(t, one.RemainingMs, uint64(types.RecommendedSettlementReviewSeconds)*freezeMillisecondsPerSecond)
	_, err = q.SettlementReview(f.ctx, &types.QuerySettlementReviewRequest{CaseId: 2})
	require.Equal(t, codes.NotFound, status.Code(err))
	for _, worker := range []string{"", f.worker} {
		list, err := q.SettlementReviews(f.ctx, &types.QuerySettlementReviewsRequest{Worker: worker, Status: reviewOpen})
		require.NoError(t, err)
		require.Len(t, list.Reviews, 1)
		require.Zero(t, list.Next)
	}
	list, err := q.SettlementReviews(f.ctx, &types.QuerySettlementReviewsRequest{Status: reviewClosed})
	require.NoError(t, err)
	require.Empty(t, list.Reviews)
	seen, after := 0, []byte(nil)
	for {
		page, err := q.SettlementReviewOrders(f.ctx, &types.QuerySettlementReviewOrdersRequest{CaseId: 1, Limit: 2, StartAfter: after})
		require.NoError(t, err)
		seen += len(page.Orders)
		if after = page.Next; len(after) == 0 {
			break
		}
	}
	require.Equal(t, 4, seen)
	f.decide(t, reviewRefund, f.orders[0])
	page, err := q.SettlementReviewOrders(f.ctx, &types.QuerySettlementReviewOrdersRequest{CaseId: 1, UndecidedOnly: true})
	require.NoError(t, err)
	require.Len(t, page.Orders, 3)
}

// proves has the billing check of the fixture's order come while a case holds it.
func (f *rcFixture) proves(t *testing.T, units uint64) {
	t.Helper()
	f.changeMeta(t, f.origin, func(meta *types.TaskAuditMetaState) {
		meta.HasBuilderAttestation, meta.AttestedBillingUnits = true, units
	})
	require.NoError(t, f.keeper.attestReviewed(f.at(int64(f.last)), f.taskKey, f.meta(t), f.last))
}

// A billing check of nothing refunds the order, although its audit is still running.
func TestReviewOfAnOrderWithoutUnits(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
	f.unproven(t, f.origin)
	f.expire(t)
	f.proves(t, 0)
	_, err := f.tryResolve(nil, reviewPay, f.origin)
	require.Equal(t, codes.FailedPrecondition, status.Code(err))
	f.requireFreezeRoundTrip(t, "nothing to be billed")
	f.judged(t, f.origin, c3Pass())
	f.run(t, f.last+3)
	require.Equal(t, payRefunded, f.pay(t, f.origin))
}

// The time limit counts from the clock, not from the block that gets to the case.
func TestReviewTimeLimitBeforeItsTurn(t *testing.T) {
	f := newFreezeFixture(t, 1, nil)
	require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
	f.unproven(t, f.origin)
	f.expire(t)
	f.auditTimesOut(t)
	f.moveClock(t, types.RecommendedSettlementReviewSeconds)
	require.False(t, reviewTimeOver(f.review(t, 1)))
	f.proves(t, anchorOnlyGenerated)
	require.Equal(t, reviewRefund, f.reviewOrder(t, f.origin).Decision)
	require.Equal(t, uint32(3), f.review(t, 1).WarningsSent)
	f.requireFreezeRoundTrip(t, "over")
	f.run(t, f.last+3)
	require.Equal(t, payRefunded, f.pay(t, f.origin))
	require.Equal(t, payPaid, f.pay(t, f.orders[0]))
}

// A decision to pay outlives a receipt that cannot be read when the audit is closed.
func TestReviewClosedWithoutItsReceipt(t *testing.T) {
	f := newFreezeFixture(t, 0, nil)
	require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
	f.expire(t)
	f.decide(t, reviewPay, f.origin)
	receipt, err := f.keeper.InferReceipt.Get(f.ctx, f.taskKey)
	require.NoError(t, err)
	require.NoError(t, f.keeper.InferReceipt.Remove(f.ctx, f.taskKey))
	require.NoError(t, f.keeper.v1ForceCloseStuckAudit(f.at(int64(f.last)), f.taskKey, f.last))
	require.False(t, f.reviewOrder(t, f.origin).Executed)
	f.run(t, f.last+3)
	require.Equal(t, reviewExecuting, f.review(t, 1).Status)
	refunds, err := v1AnyRow(f.ctx, f.keeper.Sweep.UnrefundedTasks, nil)
	require.NoError(t, err)
	require.False(t, refunds)
	require.NoError(t, f.keeper.InferReceipt.Set(f.ctx, f.taskKey, receipt))
	f.until(t, "not paid", func() bool { return f.pay(t, f.origin) == payPaid })
	require.Equal(t, reviewClosed, f.review(t, 1).Status)
}

// A forfeited order pays the audit pool back for its own audit first.
func TestReviewForfeitPaysForTheAudit(t *testing.T) {
	for _, held := range []bool{false, true} {
		f := newFreezeFixture(t, 2, nil)
		id, before := f.origin, uint64(0)
		if held {
			f.auditing(t, 2)
			id = f.orders[0]
		} else {
			require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
		}
		f.expire(t)
		f.decide(t, reviewForfeit, id)
		key := collections.Join(f.workerKey(t), uint64(0))
		if subsidy, err := f.keeper.V1C2.AuditSubsidy.Get(f.ctx, key); err == nil {
			before = mustAmount(subsidy.PoolSubsidyPaid)
		}
		fund := f.bank.module(hubtypes.SecurityFundModuleName)
		if held {
			f.passes(t, id, c3Pass())
		} else {
			f.judged(t, id, c3Pass())
		}
		f.run(t, f.last+3)
		require.Equal(t, payForfeited, f.pay(t, id))
		subsidy, err := f.keeper.V1C2.AuditSubsidy.Get(f.ctx, key)
		require.NoError(t, err)
		paid, back := mustAmount(subsidy.PoolSubsidyPaid), mustAmount(subsidy.PoolSubsidyReimbursed)
		require.Greater(t, paid, before, "the audit cost the pool something")
		require.Equal(t, min(paid, v1WorkerNet), back)
		require.EqualValues(t, v1WorkerNet-back, f.bank.module(hubtypes.SecurityFundModuleName)-fund)
	}
}

// Whoever decides about an order that nobody verified, its user keeps the verify share, and
// the pool alone has paid for the audit.
func TestReviewOfAnUnverifiedOrderLeavesTheVerifyShare(t *testing.T) {
	for _, decision := range []types.SettlementReviewDecisionV1{reviewPay, reviewForfeit} {
		f := newFreezeFixture(t, 1, nil)
		require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
		f.expire(t)
		f.decide(t, decision, f.origin)
		key, before := collections.Join(f.workerKey(t), f.meta(t).DispatchPeriod), uint64(0)
		if subsidy, err := f.keeper.V1C2.AuditSubsidy.Get(f.ctx, key); err == nil {
			before = mustAmount(subsidy.PoolSubsidyPaid)
		}
		require.NoError(t, f.conclude(t, f.last, V1AuditOutcome{
			Conclusion: types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT, Fees: f.seatFees(),
		}))
		subsidy, err := f.keeper.V1C2.AuditSubsidy.Get(f.ctx, key)
		require.NoError(t, err)
		require.EqualValues(t, v1Seats*v1SeatGross, mustAmount(subsidy.PoolSubsidyPaid)-before)
		settlement, err := f.keeper.ReadTaskSettlement(f.ctx, f.taskKey)
		require.NoError(t, err)
		require.EqualValues(t, v1VerifyShare, mustAmount(settlement.WaivedVerifyShare))
	}
}

// Under freeze_rule 0 the message is refused as it was, and costs nothing more.
func TestReviewMessageWithoutTheRule(t *testing.T) {
	f := newRCFixture(t, 1, nil)
	ctx := sdk.UnwrapSDKContext(f.at(int64(f.last))).WithGasMeter(storetypes.NewInfiniteGasMeter())
	_, err := f.server.ResolveSettlementReview(ctx, &types.MsgResolveSettlementReview{})
	require.Equal(t, codes.Unimplemented, status.Code(err))
	require.Zero(t, ctx.GasMeter().GasConsumed())
}

// An order that nobody could verify and only the Worker states the quantity of waits for
// the reviewer without its revenue: it does not lower the audit rate meanwhile, and the
// ruling takes nothing twice.
func TestReviewOfAnUnverifiedOrderTakesItsRevenueBackAtOnce(t *testing.T) {
	for _, decision := range []types.SettlementReviewDecisionV1{reviewPay, reviewRefund, reviewForfeit} {
		f := newFreezeFixture(t, 1, nil)
		require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
		require.NotZero(t, mustAmount(f.meta(t).FenwickRevenue))
		f.unproven(t, f.origin)
		f.expire(t)
		require.NoError(t, f.conclude(t, f.last, V1AuditOutcome{
			Conclusion: types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT, Fees: f.seatFees(),
		}))
		require.Zero(t, mustAmount(f.meta(t).FenwickRevenue))
		_, revenue := f.prefix(t, f.meta(t).DispatchSeq)
		f.prove(t)
		f.decide(t, decision, f.origin)
		_, after := f.prefix(t, f.meta(t).DispatchSeq)
		require.Equal(t, revenue, after)
	}
}

// An order that nobody could verify counts as passed at the end of a freeze and after it:
// no reviewer has to look at it.
func TestAnUnverifiedOrderIsPaidWithoutAReviewer(t *testing.T) {
	timesOut := V1AuditOutcome{Conclusion: types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT}
	paid := func(t *testing.T, f *rcFixture, id []byte) {
		t.Helper()
		f.until(t, "not paid", func() bool { return f.pay(t, id) == payPaid })
	}
	t.Run("before the limit", func(t *testing.T) {
		f := newFreezeFixture(t, 1, nil)
		f.freezeNow(t)
		require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
		require.NoError(t, f.conclude(t, f.last, timesOut))
		f.expire(t)
		paid(t, f, f.origin)
		f.requireFreezeRoundTrip(t, "paid at the limit")
	})
	t.Run("in review", func(t *testing.T) {
		f := newFreezeFixture(t, 1, nil)
		require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
		f.expire(t)
		require.Equal(t, payOpenReview, f.pay(t, f.origin))
		require.NoError(t, f.conclude(t, f.last, timesOut))
		order := f.reviewOrder(t, f.origin)
		require.Equal(t, reviewPay, order.Decision)
		require.Equal(t, reviewByAudit, order.Source)
		require.True(t, order.Executed)
		settlement, err := f.keeper.ReadTaskSettlement(f.ctx, f.taskKey)
		require.NoError(t, err)
		require.EqualValues(t, v1VerifyShare, mustAmount(settlement.WaivedVerifyShare), "nobody verified it")
		require.Zero(t, mustAmount(f.meta(t).FenwickRevenue))
		f.requireFreezeRoundTrip(t, "paid in review")
		paid(t, f, f.origin)
	})
	t.Run("in review, at the smaller of two quantities", func(t *testing.T) {
		f := newFreezeFixture(t, 1, nil)
		require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
		f.changeMeta(t, f.origin, func(meta *types.TaskAuditMetaState) { meta.AttestedBillingUnits = anchorOnlyGenerated / 2 })
		f.expire(t)
		require.NoError(t, f.conclude(t, f.last, timesOut))
		require.EqualValues(t, anchorOnlyGenerated/2, f.meta(t).SettledUnits)
		paid(t, f, f.origin)
	})
	t.Run("rechecked in review", func(t *testing.T) {
		f := newFreezeFixture(t, 2, nil)
		f.auditing(t, 2)
		id := f.orders[0]
		f.expire(t)
		require.Equal(t, payReviewHeld, f.pay(t, id))
		require.NoError(t, f.keeper.ApplyV1AuditConclusion(f.at(int64(f.last)), id, timesOut))
		paid(t, f, id)
	})
}

// Two ends of an audit without a verdict are no pass: a seat that could not get the
// material has the user refunded, and a quantity that only the Worker states is held.
func TestAnUnverifiedOrderThatIsNotPaid(t *testing.T) {
	unreachable := v1MaterialUnavailable(types.V1MaterialUnavailableReasonV1_V1_MATERIAL_UNAVAILABLE_REASON_V1_UNREACHABLE)
	t.Run("material out of reach", func(t *testing.T) {
		f := newFreezeFixture(t, 1, nil)
		require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
		f.expire(t)
		require.NoError(t, f.conclude(t, f.last, unreachable))
		f.run(t, f.last+3)
		require.Equal(t, payRefunded, f.pay(t, f.origin))
		require.Zero(t, f.st.earnings[f.worker])
	})
	t.Run("material out of reach, rechecked", func(t *testing.T) {
		f := newFreezeFixture(t, 2, nil)
		f.auditing(t, 2)
		id := f.orders[0]
		f.expire(t)
		require.NoError(t, f.keeper.ApplyV1AuditConclusion(f.at(int64(f.last)), id, unreachable))
		f.run(t, f.last+3)
		require.Equal(t, payRefunded, f.pay(t, id))
	})
	t.Run("no quantity of the Task Builder", func(t *testing.T) {
		f := newFreezeFixture(t, 1, nil)
		require.Equal(t, applied, f.attest(t, f.last, 0xa1, false))
		f.unproven(t, f.origin)
		f.changeMeta(t, f.origin, func(meta *types.TaskAuditMetaState) {
			meta.TriggerKind = types.AuditTriggerKindV1_AUDIT_TRIGGER_KIND_V1_BILLING_PENDING
		})
		f.expire(t)
		f.auditTimesOut(t)
		f.run(t, f.last+3)
		require.Equal(t, payOpenReview, f.pay(t, f.origin))
		require.False(t, f.reviewOrder(t, f.origin).Executed)
		require.Zero(t, f.meta(t).SettledUnits)
	})
}
