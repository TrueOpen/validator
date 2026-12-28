package keeper

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/task/types"
)

// The wire version in go.mod defines these two RPCs; this version of the module does not serve
// them yet.

// RecordOwnDispatch refuses every request.
func (m msgServer) RecordOwnDispatch(context.Context, *types.MsgRecordOwnDispatch) (*types.MsgRecordOwnDispatchResponse, error) {
	return nil, status.Error(codes.Unimplemented, "a Worker cannot record a dispatch in this version")
}

// GatewayStanding answers that no row is kept.
func (q *queryServer) GatewayStanding(_ context.Context, req *types.QueryGatewayStandingRequest) (*types.QueryGatewayStandingResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request is required")
	}
	return nil, status.Error(codes.NotFound, "no standing is kept for this gateway")
}
