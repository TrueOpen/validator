package keeper

import (
	"bytes"
	"context"
	"encoding/hex"

	"cosmossdk.io/collections"
	errorsmod "cosmossdk.io/errors"
	sdk "github.com/cosmos/cosmos-sdk/types"

	"github.com/TrueOpen/node/internal/blockstep"
	"github.com/TrueOpen/node/x/task/types"
)

// The review of the orders that a freeze left undecided at its limit.
//
//	BUILDING ─(all orders sorted)─► OPEN ─(everything decided)─► EXECUTING ─► CLOSED
//
// The first decision on an order stands: that of its audit, of the reviewers, or of the
// time limit, which pays. A decision on all that is left is written on the case and
// counts for every order at once (decisionOn), before the sweep has reached them. An
// order whose audit is running can be decided, and is carried out when the audit ends.
//
// A penalty of the Worker takes its cases over when its execution starts. It forfeits what
// is not carried out, a decision to pay among it; refunds and forfeitures stand, and an
// order whose audit is running waits for the end of that.
//
// An order that was not settled (settled = false) keeps its reservation in the session
// until then, and is settled as any other. The pay of a settled one is held in its batch
// or in a row of its own.

const (
	reviewUndecided = types.SettlementReviewDecisionV1_SETTLEMENT_REVIEW_DECISION_V1_UNSPECIFIED
	reviewPay       = types.SettlementReviewDecisionV1_SETTLEMENT_REVIEW_DECISION_V1_PAY
	reviewRefund    = types.SettlementReviewDecisionV1_SETTLEMENT_REVIEW_DECISION_V1_REFUND
	reviewForfeit   = types.SettlementReviewDecisionV1_SETTLEMENT_REVIEW_DECISION_V1_FORFEIT

	reviewByReviewer = types.SettlementReviewSourceV1_SETTLEMENT_REVIEW_SOURCE_V1_REVIEWER
	reviewByAudit    = types.SettlementReviewSourceV1_SETTLEMENT_REVIEW_SOURCE_V1_AUDIT
	reviewByExpiry   = types.SettlementReviewSourceV1_SETTLEMENT_REVIEW_SOURCE_V1_EXPIRED
	reviewByPenalty  = types.SettlementReviewSourceV1_SETTLEMENT_REVIEW_SOURCE_V1_PENALTY

	reviewBuilding  = types.SettlementReviewStatusV1_SETTLEMENT_REVIEW_STATUS_V1_BUILDING
	reviewOpen      = types.SettlementReviewStatusV1_SETTLEMENT_REVIEW_STATUS_V1_OPEN
	reviewExecuting = types.SettlementReviewStatusV1_SETTLEMENT_REVIEW_STATUS_V1_EXECUTING
	reviewClosed    = types.SettlementReviewStatusV1_SETTLEMENT_REVIEW_STATUS_V1_CLOSED

	reviewNotAudited      = types.SettlementReviewReasonV1_SETTLEMENT_REVIEW_REASON_V1_NOT_AUDITED
	reviewVerifierTimeout = types.SettlementReviewReasonV1_SETTLEMENT_REVIEW_REASON_V1_VERIFIER_TIMEOUT
	reviewAuditOpen       = types.SettlementReviewReasonV1_SETTLEMENT_REVIEW_REASON_V1_AUDIT_OPEN

	settlementReview = types.SettlementReviewKindV1_SETTLEMENT_REVIEW_KIND_V1_SETTLEMENT
)

// ---- rows ---------------------------------------------------------------------------------

func (k Keeper) newReview(ctx context.Context, worker types.AddrKey, freeze types.WorkerFreezeState) (uint64, error) {
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return 0, err
	}
	id, err := nextNumber(ctx, k.Freeze.NextCase)
	if err != nil {
		return 0, err
	}
	if err := k.Freeze.WorkerReview.Set(ctx, collections.Join(worker, id)); err != nil {
		return 0, err
	}
	return id, k.saveReview(ctx, worker, &types.SettlementReviewCaseState{
		CaseId: id, Kind: settlementReview, Worker: freeze.Worker, Status: reviewBuilding, FreezeId: freeze.FreezeId, OpenedHeight: height,
		OpenReserved: *noOrders(), OpenSettled: *noOrders(), OpenUnproven: *noOrders(),
	}, height)
}

func (k Keeper) addToReview(ctx context.Context, worker types.AddrKey, caseID uint64, order types.SettlementReviewOrderState) error {
	review, err := k.Freeze.Review.Get(ctx, caseID)
	if err != nil {
		return err
	}
	order.CaseId = caseID
	if err := k.putReviewOrder(ctx, worker, &review, nil, order); err != nil {
		return err
	}
	return k.saveReview(ctx, worker, &review, review.OpenedHeight)
}

// reviewOf returns the case and the row of an order in it.
func (k Keeper) reviewOf(ctx context.Context, taskKey types.TaskKey) (types.AddrKey, types.SettlementReviewCaseState, types.SettlementReviewOrderState, error) {
	var review types.SettlementReviewCaseState
	var order types.SettlementReviewOrderState
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil {
		return nil, review, order, err
	}
	if review, err = k.Freeze.Review.Get(ctx, meta.ReviewCaseId); err != nil {
		return nil, review, order, err
	}
	if order, err = k.Freeze.ReviewOrder.Get(ctx, collections.Join(meta.ReviewCaseId, types.Hash32Key(taskKey))); err != nil {
		return nil, review, order, err
	}
	worker, err := k.v1WorkerKey(review.Worker)
	return worker, review, order, err
}

