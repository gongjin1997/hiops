package ops_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"hiops/internal/iam/perm"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/ops"
)

func hasHanOps(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func opsRequiredStrings(raw any) []string {
	switch v := raw.(type) {
	case []string:
		return v
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func TestOpsDomainG01ContractsAndTitlesOffline(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	if typos := openapi.CheckISS24Typos(doc); len(typos) != 0 {
		t.Fatalf("unexpected ISS-24 typos: %v", typos)
	}

	wantSchemas := map[string]struct {
		schema   string
		required []string
		optional bool
	}{
		"POST /environments/{environment}/ops/scripts": {
			schema:   "OpsScriptMutationRequest",
			required: []string{"scriptName", "type", "content"},
		},
		"PUT /environments/{environment}/ops/scripts/{scriptId}": {
			schema:   "OpsScriptMutationRequest",
			required: []string{"scriptName", "type", "content"},
		},
		"POST /environments/{environment}/ops/scripts/{scriptId}/actions/revoke": {
			schema:   "OpsScriptRevokeRequest",
			optional: true,
		},
		"POST /environments/{environment}/ops/scripts/precheck": {
			schema:   "OpsScriptPrecheckRequest",
			required: []string{"scriptId", "targetHosts"},
		},
	}

	matchWrite := func(spec httpx.RouteSpec) bool {
		_, ok := wantSchemas[strings.ToUpper(spec.Method)+" "+spec.Pattern]
		return ok
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, matchWrite); len(problems) != 0 {
		t.Fatalf("ValidateDomainWriteContracts failed for ops domain: %v", problems)
	}

	// Ensure no duplicate package-prefixed schema was emitted for shared POST/PUT struct.
	if _, dup := doc.Components.Schemas["OpsOpsScriptMutationRequest"]; dup {
		t.Fatal("unexpected duplicate OpsOpsScriptMutationRequest schema")
	}

	// Verify all routes in ops scripts and unified executions carry Chinese summaries.
	opsRoutes := []struct {
		method, path string
	}{
		{"GET", "/environments/{environment}/executions"},
		{"GET", "/environments/{environment}/executions/{type}/{id}"},
		{"GET", "/environments/{environment}/ops/scripts"},
		{"GET", "/environments/{environment}/ops/scripts/candidates"},
		{"POST", "/environments/{environment}/ops/scripts"},
		{"GET", "/environments/{environment}/ops/scripts/{scriptId}"},
		{"GET", "/environments/{environment}/ops/scripts/{scriptId}/node-status"},
		{"PUT", "/environments/{environment}/ops/scripts/{scriptId}"},
		{"POST", "/environments/{environment}/ops/scripts/{scriptId}/actions/revoke"},
		{"POST", "/environments/{environment}/ops/scripts/precheck"},
		{"POST", "/environments/{environment}/ops/scripts/nodes/{nodeId}/rotate-key"},
	}

	for _, rt := range opsRoutes {
		op, ok := doc.Paths[rt.path][strings.ToLower(rt.method)].(map[string]any)
		if !ok {
			t.Fatalf("missing operation %s %s in OpenAPI", rt.method, rt.path)
		}
		summary, _ := op["summary"].(string)
		if !hasHanOps(summary) || summary == rt.method+" "+rt.path {
			t.Fatalf("%s %s missing Chinese summary: %q", rt.method, rt.path, summary)
		}
		if want, isWrite := wantSchemas[rt.method+" "+rt.path]; isWrite {
			rb := op["requestBody"].(map[string]any)
			if gotReq, _ := rb["required"].(bool); gotReq != !want.optional {
				t.Fatalf("%s %s requestBody.required = %v, want %v", rt.method, rt.path, gotReq, !want.optional)
			}
			ref := rb["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"]
			if ref != "#/components/schemas/"+want.schema {
				t.Fatalf("%s %s schema $ref = %v, want %s", rt.method, rt.path, ref, want.schema)
			}
			def := doc.Components.Schemas[want.schema].(map[string]any)
			if want.schema == "OpsScriptPrecheckRequest" {
				props := def["properties"].(map[string]any)
				if len(props) != 2 || props["scriptId"] == nil || props["targetHosts"] == nil {
					t.Fatalf("unexpected script precheck fields: %+v", props)
				}
			}
			gotReq := opsRequiredStrings(def["required"])
			for _, field := range want.required {
				if !slices.Contains(gotReq, field) {
					t.Fatalf("schema %s missing required field %q (got %v)", want.schema, field, gotReq)
				}
			}
		}
	}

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
			return httpx.Actor{ID: "synthetic-op", Username: "synthetic-op", Role: "operator"}, true
		},
		OpenEnvDB: func(context.Context, string) (*sql.DB, error) {
			t.Fatal("invalid input opened environment database")
			return nil, nil
		},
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
		{http.MethodPost, revoke, `{"comment":false}`, 422},
		{http.MethodPost, revoke, `{"comment":null}`, 422},
		{http.MethodPost, revoke, `{"comment":"first","comment":"second"}`, 422},
		{http.MethodPost, revoke, `{"reason":"other"}`, 422},
		{http.MethodPost, revoke, `{"comment":"` + strings.Repeat("x", 64<<10) + `"}`, 400},
		{http.MethodPost, base, `{"unknown":"field"}`, 400},
		{http.MethodPut, base + "/script-1", `{} true`, 400},
		{http.MethodPost, base + "/precheck", `{} {}`, 400},
		{http.MethodPost, base, `{"scriptName":"demo","type":"shell","content":"echo ok","paramRules":{"arg":"a"," arg ":"b"}}`, 422},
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
		payload, _ := json.Marshal(ops.OpsScriptMutationRequest{
			Name:        "bad name with spaces!",
			Type:        "ruby",
			Content:     "",
			ExecuteUser: "bad user!",
			Grade:       "invalid-grade",
			ParamRules:  map[string]string{"1bad": "[unclosed"},
		})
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
		for _, want := range []string{"scriptName", "type", "content", "executeUser", "grade", "paramRules"} {
			if !slices.Contains(got, want) {
				t.Fatalf("%s %s missing field error %q in %v", tc.method, tc.path, want, got)
			}
		}
	}
}
