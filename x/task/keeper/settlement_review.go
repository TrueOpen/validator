package keeper

import (
	"bytes"
	"context"

	"cosmossdk.io/collections"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

const (
	reviewOrdersPerDecision = 64
	reviewQueryDefaultLimit = 100
	reviewQueryMaximumLimit = 500
)

// ResolveSettlementReview decides where the money of orders of a review case goes: of the
// ones it names, or of every one that is undecided. What is decided is carried out at the
// end of blocks. A message is accepted as a whole or not at all.
func (m msgServer) ResolveSettlementReview(ctx context.Context, req *types.MsgResolveSettlementReview) (*types.MsgResolveSettlementReviewResponse, error) {
	// The read is free: under freeze_rule 0 the message costs what it did.
	params, err := m.k.Params.Get(withoutGas(ctx))
	if err != nil {
		return nil, err
	}
	if !params.Verification.FreezeOn() {
		return nil, status.Error(codes.Unimplemented, "ResolveSettlementReview is not enabled in this version")
	}
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request is required")
	}
	if req.Decision != reviewPay && req.Decision != reviewRefund && req.Decision != reviewForfeit {
		return nil, status.Error(codes.InvalidArgument, "decision is PAY, REFUND or FORFEIT")
	}
	if len(req.Reason) > types.V1CheatReviewReasonMaxBytes {
		return nil, status.Error(codes.InvalidArgument, "reason is too long")
	}
	if len(req.TaskIds) > reviewOrdersPerDecision {
		return nil, status.Error(codes.InvalidArgument, "at most 64 orders are decided at once")
	}
	for i, taskID := range req.TaskIds {
		if len(taskID) != types.Hash32Len || (i > 0 && bytes.Compare(req.TaskIds[i-1], taskID) >= 0) {
			return nil, status.Error(codes.InvalidArgument, "task_ids are Hash32 values in ascending order")
		}
	}
	if authority := params.Verification.SettlementReviewAuthority; authority == "" || authority != req.Authority {
		return nil, status.Error(codes.PermissionDenied, "signer is not the settlement review authority")
	}
	review, err := m.k.Freeze.Review.Get(ctx, req.CaseId)
	if errIsNotFound(err) {
		return nil, status.Error(codes.NotFound, "there is no such review case")
	}
	if err != nil {
		return nil, err
	}
	if review.Kind != settlementReview || review.Status != reviewOpen || review.PenaltyEffectId != 0 {
		return nil, status.Error(codes.FailedPrecondition, "the review case takes no decision on its orders now")
	}
	clock, err := m.k.freezeClock(ctx)
	if err != nil {
		return nil, err
	}
	if reviewTimeOver(review) || reviewLasted(review, clock) >= review.ReviewSeconds*freezeMillisecondsPerSecond {
		return nil, status.Error(codes.FailedPrecondition, "the time of the review case is over")
	}
	height, err := currentBlockHeight(ctx)
	if err != nil {
		return nil, err
	}
	worker, err := m.k.v1WorkerKey(review.Worker)
	if err != nil {
		return nil, err
	}
	decided := noOrders()
	event := types.EventSettlementReviewDecided{
		CaseId: review.CaseId, Worker: review.Worker, Height: height, Decision: req.Decision, Source: reviewByReviewer,
		Authority: req.Authority, Reason: req.Reason,
	}
	open := uint64(0)
	if len(req.TaskIds) == 0 {
		if open, err = decideRest(&review, req.Decision, decided, height); err != nil {
			return nil, err
		}
		event.UnprovenOrders = open
	} else {
		if err := m.k.decideNamed(ctx, worker, &review, *req, decided, height); err != nil {
			return nil, err
		}
		event.TaskIds, open = req.TaskIds, undecidedOrders(review)
	}
	event.Orders = decided.Orders
	if err := emitTypedEvent(ctx, &event); err != nil {
		return nil, err
	}
	if err := m.k.saveReview(ctx, worker, &review, height); err != nil {
		return nil, err
	}
	return &types.MsgResolveSettlementReviewResponse{DecidedOrders: decided.Orders, DecidedAmount: decided.Amount, OpenOrders: open}, nil
}

// decideRest decides every undecided order, but those that cannot be paid or forfeited for
// the want of a billing check. It returns how many these are.
func decideRest(review *types.SettlementReviewCaseState, decision types.SettlementReviewDecisionV1, decided *types.OrderTotalV1, height uint64) (uint64, error) {
	sums := [3]uint64{}
	for i, amount := range []shared.Amount{review.OpenReserved.Amount, review.OpenSettled.Amount, review.OpenUnproven.Amount} {
		var err error
		if sums[i], err = shared.ParseAmount(amount); err != nil {
			return 0, err
		}
	}
	left, leftAmount := review.OpenUnproven.Orders, sums[2]
	if decision == reviewRefund {
		left, leftAmount = 0, 0
	}
	total, overflow := checkedAddUint64(sums[0], sums[1])
	if overflow || total < leftAmount {
		return 0, status.Error(codes.Internal, "the totals of the review case are wrong")
	}
	decided.Orders, decided.Amount = undecidedOrders(*review)-left, shared.NewAmount(total-leftAmount)
	if decided.Orders == 0 {
		return 0, status.Error(codes.FailedPrecondition, "nothing but the Worker says how much is billed for the orders that are left")
	}
	startRestDecision(review, decision, reviewByReviewer, height)
	return left, nil
}

