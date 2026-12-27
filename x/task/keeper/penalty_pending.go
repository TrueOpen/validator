package keeper

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/task/types"
)

// The wire version in go.mod defines these RPCs for the penalties of gateways and for the
// refunds of the channel quota. This version of the module does not serve them yet.

// ChallengeDispatchInputMismatch refuses every request.
func (m msgServer) ChallengeDispatchInputMismatch(context.Context, *types.MsgChallengeDispatchInputMismatch) (*types.MsgChallengeDispatchInputMismatchResponse, error) {
	return nil, status.Error(codes.Unimplemented, "this challenge is not served in this version")
}

// ClaimGatewayFaultPay refuses every request.
func (m msgServer) ClaimGatewayFaultPay(context.Context, *types.MsgClaimGatewayFaultPay) (*types.MsgClaimGatewayFaultPayResponse, error) {
	return nil, status.Error(codes.Unimplemented, "this claim is not served in this version")
}

// DecideQuotaRefunds refuses every request.
func (m msgServer) DecideQuotaRefunds(context.Context, *types.MsgDecideQuotaRefunds) (*types.MsgDecideQuotaRefundsResponse, error) {
	return nil, status.Error(codes.Unimplemented, "refunds of the channel quota are not served in this version")
}

// QuotaOvercharge answers that no row is kept.
func (q *queryServer) QuotaOvercharge(_ context.Context, req *types.QueryQuotaOverchargeRequest) (*types.QueryQuotaOverchargeResponse, error) {
	if req == nil {
		return nil, status.Error(codes.InvalidArgument, "request is required")
	}
	return nil, status.Error(codes.NotFound, "no quota row is kept for this task")
}
