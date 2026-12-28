package api_test

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/audit"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/testkit/sampleproduct"

	"github.com/lib/pq"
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

	// 1) Capability-driven step types from Execution Kernel registry (only implemented, public template step types).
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
	h.API(http.MethodDelete, "/api/v1/environments/"+h.EnvID+"/deploy/components/"+comp.ID+"?revision=1", nil, http.StatusOK, nil)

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

	// P-16: the list pages by creation, and search and kind cover every stack.
	base := "/api/v1/environments/" + h.EnvID + "/deploy/stacks"
	var page deployapi.StackPage
	h.API(http.MethodGet, base+"?limit=1", nil, http.StatusOK, &page)
	if len(page.Items) != 1 || page.Items[0].ID != st.ID || page.NextCursor == "" {
		t.Fatalf("first page %+v", page)
	}
	var older deployapi.StackPage
	h.API(http.MethodGet, base+"?limit=1&before="+page.NextCursor, nil, http.StatusOK, &older)
	if len(older.Items) != 1 || older.Items[0].ID != rgStack.ID {
		t.Fatalf("second page %+v", older)
	}
	var groups deployapi.StackPage
	h.API(http.MethodGet, base+"?kind=run-group", nil, http.StatusOK, &groups)
	for _, it := range groups.Items {
		if it.RunGroupID == "" {
			t.Fatalf("run-group filter returned %+v", it)
		}
	}
	var found deployapi.StackPage
	h.API(http.MethodGet, base+"?q=order-SVC&kind=template", nil, http.StatusOK, &found)
	if len(found.Items) != 1 || found.Items[0].ID != st.ID || found.NextCursor != "" {
		t.Fatalf("search by service %+v", found)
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
		"POST /environments/{environment}/deploy/templates":                    {schema: "DeployTemplateCreateRequest", required: true},
		"PUT /environments/{environment}/deploy/templates/{id}":                {schema: "DeployTemplateUpdateRequest", required: true},
		"POST /environments/{environment}/deploy/templates/{id}/versions":      {schema: "DeployTemplateVersionCreateRequest", required: true},
		"POST /environments/{environment}/deploy/templates/{id}/save-as":       {schema: "DeployTemplateSaveAsRequest", required: false},
		"POST /environments/{environment}/deploy/templates/import":             {schema: "DeployTemplateImportRequest", required: true},
		"POST /environments/{environment}/deploy/run-groups":                   {schema: "DeployRunGroupCreateRequest", required: true},
		"POST /environments/{environment}/deploy/run-groups/{id}/execute":      {schema: "DeployRunGroupExecuteRequest", required: false},
		"POST /environments/{environment}/deploy/stacks":                       {schema: "DeployStackCreateRequest", required: true},
		"POST /environments/{environment}/deploy/stacks/{id}/actions/{action}": {schema: "DeployStackActionRequest", required: false},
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
		Routes: httpx.NewRouteRegistry(nil),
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

const deployActionSQLCanary = "SYNTHETIC_DEPLOY_STACK_ACTION_SQL_7741"

type stackActionFaultConn struct {
	mode string // "cancel-db-err", "retry-db-err", "cancel-terminal", "retry-running", "retry-no-failed", "retry-locked"
	hits int
}

type stackActionRows struct {
	cols   []string
	values [][]driver.Value
	idx    int
}

func (r *stackActionRows) Columns() []string { return r.cols }
func (r *stackActionRows) Close() error      { return nil }
func (r *stackActionRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.values) {
		return io.EOF
	}
	copy(dest, r.values[r.idx])
	r.idx++
	return nil
}

