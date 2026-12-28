package keeper

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TrueOpen/node/x/task/types"
)

func TestReservedMessagesAreRefused(t *testing.T) {
	server := NewMsgServerImpl(Keeper{})
	_, err := server.ChallengeDispatchInputMismatch(t.Context(), &types.MsgChallengeDispatchInputMismatch{})
	require.ErrorContains(t, err, "not enabled")
	_, err = server.ClaimGatewayFaultPay(t.Context(), &types.MsgClaimGatewayFaultPay{})
	require.ErrorContains(t, err, "not enabled")
	_, err = server.DecideQuotaRefunds(t.Context(), &types.MsgDecideQuotaRefunds{})
	require.ErrorContains(t, err, "not enabled")

	queries := NewQueryServerImpl(Keeper{})
	_, err = queries.QuotaOvercharge(t.Context(), &types.QueryQuotaOverchargeRequest{})
	require.ErrorContains(t, err, "not enabled")
	_, err = queries.PenaltyHoldCount(t.Context(), &types.QueryPenaltyHoldCountRequest{})
	require.ErrorContains(t, err, "not enabled")
	_, err = queries.RecheckOrder(t.Context(), &types.QueryRecheckOrderRequest{})
	require.ErrorContains(t, err, "not enabled")
	_, err = queries.WorkerRecheck(t.Context(), &types.QueryWorkerRecheckRequest{})
	require.ErrorContains(t, err, "not enabled")
	_, err = queries.WorkerRefusedReceipts(t.Context(), &types.QueryWorkerRefusedReceiptsRequest{})
	require.ErrorContains(t, err, "not enabled")
}
