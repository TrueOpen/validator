package keeper

import (
	"context"

	shared "github.com/TrueOpen/node/x/shared/types"
	"github.com/TrueOpen/node/x/task/types"
)

// outcomeMsgServer reports what the messages sent from an allowance changed
// (x/shared TxOutcome). A message that is not here never returns its gas: a
// heartbeat, an outage notice and the probe messages succeed however often they
// are sent.
type outcomeMsgServer struct {
	types.MsgServer
}

// NewOutcomeMsgServer wraps the server that runs the messages.
func NewOutcomeMsgServer(server types.MsgServer) types.MsgServer {
	return outcomeMsgServer{MsgServer: server}
}

func noteItems(ctx context.Context, results []types.BatchItemResultV1) {
	applied := 0
	for _, result := range results {
		if result.Status == shared.MutationStatusV1_MUTATION_STATUS_V1_APPLIED {
			applied++
		}
	}
	shared.NoteTxOutcome(ctx, applied, len(results))
}

// noteChallenge counts a challenge that is upheld at once. One that waits for an
// answer returns its gas when it is upheld (matureDispatchChallenge).
func noteChallenge(ctx context.Context, row *types.DispatchChallengeState, status shared.MutationStatusV1) {
	if row.GetStatus() != types.DispatchChallengeStatusV1_DISPATCH_CHALLENGE_STATUS_V1_UPHELD {
		status = shared.MutationStatusV1_MUTATION_STATUS_V1_NOOP
	}
	shared.NoteTxMutation(ctx, status)
}

func (s outcomeMsgServer) RecordDispatch(ctx context.Context, req *types.MsgRecordDispatch) (*types.MsgRecordDispatchResponse, error) {
	response, err := s.MsgServer.RecordDispatch(ctx, req)
	if err == nil {
		items := make([]types.BatchItemResultV1, 0, len(response.Results))
		for _, result := range response.Results {
			items = append(items, *result)
		}
		noteItems(ctx, items)
	}
	return response, err
}

func (s outcomeMsgServer) BatchSubmitInferReceipts(ctx context.Context, req *types.MsgBatchSubmitInferReceipts) (*types.MsgBatchSubmitInferReceiptsResponse, error) {
	response, err := s.MsgServer.BatchSubmitInferReceipts(ctx, req)
	if err == nil {
		noteItems(ctx, response.Results)
	}
	return response, err
}

func (s outcomeMsgServer) AttestSlowReceipts(ctx context.Context, req *types.MsgAttestSlowReceipts) (*types.MsgAttestSlowReceiptsResponse, error) {
	response, err := s.MsgServer.AttestSlowReceipts(ctx, req)
	if err == nil {
		noteItems(ctx, response.Results)
	}
	return response, err
}

func (s outcomeMsgServer) BatchAttestMaterialReceipts(ctx context.Context, req *types.MsgBatchAttestMaterialReceipts) (*types.MsgBatchAttestMaterialReceiptsResponse, error) {
	response, err := s.MsgServer.BatchAttestMaterialReceipts(ctx, req)
	if err == nil {
		noteItems(ctx, response.Results)
	}
	return response, err
}

func (s outcomeMsgServer) BatchSubmitVerifyCommit(ctx context.Context, req *types.MsgBatchSubmitVerifyCommit) (*types.MsgBatchSubmitVerifyCommitResponse, error) {
	response, err := s.MsgServer.BatchSubmitVerifyCommit(ctx, req)
	if err == nil {
		noteItems(ctx, response.Results)
	}
	return response, err
}

func (s outcomeMsgServer) BatchSubmitVerifyResult(ctx context.Context, req *types.MsgBatchSubmitVerifyResult) (*types.MsgBatchSubmitVerifyResultResponse, error) {
	response, err := s.MsgServer.BatchSubmitVerifyResult(ctx, req)
	if err == nil {
		noteItems(ctx, response.Results)
	}
	return response, err
}

func (s outcomeMsgServer) SubmitInferReceipt(ctx context.Context, req *types.MsgSubmitInferReceipt) (*types.MsgSubmitInferReceiptResponse, error) {
	response, err := s.MsgServer.SubmitInferReceipt(ctx, req)
	if err == nil {
		shared.NoteTxMutation(ctx, response.Status)
	}
	return response, err
}

// ResolveMaterialDispute rules on an open report once, so success is a change.
func (s outcomeMsgServer) ResolveMaterialDispute(ctx context.Context, req *types.MsgResolveMaterialDispute) (*types.MsgResolveMaterialDisputeResponse, error) {
	response, err := s.MsgServer.ResolveMaterialDispute(ctx, req)
	if err == nil {
		shared.NoteTxOutcome(ctx, 1, 1)
	}
	return response, err
}

func (s outcomeMsgServer) ChallengeDispatchSkip(ctx context.Context, req *types.MsgChallengeDispatchSkip) (*types.MsgChallengeDispatchSkipResponse, error) {
	response, err := s.MsgServer.ChallengeDispatchSkip(ctx, req)
	if err == nil {
		noteChallenge(ctx, response.Challenge, response.Status)
	}
	return response, err
}

func (s outcomeMsgServer) ChallengeDispatchDraw(ctx context.Context, req *types.MsgChallengeDispatchDraw) (*types.MsgChallengeDispatchDrawResponse, error) {
	response, err := s.MsgServer.ChallengeDispatchDraw(ctx, req)
	if err == nil {
		noteChallenge(ctx, response.Challenge, response.Status)
	}
	return response, err
}

func (s outcomeMsgServer) ChallengeDispatchOmission(ctx context.Context, req *types.MsgChallengeDispatchOmission) (*types.MsgChallengeDispatchOmissionResponse, error) {
	response, err := s.MsgServer.ChallengeDispatchOmission(ctx, req)
	if err == nil {
		noteChallenge(ctx, response.Challenge, response.Status)
	}
	return response, err
}

func (s outcomeMsgServer) ChallengeDispatchDoubleDispatch(ctx context.Context, req *types.MsgChallengeDispatchDoubleDispatch) (*types.MsgChallengeDispatchDoubleDispatchResponse, error) {
	response, err := s.MsgServer.ChallengeDispatchDoubleDispatch(ctx, req)
	if err == nil {
		noteChallenge(ctx, response.Challenge, response.Status)
	}
	return response, err
}

func (s outcomeMsgServer) ReportDispatchRosterUnavailable(ctx context.Context, req *types.MsgReportDispatchRosterUnavailable) (*types.MsgReportDispatchRosterUnavailableResponse, error) {
	response, err := s.MsgServer.ReportDispatchRosterUnavailable(ctx, req)
	if err == nil {
		noteChallenge(ctx, response.Challenge, response.Status)
	}
	return response, err
}
