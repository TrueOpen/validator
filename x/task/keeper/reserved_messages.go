package keeper

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/task/types"
)

// The pinned wire defines these RPCs for rules that this version does not have. The
// version that adds a rule replaces its refusal here.

// ChallengeDispatchInputMismatch refuses every request.
func (m msgServer) ChallengeDispatchInputMismatch(context.Context, *types.MsgChallengeDispatchInputMismatch) (*types.MsgChallengeDispatchInputMismatchResponse, error) {
	return nil, status.Error(codes.Unimplemented, "ChallengeDispatchInputMismatch is not enabled in this version")
}

// ClaimGatewayFaultPay refuses every request.
func (m msgServer) ClaimGatewayFaultPay(context.Context, *types.MsgClaimGatewayFaultPay) (*types.MsgClaimGatewayFaultPayResponse, error) {
	return nil, status.Error(codes.Unimplemented, "ClaimGatewayFaultPay is not enabled in this version")
}

// DecideQuotaRefunds refuses every request.
func (m msgServer) DecideQuotaRefunds(context.Context, *types.MsgDecideQuotaRefunds) (*types.MsgDecideQuotaRefundsResponse, error) {
	return nil, status.Error(codes.Unimplemented, "DecideQuotaRefunds is not enabled in this version")
}

// QuotaOvercharge refuses every request.
func (q *queryServer) QuotaOvercharge(context.Context, *types.QueryQuotaOverchargeRequest) (*types.QueryQuotaOverchargeResponse, error) {
	return nil, status.Error(codes.Unimplemented, "QuotaOvercharge is not enabled in this version")
}

// PenaltyHoldCount refuses every request.
func (q *queryServer) PenaltyHoldCount(context.Context, *types.QueryPenaltyHoldCountRequest) (*types.QueryPenaltyHoldCountResponse, error) {
	return nil, status.Error(codes.Unimplemented, "PenaltyHoldCount is not enabled in this version")
}

// RecheckOrder refuses every request.
func (q *queryServer) RecheckOrder(context.Context, *types.QueryRecheckOrderRequest) (*types.QueryRecheckOrderResponse, error) {
	return nil, status.Error(codes.Unimplemented, "RecheckOrder is not enabled in this version")
}

// WorkerRecheck refuses every request.
func (q *queryServer) WorkerRecheck(context.Context, *types.QueryWorkerRecheckRequest) (*types.QueryWorkerRecheckResponse, error) {
	return nil, status.Error(codes.Unimplemented, "WorkerRecheck is not enabled in this version")
}

// WorkerRefusedReceipts refuses every request.
func (q *queryServer) WorkerRefusedReceipts(context.Context, *types.QueryWorkerRefusedReceiptsRequest) (*types.QueryWorkerRefusedReceiptsResponse, error) {
	return nil, status.Error(codes.Unimplemented, "WorkerRefusedReceipts is not enabled in this version")
}
