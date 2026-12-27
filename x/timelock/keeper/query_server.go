package keeper

import (
	"context"
	"errors"

	"cosmossdk.io/collections"
	sdk "github.com/cosmos/cosmos-sdk/types"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/timelock/types"
)

const (
	defaultOperationsLimit = uint32(50)
	maxOperationsLimit     = uint32(200)
)

type queryServer struct {
	types.UnimplementedQueryServer
	k Keeper
}

func NewQueryServerImpl(k Keeper) types.QueryServer { return &queryServer{k: k} }

func (q *queryServer) Params(ctx context.Context, _ *types.QueryParamsRequest) (*types.QueryParamsResponse, error) {
	params, err := q.k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	meta, err := q.k.ParamsMeta.Get(ctx)
	if err != nil {
		return nil, err
	}
	pending, err := q.k.pendingCanceller(ctx)
	if err != nil {
		return nil, err
	}
	return &types.QueryParamsResponse{Params: params, Meta: meta, PendingCancellerAddress: pending}, nil
}

func (q *queryServer) Operation(ctx context.Context, req *types.QueryOperationRequest) (*types.QueryOperationResponse, error) {
	if req == nil || req.OperationId == 0 {
		return nil, status.Error(codes.InvalidArgument, "operation_id is required")
	}
	operation, err := q.k.Operations.Get(ctx, req.OperationId)
	if errors.Is(err, collections.ErrNotFound) {
		return nil, status.Errorf(codes.NotFound, "operation %d not found", req.OperationId)
	}
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &types.QueryOperationResponse{Operation: operation}, nil
}

// Operations pages from the newest operation down.
func (q *queryServer) Operations(ctx context.Context, req *types.QueryOperationsRequest) (*types.QueryOperationsResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "empty request")
	}
	if _, known := types.OperationStatus_name[int32(req.Status)]; !known {
		return nil, status.Error(codes.InvalidArgument, "unknown status")
	}
	limit := req.Limit
	if limit == 0 {
		limit = defaultOperationsLimit
	}
	if limit > maxOperationsLimit {
		return nil, status.Errorf(codes.InvalidArgument, "limit must be at most %d", maxOperationsLimit)
	}
	rng := new(collections.Range[uint64]).Descending()
	if req.StartBefore != 0 {
		rng = rng.EndExclusive(req.StartBefore)
	}
	response := &types.QueryOperationsResponse{}
	err := q.k.Operations.Walk(ctx, rng, func(_ uint64, operation types.QueuedOperation) (bool, error) {
		if req.Status != types.OperationStatus_OPERATION_STATUS_UNSPECIFIED && operation.Status != req.Status {
			return false, nil
		}
		if uint64(len(response.Operations)) == uint64(limit) {
			// One more row matches, so there is a next page.
			response.Next = response.Operations[limit-1].Id
			return true, nil
		}
		response.Operations = append(response.Operations, operation)
		return false, nil
	})
	if err != nil {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return response, nil
}

// EmergencyUpgrade counts who agrees as of the last block.
func (q *queryServer) EmergencyUpgrade(ctx context.Context, _ *types.QueryEmergencyUpgradeRequest) (*types.QueryEmergencyUpgradeResponse, error) {
	params, err := q.k.Params.Get(ctx)
	if err != nil {
		return nil, err
	}
	lane, _, err := q.k.lane(ctx)
	if err != nil {
		return nil, err
	}
	response := &types.QueryEmergencyUpgradeResponse{
		Enabled: params.EmergencyLaneOpen(sdk.UnwrapSDKContext(ctx).ChainID()), State: lane,
	}
	if latest := lane.Latest; latest.Open() {
		tally, err := q.k.countEmergency(ctx, *latest)
		if err != nil {
			return nil, err
		}
		response.Tally = &tally
	}
	return response, nil
}
