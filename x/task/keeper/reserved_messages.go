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

// WorkerRefusedReceipts refuses every request.
func (q *queryServer) WorkerRefusedReceipts(context.Context, *types.QueryWorkerRefusedReceiptsRequest) (*types.QueryWorkerRefusedReceiptsResponse, error) {
	return nil, status.Error(codes.Unimplemented, "WorkerRefusedReceipts is not enabled in this version")
}

// ResolveSettlementReview refuses every request.
func (m msgServer) ResolveSettlementReview(context.Context, *types.MsgResolveSettlementReview) (*types.MsgResolveSettlementReviewResponse, error) {
	return nil, status.Error(codes.Unimplemented, "ResolveSettlementReview is not enabled in this version")
}

// ResolveConvictionReview refuses every request.
func (m msgServer) ResolveConvictionReview(context.Context, *types.MsgResolveConvictionReview) (*types.MsgResolveConvictionReviewResponse, error) {
	return nil, status.Error(codes.Unimplemented, "ResolveConvictionReview is not enabled in this version")
}

// SetWorkerServicePause refuses every request.
func (m msgServer) SetWorkerServicePause(context.Context, *types.MsgSetWorkerServicePause) (*types.MsgSetWorkerServicePauseResponse, error) {
	return nil, status.Error(codes.Unimplemented, "SetWorkerServicePause is not enabled in this version")
}

// DismissFreezeCause refuses every request.
func (m msgServer) DismissFreezeCause(context.Context, *types.MsgDismissFreezeCause) (*types.MsgDismissFreezeCauseResponse, error) {
	return nil, status.Error(codes.Unimplemented, "DismissFreezeCause is not enabled in this version")
}

// OperatorPauses refuses every request.
func (q *queryServer) OperatorPauses(context.Context, *types.QueryOperatorPausesRequest) (*types.QueryOperatorPausesResponse, error) {
	return nil, status.Error(codes.Unimplemented, "OperatorPauses is not enabled in this version")
}

// SettlementReview refuses every request.
func (q *queryServer) SettlementReview(context.Context, *types.QuerySettlementReviewRequest) (*types.QuerySettlementReviewResponse, error) {
	return nil, status.Error(codes.Unimplemented, "SettlementReview is not enabled in this version")
}

// SettlementReviews refuses every request.
func (q *queryServer) SettlementReviews(context.Context, *types.QuerySettlementReviewsRequest) (*types.QuerySettlementReviewsResponse, error) {
	return nil, status.Error(codes.Unimplemented, "SettlementReviews is not enabled in this version")
}

// SettlementReviewOrders refuses every request.
func (q *queryServer) SettlementReviewOrders(context.Context, *types.QuerySettlementReviewOrdersRequest) (*types.QuerySettlementReviewOrdersResponse, error) {
	return nil, status.Error(codes.Unimplemented, "SettlementReviewOrders is not enabled in this version")
}

// EvidenceUse refuses every request.
func (q *queryServer) EvidenceUse(context.Context, *types.QueryEvidenceUseRequest) (*types.QueryEvidenceUseResponse, error) {
	return nil, status.Error(codes.Unimplemented, "EvidenceUse is not enabled in this version")
}
