package keeper

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/task/types"
)

// PenaltyHoldCount returns how many holds of an account ran out undecided.
func (q queryServer) PenaltyHoldCount(ctx context.Context, req *types.QueryPenaltyHoldCountRequest) (*types.QueryPenaltyHoldCountResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request is required")
	}
	if _, err := q.k.addressCodec.StringToBytes(req.AuthorityAddress); err != nil {
		return nil, status.Error(codes.InvalidArgument, "authority_address is not an address")
	}
	total, err := q.k.Penalty.ExpiredHolds.Get(ctx, req.AuthorityAddress)
	if err != nil && !errIsNotFound(err) {
		return nil, status.Error(codes.Internal, err.Error())
	}
	return &types.QueryPenaltyHoldCountResponse{Count: types.PenaltyHoldCountState{AuthorityAddress: req.AuthorityAddress, ExpiredTotal: total}}, nil
}
