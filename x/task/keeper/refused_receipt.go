package keeper

import (
	"context"

	"cosmossdk.io/collections"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/task/types"
)

// While receipt_worker_window_blocks is 0, a receipt over the quota of unchecked
// slow receipts is refused, and so is every receipt of an image or video order that
// the Worker submits itself, because nobody has checked the file. Up to max_refused_receipt_records_per_period of a
// Worker's refusals are recorded per settlement period. The Worker of such a task
// had a valid receipt before the inference deadline, so when nobody submits it the
// user is refunded and the deadline is not the Worker's fault. Nothing shows that
// the output exists, which is why the number is limited, counted and queryable.

// refusedReceiptRoom returns the Worker's counts for the task's period and whether
// one more refusal of this task can be recorded.
func (k Keeper) refusedReceiptRoom(ctx context.Context, taskKey types.TaskKey, meta types.TaskAuditMetaState, params types.TaskParamsV1) (types.WorkerRefusedReceiptCountState, collections.Pair[types.AddrKey, uint64], bool, error) {
	row := types.WorkerRefusedReceiptCountState{Worker: meta.Worker, Period: meta.DispatchPeriod}
	var key collections.Pair[types.AddrKey, uint64]
	limit := params.Verification.MaxRefusedReceiptRecordsPerPeriod
	if limit == 0 {
		return row, key, false, nil
	}
	if recorded, err := k.TaskReceiptRefused.Has(ctx, taskKey); err != nil || recorded {
		return row, key, false, err
	}
	worker, err := k.sessionAddressToStore("worker_operator_address", meta.Worker)
	if err != nil {
		return row, key, false, err
	}
	if live, err := k.v1PeriodCountersLive(ctx, worker, meta.DispatchPeriod); err != nil || !live {
		return row, key, false, err
	}
	key = v1ActorPeriodKey(worker, meta.DispatchPeriod)
	stored, err := k.V1.WorkerRefused.Get(ctx, key)
	if err != nil && !errIsNotFound(err) {
		return row, key, false, err
	}
	if err == nil {
		row = stored
	}
	return row, key, row.Recorded < limit, nil
}

// recordRefusedReceipt records the refusal and reports whether it did.
func (k Keeper) recordRefusedReceipt(ctx context.Context, taskKey types.TaskKey, taskID []byte, meta types.TaskAuditMetaState, params types.TaskParamsV1) (bool, error) {
	row, key, room, err := k.refusedReceiptRoom(ctx, taskKey, meta, params)
	if err != nil || !room {
		return false, err
	}
	row.Recorded++
	if err := k.V1.WorkerRefused.Set(ctx, key, row); err != nil {
		return false, err
	}
	if err := k.TaskReceiptRefused.Set(ctx, taskKey); err != nil {
		return false, err
	}
	return true, emitTypedEvent(ctx, &types.EventWorkerReceiptRefused{
		TaskId: append([]byte(nil), taskID...), Worker: row.Worker, Period: row.Period,
		Recorded: row.Recorded, Limit: params.Verification.MaxRefusedReceiptRecordsPerPeriod,
	})
}

// closeRefusedReceipt removes the record of a task: accepted gives its place in the
// limit back, otherwise the deadline passed without the receipt. It reports whether
// there was a record.
func (k Keeper) closeRefusedReceipt(ctx context.Context, taskKey types.TaskKey, taskID []byte, accepted bool) (bool, error) {
	recorded, err := k.TaskReceiptRefused.Has(ctx, taskKey)
	if err != nil || !recorded {
		return false, err
	}
	if err := k.TaskReceiptRefused.Remove(ctx, taskKey); err != nil {
		return true, err
	}
	meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
	if err != nil {
		return true, err
	}
	worker, err := k.sessionAddressToStore("worker_operator_address", meta.Worker)
	if err != nil {
		return true, err
	}
	key := v1ActorPeriodKey(worker, meta.DispatchPeriod)
	row, err := k.V1.WorkerRefused.Get(ctx, key)
	if errIsNotFound(err) {
		return true, nil // the period's counters are gone
	}
	if err != nil {
		return true, err
	}
	if accepted {
		row.Recorded -= min(row.Recorded, 1)
		return true, k.V1.WorkerRefused.Set(ctx, key, row)
	}
	row.Expired++
	if err := k.V1.WorkerRefused.Set(ctx, key, row); err != nil {
		return true, err
	}
	return true, emitTypedEvent(ctx, &types.EventWorkerRefusedReceiptExpired{
		TaskId: append([]byte(nil), taskID...), Worker: row.Worker, Period: row.Period, Expired: row.Expired,
	})
}

// uncountRefusedDispatch takes the dispatch of a task that ended after such a
// refusal out of the Worker's performance: it is neither a success nor a reject.
func (k Keeper) uncountRefusedDispatch(ctx context.Context, taskKey types.TaskKey, core types.TaskCoreState) {
	k.notePerformance(ctx, "refused receipt", func(ctx context.Context) error {
		meta, err := k.V1.AuditMeta.Get(ctx, taskKey)
		if err != nil {
			return err
		}
		bucket, _, err := k.taskPerformanceBucket(ctx, core.ModelId, core.ProfileVersion)
		if err != nil {
			return err
		}
		return k.hubKeeper.RevokeWorkerDispatch(ctx, meta.Worker, bucket, meta.RecordHeight)
	})
}

// WorkerRefusedReceipts returns the counts of one Worker, oldest period first.
func (q *queryServer) WorkerRefusedReceipts(ctx context.Context, req *types.QueryWorkerRefusedReceiptsRequest) (*types.QueryWorkerRefusedReceiptsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request is required")
	}
	raw, err := q.k.sessionAddressToStore("worker", req.Worker)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	iter, err := q.k.V1.WorkerRefused.Iterate(ctx, collections.NewPrefixedPairRange[types.AddrKey, uint64](raw))
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	counts, err := iter.Values()
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &types.QueryWorkerRefusedReceiptsResponse{Counts: counts}, nil
}