// reviewInTime is reviewOf for something that is about to change the order. The time limit
// comes first, when it is over and wakeReviews has not got to the case.
func (k Keeper) reviewInTime(ctx context.Context, taskKey types.TaskKey, height uint64) (types.AddrKey, types.SettlementReviewCaseState, types.SettlementReviewOrderState, error) {
	worker, review, order, err := k.reviewOf(ctx, taskKey)
	if err != nil || review.Status != reviewOpen || review.PenaltyEffectId != 0 || reviewTimeOver(review) {
		return worker, review, order, err
	}
	clock, err := k.freezeClock(ctx)
	if err != nil || reviewLasted(review, clock) < review.ReviewSeconds*freezeMillisecondsPerSecond {
		return worker, review, order, err
	}
	if err := k.wakeReview(ctx, review, clock, height); err != nil {
		return worker, review, order, err
	}
	return k.reviewOf(ctx, taskKey)
}

// countReviewOrder puts an order into the totals of its case, or takes it out.
func countReviewOrder(review *types.SettlementReviewCaseState, order types.SettlementReviewOrderState, add bool) error {
	count := func(number *uint64) error {
		if add {
			*number++
		} else if *number == 0 {
			return errorsmod.Wrap(types.ErrInvariantBroken, "a review case counts fewer orders than it has")
		} else {
			*number--
		}
		return nil
	}
	if order.Decision != reviewUndecided {
		if order.Executed {
			return nil
		}
		return count(&review.UnexecutedOrders)
	}
	if order.Reason == reviewAuditOpen {
		if err := count(&review.OpenAudits); err != nil {
			return err
		}
	}
	if order.Settled {
		return addOrder(&review.OpenSettled, order.Amount, add)
	}
	if order.BillingUnproven {
		if err := addOrder(&review.OpenUnproven, order.Amount, add); err != nil {
			return err
		}
	}
	return addOrder(&review.OpenReserved, order.Amount, add)
}

// reviewOrderDue reports a decision that can be carried out.
func reviewOrderDue(order types.SettlementReviewOrderState) bool {
	return order.Decision != reviewUndecided && !order.Executed && order.Reason != reviewAuditOpen
}

// putReviewOrder stores an order in the place of old and counts it. The caller stores the
// case (saveReview).
func (k Keeper) putReviewOrder(ctx context.Context, worker types.AddrKey, review *types.SettlementReviewCaseState, old *types.SettlementReviewOrderState, order types.SettlementReviewOrderState) error {
	if old != nil {
		if err := countReviewOrder(review, *old, false); err != nil {
			return err
		}
	}
	if err := countReviewOrder(review, order, true); err != nil {
		return err
	}
	key := collections.Join3(worker, order.CaseId, types.Hash32Key(order.TaskId))
	due := reviewOrderDue(order)
	if due {
		// One that failed waits for its next try there.
		failed, err := k.Freeze.ReviewFailed.Has(ctx, key)
		if err != nil {
			return err
		}
		due = !failed
	}
	if err := setMember(ctx, k.Freeze.ReviewDue, key, due); err != nil {
		return err
	}
	return k.Freeze.ReviewOrder.Set(ctx, collections.Join(order.CaseId, types.Hash32Key(order.TaskId)), order)
}

func undecidedOrders(review types.SettlementReviewCaseState) uint64 {
	return review.OpenReserved.Orders + review.OpenSettled.Orders
}

// reviewTimeOver reports a case whose time limit has come. What is undecided after that
// waits for its audit only.
func reviewTimeOver(review types.SettlementReviewCaseState) bool {
	return int(review.WarningsSent) > len(review.WarningSeconds)
}

// saveReview moves a case to the status its orders ask for and stores it.
func (k Keeper) saveReview(ctx context.Context, worker types.AddrKey, review *types.SettlementReviewCaseState, height uint64) error {
	if review.Status != reviewBuilding {
		switch {
		case review.Kind == convictionReview && review.Conviction == 0:
			review.Status = reviewOpen
		case review.RestDecision != reviewUndecided:
			review.Status = reviewExecuting
		case undecidedOrders(*review) != 0:
			review.Status = reviewOpen
		case review.UnexecutedOrders != 0:
			review.Status = reviewExecuting
		case review.Status != reviewClosed:
			review.Status, review.ClosedHeight = reviewClosed, height
			if err := emitTypedEvent(ctx, &types.EventSettlementReviewClosed{CaseId: review.CaseId, Worker: review.Worker, Height: height}); err != nil {
				return err
			}
		}
	}
	if err := k.Freeze.Review.Set(ctx, review.CaseId, *review); err != nil {
		return err
	}
	return k.indexReview(ctx, worker, *review)
}

