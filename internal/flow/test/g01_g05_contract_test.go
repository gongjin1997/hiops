package flow_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/flow"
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

func isFlowRoute(spec httpx.RouteSpec) bool {
	switch spec.Pattern {
	case "/environments/{project}/workflows",
		"/environments/{project}/workflows/templates",
		"/environments/{project}/workflows/runs",
		"/environments/{project}/workflows/runs/{run}",
		"/environments/{project}/workflows/runs/{run}/actions",
		"/environments/{project}/workflows/runs/{run}/actions/retry",
		"/environments/{project}/workflows/runs/{run}/actions/resume",
		"/environments/{project}/schedules",
		"/environments/{project}/schedules/{schedule}",
		"/environments/{project}/schedules/{schedule}/pause",
		"/environments/{project}/schedules/{schedule}/resume",
		"/environments/{project}/schedules/{schedule}/runs",
		"/environments/{project}/schedules/{schedule}/runs/{occurrence}/replay":
		return true
	}
	return false
}

func TestFlowG01OpenAPIContractsAndTitles(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()

	var matched []httpx.RouteSpec
	for _, spec := range specs {
		if isFlowRoute(spec) {
			matched = append(matched, spec)
		}
	}
	if len(matched) != 14 {
		t.Fatalf("expected 14 flow/schedule routes, got %d", len(matched))
	}

	wantJSONWrite := map[string]string{
		"POST /environments/{project}/workflows/templates":                 "FlowTemplateSaveRequest",
		"POST /environments/{project}/workflows/runs":                      "FlowRunStartRequest",
		"POST /environments/{project}/workflows/runs/{run}/actions":        "FlowRunActionRequest",
		"POST /environments/{project}/workflows/runs/{run}/actions/retry":  "FlowRunNamedActionRequest",
		"POST /environments/{project}/workflows/runs/{run}/actions/resume": "FlowRunNamedActionRequest",
		"POST /environments/{project}/schedules":                           "FlowScheduleCreateRequest",
	}

	noBodyRoutes := map[string]bool{
		"POST /environments/{project}/schedules/{schedule}/pause":                    true,
		"POST /environments/{project}/schedules/{schedule}/resume":                   true,
		"POST /environments/{project}/schedules/{schedule}/runs":                     true,
		"POST /environments/{project}/schedules/{schedule}/runs/{occurrence}/replay": true,
	}

	jsonWriteMatch := func(spec httpx.RouteSpec) bool {
		_, ok := wantJSONWrite[spec.Method+" "+spec.Pattern]
		return ok
	}
	if problems := openapi.ValidateDomainWriteContracts(specs, doc, jsonWriteMatch); len(problems) > 0 {
		t.Fatalf("flow JSON write contract problems:\n%s", strings.Join(problems, "\n"))
	}

	for _, spec := range matched {
		key := spec.Method + " " + spec.Pattern
		item, ok := doc.Paths[spec.Pattern]
		if !ok {
			t.Fatalf("missing OpenAPI path %s", spec.Pattern)
		}
		op, ok := item[strings.ToLower(spec.Method)].(map[string]any)
		if !ok {
			t.Fatalf("missing OpenAPI operation %s", key)
		}
		summary, _ := op["summary"].(string)
		if strings.TrimSpace(summary) == "" || summary == key || !hasHan(summary) {
			t.Fatalf("%s missing Chinese summary: %q", key, summary)
		}
		if wantSchema, ok := wantJSONWrite[key]; ok {
			rb, _ := op["requestBody"].(map[string]any)
			if req, _ := rb["required"].(bool); !req {
				t.Fatalf("%s expected required requestBody", key)
			}
			content, _ := rb["content"].(map[string]any)
			appJSON, _ := content["application/json"].(map[string]any)
			schema, _ := appJSON["schema"].(map[string]any)
			if schema["$ref"] != "#/components/schemas/"+wantSchema {
				t.Fatalf("%s request schema = %#v, want %s", key, schema, wantSchema)
			}
		}
		if noBodyRoutes[key] && spec.Request != nil {
			t.Fatalf("%s is a no-body endpoint and must not fabricate spec.Request", key)
		}
	}

	// Verify nested schemas exist and all fields have Chinese titles.
	for _, nested := range []string{"FlowTemplateSpec", "FlowStepSpec", "ReleaseInput", "FlowScheduleBinding"} {
		s, ok := doc.Components.Schemas[nested].(map[string]any)
		if !ok {
			t.Fatalf("missing nested schema %q", nested)
		}
		props, _ := s["properties"].(map[string]any)
		if len(props) == 0 {
			t.Fatalf("nested schema %q has no properties", nested)
		}
		for propName, raw := range props {
			propMap, _ := raw.(map[string]any)
			if title, _ := propMap["title"].(string); !hasHan(title) {
				t.Fatalf("nested schema %s.%s missing Chinese title: %q", nested, propName, title)
			}
		}
	}

	// Verify zero duplicate package-prefixed schemas.
	for name := range doc.Components.Schemas {
		if strings.HasPrefix(name, "FlowFlow") || strings.HasPrefix(name, "FlowRelease") {
			t.Fatalf("unexpected duplicate prefixed schema %q", name)
		}
	}
	if typos := openapi.CheckISS24Typos(doc); len(typos) > 0 {
		t.Fatalf("ISS-24 typos found: %v", typos)
	}
}

