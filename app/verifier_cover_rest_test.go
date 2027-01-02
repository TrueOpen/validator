package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/grpc-ecosystem/grpc-gateway/runtime"
	"github.com/stretchr/testify/require"
)

// Contract check for the read-only gateway pre-dispatch query
// /TrueOpen/task/v1/v1_verifier_cover/{model_id}/{worker_address} and the
// round query /TrueOpen/task/v1/v1_panel_draw_round/{model_id}/{env_class_id}.
func TestVerifierCoverAndDrawRoundRESTContract(t *testing.T) {
	files := wireTestFiles(t)
	routes, err := buildRESTRoutes(files)
	require.NoError(t, err)

	rawModel := bytes.Repeat([]byte{0x42}, hash32Bytes)
	hexModel := "0x" + strings.Repeat("42", hash32Bytes)
	urlModel := base64.URLEncoding.EncodeToString(rawModel)
	worker := "trueopen1workeraddr"
	envClass := "gpu-h100-cuda12"

	// 1. Canonical 0x-prefixed 64-hex model_id path rewriting.
	_, gotCoverPath, err := rewriteRESTPath(routes, http.MethodGet, "/TrueOpen/task/v1/v1_verifier_cover/"+hexModel+"/"+worker)
	require.NoError(t, err)
	require.Equal(t, "/TrueOpen/task/v1/v1_verifier_cover/"+urlModel+"/"+worker, gotCoverPath)

	_, gotRoundPath, err := rewriteRESTPath(routes, http.MethodGet, "/TrueOpen/task/v1/v1_panel_draw_round/"+hexModel+"/"+envClass)
	require.NoError(t, err)
	require.Equal(t, "/TrueOpen/task/v1/v1_panel_draw_round/"+urlModel+"/"+envClass, gotRoundPath)

	// Non-canonical model_id hex is rejected on both routes.
	for _, bad := range []string{strings.Repeat("42", hash32Bytes), "0x" + strings.Repeat("42", 31), "0x" + strings.ToUpper(strings.Repeat("ab", hash32Bytes))} {
		_, _, err = rewriteRESTPath(routes, http.MethodGet, "/TrueOpen/task/v1/v1_verifier_cover/"+bad+"/"+worker)
		require.ErrorContains(t, err, "QueryV1VerifierCoverRequest.model_id")
		_, _, err = rewriteRESTPath(routes, http.MethodGet, "/TrueOpen/task/v1/v1_panel_draw_round/"+bad+"/"+envClass)
		require.ErrorContains(t, err, "QueryV1PanelDrawRoundRequest.model_id")
	}

	// 2. End-to-end HTTP mux test for /TrueOpen/task/v1/v1_verifier_cover/{model_id}/{worker_address}.
	mux := runtime.NewServeMux()
	coverPattern := runtime.MustPattern(runtime.NewPattern(
		1,
		[]int{2, 0, 2, 1, 2, 2, 2, 3, 1, 0, 4, 1, 5, 4, 1, 0, 4, 1, 5, 5},
		[]string{"TrueOpen", "task", "v1", "v1_verifier_cover", "model_id", "worker_address"},
		"",
		runtime.AssumeColonVerbOpt(false),
	))
	mux.Handle(http.MethodGet, coverPattern, func(w http.ResponseWriter, _ *http.Request, pathParams map[string]string) {
		require.Equal(t, urlModel, pathParams["model_id"])
		require.Equal(t, worker, pathParams["worker_address"])
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"env_class_id":"` + envClass + `","force_reference_majority":false,"entities":4,"entities_apart_from_worker":3,"required_entities":4,"worker_refused":true,"snapshot_height":"120","height":"125"}`))
	})

	req := httptest.NewRequest(http.MethodGet, "/TrueOpen/task/v1/v1_verifier_cover/"+hexModel+"/"+worker, nil)
	rec := httptest.NewRecorder()
	newHash32RESTHandler(mux).ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())

	var coverBody map[string]any
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &coverBody))
	require.Equal(t, envClass, coverBody["env_class_id"])
	require.Equal(t, false, coverBody["force_reference_majority"])
	require.Equal(t, float64(4), coverBody["entities"])
	require.Equal(t, float64(3), coverBody["entities_apart_from_worker"])
	require.Equal(t, float64(4), coverBody["required_entities"])
	require.Equal(t, true, coverBody["worker_refused"])
	require.Equal(t, "120", coverBody["snapshot_height"])
	require.Equal(t, "125", coverBody["height"])

	// 3. Response Hash32 encoding check for QueryV1PanelDrawRoundResponse.
	roundDesc := wireMessage(t, files, "task.v1.QueryV1PanelDrawRoundResponse")
	rawTask := bytes.Repeat([]byte{0xcd}, hash32Bytes)
	hexTask := "0x" + strings.Repeat("cd", hash32Bytes)
	b64Model := base64.StdEncoding.EncodeToString(rawModel)
	b64Task := base64.StdEncoding.EncodeToString(rawTask)
	encoded, err := encodeRESTJSON([]byte(`{"found":true,"round":{"model_id":"`+b64Model+`","env_class_id":"`+envClass+`","anchor_height":"15","resume_after_queued_height":"15","resume_after_task_id":"`+b64Task+`"},"height":"18"}`), roundDesc)
	require.NoError(t, err)
	var roundBody map[string]any
	require.NoError(t, json.Unmarshal(encoded, &roundBody))
	roundObj := roundBody["round"].(map[string]any)
	require.Equal(t, hexModel, roundObj["model_id"])
	require.Equal(t, hexTask, roundObj["resume_after_task_id"])
}