// indexReview keeps the derived rows of a case.
func (k Keeper) indexReview(ctx context.Context, worker types.AddrKey, review types.SettlementReviewCaseState) error {
	if err := setMember(ctx, k.Freeze.OpenReview, collections.Join(worker, review.CaseId), review.Status != reviewClosed); err != nil {
		return err
	}
	at := uint64(0)
	if review.Status == reviewOpen && review.PenaltyEffectId == 0 && !reviewTimeOver(review) {
		clock, err := k.freezeClock(ctx)
		if err != nil {
			return err
		}
		// An outage moves the point further away; the look then finds that it is too early.
		at = clock.RunMs + nextReviewPoint(review) - min(nextReviewPoint(review), reviewLasted(review, clock))
	}
	if err := k.setReviewWake(ctx, review.CaseId, at); err != nil {
		return err
	}
	return k.noteSweepWork(ctx, worker)
}

func reviewLasted(review types.SettlementReviewCaseState, clock types.FreezeClockReadingV1) uint64 {
	if review.Started == nil {
		return 0
	}
	return freezeClockSpan(*review.Started, clock, review.OutageCreditMaxSeconds)
}

// nextReviewPoint is when the next warning of a case is due, or its time is over.
func nextReviewPoint(review types.SettlementReviewCaseState) uint64 {
	if int(review.WarningsSent) < len(review.WarningSeconds) {
		return review.WarningSeconds[review.WarningsSent] * freezeMillisecondsPerSecond
	}
	return review.ReviewSeconds * freezeMillisecondsPerSecond
}

func (k Keeper) setReviewWake(ctx context.Context, caseID, at uint64) error {
	current, err := k.Freeze.ReviewWakeAt.Get(ctx, caseID)
	if err != nil && !errIsNotFound(err) {
		return err
	}
	if err == nil {
		if current == at {
			return nil
		}
		if err := k.Freeze.ReviewWake.Remove(ctx, collections.Join(current, caseID)); err != nil {
			return err
		}
	}
	if at == 0 {
		return k.Freeze.ReviewWakeAt.Remove(ctx, caseID)
	}
	if err := k.Freeze.ReviewWakeAt.Set(ctx, caseID, at); err != nil {
		return err
	}
	return k.Freeze.ReviewWake.Set(ctx, collections.Join(at, caseID))
}

// ---- opening, warnings, time limit ----------------------------------------------------------

// openReview has the time of a case run once all of its orders are in it. Zero is no case.
func (k Keeper) openReview(ctx context.Context, worker types.AddrKey, caseID, height uint64) error {
	if caseID == 0 {
		return nil
	}
	review, err := k.Freeze.Review.Get(ctx, caseID)
	if err != nil {
		return err
	}
	params, err := k.Params.Get(ctx)
	if err != nil {
		return err
	}
	clock, err := k.freezeClock(ctx)
	if err != nil {
		return err
	}
	review.Status, review.Started, review.OpenedHeight = reviewOpen, &clock, height
	review.ReviewSeconds, review.WarningSeconds = params.Verification.SettlementReviewSeconds, params.Verification.SettlementReviewWarningSeconds
	review.OutageCreditMaxSeconds = params.Verification.FreezeOutageCreditMaxSeconds
	if undecidedOrders(review) != 0 {
		if err := emitTypedEvent(ctx, &types.EventSettlementReviewOpened{
			CaseId: caseID, Kind: review.Kind, Worker: review.Worker, Height: height, ReviewSeconds: review.ReviewSeconds,
			OpenReserved: review.OpenReserved, OpenSettled: review.OpenSettled, OpenUnproven: review.OpenUnproven, OpenAudits: review.OpenAudits,
		}); err != nil {
			return err
		}
	}
	return k.saveReview(ctx, worker, &review, height)
}

// wakeReviews looks at the cases whose next point in time has come.
func (k Keeper) wakeReviews(ctx context.Context, height uint64, limit int) error {
	clock, err := k.freezeClock(ctx)
	if err != nil {
		return err
	}
	return sweepDueRows(ctx, k, k.Freeze.ReviewWake, dueBy(pairHeight[uint64], clock.RunMs), height, limit,
		func(ctx context.Context, due collections.Pair[uint64, uint64]) error {
			review, err := k.Freeze.Review.Get(ctx, due.K2())
			if err != nil {
				return err
			}
			return k.wakeReview(ctx, review, clock, height)
		}, nil)
}

func (k Keeper) wakeReview(ctx context.Context, review types.SettlementReviewCaseState, clock types.FreezeClockReadingV1, height uint64) error {
	worker, err := k.v1WorkerKey(review.Worker)
	if err != nil {
		return err
	}
	lasted := reviewLasted(review, clock)
	for !reviewTimeOver(review) && lasted >= nextReviewPoint(review) {
		over := int(review.WarningsSent) == len(review.WarningSeconds)
		review.WarningsSent++
		end := review.ReviewSeconds * freezeMillisecondsPerSecond
		if err := emitTypedEvent(ctx, &types.EventSettlementReviewWarning{
			CaseId: review.CaseId, Kind: review.Kind, Worker: review.Worker, Height: height, Warning: review.WarningsSent, Expired: over,
			RemainingMs: end - min(end, lasted), OpenReserved: review.OpenReserved, OpenSettled: review.OpenSettled,
			OpenUnproven: review.OpenUnproven, OpenAudits: review.OpenAudits,
		}); err != nil {
			return err
		}
		if !over {
			continue
		}
		if review.Kind == convictionReview {
			_, err := k.closeConviction(ctx, review, types.EventConvictionReviewDecided{Decision: dismiss, Source: reviewByExpiry}, height)
			return err
		}
		if orders := undecidedOrders(review) - review.OpenAudits; orders != 0 {
			startRestDecision(&review, reviewPay, reviewByExpiry, height)
			if err := emitTypedEvent(ctx, &types.EventSettlementReviewDecided{
				CaseId: review.CaseId, Worker: review.Worker, Height: height, Decision: reviewPay, Source: reviewByExpiry, Orders: orders,
			}); err != nil {
				return err
			}
		}
	}
	return k.saveReview(ctx, worker, &review, height)
}

