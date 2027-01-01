package ops_test

import (
	"bytes"
	"encoding/json"
	"hiops/internal/iam/perm"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/ops"
	"hiops/internal/testkit/contracttest"
)

func TestOpsDomainG01ContractsAndTitlesOffline(t *testing.T) {
	raw, specs := app.CollectOpenAPIWithSpecs()
	doc := contracttest.New(t, raw, specs)
	if _, dup := doc.Components.Schemas["OpsOpsScriptMutationRequest"]; dup {
		t.Fatal("unexpected duplicate OpsOpsScriptMutationRequest schema")
	}

	doc.Operation("GET /environments/{environment}/executions")
	doc.Operation("GET /environments/{environment}/ops/jobs/{id}")
	events := doc.Operation("GET /environments/{environment}/executions/{id}/events")
	feed := events["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)
	if len(feed) != 1 || feed["text/event-stream"] == nil {
		t.Fatal("execution events have a JSON response")
	}
	for route, code := range map[string]string{
		"GET /environments/{environment}/executions/{id}":    "200",
		"POST /environments/{environment}/executions":        "202",
		"POST /environments/{environment}/ops/commands":      "202",
		"POST /environments/{environment}/ops/file-dispatch": "202",
		"POST /environments/{environment}/ops/file-collect":  "202",
	} {
		resp := doc.Operation(route)["responses"].(map[string]any)[code].(map[string]any)
		schema := resp["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
		if schema["$ref"] != "#/components/schemas/Run" {
			t.Errorf("%s: divergent receipt: %v", route, schema)
		}
	}
	doc.Operation("GET /environments/{environment}/ops/scripts")
	doc.Operation("GET /environments/{environment}/ops/scripts/candidates")
	doc.Request("POST /environments/{environment}/ops/scripts", "OpsScriptMutationRequest", true, "scriptName", "type", "uploadId")
	doc.Operation("GET /environments/{environment}/ops/scripts/{scriptId}")
	doc.Operation("GET /environments/{environment}/ops/scripts/{scriptId}/node-status")
	doc.Request("PUT /environments/{environment}/ops/scripts/{scriptId}", "OpsScriptUpdateRequest", true, "scriptName", "type", "revision")
	doc.Request("POST /environments/{environment}/ops/scripts/{scriptId}/actions/revoke", "OpsScriptRevokeRequest", true, "revision")
	props := doc.Request("POST /environments/{environment}/ops/scripts/precheck", "OpsScriptPrecheckRequest", true, "scriptId", "targetHosts")
	if len(props) != 2 || props["scriptId"] == nil || props["targetHosts"] == nil {
		t.Fatalf("unexpected script precheck fields: %+v", props)
	}
	doc.Operation("POST /environments/{environment}/ops/scripts/nodes/{nodeId}/rotate-key")

	// Verify genuinely bodyless rotate-key route has no fabricated schema $ref.
	rotateOp := doc.Paths["/environments/{environment}/ops/scripts/nodes/{nodeId}/rotate-key"]["post"].(map[string]any)
	if _, exists := rotateOp["requestBody"]; exists {
		t.Fatal("bodyless command must omit requestBody")
	}
}

func TestOpsScriptMutationFormValidationG05Synthetic(t *testing.T) {
	reg := httpx.NewRouteRegistry(nil)
	api := ops.ScriptRegistryAPI{
		Routes: reg,
		ProjectAuth: func(w http.ResponseWriter, r *http.Request, _ perm.Level) (httpx.Actor, bool) {
			return httpx.Actor{ID: "synthetic-op", Username: "synthetic-op"}, true
		},
		Ops: &ops.Service{},
	}
	mux := http.NewServeMux()
	api.RegisterRoutes(mux)

	const base = "/api/v1/environments/env-synth/ops/scripts"
	const revoke = base + "/script-1/actions/revoke"
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{http.MethodPost, revoke, `{"comment":`, 400},
		{http.MethodPost, revoke, `{} {}`, 400},
		{http.MethodPost, revoke, `{"revision":1,"comment":false}`, 422},
		{http.MethodPost, revoke, `{"comment":"reload"}`, 422},
		{http.MethodPost, revoke, `{"revision":1,"revision":2}`, 422},
		{http.MethodPost, revoke, `{"revision":-1}`, 422},
		{http.MethodPut, base + "/script-1", `{"scriptName":"demo","type":"shell","uploadId":"abc"}`, 422},
		{http.MethodPost, revoke, `{"comment":null}`, 422},
		{http.MethodPost, revoke, `{"comment":"first","comment":"second"}`, 422},
		{http.MethodPost, revoke, `{"reason":"other"}`, 422},
		{http.MethodPost, revoke, `{"comment":"` + strings.Repeat("x", 64<<10) + `"}`, 400},
		{http.MethodPost, base, `{"unknown":"field"}`, 400},
		{http.MethodPut, base + "/script-1", `{} true`, 400},
		{http.MethodPost, base + "/precheck", `{} {}`, 400},
		{http.MethodPost, base, `{"scriptName":"demo","type":"shell","uploadId":"abc","paramRules":{"LANG":".*"}}`, 422},
		{http.MethodPost, base, `{"scriptName":"demo","type":"shell","uploadId":"abc","paramRules":{"arg":"a"," arg ":"b"}}`, 422},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Fatalf("%s %s body %.50s: status %d, want %d (%s)", tc.method, tc.path, tc.body, w.Code, tc.status, w.Body.String())
		}
	}

	for _, tc := range []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/v1/environments/env-synth/ops/scripts"},
		{http.MethodPut, "/api/v1/environments/env-synth/ops/scripts/script-1"},
	} {
		payload, _ := json.Marshal(ops.OpsScriptMutationRequest{UploadID: "", ScriptSettings: ops.ScriptSettings{
			Name: "bad name with spaces!",
			Type: "ruby",

			ExecuteUser: "bad user!",
			Grade:       "invalid-grade",
			ParamRules:  map[string]string{"1bad": "[unclosed"},
		}})
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("%s %s status = %d, want 422; body=%s", tc.method, tc.path, w.Code, w.Body.String())
		}
		var env struct {
			Error struct {
				Code    string `json:"code"`
				Details struct {
					Fields []httpx.FieldError `json:"fields"`
				} `json:"details"`
			} `json:"error"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatalf("decode envelope: %v", err)
		}
		if env.Error.Code != httpx.ErrCodeValidationFailed {
			t.Fatalf("error.code = %q, want %q", env.Error.Code, httpx.ErrCodeValidationFailed)
		}
		got := make([]string, 0, len(env.Error.Details.Fields))
		for _, f := range env.Error.Details.Fields {
			got = append(got, f.Field)
		}
		required := "uploadId"
		if tc.method == http.MethodPut {
			required = "revision"
		}
		for _, want := range []string{"scriptName", "type", required, "executeUser", "grade", "paramRules"} {
			if !slices.Contains(got, want) {
				t.Fatalf("%s %s missing field error %q in %v", tc.method, tc.path, want, got)
			}
		}
	}
}
