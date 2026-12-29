package keeper

import (
	"context"

	"cosmossdk.io/collections"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/task/types"
)

const (
	recheckQueryDefaultLimit = 50
	recheckQueryMaxLimit     = 200
)

// RecheckOrder returns the recheck row of one order.
func (q queryServer) RecheckOrder(ctx context.Context, req *types.QueryRecheckOrderRequest) (*types.QueryRecheckOrderResponse, error) {
	if req == nil || len(req.TaskId) != types.Hash32Len {
		return nil, status.Error(codes.InvalidArgument, "task_id must be 32 bytes")
	}
	order, err := q.k.V1RC.Order.Get(ctx, types.NewTaskKey(req.TaskId))
	if errIsNotFound(err) {
		return nil, status.Error(codes.NotFound, "the order is part of no recheck")
	}
	if err != nil {
		return nil, err
	}
	return &types.QueryRecheckOrderResponse{Order: order}, nil
}

// WorkerRecheck returns a Worker's forced audits and its rechecks, by task_id.
func (q queryServer) WorkerRecheck(ctx context.Context, req *types.QueryWorkerRecheckRequest) (*types.QueryWorkerRecheckResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "worker recheck request is required")
	}
	raw, _, err := q.k.canonicalAddress("worker", req.Worker)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if len(req.StartAfter) != 0 && len(req.StartAfter) != types.Hash32Len {
		return nil, status.Error(codes.InvalidArgument, "start_after must be empty or 32 bytes")
	}
	limit := int(min(req.Limit, recheckQueryMaxLimit))
	if limit == 0 {
		limit = recheckQueryDefaultLimit
	}
	worker := types.AddrKey(raw)
	out := &types.QueryWorkerRecheckResponse{}
	row, err := q.k.V1RC.MustAudit.Get(ctx, worker)
	if err != nil && !errIsNotFound(err) {
		return nil, err
	}
	if err == nil {
		out.MustAudit = &row
	}
	ranger := collections.NewPrefixedPairRange[types.AddrKey, types.Hash32Key](worker)
	if len(req.StartAfter) != 0 {
		ranger = ranger.StartExclusive(types.NewTaskKey(req.StartAfter))
	}
	iter, err := q.k.V1RC.WorkerTrigger.Iterate(ctx, ranger)
	if err != nil {
		return nil, err
	}
	defer iter.Close()
	for ; iter.Valid(); iter.Next() {
		if len(out.Rechecks) == limit {
			out.Next = v1CloneBytes(out.Rechecks[limit-1].TaskId)
			break
		}
		key, err := iter.Key()
		if err != nil {
			return nil, err
		}
		trigger, err := q.k.V1RC.Trigger.Get(ctx, key.K2())
		if err != nil {
			return nil, err
		}
		out.Rechecks = append(out.Rechecks, trigger)
	}
	return out, nil
}