// startRestDecision decides every order of a case that is undecided.
func startRestDecision(review *types.SettlementReviewCaseState, decision types.SettlementReviewDecisionV1, source types.SettlementReviewSourceV1, height uint64) {
	review.RestDecision, review.RestSource, review.RestDecidedHeight = decision, source, height
	review.Cursor = types.SettlementSweepCursorV1{Stage: sweepCaseOrders, CaseId: review.CaseId}
}

// ---- decisions ------------------------------------------------------------------------------

type reviewRuling struct {
	decision types.SettlementReviewDecisionV1
	source   types.SettlementReviewSourceV1
	height   uint64
}

func (r reviewRuling) made() bool { return r.decision != reviewUndecided }

// decisionOn is the decision that stands on an order now, whether or not the sweep of a
// decision on the rest has reached it.
func decisionOn(review types.SettlementReviewCaseState, order types.SettlementReviewOrderState, height uint64) reviewRuling {
	penalized := review.PenaltyEffectId != 0
	if order.Decision != reviewUndecided && !takenByPenalty(review, order) {
		return reviewRuling{order.Decision, order.Source, order.DecidedHeight}
	}
	switch {
	case penalized && (order.Decision != reviewUndecided || review.RestSource != reviewByReviewer ||
		order.BillingUnproven && review.RestDecision != reviewRefund):
		return penaltyRuling(review, order, height)
	case review.RestSource == reviewByReviewer:
		if review.RestDecision != reviewRefund && (order.BillingUnproven || order.LeftOutHeight == review.RestDecidedHeight) {
			return reviewRuling{}
		}
		return reviewRuling{review.RestDecision, review.RestSource, review.RestDecidedHeight}
	case !reviewTimeOver(review) || order.Reason == reviewAuditOpen:
		return reviewRuling{}
	case review.RestDecidedHeight != 0:
		height = review.RestDecidedHeight
	}
	// The time is over. Nobody but the Worker says what an unproven order costs.
	if order.BillingUnproven {
		return reviewRuling{reviewRefund, reviewByExpiry, height}
	}
	return reviewRuling{reviewPay, reviewByExpiry, height}
}

// takenByPenalty reports a decision to pay that is not carried out and that the penalty of
// the Worker overrules.
func takenByPenalty(review types.SettlementReviewCaseState, order types.SettlementReviewOrderState) bool {
	return review.PenaltyEffectId != 0 && order.Decision == reviewPay && !order.Executed
}

// penaltyRuling is what a penalty decides about an order of a case. An open audit goes
// first. Nobody but the Worker says what an unproven order costs: the user gets it back.
func penaltyRuling(review types.SettlementReviewCaseState, order types.SettlementReviewOrderState, height uint64) reviewRuling {
	if order.Reason == reviewAuditOpen {
		return reviewRuling{}
	}
	if review.RestSource == reviewByPenalty {
		height = review.RestDecidedHeight
	}
	if order.BillingUnproven {
		return reviewRuling{reviewRefund, reviewByPenalty, height}
	}
	return reviewRuling{reviewForfeit, reviewByPenalty, height}
}

// under has a penalty that took the case over overrule a decision to pay.
func (r reviewRuling) under(review types.SettlementReviewCaseState) reviewRuling {
	if review.PenaltyEffectId != 0 && r.decision == reviewPay {
		return reviewRuling{reviewForfeit, reviewByPenalty, r.height}
	}
	return r
}

func (r reviewRuling) on(order types.SettlementReviewOrderState) types.SettlementReviewOrderState {
	order.Decision, order.Source, order.DecidedHeight = r.decision, r.source, r.height
	return order
}

func emitReviewDecided(ctx context.Context, review types.SettlementReviewCaseState, taskKey types.TaskKey, ruling reviewRuling) error {
	return emitTypedEvent(ctx, &types.EventSettlementReviewDecided{
		CaseId: review.CaseId, Worker: review.Worker, Height: ruling.height, Decision: ruling.decision, Source: ruling.source,
		TaskIds: [][]byte{v1CloneBytes(taskKey)}, Orders: 1,
	})
}

