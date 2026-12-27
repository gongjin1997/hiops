package stackops_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode"

	_ "github.com/lib/pq"

	"hiops/internal/app"
	"hiops/internal/deploy/stackops"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

func hasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func TestStackOpsG01OpenAPIContractsAndTitles(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	match := func(spec httpx.RouteSpec) bool {
		return strings.Contains(spec.Pattern, "/stack-ops") || strings.Contains(spec.Pattern, "/deploy/stacks/{stackId}/ops")
	}

	var matched []httpx.RouteSpec
	for _, spec := range specs {
		if match(spec) {
			matched = append(matched, spec)
		}
	}
	if len(matched) != 6 {
		t.Fatalf("expected 6 stackops routes, got %d", len(matched))
	}

	if problems := openapi.ValidateDomainWriteContracts(specs, doc, match); len(problems) > 0 {
		t.Fatalf("stackops write contract problems:\n%s", strings.Join(problems, "\n"))
	}

	wantWrite := map[string]struct {
		schema   string
		required bool
	}{
		"PUT /environments/{environment}/deploy/templates/{templateId}/stack-ops":                 {schema: "DeployStackOpsSaveRequest", required: true},
		"POST /environments/{environment}/deploy/stacks/{stackId}/ops/commands/{commandName}/run": {schema: "DeployStackOpsCommandRunRequest", required: false},
		"POST /environments/{environment}/deploy/stacks/{stackId}/ops/status/check":               {schema: "DeployStackOpsStatusCheckRequest", required: false},
	}

	for _, spec := range matched {
		item, ok := doc.Paths[spec.Pattern]
		if !ok {
			t.Fatalf("missing OpenAPI path %s", spec.Pattern)
		}
		op, ok := item[strings.ToLower(spec.Method)].(map[string]any)
		if !ok {
			t.Fatalf("missing OpenAPI operation %s %s", spec.Method, spec.Pattern)
		}
		summary, _ := op["summary"].(string)
		if strings.TrimSpace(summary) == "" || summary == spec.Method+" "+spec.Pattern || !hasHan(summary) {
			t.Fatalf("%s %s missing Chinese summary: %q", spec.Method, spec.Pattern, summary)
		}
		key := spec.Method + " " + spec.Pattern
		if want, ok := wantWrite[key]; ok {
			rb, _ := op["requestBody"].(map[string]any)
			req, _ := rb["required"].(bool)
			if req != want.required {
				t.Fatalf("%s requestBody.required = %v, want %v", key, req, want.required)
			}
			content, _ := rb["content"].(map[string]any)
			appJSON, _ := content["application/json"].(map[string]any)
			schema, _ := appJSON["schema"].(map[string]any)
			if schema["$ref"] != "#/components/schemas/"+want.schema {
				t.Fatalf("%s request schema = %#v, want %s", key, schema, want.schema)
			}
		}
	}

	for name := range doc.Components.Schemas {
		if strings.HasPrefix(name, "Stackops") {
			t.Fatalf("unexpected duplicate prefixed schema %q", name)
		}
	}
	if typos := openapi.CheckISS24Typos(doc); len(typos) > 0 {
		t.Fatalf("ISS-24 typos found: %v", typos)
	}
}

func TestStackOpsG01DecodeSemanticsOffline(t *testing.T) {
	mux := http.NewServeMux()
	// Open a non-connecting sql.DB handle; valid/optional requests use an already-canceled
	// context so RequireProductionConfirm fails immediately at ctx.Err() without any network I/O.
	dummyDB, err := sql.Open("postgres", "")
	if err != nil {
		t.Fatalf("open dummy db handle: %v", err)
	}
	t.Cleanup(func() { _ = dummyDB.Close() })

	sentinel := &httpx.ReleaseError{Status: http.StatusServiceUnavailable, Message: "synthetic-stop-after-decode"}
	svc := &stackops.Service{
		DB: dummyDB,
		ProjectAuth: func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool) {
			return httpx.Actor{ID: "synthetic-op", Username: "op"}, true
		},
		OpenEnvScope: func(ctx context.Context, project string) (stackops.EnvScope, func(), error) {
			return stackops.EnvScope{}, func() {}, sentinel
		},
	}
	svc.RegisterRoutes(mux)

	cases := []struct {
		name         string
		method       string
		path         string
		body         string
		cancelCtx    bool
		wantStatus   int
		wantContains string
	}{
		{
			name:       "saveStackOpsMalformedJSON",
			method:     http.MethodPut,
			path:       "/api/v1/environments/main/deploy/templates/tpl-1/stack-ops?version=v1",
			body:       "{",
			wantStatus: http.StatusBadRequest,
		},
		{
			name:         "saveStackOpsValidJSONReachesScope",
			method:       http.MethodPut,
			path:         "/api/v1/environments/main/deploy/templates/tpl-1/stack-ops",
			body:         `{"templateVersion":"v1","commands":[],"statusChecks":[]}`,
			wantStatus:   http.StatusServiceUnavailable,
			wantContains: sentinel.Message,
		},
		{
			name:       "runCommandMalformedJSON",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/deploy/stacks/st-1/ops/commands/restart/run",
			body:       `{"confirmEnvironment":"main"}{}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "runCommandEmptyBodyAcceptedByDecoder",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/deploy/stacks/st-1/ops/commands/restart/run",
			body:       "",
			cancelCtx:  true,
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "statusCheckMalformedJSON",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/deploy/stacks/st-1/ops/status/check",
			body:       `{"hosts":[]}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "statusCheckNullBodyAcceptedByDecoder",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/deploy/stacks/st-1/ops/status/check",
			body:       "null",
			cancelCtx:  true,
			wantStatus: http.StatusInternalServerError,
		},
		{
			name:       "statusCheckShortExpectedBindingRejected",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/deploy/stacks/st-1/ops/status/check",
			body:       `{"expectedBinding":"abc"}`,
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "statusCheckValidJSONAcceptedByDecoder",
			method:     http.MethodPost,
			path:       "/api/v1/environments/main/deploy/stacks/st-1/ops/status/check",
			body:       `{"expectedCheckSequence":1,"expectedBinding":"` + strings.Repeat("a", 64) + `","confirmEnvironment":"main"}`,
			cancelCtx:  true,
			wantStatus: http.StatusInternalServerError,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
			if tc.cancelCtx {
				ctx, cancel := context.WithCancel(req.Context())
				cancel()
				req = req.WithContext(ctx)
			}
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			if w.Code != tc.wantStatus {
				t.Fatalf("%s %s body=%q got %d, want %d (%s)", tc.method, tc.path, tc.body, w.Code, tc.wantStatus, w.Body.String())
			}
			if tc.wantContains != "" && !strings.Contains(w.Body.String(), tc.wantContains) {
				t.Fatalf("expected response to contain %q, got %s", tc.wantContains, w.Body.String())
			}
		})
	}
}