func (c *stackActionFaultConn) Connect(context.Context) (driver.Conn, error) { return c, nil }
func (c *stackActionFaultConn) Driver() driver.Driver                        { return nil }
func (c *stackActionFaultConn) Close() error                                 { return nil }
func (c *stackActionFaultConn) Prepare(string) (driver.Stmt, error)          { panic("unused") }
func (c *stackActionFaultConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}
func (c *stackActionFaultConn) BeginTx(_ context.Context, opts driver.TxOptions) (driver.Tx, error) {
	switch c.mode {
	case "cancel-db-err":
		c.hits++
		return nil, &pq.Error{Code: "XX000", Message: deployActionSQLCanary}
	case "retry-read-run-err":
		c.hits++
		return nil, &pq.Error{Code: "XX000", Message: deployActionSQLCanary}
	case "retry-db-err":
		if !opts.ReadOnly {
			c.hits++
			return nil, &pq.Error{Code: "XX000", Message: deployActionSQLCanary}
		}
	case "retry-locked":
		if !opts.ReadOnly {
			c.hits++
			return nil, fmt.Errorf("pq: %s: %w", deployActionSQLCanary, execution.TargetLockConflict{
				HolderRunID: "holder-run-1", ServiceName: "order-svc", TargetKey: "host-1",
			})
		}
	}
	return c, nil
}
func (c *stackActionFaultConn) Commit() error   { return nil }
func (c *stackActionFaultConn) Rollback() error { return nil }
func (c *stackActionFaultConn) ExecContext(context.Context, string, []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(0), nil
}

func (c *stackActionFaultConn) QueryContext(_ context.Context, q string, _ []driver.NamedValue) (driver.Rows, error) {
	now := time.Unix(1, 0)
	if strings.Contains(q, "SELECT EXISTS") && strings.Contains(q, "FROM deploy_stacks") {
		return &stackActionRows{cols: []string{"exists"}, values: [][]driver.Value{{false}}}, nil
	}
	if strings.Contains(q, "FROM deploy_stacks") {
		raw := []byte(`{"id":"stk-1","appId":"app-main","name":"stack-demo","executionRunId":"run-1","status":"failed"}`)
		return &stackActionRows{cols: []string{"payload"}, values: [][]driver.Value{{raw}}}, nil
	}
	if strings.Contains(q, "FROM node_agents") && strings.Contains(q, "env_integrations") {
		return &stackActionRows{cols: []string{"agent", "config"}, values: [][]driver.Value{{false, nil}}}, nil
	}
	if strings.Contains(q, "FROM ops_scripts") {
		return &stackActionRows{cols: []string{"script"}, values: [][]driver.Value{{false}}}, nil
	}
	if strings.Contains(q, "FROM env_integrations") {
		return &stackActionRows{cols: []string{"name", "config"}}, nil
	}
	if strings.Contains(q, "FROM env_environments") {
		return &stackActionRows{cols: []string{"name", "environment_class"}, values: [][]driver.Value{{"staging", "development"}}}, nil
	}
	if strings.Contains(q, "FROM exec_runs ") {
		status := execution.StatusFailed
		switch c.mode {
		case "cancel-terminal", "retry-no-failed":
			status = execution.StatusSucceeded
		case "retry-running":
			status = execution.StatusRunning
		}
		b := []byte("{}")
		return &stackActionRows{
			cols: make([]string, 22),
			values: [][]driver.Value{{
				"run-1", "main", "template", "stack-demo", "order-svc", "tpl-1", "", "op", "user", status,
				b, b, b, "", int64(0), "", "", nil, now, nil, nil, now,
			}},
		}, nil
	}
	if strings.Contains(q, "FROM exec_steps ") || strings.Contains(q, "FROM exec_targets ") || strings.Contains(q, "FROM exec_attempts ") {
		return &stackActionRows{cols: make([]string, 16)}, nil
	}
	if strings.Contains(q, "to_regclass") {
		return &stackActionRows{cols: []string{"ok"}, values: [][]driver.Value{{false}}}, nil
	}
	if strings.Contains(q, "COUNT(") || strings.Contains(q, "count(") {
		return &stackActionRows{cols: []string{"c"}, values: [][]driver.Value{{int64(0)}}}, nil
	}
	return &stackActionRows{cols: []string{"id"}}, nil
}