// decideReviewed decides one order of a case that nobody has decided. It is carried out by
// the sweep, or when its audit ends.
func (k Keeper) decideReviewed(ctx context.Context, taskKey types.TaskKey, decision types.SettlementReviewDecisionV1, source types.SettlementReviewSourceV1, height uint64) error {
	worker, review, order, err := k.reviewInTime(ctx, taskKey, height)
	if err != nil {
		return err
	}
	if decisionOn(review, order, height).made() {
		return nil
	}
	ruling := reviewRuling{decision, source, height}
	if err := k.putReviewOrder(ctx, worker, &review, &order, ruling.on(order)); err != nil {
		return err
	}
	if err := emitReviewDecided(ctx, review, taskKey, ruling); err != nil {
		return err
	}
	return k.saveReview(ctx, worker, &review, height)
}

// rulingOfAudit is what the end of an audit decides about an order that nobody decided.
// One that nobody could verify counts as passed. One that was not audited, or has no
// quantity to be paid for (pay is false), stays with the reviewers: next says why.
func rulingOfAudit(conclusion types.AuditConclusionV1, pay bool, height uint64) (ruling reviewRuling, next types.SettlementReviewReasonV1) {
	switch conclusion {
	case types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNSELECTED_PASS:
		return reviewRuling{}, reviewNotAudited
	case types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT:
		if pay {
			return reviewRuling{reviewPay, reviewByAudit, height}, 0
		}
		return reviewRuling{}, reviewVerifierTimeout
	case types.AuditConclusionV1_AUDIT_CONCLUSION_V1_PASS:
		if pay {
			return reviewRuling{reviewPay, reviewByAudit, height}, 0
		}
	}
	return reviewRuling{reviewRefund, reviewByAudit, height}, 0
}

// concludeReviewed is the end of the audit of an order that is not settled. If somebody
// has decided, or the conclusion does, the order is settled now. What the audit pool pays
// for the audit is recorded before: a forfeited order pays it back.
func (k Keeper) concludeReviewed(ctx context.Context, taskKey types.TaskKey, meta *types.TaskAuditMetaState, pay bool, units uint64, fees []V1VerifierFee, height uint64) error {
	worker, review, order, err := k.reviewInTime(ctx, taskKey, height)
	if err != nil {
		return err
	}
	if order.Executed || order.Settled {
		return errorsmod.Wrap(types.ErrInvariantBroken, "an order that is settled is concluded")
	}
	if meta.ConclusionHeight == 0 {
		meta.ConclusionHeight = height
	}
	proven, err := k.provenUnits(ctx, taskKey, *meta)
	if err != nil {
		return err
	}
	if meta.Conclusion != types.AuditConclusionV1_AUDIT_CONCLUSION_V1_PASS {
		units = proven
	}
	old := order
	ruling := decisionOn(review, order, height)
	if !ruling.made() {
		var next types.SettlementReviewReasonV1
		priced := proven != 0 || meta.Conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_PASS
		if ruling, next = rulingOfAudit(meta.Conclusion, pay && priced, height); !ruling.made() {
			order.Reason = next
			if !order.BillingUnproven && proven == 0 {
				ruling = reviewRuling{reviewRefund, reviewByAudit, height}
			} else {
				ruling = decisionOn(review, order, height) // the time can be over
			}
		}
		ruling = ruling.under(review)
		if ruling.made() {
			if err := emitReviewDecided(ctx, review, taskKey, ruling); err != nil {
				return err
			}
		}
	}
	settled := uint64(0)
	if ruling.made() && ruling.decision != reviewRefund && !v1WaivesVerifyShare(*meta) {
		settled = units
	}
	share, err := k.v1VerifyShare(ctx, taskKey, settled)
	if err != nil {
		return err
	}
	if err := k.v1RecordAuditSubsidy(ctx, *meta, fees, share); err != nil {
		return err
	}
	if ruling.made() {
		order = ruling.on(order)
		if err := k.settleReviewed(ctx, taskKey, meta, order, units, fees, height); err != nil {
			return err
		}
		order.Executed = true
	} else {
		// The reviewer can take long: the revenue nobody verified does not count until then.
		if meta.Conclusion == types.AuditConclusionV1_AUDIT_CONCLUSION_V1_UNVERIFIED_TIMEOUT {
			if err := k.v1TakeBackRevenue(ctx, meta); err != nil {
				return err
			}
		}
		if err := k.V1.AuditMeta.Set(ctx, taskKey, *meta); err != nil {
			return err
		}
	}
	if err := k.putReviewOrder(ctx, worker, &review, &old, order); err != nil {
		return err
	}
	return k.saveReview(ctx, worker, &review, height)
}

// concludeRecheckedReview is the end of the recheck of a settled order whose pay a case
// holds. It returns how the order ends for the recheck.
func (k Keeper) concludeRecheckedReview(ctx context.Context, taskKey types.TaskKey, refund bool) (types.RecheckOrderStatusV1, error) {
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return 0, err
	}
	worker, review, order, err := k.reviewInTime(ctx, taskKey, height)
	if err != nil {
		return 0, err
	}
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil {
		return 0, err
	}
	old := order
	ruling := decisionOn(review, order, height)
	if !ruling.made() {
		if refund {
			ruling = reviewRuling{reviewRefund, reviewByAudit, height}
		} else if ruling, order.Reason = rulingOfAudit(meta.Conclusion, true, height); !ruling.made() {
			ruling = decisionOn(review, order, height)
		} else {
			order.Reason = old.Reason
		}
		ruling = ruling.under(review)
		if ruling.made() {
			if err := emitReviewDecided(ctx, review, taskKey, ruling); err != nil {
				return 0, err
			}
		}
	}
	status := rcOrderReleased
	if ruling.made() {
		order = ruling.on(order)
		if err := k.moveReviewed(ctx, taskKey, order); err != nil {
			return 0, err
		}
		order.Executed = true
		switch order.Decision {
		case reviewRefund:
			status = rcOrderRefunded
		case reviewForfeit:
			status = rcOrderForfeited
		}
	}
	if err := k.putReviewOrder(ctx, worker, &review, &old, order); err != nil {
		return 0, err
	}
	return status, k.saveReview(ctx, worker, &review, height)
}

