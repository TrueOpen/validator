package keeper

import (
	"context"

	"cosmossdk.io/collections"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// WorkerFreeze returns whether and why the pay of a Worker is held.
func (q *queryServer) WorkerFreeze(ctx context.Context, req *types.QueryWorkerFreezeRequest) (*types.QueryWorkerFreezeResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request is required")
	}
	worker, err := q.k.v1WorkerKey(req.Worker)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	out := &types.QueryWorkerFreezeResponse{}
	freeze, frozen, err := q.k.workerFreeze(ctx, worker)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	if frozen {
		clock, err := q.k.freezeClock(ctx)
		if err != nil {
			return nil, status.Error(codes.Internal, err.Error())
		}
		out.Freeze, out.FrozenMs = &freeze, freezeClockSpan(freeze.Started, clock, freeze.Terms.OutageCreditMaxSeconds)
	}
	if out.ReviewCaseIds, err = q.k.openReviewsOf(ctx, worker); err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	if forfeit, err := q.k.Freeze.Forfeit.Get(ctx, worker); err == nil {
		out.Forfeit = &forfeit
	} else if !errIsNotFound(err) {
		return nil, status.Error(codes.Internal, err.Error())
	}
	if forfeited, err := q.k.Freeze.ForfeitedThrough.Get(ctx, worker); err == nil && len(forfeited.Ranges) != 0 {
		out.ForfeitedThroughHeight = forfeited.Ranges[len(forfeited.Ranges)-1].ThroughHeight
	} else if err != nil && !errIsNotFound(err) {
		return nil, status.Error(codes.Internal, err.Error())
	}
	if watched, err := q.k.Freeze.Watched.Get(ctx, worker); err == nil {
		out.WatchedOrders = watched.OpenOrders
	} else if !errIsNotFound(err) {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return out, nil
}

// OrderPay returns where the money of one order is.
func (q *queryServer) OrderPay(ctx context.Context, req *types.QueryOrderPayRequest) (*types.QueryOrderPayResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request is required")
	}
	taskKey, err := taskStoreKey(req.TaskId)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	out, found, err := q.k.orderPay(ctx, taskKey)
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	if !found {
		return nil, status.Error(codes.NotFound, "no pay of this order is recorded")
	}
	return out, nil
}

func (k Keeper) orderPay(ctx context.Context, taskKey types.TaskKey) (*types.QueryOrderPayResponse, bool, error) {
	out := &types.QueryOrderPayResponse{Amount: shared.NewAmount(0)}
	if row, err := k.Freeze.HeldPay.Get(ctx, taskKey); err == nil {
		out.Worker, out.Period, out.Status, out.Amount = row.Worker, row.Period, row.Status, row.Amount
	} else if !errIsNotFound(err) {
		return nil, false, err
	} else {
		member, batch, _, found, err := k.workerBatchOfTask(ctx, taskKey)
		if err != nil || !found || !freezeRuleBatch(batch) {
			return nil, false, err
		}
		out.Worker, out.Period, out.Status, out.Amount = member.OperatorAddress, member.Period, orderPayStatus(member, batch), member.WorkerNet
		if out.Status == payOpenReview {
			// Its member row stays like that: the case tells what became of it.
			if err := k.reviewedOrderPay(ctx, taskKey, out); err != nil {
				return nil, false, err
			}
		}
		if out.Status == payOpen {
			budget, err := k.TaskBudget.Get(ctx, taskKey)
			if err != nil && !errIsNotFound(err) {
				return nil, false, err
			}
			if err == nil {
				out.Amount = budget.ReservedAmount
			}
		}
	}
	if meta, err := k.V1.AuditMeta.Get(ctx, taskKey); err == nil {
		out.ReviewCaseId = meta.ReviewCaseId
	} else if !errIsNotFound(err) {
		return nil, false, err
	}
	if owed, err := k.Freeze.RefundOwed.Get(ctx, taskKey); err == nil {
		out.RefundOwed = &owed
	} else if !errIsNotFound(err) {
		return nil, false, err
	}
	if types.OrderPayFinal(out.Status) {
		return out, true, nil
	}
	worker, err := k.v1WorkerKey(out.Worker)
	if err != nil {
		return nil, false, err
	}
	if out.Frozen, err = k.Freeze.Row.Has(ctx, worker); err != nil {
		return nil, false, err
	}
	out.PenaltyPending, err = v1AnyRow(ctx, k.V1C2.WorkerPendingIdx, collections.NewPrefixedPairRange[types.AddrKey, uint64](worker))
	// A freeze alone does not hold what it has released.
	out.Frozen = (out.Frozen && out.Status != payReleased) || out.PenaltyPending
	return out, true, err
}
