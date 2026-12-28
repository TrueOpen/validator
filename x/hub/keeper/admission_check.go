package keeper

import (
	"context"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/TrueOpen/node/x/hub/types"
)

// The pinned wire defines these RPCs for the admission check of a GPU node, a rule that
// this version does not have. The version that adds it replaces the refusals.

// RequestAdmissionCheck refuses every request.
func (m msgServer) RequestAdmissionCheck(context.Context, *types.MsgRequestAdmissionCheck) (*types.MsgRequestAdmissionCheckResponse, error) {
	return nil, status.Error(codes.Unimplemented, "RequestAdmissionCheck is not enabled in this version")
}

// AdmissionCheck refuses every request.
func (q queryServer) AdmissionCheck(context.Context, *types.QueryAdmissionCheckRequest) (*types.QueryAdmissionCheckResponse, error) {
	return nil, status.Error(codes.Unimplemented, "AdmissionCheck is not enabled in this version")
}

// AdmissionChecks refuses every request.
func (q queryServer) AdmissionChecks(context.Context, *types.QueryAdmissionChecksRequest) (*types.QueryAdmissionChecksResponse, error) {
	return nil, status.Error(codes.Unimplemented, "AdmissionChecks is not enabled in this version")
}