// attestReviewed takes the billing check of an order in a case. What was decided about it
// before does not change; a decision to pay that is being carried out has left it out.
func (k Keeper) attestReviewed(ctx context.Context, taskKey types.TaskKey, meta types.TaskAuditMetaState, height uint64) error {
	worker, review, order, err := k.reviewInTime(ctx, taskKey, height)
	if err != nil || !order.BillingUnproven {
		return err
	}
	old := order
	ruling := decisionOn(review, order, height)
	order.BillingUnproven = false
	if ruling.made() {
		order = ruling.on(order)
	} else {
		units, err := k.provenUnits(ctx, taskKey, meta)
		if err != nil {
			return err
		}
		if units == 0 {
			ruling = reviewRuling{reviewRefund, reviewByAudit, height}
			order = ruling.on(order)
			if err := emitReviewDecided(ctx, review, taskKey, ruling); err != nil {
				return err
			}
		}
	}
	if order.Decision == reviewUndecided && review.RestSource == reviewByReviewer {
		order.LeftOutHeight = review.RestDecidedHeight
	}
	if err := k.putReviewOrder(ctx, worker, &review, &old, order); err != nil {
		return err
	}
	return k.saveReview(ctx, worker, &review, height)
}

// provenUnits is the billing quantity that not only the Worker states: the smaller of its
// own and the Task Builder's, or zero without a check.
func (k Keeper) provenUnits(ctx context.Context, taskKey types.TaskKey, meta types.TaskAuditMetaState) (uint64, error) {
	if !meta.HasBuilderAttestation {
		return 0, nil
	}
	infer, err := k.ReadInferReceipt(ctx, taskKey)
	return min(infer.GeneratedTokenCount, meta.AttestedBillingUnits), err
}

// ---- carrying out ---------------------------------------------------------------------------

// settleReviewed settles an order that was open when the case took it, as decided.
func (k Keeper) settleReviewed(ctx context.Context, taskKey types.TaskKey, meta *types.TaskAuditMetaState, order types.SettlementReviewOrderState, units uint64, fees []V1VerifierFee, height uint64) error {
	to := &settledTo{status: payLateDue, reviewPaid: true, caseID: order.CaseId}
	switch {
	case order.Decision == reviewForfeit:
		to = &settledTo{status: payForfeited, caseID: order.CaseId}
	case order.Source == reviewByAudit:
		to = &settledTo{status: payReleased, caseID: order.CaseId}
	}
	if order.Decision != reviewPay {
		// The user pays for the Worker's registration only when the Worker is paid.
		if err := k.v1ReverseSelfRescueGas(ctx, taskKey); err != nil {
			return err
		}
	}
	pay := order.Decision != reviewRefund && units != 0
	if !pay {
		units = 0
	}
	if err := k.v1SettleTask(ctx, taskKey, meta, pay, units, fees, height, to); err != nil || pay {
		return err
	}
	return emitOrderPay(ctx, taskKey, meta.Worker, meta.DispatchPeriod, payOpenReview, payRefunded, order.Amount, order.CaseId)
}

// moveReviewed moves the held pay of a settled order, as decided.
func (k Keeper) moveReviewed(ctx context.Context, taskKey types.TaskKey, order types.SettlementReviewOrderState) error {
	money, found, err := k.orderMoneyOf(ctx, taskKey)
	if err != nil {
		return err
	}
	if !found || money.status != payReviewHeld {
		return errorsmod.Wrap(types.ErrInvariantBroken, "a review case decides about pay that it does not hold")
	}
	switch {
	case order.Decision == reviewRefund:
		return k.moveOrderMoney(ctx, money, payRefunded, false, order.CaseId)
	case order.Decision == reviewForfeit:
		return k.moveOrderMoney(ctx, money, payForfeited, false, order.CaseId)
	case order.Source == reviewByAudit:
		return k.moveOrderMoney(ctx, money, payReleased, false, order.CaseId)
	}
	return k.moveOrderMoney(ctx, money, payLateDue, true, order.CaseId)
}

// carryOutReviewed carries out one decision. A refund that cannot be settled now is final
// all the same: v1RetryRefunds goes on with it, and the case does not wait.
func (k Keeper) carryOutReviewed(ctx context.Context, taskKey types.TaskKey, height uint64) error {
	worker, review, order, err := k.reviewOf(ctx, taskKey)
	if err != nil {
		return err
	}
	if !reviewOrderDue(order) {
		return errorsmod.Wrap(types.ErrInvariantBroken, "an order without a decision to carry out is in the queue")
	}
	old := order
	order = decisionOn(review, order, height).on(order)
	if order.Settled {
		err = k.moveReviewed(ctx, taskKey, order)
	} else {
		err = k.settleLater(ctx, taskKey, order, height)
	}
	if err != nil {
		return err
	}
	order.Executed = true
	if err := k.putReviewOrder(ctx, worker, &review, &old, order); err != nil {
		return err
	}
	return k.saveReview(ctx, worker, &review, height)
}

