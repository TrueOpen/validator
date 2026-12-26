package keeper

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/hub/types"
)

// The messages below belong to Hub parameter schema version 4, which this
// binary does not accept. Treasury payments and gateway list changes stay with
// the typed governance contents until then.
var errNeedsHubSchemaV4 = status.Error(codes.Unimplemented, "the message needs Hub parameter schema version 4")

func (m *msgServer) RefundModelRegistrationDeposit(context.Context, *types.MsgRefundModelRegistrationDeposit) (*types.MsgRefundModelRegistrationDepositResponse, error) {
	return nil, errNeedsHubSchemaV4
}

func (m *msgServer) DelistModel(context.Context, *types.MsgDelistModel) (*types.MsgDelistModelResponse, error) {
	return nil, errNeedsHubSchemaV4
}

func (m *msgServer) TreasurySpend(context.Context, *types.MsgTreasurySpend) (*types.MsgTreasurySpendResponse, error) {
	return nil, errNeedsHubSchemaV4
}

func (m *msgServer) ReplaceBuilderSet(context.Context, *types.MsgReplaceBuilderSet) (*types.MsgReplaceBuilderSetResponse, error) {
	return nil, errNeedsHubSchemaV4
}