func (k Keeper) decideNamed(ctx context.Context, worker types.AddrKey, review *types.SettlementReviewCaseState, req types.MsgResolveSettlementReview, decided *types.OrderTotalV1, height uint64) error {
	for _, taskID := range req.TaskIds {
		order, err := k.Freeze.ReviewOrder.Get(ctx, collections.Join(review.CaseId, types.Hash32Key(taskID)))
		if errIsNotFound(err) {
			return status.Errorf(codes.NotFound, "the review case has no order %X", taskID)
		}
		if err != nil {
			return err
		}
		if order.Decision != reviewUndecided {
			return status.Errorf(codes.FailedPrecondition, "the order %X is decided already", taskID)
		}
		if order.BillingUnproven && req.Decision != reviewRefund {
			return status.Errorf(codes.FailedPrecondition, "nobody but the Worker says how much is billed for the order %X", taskID)
		}
		if err := addOrder(decided, order.Amount, true); err != nil {
			return err
		}
		if err := k.putReviewOrder(ctx, worker, review, &order, reviewRuling{req.Decision, reviewByReviewer, height}.on(order)); err != nil {
			return err
		}
	}
	return nil
}

// ---- queries ------------------------------------------------------------------------------

func reviewQueryLimit(limit uint32) int {
	if limit == 0 {
		return reviewQueryDefaultLimit
	}
	return int(min(limit, reviewQueryMaximumLimit))
}

// SettlementReview returns one review case.
func (q *queryServer) SettlementReview(ctx context.Context, req *types.QuerySettlementReviewRequest) (*types.QuerySettlementReviewResponse, error) {
	if req == nil || req.CaseId == 0 {
		return nil, status.Error(codes.InvalidArgument, "case_id is required")
	}
	review, err := q.k.Freeze.Review.Get(ctx, req.CaseId)
	if errIsNotFound(err) {
		return nil, status.Error(codes.NotFound, "there is no such review case")
	}
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	clock, err := q.k.freezeClock(ctx)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	end := review.ReviewSeconds * freezeMillisecondsPerSecond
	out := &types.QuerySettlementReviewResponse{Review: review, RemainingMs: end - min(end, reviewLasted(review, clock))}
	if review.Kind == convictionReview {
		if out.Hits, err = q.k.hitsOf(ctx, review.Worker, review.IncidentIds); err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
	}
	return out, nil
}

// SettlementReviews lists review cases by case_id. A page can be short, or empty, and have
// a next one: the limit counts the cases that were looked at.
func (q *queryServer) SettlementReviews(ctx context.Context, req *types.QuerySettlementReviewsRequest) (*types.QuerySettlementReviewsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request is required")
	}
	limit := reviewQueryLimit(req.Limit)
	ids, err := q.k.reviewIDsAfter(ctx, req.Worker, req.StartAfter, limit+1)
	if err != nil {
		return nil, err
	}
	out := &types.QuerySettlementReviewsResponse{}
	if len(ids) > limit {
		ids = ids[:limit]
		out.Next = ids[limit-1]
	}
	for _, id := range ids {
		review, err := q.k.Freeze.Review.Get(ctx, id)
		if err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
		if req.Status == 0 || review.Status == req.Status {
			out.Reviews = append(out.Reviews, review)
		}
	}
	return out, nil
}

func (k Keeper) reviewIDsAfter(ctx context.Context, address string, after uint64, limit int) ([]uint64, error) {
	if address != "" {
		worker, err := k.v1WorkerKey(address)
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		var ids []uint64
		err = k.Freeze.WorkerReview.Walk(ctx, collections.NewPrefixedPairRange[types.AddrKey, uint64](worker).StartExclusive(after),
			func(key collections.Pair[types.AddrKey, uint64]) (bool, error) {
				ids = append(ids, key.K2())
				return len(ids) == limit, nil
			})
		return ids, err
	}
	var ids []uint64
	err := k.Freeze.Review.Walk(ctx, new(collections.Range[uint64]).StartExclusive(after), func(id uint64, _ types.SettlementReviewCaseState) (bool, error) {
		ids = append(ids, id)
		return len(ids) == limit, nil
	})
	return ids, err
}

// SettlementReviewOrders lists the orders of a review case by task_id. As with
// SettlementReviews, the limit counts the orders that were looked at.
func (q *queryServer) SettlementReviewOrders(ctx context.Context, req *types.QuerySettlementReviewOrdersRequest) (*types.QuerySettlementReviewOrdersResponse, error) {
	if req == nil || req.CaseId == 0 || (len(req.StartAfter) != 0 && len(req.StartAfter) != types.Hash32Len) {
		return nil, status.Error(codes.InvalidArgument, "case_id is required and start_after is a Hash32 value")
	}
	limit := reviewQueryLimit(req.Limit)
	orders, err := q.k.reviewOrdersAfter(ctx, req.CaseId, req.StartAfter, limit+1)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	out := &types.QuerySettlementReviewOrdersResponse{}
	if len(orders) > limit {
		orders = orders[:limit]
		out.Next = orders[limit-1].TaskId
	}
	for _, order := range orders {
		if !req.UndecidedOnly || order.Decision == reviewUndecided {
			out.Orders = append(out.Orders, order)
		}
	}
	return out, nil
}

func (k Keeper) openReviewsOf(ctx context.Context, worker types.AddrKey) ([]uint64, error) {
	return firstPairSuffixes(ctx, k.Freeze.OpenReview, worker, reviewQueryMaximumLimit)
}

// reviewedOrderPay fills in the pay of an order that a review case took before it was
// settled and that has no pay row.
func (k Keeper) reviewedOrderPay(ctx context.Context, taskKey types.TaskKey, out *types.QueryOrderPayResponse) error {
	_, _, order, err := k.reviewOf(ctx, taskKey)
	if errIsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	out.Amount = order.Amount
	if order.Executed {
		out.Status = payRefunded
	}
	return nil
}