func TestFlowG01DecodeAndG05ActionFieldErrorsOffline(t *testing.T) {
	mux := http.NewServeMux()
	svc := &flow.Service{
		ProjectAuth: func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool) {
			return httpx.Actor{ID: "synthetic-op", Username: "op"}, true
		},
	}
	svc.RegisterFlows(mux)
	svc.RegisterSchedules(mux)

	type errEnv struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
			Details struct {
				Fields []httpx.FieldError `json:"fields"`
			} `json:"details"`
		} `json:"error"`
	}

	t.Run("actionInvalidReturns422FieldError", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/environments/main/workflows/runs/run-1/actions", strings.NewReader(`{"action":"bogus","reason":"合理由说明"}`))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("got %d, want 422: %s", w.Code, w.Body.String())
		}
		var env errEnv
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if env.Error.Code != httpx.ErrCodeValidationFailed || len(env.Error.Details.Fields) != 1 || env.Error.Details.Fields[0].Field != "action" {
			t.Fatalf("unexpected action 422 payload: %+v", env)
		}
	})

	for _, endpoint := range []struct {
		name string
		path string
		body string
	}{
		{"actionsShortReason", "/api/v1/environments/main/workflows/runs/run-1/actions", `{"action":"cancel","reason":"ok"}`},
		{"retryBlankReason", "/api/v1/environments/main/workflows/runs/run-1/actions/retry", `{"key":"s1","reason":"  "}`},
		{"resumeShortReason", "/api/v1/environments/main/workflows/runs/run-1/actions/resume", `{"reason":"no"}`},
	} {
		t.Run(endpoint.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, endpoint.path, strings.NewReader(endpoint.body))
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			if w.Code != http.StatusUnprocessableEntity {
				t.Fatalf("got %d, want 422: %s", w.Code, w.Body.String())
			}
			var env errEnv
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
				t.Fatal(err)
			}
			if env.Error.Code != httpx.ErrCodeValidationFailed || len(env.Error.Details.Fields) != 1 || env.Error.Details.Fields[0].Field != "reason" {
				t.Fatalf("unexpected reason 422 payload: %+v", env)
			}
		})
	}

	t.Run("templateMissingDeliveryProjectReturns422FieldError", func(t *testing.T) {
		body := `{"expectedRevision":0,"spec":{"name":"tpl-1","steps":[{"key":"dp1","kind":"delivery_plan","after":[],"deliveryProjectId":""}]}}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/environments/main/workflows/templates", strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("got %d, want 422: %s", w.Code, w.Body.String())
		}
		var env errEnv
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if env.Error.Code != httpx.ErrCodeValidationFailed || len(env.Error.Details.Fields) != 1 || env.Error.Details.Fields[0].Field != "spec.steps[0].deliveryProjectId" {
			t.Fatalf("unexpected delivery_plan 422 payload: %+v", env)
		}
	})

	t.Run("scheduleInvalidKindReturns422FieldError", func(t *testing.T) {
		body := `{"name":"s1","templateId":"tpl-1","revision":1,"kind":"monthly","timezone":"Asia/Shanghai","localStart":"2026-12-20T09:00","missedPolicy":"skip","bindings":{}}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/environments/main/schedules", strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("got %d, want 422: %s", w.Code, w.Body.String())
		}
		var env errEnv
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if env.Error.Code != httpx.ErrCodeValidationFailed || len(env.Error.Details.Fields) != 1 || env.Error.Details.Fields[0].Field != "kind" {
			t.Fatalf("unexpected schedule kind 422 payload: %+v", env)
		}
	})

	t.Run("unknownFieldsRejected400", func(t *testing.T) {
		for _, tc := range []struct {
			path string
			body string
		}{
			{"/api/v1/environments/main/workflows/templates", `{"unknown":1,"spec":{"name":"a","steps":[]}}`},
			{"/api/v1/environments/main/workflows/runs", `{"template":"t","revision":1,"unknown":1}`},
			{"/api/v1/environments/main/workflows/runs/r1/actions", `{"action":"cancel","reason":"原因足够长","unknown":1}`},
			{"/api/v1/environments/main/workflows/runs/r1/actions/retry", `{"reason":"原因足够长","unknown":1}`},
			{"/api/v1/environments/main/schedules", `{"name":"s","unknown":1}`},
		} {
			req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			if w.Code != http.StatusBadRequest {
				t.Fatalf("POST %s got %d, want 400 (%s)", tc.path, w.Code, w.Body.String())
			}
		}
	})
}