func TestDeployStackActionSafeErrorsOffline(t *testing.T) {
	var logBuf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(prev) })

	cases := []struct {
		name       string
		action     string
		mode       string
		wantStatus int
		wantCode   string
		wantSubstr string
		wantLogged bool
	}{
		{
			name:       "cancelDBFaultSanitized",
			action:     "cancel",
			mode:       "cancel-db-err",
			wantStatus: http.StatusConflict,
			wantCode:   httpx.ErrCodeConflict,
			wantSubstr: "取消部署堆栈执行未能确认",
			wantLogged: true,
		},
		{
			name:       "retryReadRunDBFaultSanitized",
			action:     "retry",
			mode:       "retry-read-run-err",
			wantStatus: http.StatusConflict,
			wantCode:   httpx.ErrCodeConflict,
			wantSubstr: "无法读取当前环境的堆栈执行记录",
			wantLogged: true,
		},
		{
			name:       "retryDBFaultSanitized",
			action:     "retry",
			mode:       "retry-db-err",
			wantStatus: http.StatusConflict,
			wantCode:   httpx.ErrCodeConflict,
			wantSubstr: "重试部署堆栈执行未能确认",
			wantLogged: true,
		},
		{
			name:       "cancelTerminalBusinessRejectionPreserved",
			action:     "cancel",
			mode:       "cancel-terminal",
			wantStatus: http.StatusConflict,
			wantCode:   httpx.ErrCodeConflict,
			wantSubstr: "执行已处于终态，不能取消",
		},
		{
			name:       "retryRunningBusinessRejectionPreserved",
			action:     "retry",
			mode:       "retry-running",
			wantStatus: http.StatusConflict,
			wantCode:   httpx.ErrCodeConflict,
			wantSubstr: "执行尚在运行中，不能重复重试",
		},
		{
			name:       "retryNoFailedStepsBusinessRejectionPreserved",
			action:     "retry",
			mode:       "retry-no-failed",
			wantStatus: http.StatusConflict,
			wantCode:   httpx.ErrCodeConflict,
			wantSubstr: "没有可重试的失败步骤",
		},
		{
			name:       "retryWrappedLockConflictPreservesInnerMessageOnly",
			action:     "retry",
			mode:       "retry-locked",
			wantStatus: http.StatusConflict,
			wantCode:   httpx.ErrCodeConflict,
			wantSubstr: "holder-run-1",
		},
		{
			name:       "unsupportedActionReturns400",
			action:     "unknown",
			mode:       "cancel-terminal",
			wantStatus: http.StatusBadRequest,
			wantCode:   httpx.ErrCodeBadRequest,
			wantSubstr: "不支持的堆栈操作",
		},
	}

	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logBuf.Reset()
			conn := &stackActionFaultConn{mode: tc.mode}
			db := sql.OpenDB(conn)
			defer db.Close()

			routes := httpx.NewRouteRegistry(nil)
			auth := func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool) {
				return httpx.Actor{ID: "op-1", Username: "op", SubjectType: "user", IsAdmin: true}, true
			}
			ex := execution.NewService(execution.Options{DB: db, Routes: routes, ProjectAuth: auth})
			svc := deployapi.NewService(deployapi.Options{
				ControlDB:        db,
				Routes:           routes,
				ExecutionService: ex,
				ProjectAuth:      auth,
				OpenEnvDB: func(context.Context, string) (*sql.DB, string, error) {
					return db, "app-main", nil
				},
			})
			mux := http.NewServeMux()
			svc.RegisterRoutes(mux)

			reqID := fmt.Sprintf("deploy-action-e03-%03d", i)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/environments/main/deploy/stacks/stk-1/actions/"+tc.action, strings.NewReader(`{}`))
			req.Header.Set(httpx.RequestIDHeader, reqID)
			w := httptest.NewRecorder()
			audit.RequestContextMiddleware(mux).ServeHTTP(w, req)

			if w.Code != tc.wantStatus {
				t.Fatalf("status=%d want=%d body=%s", w.Code, tc.wantStatus, w.Body.String())
			}
			if gotID := w.Header().Get(httpx.RequestIDHeader); gotID != reqID {
				t.Fatalf("X-Request-Id=%q want=%q", gotID, reqID)
			}
			var env httpx.ErrorEnvelope
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil {
				t.Fatalf("unmarshal: %v body=%s", err, w.Body.String())
			}
			if env.Error.Code != tc.wantCode || !deployHasHan(env.Error.Message) || !strings.Contains(env.Error.Message, tc.wantSubstr) {
				t.Fatalf("unexpected error: %+v want code=%s substr=%q", env, tc.wantCode, tc.wantSubstr)
			}
			if tc.wantLogged && !strings.Contains(logBuf.String(), "id="+reqID) {
				t.Fatalf("expected request ID %q in log, got %q", reqID, logBuf.String())
			}
			if strings.Contains(w.Body.String()+logBuf.String()+fmt.Sprint(w.Header()), deployActionSQLCanary) || strings.Contains(w.Body.String(), "pq:") {
				t.Fatalf("leaked private diagnostics: body=%s log=%s", w.Body.String(), logBuf.String())
			}
		})
	}
}

func TestDeployStackActionBusinessAndNormalPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)

	var tpl deployapi.TemplateRecord
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/deploy/templates", map[string]any{
		"name":    "action-tpl",
		"version": "1.0.0",
		"steps": []map[string]any{
			{"key": "s1", "name": "准备", "type": "startStep"},
		},
	}, http.StatusCreated, &tpl)

	var st deployapi.StackRecord
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/deploy/stacks", map[string]any{
		"name":        "action-stack",
		"templateId":  tpl.ID,
		"serviceName": "action-svc",
	}, http.StatusAccepted, &st)
	for range 4 {
		_, _ = h.Server.ExecutionService().AdvanceRun(ctx, st.ExecutionRunID)
	}

	// Terminal cancel -> 409 business rejection preserved.
	cancelResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/deploy/stacks/"+st.ID+"/actions/cancel", map[string]any{}, nil)
	cancelBody, _ := io.ReadAll(cancelResp.Body)
	_ = cancelResp.Body.Close()
	if cancelResp.StatusCode != http.StatusConflict || !strings.Contains(string(cancelBody), "执行已处于终态，不能取消") {
		t.Fatalf("expected 409 terminal cancel rejection, got %d %s", cancelResp.StatusCode, string(cancelBody))
	}

	// Retry on succeeded stack -> 409 business rejection preserved.
	retryResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/deploy/stacks/"+st.ID+"/actions/retry", map[string]any{}, nil)
	retryBody, _ := io.ReadAll(retryResp.Body)
	_ = retryResp.Body.Close()
	if retryResp.StatusCode != http.StatusConflict || !strings.Contains(string(retryBody), "没有可重试的失败步骤") {
		t.Fatalf("expected 409 no failed steps rejection, got %d %s", retryResp.StatusCode, string(retryBody))
	}

	// P-08: the stack offers reconcile / confirm-succeeded / abandon; on a finished stack
	// they are refused with the execution's own reason instead of an unsupported action.
	for action, want := range map[string]string{"confirm-succeeded": "仅待核对或需人工处理的执行允许确认成功", "abandon": "仅待核对或需人工处理的执行允许放弃"} {
		resp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/deploy/stacks/"+st.ID+"/actions/"+action, map[string]any{}, nil)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusConflict || !strings.Contains(string(body), want) {
			t.Fatalf("%s on a finished stack: got %d %s", action, resp.StatusCode, string(body))
		}
	}
}