// settleLater settles an order whose audit has ended before.
func (k Keeper) settleLater(ctx context.Context, taskKey types.TaskKey, order types.SettlementReviewOrderState, height uint64) error {
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil {
		return err
	}
	if order.Decision != reviewRefund {
		units, err := k.provenUnits(ctx, taskKey, meta)
		if err != nil {
			return err
		}
		return k.settleReviewed(ctx, taskKey, &meta, order, units, nil, height)
	}
	cause := blockstep.Run(ctx, func(ctx context.Context) error {
		return k.settleReviewed(ctx, taskKey, &meta, order, 0, nil, height)
	})
	if cause == nil {
		return nil
	}
	return k.holdUnrefundedTask(ctx, taskKey, height, cause)
}

// closeReviewed ends an order whose audit is closed without a conclusion. It is refunded,
// unless somebody has decided otherwise. The caller stores meta.
func (k Keeper) closeReviewed(ctx context.Context, taskKey types.TaskKey, meta *types.TaskAuditMetaState, height uint64) error {
	worker, review, order, err := k.reviewInTime(ctx, taskKey, height)
	if err != nil {
		return err
	}
	old := order
	ruling := decisionOn(review, order, height)
	if !ruling.made() {
		ruling = reviewRuling{reviewRefund, reviewByAudit, height}
		if err := emitReviewDecided(ctx, review, taskKey, ruling); err != nil {
			return err
		}
	}
	order = ruling.on(order)
	settled := *meta
	cause := blockstep.Run(ctx, func(ctx context.Context) error {
		units, err := k.provenUnits(ctx, taskKey, settled)
		if err != nil && order.Decision != reviewRefund {
			return err
		}
		return k.settleReviewed(ctx, taskKey, &settled, order, units, nil, height)
	})
	switch {
	case cause == nil:
		*meta, order.Executed = settled, true
	case order.Decision == reviewRefund:
		order.Executed = true
		if err := k.holdUnrefundedTask(ctx, taskKey, height, cause); err != nil {
			return err
		}
	default:
		// Tried again as any other decision.
		order.Reason = reviewVerifierTimeout
		sdk.UnwrapSDKContext(ctx).Logger().Error("the decision on a closed order could not be carried out",
			"task_id", hex.EncodeToString(taskKey), "error", cause.Error())
	}
	if err := k.putReviewOrder(ctx, worker, &review, &old, order); err != nil {
		return err
	}
	return k.saveReview(ctx, worker, &review, height)
}

// hasReviewWork reports a decision of a case of the Worker that can be carried out.
func (k Keeper) hasReviewWork(ctx context.Context, worker types.AddrKey) (bool, error) {
	if due, err := v1AnyRow(ctx, k.Freeze.ReviewDue, collections.NewPrefixedTripleRange[types.AddrKey, uint64, types.Hash32Key](worker)); err != nil || due {
		return due, err
	}
	_, found, err := k.restToSweep(ctx, worker)
	return found, err
}

// restToSweep is the first case of a Worker with a decision on the rest.
func (k Keeper) restToSweep(ctx context.Context, worker types.AddrKey) (types.SettlementReviewCaseState, bool, error) {
	iter, err := k.Freeze.OpenReview.Iterate(ctx, collections.NewPrefixedPairRange[types.AddrKey, uint64](worker))
	if err != nil {
		return types.SettlementReviewCaseState{}, false, err
	}
	defer iter.Close()
	for ; iter.Valid(); iter.Next() {
		key, err := iter.Key()
		if err != nil {
			return types.SettlementReviewCaseState{}, false, err
		}
		review, err := k.Freeze.Review.Get(ctx, key.K2())
		if err != nil || review.RestDecision != reviewUndecided {
			return review, err == nil, err
		}
	}
	return types.SettlementReviewCaseState{}, false, nil
}

// sweepReviews carries out up to limit decisions on orders of a Worker. When none is
// waiting, it goes on with a decision on the rest of a case.
func (k Keeper) sweepReviews(ctx context.Context, worker types.AddrKey, height uint64, limit int) (int, error) {
	due, err := k.reviewsDue(ctx, worker, limit)
	if err != nil {
		return 0, err
	}
	for _, row := range due {
		cause := blockstep.Run(ctx, func(ctx context.Context) error { return k.carryOutReviewed(ctx, types.NewTaskKey(row.K3()), height) })
		if cause == nil {
			continue
		}
		sdk.UnwrapSDKContext(ctx).Logger().Error("a decision of a review could not be carried out and is tried again",
			"task_id", hex.EncodeToString(row.K3()), "error", cause.Error())
		if err := k.Freeze.ReviewDue.Remove(ctx, row); err != nil {
			return 0, err
		}
		if err := k.Freeze.ReviewFailed.Set(ctx, row); err != nil {
			return 0, err
		}
	}
	if len(due) != 0 {
		return len(due), nil
	}
	review, found, err := k.restToSweep(ctx, worker)
	if err != nil || !found {
		return 0, err
	}
	return k.sweepRest(ctx, worker, review, height, limit)
}

