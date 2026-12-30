package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"unicode"

	"hiops/internal/app"
	"hiops/internal/audit"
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

	// 2) A template of a product version is read-only; save-as makes an editable copy.
	roTpl := sampleproduct.SaveTemplate(t, h.EnvDB(), deployapi.TemplateRecord{
		ID: "pv-order", Name: "erp-order-tpl", Version: "1.0.0", SourceVersionID: "ver-sample-100",
		Steps: []deployapi.TemplateStep{
			{Key: "s1", Name: "准备阶段", Type: "startStep"},
			{Key: "s2", Name: "收尾阶段", Type: "startStep", DependsOn: []string{"s1"}},
		},
	})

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

	// Export + Import + Components
	var exported map[string]any
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/deploy/templates/"+localCopy.ID+"/export", nil, http.StatusOK, &exported)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/deploy/templates/import", exported, http.StatusCreated, nil)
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
			{"key": "m1", "templateId": roTpl.ID},
			{"key": "m2", "templateId": localCopy.ID, "dependsOn": []string{"m1"}},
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
		_, _ = h.Server.Execution.AdvanceRun(ctx, rgStack.ExecutionRunID)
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
		_, _ = h.Server.Execution.AdvanceRun(ctx, st.ExecutionRunID)
	}
	var logs struct {
		Events []execution.Event `json:"events"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/deploy/stacks/"+st.ID+"/logs", nil, http.StatusOK, &logs)
	if len(logs.Events) == 0 {
		t.Fatalf("expected execution kernel events in stack logs")
	}

	// P-16: the list pages by creation, and search and kind cover every stack.
	base := "/api/v1/environments/" + h.EnvID + "/deploy/records"
	var page deployapi.DeploymentPage
	h.API(http.MethodGet, base+"?limit=1", nil, http.StatusOK, &page)
	if len(page.Items) != 1 || page.Items[0].ID != st.ID || page.NextCursor == "" {
		t.Fatalf("first page %+v", page)
	}
	var older deployapi.DeploymentPage
	h.API(http.MethodGet, base+"?limit=1&before="+page.NextCursor, nil, http.StatusOK, &older)
	if len(older.Items) != 1 || older.Items[0].ID != rgStack.ID {
		t.Fatalf("second page %+v", older)
	}
	var groups deployapi.DeploymentPage
	h.API(http.MethodGet, base+"?kind=run-group", nil, http.StatusOK, &groups)
	for _, it := range groups.Items {
		if it.Kind != "run-group" || it.SourceID == "" {
			t.Fatalf("run-group filter returned %+v", it)
		}
	}
	var found deployapi.DeploymentPage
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
		"POST /environments/{environment}/deploy/stacks/{id}/actions/{action}": {schema: "ResolutionInput", required: false},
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

	logs, _ := doc.Components.Schemas["StackLogs"].(stepMap)
	required, _ := logs["required"].([]string)
	if !slices.Contains(required, "events") {
		t.Fatalf("stack logs must always include an events list: %v", required)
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

func TestDeployBodyErrorsPostgres(t *testing.T) {
	mux, _ := newAPIFixture(t).routes()
	for _, tc := range []struct {
		name, path, body string
		status           int
		fields           []string
	}{
		{"repeated config", "templates", `{"name":"repeat","steps":[{"type":"startStep","config":{},"config":{}}]}`, 422, []string{"steps[0].config"}},
		{"null step fields", "templates", `{"name":"empty","steps":[{"type":"startStep","config":null,"policy":null,"dependsOn":null}]}`, 422, []string{"steps[0].config", "steps[0].policy", "steps[0].dependsOn"}},
		{"ambiguous policy", "templates", `{"name":"policy","steps":[{"type":"startStep","policy":{"retryCount":1,"retryCount":2,"TimeoutSeconds":1,"other":true}}]}`, 422, []string{"steps[0].policy.retryCount", "steps[0].policy.TimeoutSeconds", "steps[0].policy.other"}},
		{"repeated step field", "templates", `{"name":"repeat","steps":[{"type":"startStep","name":"first","name":"second"}]}`, 422, []string{"steps[0].name"}},
		{"repeated config entry", "templates", `{"name":"ambiguous","steps":[{"type":"sleepStep","config":{"seconds":5,"seconds":6}}]}`, 422, []string{"steps[0].config.seconds"}},
		{"repeated version in import", "templates/import", `{"formatVersion":2,"formatVersion":1,"template":{"name":"file","steps":[{"type":"startStep"}]}}`, 422, []string{"formatVersion"}},
		{"repeated template steps in import", "templates/import", `{"formatVersion":1,"template":{"name":"file","steps":[],"steps":[{"type":"startStep"}]}}`, 422, []string{"template.steps"}},
		{"template without a name", "templates", `{"name":"  ","steps":[]}`, 422, []string{"name"}},
		{"template not JSON", "templates", "{", 400, nil},
		{"import without a template", "templates/import", `{"formatVersion":1}`, 422, []string{"template.name"}},
		{"import with a wrong default", "templates/import", `{"formatVersion":1,"template":{"name":"imp-1","parameters":[{"key":"flag","type":"bool","defaultValue":"not-a-bool"}],"steps":[]}}`, 422, []string{"parameters[0].defaultValue"}},
		{"empty run group", "run-groups", `{"name":"","members":[]}`, 422, []string{"name", "members"}},
		{"run group not JSON", "run-groups", "{", 400, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/environments/"+apiEnv+"/deploy/"+tc.path, strings.NewReader(tc.body)))
			var env apiErrorEnvelope
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || w.Code != tc.status {
				t.Fatalf("got %d, want %d: %s", w.Code, tc.status, w.Body)
			}
			for _, field := range tc.fields {
				if !hasFieldError(env.Error.Details.Fields, field) {
					t.Fatalf("no error at %s: %s", field, w.Body)
				}
			}
		})
	}
}

// A refused action says why. A database error stays in the log, with the number
// of the request.
func TestDeployStackActionErrorsPostgres(t *testing.T) {
	const private = "SYNTHETIC_DEPLOY_STACK_ACTION_SQL_7741"
	var logBuf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logBuf)
	t.Cleanup(func() { log.SetOutput(prev) })
	for i, tc := range []struct {
		name, action, status string
		prepare              string
		code                 int
		want                 string
		logged               bool
	}{
		{name: "cancel fails", action: "cancel", status: "running", prepare: "exec_runs", code: 409, want: "取消部署堆栈执行未能确认", logged: true},
		{name: "retry fails", action: "retry", status: "failed", prepare: "exec_runs", code: 409, want: "重试部署堆栈执行未能确认", logged: true},
		{name: "run unreadable", action: "retry", status: "failed", prepare: "unreadable", code: 500, want: "操作未完成", logged: true},
		{name: "cancel finished", action: "cancel", status: "succeeded", code: 409, want: "执行已处于终态，不能取消"},
		{name: "retry running", action: "retry", status: "running", code: 409, want: "执行尚在运行中，不能重复重试"},
		{name: "retry nothing", action: "retry", status: "succeeded", code: 409, want: "没有可重试的失败步骤"},
		{name: "retry locked", action: "retry", status: "failed", prepare: "locked", code: 409, want: "holder-run-1"},
		{name: "unknown", action: "unknown", status: "failed", code: 400, want: "不支持的堆栈操作"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newAPIFixture(t)
			mux, _ := f.routes()
			f.seedRun(execution.Run{ID: "run", Status: tc.status, Steps: []execution.Step{{
				ID: "step", StepKey: "step", ExecutorType: "startStep", Status: tc.status, Targets: []execution.Target{{ID: "target", TargetKey: "control", Status: tc.status, AttemptCount: 1}},
			}}})
			f.seedStack("stack", "run")
			switch tc.prepare {
			case "exec_runs":
				f.exec(`CREATE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION '` + private + `'; END $$`)
				f.exec(`CREATE TRIGGER refuse BEFORE UPDATE ON exec_runs FOR EACH ROW EXECUTE FUNCTION refuse()`)
			case "unreadable":
				f.exec(`ALTER TABLE exec_steps RENAME TO ` + private)
			case "locked":
				f.exec(`UPDATE exec_targets SET target_kind='host',service_name='order'`)
				f.exec(`INSERT INTO exec_target_locks(environment_id,service_name,target_key,run_id) VALUES($1,'order','control','holder-run-1')`, apiEnv)
			}
			logBuf.Reset()
			reqID := fmt.Sprintf("deploy-action-%03d", i)
			req := httptest.NewRequest(http.MethodPost, "/api/v1/environments/"+apiEnv+"/deploy/stacks/stack/actions/"+tc.action, strings.NewReader(`{}`))
			req.Header.Set(httpx.RequestIDHeader, reqID)
			w := httptest.NewRecorder()
			audit.RequestContextMiddleware(mux).ServeHTTP(w, req)
			var env httpx.ErrorEnvelope
			if err := json.Unmarshal(w.Body.Bytes(), &env); err != nil || w.Code != tc.code || !strings.Contains(env.Error.Message, tc.want) {
				t.Fatalf("%d %s, want %d %s", w.Code, w.Body, tc.code, tc.want)
			}
			if got := w.Header().Get(httpx.RequestIDHeader); got != reqID {
				t.Fatalf("request number %q", got)
			}
			if tc.logged != strings.Contains(logBuf.String(), "id="+reqID) {
				t.Fatalf("log %q", logBuf.String())
			}
			if all := w.Body.String() + logBuf.String(); strings.Contains(all, private) || strings.Contains(all, "pq:") || strings.Contains(all, "exec_steps") {
				t.Fatalf("database details leaked: %s", all)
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
		_, _ = h.Server.Execution.AdvanceRun(ctx, st.ExecutionRunID)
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
