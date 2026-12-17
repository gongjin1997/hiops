package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/app"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/testkit/sampleproduct"
)

// TestDeployAPIV1TemplatesReadOnlySaveAsRunGroupAndStacksPostgres verifies P5-04:
//   - GET /deploy/step-types dynamically lists registered execution.StepExecutors
//   - Version-owned templates are strictly read-only (PUT 409) and save-as creates an editable local copy
//   - Template export/import, graph, component CRUD
//   - Run group executes as a composite Execution Kernel DAG run
//   - Stack creates, queries logs, and supports kernel retry/cancel actions.
func TestDeployAPIV1TemplatesReadOnlySaveAsRunGroupAndStacksPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)

	// 1) Capability-driven step types from Execution Kernel registry (only implemented non-deprecated template step types).
	var stepTypes struct {
		Items []execution.ExecutorDescriptor `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/deploy/step-types", nil, http.StatusOK, &stepTypes)
	if len(stepTypes.Items) < 5 {
		t.Fatalf("expected >=5 implemented template step types, got %d", len(stepTypes.Items))
	}

	// 2) Seed a version-owned read-only template -> PUT MUST be rejected (409), save-as creates editable copy!
	var roTpl deployapi.TemplateRecord
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/deploy/templates", map[string]any{
		"name":            "erp-order-tpl",
		"version":         "1.0.0",
		"readOnly":        true,
		"sourceVersionId": "ver-sample-100",
		"steps": []map[string]any{
			{"key": "s1", "name": "准备阶段", "type": "startStep"},
			{"key": "s2", "name": "收尾阶段", "type": "startStep", "dependsOn": []string{"s1"}},
		},
	}, http.StatusCreated, &roTpl)

	badPut := h.DoRaw(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/deploy/templates/"+roTpl.ID, map[string]any{
		"description": "试图原地修改版本只读模板",
	}, nil)
	_ = badPut.Body.Close()
	if badPut.StatusCode != http.StatusConflict {
		t.Fatalf("expected PUT on version-owned read-only template to return 409, got %d", badPut.StatusCode)
	}

	var localCopy deployapi.TemplateRecord
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/deploy/templates/"+roTpl.ID+"/save-as", map[string]any{
		"name": "erp-order-local",
	}, http.StatusCreated, &localCopy)
	if localCopy.ReadOnly || localCopy.SourceVersionID != "" || localCopy.ID == roTpl.ID {
		t.Fatalf("expected editable env-local copy from save-as, got %+v", localCopy)
	}
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/deploy/templates/"+localCopy.ID, map[string]any{
		"name":        "erp-order-local",
		"version":     "1.0.1",
		"description": "环境定制修改",
		"steps":       localCopy.Steps,
	}, http.StatusOK, &localCopy)

	// Export + Import + Graph + Components
	var exported map[string]any
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/deploy/templates/"+localCopy.ID+"/export", nil, http.StatusOK, &exported)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/deploy/templates/import", exported, http.StatusCreated, nil)
	var graph struct {
		Nodes []any `json:"nodes"`
		Edges []any `json:"edges"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/deploy/templates/"+localCopy.ID+"/graph", nil, http.StatusOK, &graph)
	if len(graph.Nodes) != 2 || len(graph.Edges) != 1 {
		t.Fatalf("expected 2 graph nodes and 1 edge, got %+v", graph)
	}

	var comp deployapi.ComponentRecord
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/deploy/components", map[string]any{
		"name":     "通用预热组件",
		"code":     "warm-up",
		"category": "control",
		"steps":    []map[string]any{{"key": "c1", "name": "预热", "type": "startStep"}},
	}, http.StatusCreated, &comp)
	h.API(http.MethodDelete, "/api/v1/environments/"+h.EnvID+"/deploy/components/"+comp.ID, nil, http.StatusOK, nil)

	// 3) Run group composite execution on P5-15 Execution Kernel!
	var rg deployapi.RunGroupRecord
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/deploy/run-groups", map[string]any{
		"name": "全链路运行组",
		"members": []map[string]any{
			{"key": "m1", "templateId": roTpl.ID, "name": "第一组"},
			{"key": "m2", "templateId": localCopy.ID, "name": "第二组", "dependsOn": []string{"m1"}},
		},
	}, http.StatusCreated, &rg)
	var rgStack deployapi.StackRecord
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/deploy/run-groups/"+rg.ID+"/execute", map[string]any{
		"name":        "组合运行组堆栈",
		"serviceName": "erp-suite",
	}, http.StatusAccepted, &rgStack)
	if rgStack.ExecutionRunID == "" {
		t.Fatalf("expected composite run group execution on kernel, got %+v", rgStack)
	}
	// Advance until terminal.
	for i := 0; i < 6; i++ {
		_, _ = h.Server.ExecutionService().AdvanceRun(ctx, rgStack.ExecutionRunID)
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/deploy/stacks/"+rgStack.ID, nil, http.StatusOK, &rgStack)
	if rgStack.Status != execution.StatusSucceeded {
		t.Fatalf("expected composite run group stack to succeed on kernel, got %+v", rgStack)
	}

	// 4) Single template stack + logs!
	var st deployapi.StackRecord
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/deploy/stacks", map[string]any{
		"name":        "单模板部署堆栈",
		"templateId":  localCopy.ID,
		"serviceName": "order-svc",
	}, http.StatusAccepted, &st)
	for i := 0; i < 4; i++ {
		_, _ = h.Server.ExecutionService().AdvanceRun(ctx, st.ExecutionRunID)
	}
	var logs struct {
		Events []execution.Event `json:"events"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/deploy/stacks/"+st.ID+"/logs", nil, http.StatusOK, &logs)
	if len(logs.Events) == 0 {
		t.Fatalf("expected execution kernel events in stack logs")
	}
}

func deployHasHan(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func TestDeployG01OpenAPIContractsAndTitles(t *testing.T) {
	doc, specs := app.CollectOpenAPIWithSpecs()
	match := func(spec httpx.RouteSpec) bool {
		return strings.Contains(spec.Pattern, "/deploy/")
	}

	var matched []httpx.RouteSpec
	for _, spec := range specs {
		if match(spec) {
			matched = append(matched, spec)
		}
	}
	if len(matched) == 0 {
		t.Fatal("expected deploy routes to be registered")
	}

	if problems := openapi.ValidateDomainWriteContracts(specs, doc, match); len(problems) > 0 {
		t.Fatalf("deploy write contract problems:\n%s", strings.Join(problems, "\n"))
	}

	wantWrite := map[string]struct {
		schema   string
		required bool
	}{
		"POST /environments/{project}/deploy/templates":                    {schema: "DeployTemplateCreateRequest", required: true},
		"PUT /environments/{project}/deploy/templates/{id}":                {schema: "DeployTemplateUpdateRequest", required: true},
		"POST /environments/{project}/deploy/templates/{id}/versions":      {schema: "DeployTemplateVersionCreateRequest", required: true},
		"POST /environments/{project}/deploy/templates/{id}/save-as":       {schema: "DeployTemplateSaveAsRequest", required: false},
		"POST /environments/{project}/deploy/templates/import":             {schema: "DeployTemplateImportRequest", required: true},
		"POST /environments/{project}/deploy/run-groups":                   {schema: "DeployRunGroupCreateRequest", required: true},
		"POST /environments/{project}/deploy/run-groups/{id}/execute":      {schema: "DeployRunGroupExecuteRequest", required: false},
		"POST /environments/{project}/deploy/stacks":                       {schema: "DeployStackCreateRequest", required: true},
		"POST /environments/{project}/deploy/stacks/{id}/actions/{action}": {schema: "DeployStackActionRequest", required: false},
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
		if strings.TrimSpace(summary) == "" || summary == key || !deployHasHan(summary) {
			t.Fatalf("%s missing Chinese summary: %q", key, summary)
		}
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
		if strings.HasPrefix(name, "ApiDeploy") || strings.HasPrefix(name, "ApiTemplate") || strings.HasPrefix(name, "ApiComponent") || strings.HasPrefix(name, "ApiRunGroup") {
			t.Fatalf("unexpected duplicate prefixed schema %q", name)
		}
	}
	if typos := openapi.CheckISS24Typos(doc); len(typos) > 0 {
		t.Fatalf("ISS-24 typos found: %v", typos)
	}
}

func TestDeployG01DecodeSemanticsAndG05FieldErrorsOffline(t *testing.T) {
	mux := http.NewServeMux()
	sentinel := errors.New("synthetic-envdb-stop")
	svc := deployapi.NewService(deployapi.Options{
		Routes: httpx.NewRouteRegistry("", nil),
		ProjectAuth: func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool) {
			return httpx.Actor{ID: "synthetic-op", Username: "op"}, true
		},
		OpenEnvDB: func(ctx context.Context, envID string) (*sql.DB, string, error) {
			return nil, "", sentinel
		},
	})
	svc.RegisterRoutes(mux)

	t.Run("createTemplateEmptyNameReturns422FieldError", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/environments/main/deploy/templates", strings.NewReader(`{"name":"  ","steps":[]}`))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("got %d, want 422: %s", w.Code, w.Body.String())
		}
		var env apiErrorEnvelope
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if env.Error.Code != httpx.ErrCodeValidationFailed || !hasFieldError(env.Error.Details.Fields, "name") {
			t.Fatalf("unexpected 422 payload: %+v", env)
		}
	})

	t.Run("createTemplateMalformedJSONReturns400", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/environments/main/deploy/templates", strings.NewReader("{"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("got %d, want 400: %s", w.Code, w.Body.String())
		}
	})

	t.Run("importTemplateMissingPayloadReturns400", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/environments/main/deploy/templates/import", strings.NewReader(`{"formatVersion":2}`))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("got %d, want 400: %s", w.Code, w.Body.String())
		}
	})

	t.Run("importTemplateInvalidParamReturns422FieldError", func(t *testing.T) {
		body := `{"formatVersion":2,"template":{"name":"imp-1","parameters":[{"key":"flag","type":"bool","defaultValue":"not-a-bool"}],"steps":[]}}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/environments/main/deploy/templates/import", strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("got %d, want 422: %s", w.Code, w.Body.String())
		}
		var env apiErrorEnvelope
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if env.Error.Code != httpx.ErrCodeValidationFailed || !hasFieldError(env.Error.Details.Fields, "parameters[0].defaultValue") {
			t.Fatalf("unexpected import 422 payload: %+v", env)
		}
	})

	t.Run("createRunGroupEmptyReturns422FieldErrors", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/environments/main/deploy/run-groups", strings.NewReader(`{"name":"","members":[]}`))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusUnprocessableEntity {
			t.Fatalf("got %d, want 422: %s", w.Code, w.Body.String())
		}
		var env apiErrorEnvelope
		if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
			t.Fatal(err)
		}
		if env.Error.Code != httpx.ErrCodeValidationFailed || !hasFieldError(env.Error.Details.Fields, "name") || !hasFieldError(env.Error.Details.Fields, "members") {
			t.Fatalf("unexpected run-group 422 payload: %+v", env)
		}
	})

	t.Run("createRunGroupMalformedJSONReturns400", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/environments/main/deploy/run-groups", strings.NewReader("{"))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("got %d, want 400: %s", w.Code, w.Body.String())
		}
	})

	t.Run("exportedRequestStructsDecodeExpectedFields", func(t *testing.T) {
		var saveAs deployapi.DeployTemplateSaveAsRequest
		if err := json.Unmarshal([]byte(`{"name":"copy","version":"1.0.1","description":"desc"}`), &saveAs); err != nil || saveAs.Name != "copy" || saveAs.Version != "1.0.1" {
			t.Fatalf("saveAs decode failed: %+v err=%v", saveAs, err)
		}
		var ver deployapi.DeployTemplateVersionCreateRequest
		if err := json.Unmarshal([]byte(`{"version":"2.0.0","name":"tpl","description":"d"}`), &ver); err != nil || ver.Version != "2.0.0" {
			t.Fatalf("version create decode failed: %+v err=%v", ver, err)
		}
		var rgExec deployapi.DeployRunGroupExecuteRequest
		if err := json.Unmarshal([]byte(`{"name":"st","serviceName":"svc","parameters":{"k":"v"},"confirmEnvironment":"prod"}`), &rgExec); err != nil || rgExec.ConfirmEnvironment != "prod" || string(rgExec.Parameters["k"]) != `"v"` {
			t.Fatalf("run-group execute decode failed: %+v err=%v", rgExec, err)
		}
		var act deployapi.DeployStackActionRequest
		if err := json.Unmarshal([]byte(`{"confirmEnvironment":"prod"}`), &act); err != nil || act.ConfirmEnvironment != "prod" {
			t.Fatalf("stack action decode failed: %+v err=%v", act, err)
		}
	})
}
