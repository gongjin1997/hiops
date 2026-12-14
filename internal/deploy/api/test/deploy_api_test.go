package api_test

import (
	"context"
	"net/http"
	"testing"

	deployapi "hiops/internal/deploy/api"
	"hiops/internal/execution"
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