func (k Keeper) reviewsDue(ctx context.Context, worker types.AddrKey, limit int) ([]collections.Triple[types.AddrKey, uint64, types.Hash32Key], error) {
	iter, err := k.Freeze.ReviewDue.Iterate(ctx, collections.NewPrefixedTripleRange[types.AddrKey, uint64, types.Hash32Key](worker))
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	var out []collections.Triple[types.AddrKey, uint64, types.Hash32Key]
	for ; iter.Valid() && len(out) < limit; iter.Next() {
		key, err := iter.Key()
		if err != nil {
			return nil, err
		}
		out = append(out, collections.Join3(bytes.Clone(key.K1()), key.K2(), types.Hash32Key(bytes.Clone(key.K3()))))
	}
	return out, nil
}

// sweepRest writes a decision on the rest of a case on its next orders.
func (k Keeper) sweepRest(ctx context.Context, worker types.AddrKey, review types.SettlementReviewCaseState, height uint64, limit int) (int, error) {
	orders, err := k.reviewOrdersAfter(ctx, review.CaseId, review.Cursor.TaskId, limit)
	if err != nil {
		return 0, err
	}
	for _, order := range orders {
		review.Cursor.TaskId = order.TaskId
		if order.Decision != reviewUndecided && !takenByPenalty(review, order) {
			continue
		}
		// A decision to pay an order whose audit is running is taken back.
		if ruling := decisionOn(review, order, height); ruling.made() || order.Decision != reviewUndecided {
			if err := k.putReviewOrder(ctx, worker, &review, &order, ruling.on(order)); err != nil {
				return 0, err
			}
		}
	}
	if len(orders) < limit {
		penaltyNext := review.PenaltyEffectId != 0 && review.RestSource != reviewByPenalty
		review.RestDecision, review.RestSource, review.RestDecidedHeight = 0, 0, 0
		review.Cursor = types.SettlementSweepCursorV1{}
		if penaltyNext {
			if err := startPenaltyDecision(ctx, &review, height); err != nil {
				return 0, err
			}
		}
	}
	return max(len(orders), 1), k.saveReview(ctx, worker, &review, height)
}

func (k Keeper) reviewOrdersAfter(ctx context.Context, caseID uint64, after []byte, limit int) ([]types.SettlementReviewOrderState, error) {
	part := collections.NewPrefixedPairRange[uint64, types.Hash32Key](caseID)
	if len(after) != 0 {
		part = part.StartExclusive(types.Hash32Key(after))
	}
	iter, err := k.Freeze.ReviewOrder.Iterate(ctx, part)
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	var out []types.SettlementReviewOrderState
	for ; iter.Valid() && len(out) < limit; iter.Next() {
		order, err := iter.Value()
		if err != nil {
			return nil, err
		}
		out = append(out, order)
	}
	return out, nil
}

// retryReviewed tries the decisions again that could not be carried out.
func (k Keeper) retryReviewed(ctx context.Context, height uint64, limit int) error {
	return sweepDueRows(ctx, k, k.Freeze.ReviewFailed, func(collections.Triple[types.AddrKey, uint64, types.Hash32Key]) bool { return true }, height, limit,
		func(ctx context.Context, row collections.Triple[types.AddrKey, uint64, types.Hash32Key]) error {
			if err := k.carryOutReviewed(ctx, types.NewTaskKey(row.K3()), height); err != nil {
				return err
			}
			if err := k.Freeze.ReviewFailed.Remove(ctx, row); err != nil {
				return err
			}
			return k.noteSweepWork(ctx, row.K1())
		}, nil)
}

// ---- cleanup --------------------------------------------------------------------------------

// forgetReviewOrder removes an order from its closed case, with the evidence of the order.
// The case goes with the last one. It reports whether there was something to remove.
func (k Keeper) forgetReviewOrder(ctx context.Context, caseID uint64, taskKey types.TaskKey) (bool, error) {
	key := collections.Join(caseID, types.Hash32Key(taskKey))
	if has, err := k.Freeze.ReviewOrder.Has(ctx, key); err != nil || !has {
		return false, err
	}
	review, err := k.Freeze.Review.Get(ctx, caseID)
	if err != nil {
		return false, err
	}
	if review.Status != reviewClosed {
		return false, errorsmod.Wrap(types.ErrInvariantBroken, "an order of an open review case is removed")
	}
	if err := k.Freeze.ReviewOrder.Remove(ctx, key); err != nil {
		return false, err
	}
	if left, err := k.reviewOrdersAfter(ctx, caseID, nil, 1); err != nil || len(left) != 0 {
		return true, err
	}
	worker, err := k.v1WorkerKey(review.Worker)
	if err != nil {
		return false, err
	}
	if err := k.Freeze.WorkerReview.Remove(ctx, collections.Join(worker, caseID)); err != nil {
		return false, err
	}
	return true, k.Freeze.Review.Remove(ctx, caseID)
}
