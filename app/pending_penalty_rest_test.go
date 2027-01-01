package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"cosmossdk.io/log"
	"github.com/cosmos/cosmos-sdk/client"
	"github.com/cosmos/cosmos-sdk/server/api"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"

	tasktypes "github.com/TrueOpen/node/x/task/types"
)

type penaltyQueryStub struct {
	tasktypes.QueryClient
	one  *tasktypes.QueryPendingPenaltyRequest
	list *tasktypes.QueryPendingPenaltiesRequest
	hash []byte
}

func (s *penaltyQueryStub) PendingPenalty(_ context.Context, req *tasktypes.QueryPendingPenaltyRequest, _ ...grpc.CallOption) (*tasktypes.QueryPendingPenaltyResponse, error) {
	s.one = req
	return &tasktypes.QueryPendingPenaltyResponse{Penalty: tasktypes.PendingPenaltyV1{
		Kind: req.Kind, PenaltyId: req.PenaltyId,
		Worker: &tasktypes.PendingCheatEffectState{EffectId: req.PenaltyId, ModelId: s.hash, TriggerTaskId: s.hash},
		Hits:   []tasktypes.SporadicHitEntryV1{{IncidentId: 1, ModelId: s.hash, ProbeTaskIds: [][]byte{s.hash}}},
	}}, nil
}

func (s *penaltyQueryStub) PendingPenalties(_ context.Context, req *tasktypes.QueryPendingPenaltiesRequest, _ ...grpc.CallOption) (*tasktypes.QueryPendingPenaltiesResponse, error) {
	s.list = req
	verifier := tasktypes.PendingPenaltyKindV1_PENDING_PENALTY_KIND_V1_VERIFIER
	return &tasktypes.QueryPendingPenaltiesResponse{
		Penalties: []tasktypes.PendingPenaltyV1{{Kind: verifier, PenaltyId: 4, Verifier: &tasktypes.V1VerifierPendingPenaltyState{PenaltyId: 4, TaskId: s.hash}}},
		NextKind:  uint32(verifier), NextId: 4,
	}, nil
}

func TestPendingPenaltiesOverREST(t *testing.T) {
	stub := &penaltyQueryStub{hash: bytes.Repeat([]byte{0xab}, hash32Bytes)}
	mux := api.New(client.Context{}, log.NewNopLogger(), nil).GRPCGatewayRouter
	require.NoError(t, tasktypes.RegisterQueryHandlerClient(context.Background(), mux, stub))
	handler := newHash32RESTHandler(mux)
	get := func(path string) (int, map[string]any) {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		var body map[string]any
		require.NoError(t, json.Unmarshal(response.Body.Bytes(), &body), response.Body.String())
		return response.Code, body
	}
	hexHash := "0x" + strings.Repeat("ab", hash32Bytes)
	worker := tasktypes.PendingPenaltyKindV1_PENDING_PENALTY_KIND_V1_WORKER

	for _, kind := range []string{"1", "PENDING_PENALTY_KIND_V1_WORKER"} {
		code, body := get("/TrueOpen/task/v1/pending_penalty/" + kind + "/7")
		require.Equal(t, http.StatusOK, code, body)
		require.Equal(t, &tasktypes.QueryPendingPenaltyRequest{Kind: worker, PenaltyId: 7}, stub.one)
		penalty := body["penalty"].(map[string]any)
		require.Equal(t, "PENDING_PENALTY_KIND_V1_WORKER", penalty["kind"])
		require.Equal(t, "7", penalty["penalty_id"])
		require.Nil(t, penalty["verifier"])
		require.Equal(t, hexHash, penalty["worker"].(map[string]any)["trigger_task_id"])
		require.Equal(t, []any{hexHash}, penalty["hits"].([]any)[0].(map[string]any)["probe_task_ids"])
	}
	code, _ := get("/TrueOpen/task/v1/pending_penalty/gpu/7")
	require.Equal(t, http.StatusBadRequest, code)

	// The gateway takes an enum in a query string by its number only.
	code, body := get("/TrueOpen/task/v1/pending_penalties?kind=2&operator_address=someone&start_after_kind=1&start_after_id=3&limit=5")
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, &tasktypes.QueryPendingPenaltiesRequest{Kind: 2, OperatorAddress: "someone", StartAfterKind: 1, StartAfterId: 3, Limit: 5}, stub.list)
	require.Equal(t, hexHash, body["penalties"].([]any)[0].(map[string]any)["verifier"].(map[string]any)["task_id"])
	require.Equal(t, "4", body["next_id"])
	code, body = get(fmt.Sprintf("/TrueOpen/task/v1/pending_penalties?start_after_kind=%v&start_after_id=%v", body["next_kind"], body["next_id"]))
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, &tasktypes.QueryPendingPenaltiesRequest{StartAfterKind: 2, StartAfterId: 4}, stub.list)
}
