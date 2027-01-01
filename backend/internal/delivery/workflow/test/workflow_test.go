package workflow_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"

	"github.com/xuri/excelize/v2"
)

func waitProjectSettled(t *testing.T, h *sampleproduct.ClusterHarness, projectID string, timeout time.Duration) workflow.Project {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		_, _ = h.Server.Execution.AdvanceWithBurst(t.Context(), h.EnvID)
		var p workflow.Project
		h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projectID, nil, http.StatusOK, &p)
		if p.Status != workflow.StatusRunning && p.Status != workflow.StatusVerifying {
			return p
		}
		time.Sleep(150 * time.Millisecond)
	}
	var last workflow.Project
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projectID, nil, http.StatusOK, &last)
	t.Fatalf("delivery project %s did not settle within %s; last=%+v", projectID, timeout, last)
	return last
}

func verifyAndWaitSettled(t *testing.T, h *sampleproduct.ClusterHarness, projectID string, timeout time.Duration) workflow.Project {
	t.Helper()
	resp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projectID+"/actions/verify", map[string]any{}, nil)
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted && resp.StatusCode != http.StatusOK {
		t.Fatalf("POST .../actions/verify: got HTTP %d, want 200 or 202: %s", resp.StatusCode, string(body))
	}
	return waitProjectSettled(t, h, projectID, timeout)
}

// 场景和工程详情共用步骤标签。进度条需要的阶段数只在工程里返回。
func TestDeliveryStepContract(t *testing.T) {
	for _, def := range workflow.ListScenarios() {
		if def.Code == workflow.ScenarioDeploy && def.Label != "版本部署" {
			t.Errorf("deploy covers both full and partial plans, got %q", def.Label)
		}
		start, next := "site_plan_params", "precheck"
		if def.Code == workflow.ScenarioRollback || def.Code == workflow.ScenarioDialingTest {
			start = "scene_confirm"
		}
		expected := []string{start, next, "execute", "accept"}
		if def.Code == workflow.ScenarioDialingTest {
			expected = []string{start, "execute", "accept"}
		}
		var keys []string
		for _, step := range def.Steps {
			keys = append(keys, step.Key)
			if step.Key == "execute" && def.Code != workflow.ScenarioDialingTest {
				if len(step.Children) != 2 || step.Children[0].Key != "deploy_run" || step.Children[1].Key != "verify" || step.Children[1].Label != "服务调测" {
					t.Errorf("%s: unexpected execution steps %+v", def.Code, step.Children)
				}
			}
			if step.Key == "accept" && !strings.Contains(step.Description, "验收报告") {
				t.Errorf("%s: missing report reminder", def.Code)
			}
		}
		if !slices.Equal(keys, expected) || len(def.Steps[0].Children) != 0 || len(def.Steps[1].Children) != 0 {
			t.Fatalf("unexpected stages for %s: %v", def.Code, keys)
		}
	}
	schemas := app.CollectOpenAPIDocument().Components.Schemas
	for name, fields := range map[string][]string{
		"ScenarioDefinition": {"code", "requiresVersion", "label", "description", "steps"},
		"StepTemplate":       {"key", "label", "description", "children"},
		"StepNode":           {"key", "label", "description", "children", "status", "gateSatisfied", "gateReason"},
	} {
		schema, _ := schemas[name].(map[string]any)
		props, _ := schema["properties"].(map[string]any)
		if len(props) != len(fields) {
			t.Errorf("%s has %d properties, want %v", name, len(props), fields)
		}
		for _, field := range fields {
			if props[field] == nil {
				t.Errorf("%s missing %q", name, field)
			}
		}
	}
}

func TestD29ProjectOpenAPI(t *testing.T) {
	doc := app.CollectOpenAPIDocument()
	const base = "/environments/{environment}/delivery/projects"
	// Resolve the schemas referenced by the actual operations. The generator
	// can assign different names to the Project returned by different routes.
	check := func(method string, body any) {
		t.Helper()
		for _, key := range []string{"content", "application/json", "schema", "$ref"} {
			obj, _ := body.(map[string]any)
			body = obj[key]
		}
		ref, _ := body.(string)
		schema, _ := doc.Components.Schemas[strings.TrimPrefix(ref, "#/components/schemas/")].(map[string]any)
		props, _ := schema["properties"].(map[string]any)
		if props["selectedServices"] == nil || props["forceReinstallServices"] == nil {
			t.Fatalf("%s missing project service selection in %q", method, ref)
		}
		if _, exists := props["pauseAfterServices"]; exists {
			t.Errorf("%s still advertises pauseAfterServices in %s", method, ref)
		}
	}
	for _, route := range []struct{ method, path, id string }{
		{"get", base, "listDeliveryProjects"},
		{"post", base, "createDeliveryProject"},
		{"get", base + "/{id}", "getDeliveryProject"},
		{"patch", base + "/{id}", "updateDeliveryProjectConfig"},
	} {
		method := route.method
		op, _ := doc.Paths[route.path][method].(map[string]any)
		if op["operationId"] != route.id {
			t.Errorf("%s %s operationId = %v, want %s", method, route.path, op["operationId"], route.id)
		}
		if method == "get" && route.path == base {
			continue // 列表返回分页，以下只核对工程详情。
		}
		if summary, _ := op["summary"].(string); strings.Contains(summary, "暂停点") {
			t.Errorf("%s still advertises pause points: %s", method, summary)
		}
		if method != "get" {
			check(method+" request", op["requestBody"])
		}
		responses, _ := op["responses"].(map[string]any)
		success := responses["200"]
		if responses["201"] != nil {
			success = responses["201"]
		}
		check(method+" response", success)
	}
}

func TestD29ProjectRejectsUnknownFieldsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/delivery/projects"
	type response struct {
		workflow.Project
		Removed json.RawMessage `json:"pauseAfterServices"`
	}
	check := func(step string, got response, service string) {
		t.Helper()
		if got.Removed != nil {
			t.Errorf("%s returned pauseAfterServices=%s, want field absent", step, got.Removed)
		}
		if got.ID == "" || got.EnvID != h.EnvID || got.Status != workflow.StatusDraft ||
			got.Description != service || !slices.Equal(got.SelectedServices, []string{service}) ||
			!slices.Equal(got.ForceReinstall, []string{service}) {
			t.Fatalf("%s lost editable fields or draft identity", step)
		}
	}
	var created, updated, detail response
	h.API(http.MethodPost, base, map[string]any{
		"name": "D29", "product": "sample-erp", "scenario": workflow.ScenarioDialingTest,
		"description": "svc-a", "selectedServices": []string{"svc-a"}, "forceReinstallServices": []string{"svc-a"},
	}, http.StatusCreated, &created)
	check("POST", created, "svc-a")
	path := base + "/" + created.ID
	h.API(http.MethodPatch, path, map[string]any{
		"description": "svc-b", "selectedServices": []string{"svc-b"}, "forceReinstallServices": []string{"svc-b"},
	}, http.StatusOK, &updated)
	check("PATCH", updated, "svc-b")
	h.API(http.MethodGet, path, nil, http.StatusOK, &detail)
	check("GET", detail, "svc-b")
	var list workflow.DeliveryProjectPage
	h.API(http.MethodGet, base, nil, http.StatusOK, &list)
	if len(list.Items) != 1 {
		t.Fatal("expected only the project just created in this environment")
	}
	item := list.Items[0]
	if item.ID != created.ID || item.EnvID != h.EnvID || item.Status != workflow.StatusDraft || item.Name != detail.Name || !item.UpdatedAt.Equal(detail.UpdatedAt) {
		t.Fatal("list summary does not identify the updated draft")
	}
	for method, endpoint := range map[string]string{http.MethodPost: base, http.MethodPatch: path} {
		var bad httpx.ErrorEnvelope
		h.API(method, endpoint, []string{"invalid body"}, http.StatusUnprocessableEntity, &bad)
		if bad.Error.Code != httpx.ErrCodeValidationFailed {
			t.Fatalf("%s unexpected decode error: %+v", method, bad.Error)
		}
		input := map[string]any{"pauseAfterServices": []string{"svc-a"}, "unknownField": true}
		raw := doWFRequest(t, h, method, endpoint, input, http.StatusUnprocessableEntity)
		assertWFFieldErrors(t, raw, "", "pauseAfterServices", "unknownField")
	}
	var denied httpx.ErrorEnvelope
	h.API(http.MethodPatch, path, map[string]any{
		"status": "running",
	}, http.StatusUnprocessableEntity, &denied)
	if denied.Error.Code != httpx.ErrCodeGateUnsatisfied {
		t.Fatalf("writing status returned %q, want gate rejection", denied.Error.Code)
	}
	var creates, updates int
	err := h.DB.QueryRowContext(t.Context(), `SELECT
 count(*) FILTER (WHERE action='delivery.project.create'),
 count(*) FILTER (WHERE action='delivery.project.update')
 FROM audit_env_events WHERE environment_id=$1 AND resource_id=$2 AND outcome='success'`,
		h.EnvID, created.ID).Scan(&creates, &updates)
	if err != nil || creates != 1 || updates != 1 {
		t.Fatalf("project audit entries: creates=%d updates=%d err=%v", creates, updates, err)
	}
}

// The database itself refuses to change or delete a stored acceptance report.
// The customer signs once.
func TestAcceptanceReportImmutablePostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_projects(id, environment_id, name, product, scenario, status)
 VALUES('p-imm','main','imm-proj','sample-erp','deploy','accepted')`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_acceptance_reports(id, project_id, environment_id, product, scenario, version, report_digest, snapshot_json, accepted_by)
 VALUES('r-imm','p-imm','main','sample-erp','deploy','1.0.0','abc123','{"version":"1.0.0"}'::jsonb,'admin')`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_acceptance_reports SET snapshot_json='{"version":"tampered"}'::jsonb WHERE id='r-imm'`); err == nil {
		t.Fatal("expected DB immutability trigger to reject snapshot_json mutation")
	}
	if _, err := h.DB.ExecContext(ctx, `DELETE FROM delivery_acceptance_reports WHERE id='r-imm'`); err == nil {
		t.Fatal("expected DB immutability trigger to reject report deletion")
	}
	// Customer signoff allowed ONCE, second tamper rejected!
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_acceptance_reports SET signed_by='customer-a', signed_at=now(), signoff_note='同意验收' WHERE id='r-imm'`); err != nil {
		t.Fatalf("first customer signoff should succeed: %v", err)
	}
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_acceptance_reports SET signed_by='customer-b' WHERE id='r-imm'`); err == nil {
		t.Fatal("expected DB immutability trigger to reject tampering after customer signoff")
	}
	legacy, err := h.Server.Workflows.GetAcceptanceReport(ctx, "main", "p-imm")
	if err != nil || legacy.Snapshot.Version != "1.0.0" || len(legacy.Snapshot.RollbackVersions) != 0 || legacy.ReportDigest != "abc123" {
		t.Fatal("existing snapshots must still be readable without rollback details")
	}
}

// 使用本地节点进程依次验证部署、升级、扩容、回滚、调测、验收和回传。
func TestDeliveryScenariosAndReportsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 3)
	h.AllowLocalOutbound()

	// Build both 1.0.0 and 1.1.0 kits.
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.1.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}

	// Import 1.0.0 at platform level (Decision D2).
	var v100 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"sourcePath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &v100)

	// Save initial site plan (3 real hiops-agents + real PostgreSQL).
	jdbcURL, pgUser, pgPass, pgSchema := h.RegisterSampleERP()
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": v100.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "hosts": []string{h.Agents[0].Name}, "replicas": 1, "spec": map[string]string{"cpu": "1", "memory": "1Gi"}},
			{"serviceName": "auth-svc", "hosts": []string{h.Agents[1].Name}, "replicas": 1, "spec": map[string]string{"cpu": "2", "memory": "2Gi"}},
			{"serviceName": "order-api", "hosts": []string{h.Agents[1].Name, h.Agents[2].Name}, "replicas": 2, "spec": map[string]string{"cpu": "2", "memory": "4Gi"}},
			{"serviceName": "report-worker", "hosts": []string{h.Agents[2].Name}, "replicas": 1, "spec": map[string]string{"cpu": "2", "memory": "4Gi"}},
		},
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": jdbcURL},
			{"key": "DB_USERNAME", "scope": "environment", "value": pgUser},
			{"key": "DB_PASSWORD", "scope": "environment", "value": pgPass, "sensitive": true},
			{"key": "SERVICE_PORT_BASE", "scope": "environment", "value": "18080"},
		},
	}, http.StatusOK, nil)

	// Verify backend scenario registry exposes all 5 scenarios.
	var scResp struct {
		Items []workflow.ScenarioDefinition `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/scenarios", nil, http.StatusOK, &scResp)
	if len(scResp.Items) != 5 {
		t.Fatalf("expected 5 backend scenarios, got %d", len(scResp.Items))
	}

	// ==================== SCENARIO ①: FULL DEPLOY 1.0.0 ====================
	var proj1 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":            "场景1-版本部署-1.0.0",
		"product":         sampleproduct.ProductCode,
		"scenario":        workflow.ScenarioDeploy,
		"targetVersionId": v100.ID,
		"description":     "新现场版本部署",
	}, http.StatusCreated, &proj1)

	// Security / authority proof: client direct status write MUST be rejected (422)!
	badPatch := h.DoRaw(http.MethodPatch, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID, map[string]any{"status": "accepted"}, nil)
	_ = badPatch.Body.Close()
	if badPatch.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected direct client status write to be rejected with 422, got %d", badPatch.StatusCode)
	}

	// Generate & preview deterministic plan.
	var plan1 workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/plan", map[string]any{}, http.StatusOK, &plan1)
	if plan1.PlanDigest == "" || plan1.ExecutableCount != 6 || plan1.SkippedCount != 0 {
		t.Fatalf("expected 6 executable items (db-init + cfg-core + auth-svc + 2x order-api + report-worker), got %+v", plan1)
	}

	// Backend gate proof: start BEFORE precheck passed MUST be rejected (422)!
	blockedStart := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/actions/start", map[string]any{}, nil)
	_ = blockedStart.Body.Close()
	if blockedStart.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected start before precheck to be blocked (422), got %d", blockedStart.StatusCode)
	}

	var pre1 site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v100.ID}, http.StatusCreated, &pre1)
	if !pre1.GateSatisfied {
		t.Fatalf("expected real 3-agent precheck to pass, got %+v", pre1)
	}
	for _, it := range pre1.Items {
		if it.Category == "scripts_approved" {
			t.Fatalf("Z5: precheck must not contain scripts_approved check, got %+v", it)
		}
	}

	// A retired action follows the same 404 contract as any unknown action.
	badApprove := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/actions/approve", map[string]any{}, nil)
	_ = badApprove.Body.Close()
	if badApprove.StatusCode != http.StatusNotFound {
		t.Fatalf("Z5: expected removed /actions/approve to return 404, got %d", badApprove.StatusCode)
	}

	// Start execution on P5-15 Execution Kernel -> real PG SQL + 3 real hiops-agents (plan freezes atomically)!
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &proj1)
	if !proj1.PlanFrozen {
		t.Fatalf("Z5: expected planFrozen=true immediately after StartExecution")
	}
	frozenMut := h.DoRaw(http.MethodPatch, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID, map[string]any{"description": "tamper"}, nil)
	_ = frozenMut.Body.Close()
	if frozenMut.StatusCode != http.StatusConflict {
		t.Fatalf("expected editing frozen project to return 409, got %d", frozenMut.StatusCode)
	}
	proj1 = waitProjectSettled(t, h, proj1.ID, 30*time.Second)
	if proj1.Status != workflow.StatusPendingVerification || proj1.Summary == nil || proj1.Summary.SucceededItems != 6 {
		t.Fatalf("expected all 6 services to succeed on real agents+PG, got status=%s summary=%+v items=%+v", proj1.Status, proj1.Summary, proj1.PlanItems)
	}

	// Verify real SQL executed in target PG schema!
	var seeded int
	if err := h.DB.QueryRow(`SELECT count(*) FROM ` + pgSchema + `.sample_erp_orders WHERE id='seed-1.0.0'`).Scan(&seeded); err != nil || seeded != 1 {
		t.Fatalf("expected real sqlTool to create and seed sample_erp_orders in %s, got count=%d err=%v", pgSchema, seeded, err)
	}

	// Gate proof: accept BEFORE verify (service checks) MUST be rejected (422)!
	blockedAccept := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/actions/accept", map[string]any{}, nil)
	_ = blockedAccept.Body.Close()
	if blockedAccept.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected accept before service checks to be rejected (422), got %d", blockedAccept.StatusCode)
	}

	// Run service checks asynchronously via kernel (B17) then accept -> seals immutable AcceptanceReport!
	proj1 = verifyAndWaitSettled(t, h, proj1.ID, 30*time.Second)
	if proj1.Summary == nil || !proj1.Summary.CanAccept {
		t.Fatalf("expected CanAccept=true after verify, got summary=%+v", proj1.Summary)
	}

	var report1 workflow.AcceptanceReport
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/actions/accept", map[string]any{}, http.StatusOK, &report1)
	if report1.ReportDigest == "" || report1.ManifestDigest != v100.ManifestSHA256 || report1.PlanDigest != plan1.PlanDigest {
		t.Fatalf("unexpected acceptance report digests: %+v", report1)
	}
	// Verify secrets in report snapshot are strictly redacted to "已设置"!
	foundRedactedPass := false
	for _, p := range report1.Snapshot.RedactedParams {
		if p.Key == "DB_PASSWORD" {
			if p.Value != "已设置" || strings.Contains(p.Value, pgPass) {
				t.Fatalf("secret parameter leaked in acceptance report: %+v", p)
			}
			foundRedactedPass = true
		}
	}
	if !foundRedactedPass {
		t.Fatalf("expected DB_PASSWORD redacted entry in acceptance report")
	}

	// Finished project MUST reject starting execution again (409)!
	reStart := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/actions/start", map[string]any{}, nil)
	_ = reStart.Body.Close()
	if reStart.StatusCode != http.StatusConflict {
		t.Fatalf("expected finished project to reject start (409), got %d", reStart.StatusCode)
	}

	// Export report in XLSX and PDF formats & record customer signoff!
	xlsxResp := h.DoRaw(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/acceptance-report?format=xlsx", nil, nil)
	xlsxBytes, _ := io.ReadAll(xlsxResp.Body)
	_ = xlsxResp.Body.Close()
	if xlsxResp.StatusCode != http.StatusOK || !bytes.HasPrefix(xlsxBytes, []byte("PK\x03\x04")) {
		t.Fatalf("expected valid XLSX export, status=%d len=%d", xlsxResp.StatusCode, len(xlsxBytes))
	}
	pdfResp := h.DoRaw(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/acceptance-report?format=pdf", nil, nil)
	pdfBytes, _ := io.ReadAll(pdfResp.Body)
	_ = pdfResp.Body.Close()
	if pdfResp.StatusCode != http.StatusOK || !bytes.HasPrefix(pdfBytes, []byte("%PDF-1.4")) {
		t.Fatalf("expected valid PDF export, status=%d len=%d", pdfResp.StatusCode, len(pdfBytes))
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/acceptance-report/signoff", map[string]any{
		"signedBy":    "客户代表-张工",
		"signoffNote": "1.0.0 首装验收通过",
	}, http.StatusOK, &report1)
	if report1.SignedBy != "客户代表-张工" {
		t.Fatalf("expected signoff persisted, got %+v", report1)
	}

	// Verify SSE event stream returns append-only events.
	sseResp := h.DoRaw(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/events?once=1", nil, nil)
	sseBody, _ := io.ReadAll(sseResp.Body)
	_ = sseResp.Body.Close()
	if sseResp.StatusCode != http.StatusOK || !strings.Contains(string(sseBody), "event: project.accepted") {
		t.Fatalf("expected SSE events stream with project.accepted, status=%d body=%s", sseResp.StatusCode, string(sseBody))
	}

	// Verify Decision D2: cross-site return package endpoints are retired (404),
	// and platform delivery ledger returns local accepted projects only.
	for _, retired := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/environments/" + h.EnvID + "/delivery/projects/" + proj1.ID + "/return-package"},
		{http.MethodGet, "/api/v1/system/delivery/return-packages"},
		{http.MethodPost, "/api/v1/system/delivery/return-packages/import"},
	} {
		resp := h.DoRaw(retired.method, retired.path, nil, nil)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("expected retired D2 route %s %s to return 404, got %d", retired.method, retired.path, resp.StatusCode)
		}
	}
	var ledgerResp struct {
		Items []workflow.LedgerEntry `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/system/delivery/ledger?product="+sampleproduct.ProductCode, nil, http.StatusOK, &ledgerResp)
	if len(ledgerResp.Items) != 1 || ledgerResp.Items[0].ProjectID != proj1.ID {
		t.Fatalf("expected platform ledger to contain 1 local accepted project, got %+v", ledgerResp.Items)
	}

	// Verify live inventory matches deployed 1.0.0 state (6 service instances)!
	var inv1 struct {
		Items []site.LiveInventoryEntry `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory?product="+sampleproduct.ProductCode, nil, http.StatusOK, &inv1)
	if len(inv1.Items) != 6 {
		t.Fatalf("expected 6 live inventory entries after Scenario 1, got %d: %+v", len(inv1.Items), inv1.Items)
	}

	// ==================== SCENARIO ②: PATCH UPGRADE 1.0.0 -> 1.1.0 ====================
	var v110 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"sourcePath": "1.1.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &v110)

	var sc110 version.VersionScriptsView
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/product-versions/"+v110.ID+"/scripts", nil, http.StatusOK, &sc110)
	if sc110.AllApproved || sc110.ApprovedCount != 3 || sc110.PendingCount != 1 {
		t.Fatalf("only unchanged scripts should match before planning: %+v", sc110)
	}
	// Fill new required param ORDER_RATE_LIMIT for 1.1.0 and run precheck.
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": v110.ID,
		"parameters": []map[string]any{
			{"key": "ORDER_RATE_LIMIT", "scope": "service", "service": "order-api", "value": "200"},
		},
	}, http.StatusOK, nil)
	var pre2 site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v110.ID}, http.StatusCreated, &pre2)
	if !pre2.GateSatisfied {
		t.Fatalf("expected 1.1.0 upgrade precheck to pass, got %+v", pre2)
	}

	var proj2 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":            "场景2-补丁升级-1.1.0",
		"product":         sampleproduct.ProductCode,
		"scenario":        workflow.ScenarioUpgrade,
		"targetVersionId": v110.ID,
	}, http.StatusCreated, &proj2)
	var plan2 workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj2.ID+"/plan", map[string]any{}, http.StatusOK, &plan2)
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/product-versions/"+v110.ID+"/scripts", nil, http.StatusOK, &sc110)
	if !sc110.AllApproved || sc110.ApprovedCount != 4 || sc110.ReusedCount != 3 {
		t.Fatalf("expected a single new script after upgrade planning: %+v", sc110)
	}
	// ONLY auth-svc (1 host) and order-api (2 hosts) changed -> exact 3 upgrades, 3 skips!
	if plan2.ExecutableCount != 3 || plan2.SkippedCount != 3 {
		t.Fatalf("expected exact 3 upgrades (auth-svc + 2x order-api) and 3 skips, got exec=%d skip=%d items=%+v", plan2.ExecutableCount, plan2.SkippedCount, plan2.Items)
	}
	for _, it := range plan2.Items {
		if it.ServiceName == "auth-svc" || it.ServiceName == "order-api" {
			if it.Action != workflow.ActionUpgrade {
				t.Fatalf("expected %s to be upgrade, got %s", it.ServiceName, it.Action)
			}
		} else if it.Action != workflow.ActionSkip {
			t.Fatalf("expected unchanged %s to be skip, got %s", it.ServiceName, it.Action)
		}
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj2.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &proj2)
	proj2 = waitProjectSettled(t, h, proj2.ID, 30*time.Second)
	if proj2.Status != workflow.StatusPendingVerification {
		t.Fatalf("expected Scenario 2 upgrade to succeed, got %+v", proj2)
	}
	proj2 = verifyAndWaitSettled(t, h, proj2.ID, 30*time.Second)
	var report2 workflow.AcceptanceReport
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj2.ID+"/actions/accept", map[string]any{}, http.StatusOK, &report2)

	// Immutability proof: Scenario 1's report MUST remain 100% unchanged after Scenario 2!
	var report1After workflow.AcceptanceReport
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/acceptance-report", nil, http.StatusOK, &report1After)
	if report1After.ReportDigest != report1.ReportDigest || report1After.Version != "1.0.0" {
		t.Fatalf("Scenario 1 report mutated after Scenario 2!")
	}

	// ==================== SCENARIO ③: SCALE-OUT (4TH REAL HIOPS-AGENT) ====================
	h.StartRealAgents(1) // enrolls & starts real sample-node-4!
	node4 := h.Agents[3].Name
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": v110.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "hosts": []string{h.Agents[0].Name}, "replicas": 1, "spec": map[string]string{"cpu": "1", "memory": "1Gi"}},
			{"serviceName": "auth-svc", "hosts": []string{h.Agents[1].Name}, "replicas": 1, "spec": map[string]string{"cpu": "2", "memory": "2Gi"}},
			{"serviceName": "order-api", "hosts": []string{h.Agents[1].Name, h.Agents[2].Name, node4}, "replicas": 3, "spec": map[string]string{"cpu": "2", "memory": "4Gi"}},
			{"serviceName": "report-worker", "hosts": []string{h.Agents[2].Name}, "replicas": 1, "spec": map[string]string{"cpu": "2", "memory": "4Gi"}},
		},
	}, http.StatusOK, nil)
	var pre3 site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v110.ID}, http.StatusCreated, &pre3)
	if !pre3.GateSatisfied {
		t.Fatalf("expected scale-out precheck with 4th real agent to pass, got %+v", pre3)
	}

	projectsURL := "/api/v1/environments/" + h.EnvID + "/delivery/projects"
	scale := map[string]any{"name": "扩容-指定版本", "product": sampleproduct.ProductCode, "targetVersionId": v100.ID, "scenario": workflow.ScenarioScaleOut}
	assertWFFieldErrors(t, doWFRequest(t, h, "POST", projectsURL, scale, 422), "", "targetVersionId")
	delete(scale, "targetVersionId")
	// One planned service cannot inherit two different live versions.
	setSource := func(versionID, label string) {
		t.Helper()
		planExec(t, h.DB, `UPDATE delivery_live_inventory SET version_id=$3,version=$4
 WHERE environment_id=$1 AND service_name='order-api' AND target_key=$2`, h.EnvID, h.Agents[1].Name, versionID, label)
	}
	setSource(v100.ID, v100.Version)
	assertWFFieldErrors(t, doWFRequest(t, h, "POST", projectsURL, scale, 422), "", "product")
	setSource(v110.ID, v110.Version)
	var proj3 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":     "场景3-扩容新增节点4",
		"product":  sampleproduct.ProductCode,
		"scenario": workflow.ScenarioScaleOut,
	}, http.StatusCreated, &proj3)
	if proj3.TargetVersionID != v110.ID {
		t.Fatalf("expected active order-api version, got %s", proj3.TargetVersionID)
	}
	var plan3 workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj3.ID+"/plan", map[string]any{}, http.StatusOK, &plan3)
	// ONLY (order-api, sample-node-4) should execute; all 6 existing instances MUST be skipped!
	if plan3.ExecutableCount != 1 || plan3.SkippedCount != 6 {
		t.Fatalf("expected scaleOut to execute ONLY on new host %s (1 exec, 6 skip), got exec=%d skip=%d items=%+v", node4, plan3.ExecutableCount, plan3.SkippedCount, plan3.Items)
	}
	setSource(v100.ID, v100.Version)
	var stale struct{ Error struct{ Code string } }
	h.API(http.MethodPost, projectsURL+"/"+proj3.ID+"/actions/start", map[string]any{}, 422, &stale)
	if stale.Error.Code != "precheck_stale" {
		t.Fatalf("changed scale-out source: %s", stale.Error.Code)
	}
	setSource(v110.ID, v110.Version)
	h.API(http.MethodPost, projectsURL+"/"+proj3.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &proj3)
	proj3 = waitProjectSettled(t, h, proj3.ID, 30*time.Second)
	proj3 = verifyAndWaitSettled(t, h, proj3.ID, 30*time.Second)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj3.ID+"/actions/accept", map[string]any{}, http.StatusOK, nil)

	// ==================== SCENARIO ⑤: ROLLBACK 1.1.0 -> 1.0.0 ====================
	var proj5 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":     "场景5-回滚至1.0.0",
		"product":  sampleproduct.ProductCode,
		"scenario": workflow.ScenarioRollback,
	}, http.StatusCreated, &proj5)
	var plan5 workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj5.ID+"/plan", map[string]any{}, http.StatusOK, &plan5)
	// auth-svc@node-2, order-api@node-2, order-api@node-3 upgraded from 1.0.0 -> 1.1.0, so exact 3 rollbacks!
	if plan5.ExecutableCount != 3 {
		t.Fatalf("expected 3 rollback items (services with previous_version=1.0.0), got exec=%d items=%+v", plan5.ExecutableCount, plan5.Items)
	}
	for _, it := range plan5.Items {
		if it.Action == workflow.ActionRollback && it.ToVersion != "1.0.0" {
			t.Fatalf("expected rollback target 1.0.0, got %+v", it)
		}
	}
	// Run precheck for 1.0.0 before starting rollback.
	var pre5 site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v100.ID, "projectId": proj5.ID}, http.StatusCreated, &pre5)
	if !pre5.GateSatisfied {
		t.Fatalf("expected rollback precheck to pass, got %+v", pre5)
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj5.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &proj5)
	proj5 = waitProjectSettled(t, h, proj5.ID, 30*time.Second)
	proj5 = verifyAndWaitSettled(t, h, proj5.ID, 30*time.Second)
	var report5 workflow.AcceptanceReport
	rbPath := "/api/v1/environments/" + h.EnvID + "/delivery/projects/" + proj5.ID
	h.API(http.MethodPost, rbPath+"/actions/accept", map[string]any{}, http.StatusOK, &report5)
	if report5.Version != "1.0.0" || report5.VersionID != v100.ID || report5.ManifestDigest != v100.ManifestSHA256 || len(report5.Snapshot.Artifacts) == 0 {
		t.Errorf("expected 1.0.0 rollback evidence, got version=%q id=%q manifest=%q artifacts=%d", report5.Version, report5.VersionID, report5.ManifestDigest, len(report5.Snapshot.Artifacts))
	}
	var accepted5 workflow.Project
	h.API(http.MethodGet, rbPath, nil, http.StatusOK, &accepted5)
	if step := projectStep(t, accepted5.StepTree, "precheck"); !step.GateSatisfied || step.Status != workflow.StepStatusDone {
		t.Errorf("accepted rollback precheck regressed to %s: %s", step.Status, step.GateReason)
	}
	if accepted5.Summary.SucceededItems != 3 || accepted5.Summary.SkippedItems != 4 {
		t.Fatalf("expected three successful rollbacks and four skips including the extra scale-out host: %+v", accepted5.Summary)
	}
	checkRollbackReport(t, h, report5, pgPass, v100)

	// Confirm live inventory for auth-svc@node-2 is back at 1.0.0!
	var invFinal struct {
		Items []site.LiveInventoryEntry `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory?product="+sampleproduct.ProductCode+"&serviceName=auth-svc", nil, http.StatusOK, &invFinal)
	if len(invFinal.Items) != 1 || invFinal.Items[0].Version != "1.0.0" {
		t.Fatalf("expected auth-svc rolled back to 1.0.0 in live inventory, got %+v", invFinal.Items)
	}

	// ==================== DIALING TEST & MANDATORY WAIVER RATIONALE ====================
	var projDT workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":     "场景调测-快速检查",
		"product":  sampleproduct.ProductCode,
		"scenario": workflow.ScenarioDialingTest,
	}, http.StatusCreated, &projDT)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projDT.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projDT.ID+"/actions/verify", map[string]any{}, http.StatusAccepted, &projDT)
	projDT = waitProjectSettled(t, h, projDT.ID, 30*time.Second)
	if projDT.Summary == nil || !projDT.Summary.CanAccept {
		t.Fatalf("expected dialingTest to complete checks cleanly, got %+v", projDT.Summary)
	}
	// A waive without a reason is no longer rejected for the missing reason; this item
	// succeeded, so the waive is refused for its state instead (409).
	badWaive := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projDT.ID+"/actions/waive", map[string]any{
		"planItemId": projDT.PlanItems[0].ID,
		"reason":     "",
	}, nil)
	_ = badWaive.Body.Close()
	if badWaive.StatusCode != http.StatusConflict {
		t.Fatalf("expected waive of a succeeded item refused for its state (409), got %d", badWaive.StatusCode)
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projDT.ID+"/actions/accept", map[string]any{}, http.StatusOK, nil)

	// Verify audit trail recorded delivery workflow operations.
	var auditCount int
	if err := h.DB.QueryRow(`SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action LIKE 'delivery.%'`, h.EnvID).Scan(&auditCount); err != nil || auditCount < 10 {
		t.Fatalf("expected comprehensive delivery.* env audit events, got count=%d err=%v", auditCount, err)
	}
	_ = sql.ErrNoRows
	_ = store.UID()
}

func TestFullPlanRequiresAllHostsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var pv version.ProductVersion
	h.API("POST", "/api/v1/system/product-versions/import", map[string]any{"sourcePath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json"}, 201, &pv)
	base := "/api/v1/environments/" + h.EnvID
	save := func(names ...string) site.SitePlanView {
		t.Helper()
		bindings := make([]site.ServiceBinding, 0, len(names))
		for _, name := range names {
			bindings = append(bindings, site.ServiceBinding{ServiceName: name, Hosts: h.AgentNames(), CreateOnly: true})
		}
		var plan site.SitePlanView
		h.API("PUT", base+"/site/plan", site.SavePlanRequest{Product: pv.Product, VersionID: pv.ID, Bindings: bindings}, 200, &plan)
		return plan
	}
	draft := save("cfg-core")
	var project workflow.Project
	h.API("POST", base+"/delivery/projects", map[string]any{"product": pv.Product, "scenario": "deploy", "name": "默认全选", "targetVersionId": pv.ID}, 201, &project)
	var report site.PrecheckRun
	h.API("POST", base+"/site/prechecks", map[string]any{"versionId": pv.ID, "projectId": project.ID}, 201, &report)
	missing := []string{"auth-svc", "order-api", "report-worker"}
	var issues []string
	for _, it := range report.Items {
		if it.Category == "planning_hosts" && it.Status == site.PrecheckFailed {
			issues = append(issues, it.ServiceName)
		}
	}
	slices.Sort(issues)
	var shown []string
	for _, svc := range draft.Services {
		if svc.TargetIssue != "" {
			shown = append(shown, svc.Name)
		}
	}
	slices.Sort(shown)
	if !slices.Equal(shown, missing) {
		t.Errorf("site draft issues=%v, want %v", shown, missing)
	}
	if !slices.Equal(issues, missing) {
		t.Errorf("precheck missing targets=%v, want %v", issues, missing)
	}
	path := base + "/delivery/projects/" + project.ID + "/plan"
	resp := h.DoRaw("POST", path, map[string]any{}, nil)
	raw, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != 422 {
		t.Fatalf("partial draft with %d bindings returned %d, want 422 (err=%v)", len(draft.Bindings), resp.StatusCode, err)
	}
	for _, name := range missing {
		if !strings.Contains(string(raw), name) {
			t.Errorf("missing target %s not named", name)
		}
	}
	var stored int
	if err := h.DB.QueryRow(`SELECT count(*) FROM delivery_v2_plan_items WHERE project_id=$1`, project.ID).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("stored %d items on incomplete draft: %v", stored, err)
	}
	partial := makeRegressionPlan(t, h, pv, "指定一个服务", "deploy", "cfg-core")
	if len(partial.Items) != 1 || partial.Items[0].ServiceName != "cfg-core" {
		t.Fatal("explicit selection lost")
	}
	save(missing...)
	var full workflow.DeliveryPlan
	h.API("POST", path, map[string]any{}, 200, &full)
	for _, name := range missing {
		findPlanItem(t, full.Items, name, h.Agents[0].Name)
	}
}

func TestB12SampleRollbackAcceptancePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 3)
	h.AllowLocalOutbound()
	hosts := h.AgentNames()
	base := "/api/v1/environments/" + h.EnvID
	jdbc, user, pass, _ := h.RegisterSampleERP()
	var target version.ProductVersion
	for _, name := range []string{"1.0.0", "1.1.0"} {
		if _, err := sampleproduct.BuildVersion(h.KitRoot, name, sampleproduct.BuildOptions{}); err != nil {
			t.Fatal(err)
		}
		var pv version.ProductVersion
		h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
			"sourcePath": name + "/" + sampleproduct.ProductCode + "/manifest-v2.json",
		}, http.StatusCreated, &pv)
		scenario := workflow.ScenarioUpgrade
		if name == "1.0.0" {
			scenario, target = workflow.ScenarioDeploy, pv
		}
		h.API(http.MethodPut, base+"/site/plan", map[string]any{
			"product": pv.Product, "versionId": pv.ID,
			"bindings": []map[string]any{
				{"serviceName": "cfg-core", "hosts": hosts[:1]},
				{"serviceName": "auth-svc", "hosts": hosts[1:2]},
				{"serviceName": "order-api", "hosts": hosts[1:]},
				{"serviceName": "report-worker", "hosts": hosts[2:]},
			},
			"parameters": []map[string]any{
				{"key": "DB_JDBC_URL", "scope": "environment", "value": jdbc},
				{"key": "DB_USERNAME", "scope": "environment", "value": user},
				{"key": "DB_PASSWORD", "scope": "environment", "value": pass, "sensitive": true},
				{"key": "ORDER_RATE_LIMIT", "scope": "service", "service": "order-api", "value": "200"},
			},
		}, http.StatusOK, nil)
		h.API(http.MethodPost, base+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, nil)
		plan := makeRegressionPlan(t, h, pv, name, scenario)
		runRegressionAction(t, h, plan.ProjectID, "start", map[string]any{})
		if p := waitProjectSettled(t, h, plan.ProjectID, 30*time.Second); p.Status != workflow.StatusPendingVerification {
			t.Fatalf("%s failed: %s", scenario, p.Status)
		}
	}
	plan := makeRegressionPlan(t, h, version.ProductVersion{Product: target.Product}, "sample-rollback", workflow.ScenarioRollback)
	runRollbackPrechecks(t, h, plan.ProjectID)
	if plan.ExecutableCount != 3 || plan.SkippedCount != 3 || plan.TargetVersionID != "" {
		t.Fatalf("expected three rollbacks and three skips, got %d and %d", plan.ExecutableCount, plan.SkippedCount)
	}
	checkStartGate(t, h, plan.ProjectID, true)
	runRegressionAction(t, h, plan.ProjectID, "start", map[string]any{})
	waitProjectSettled(t, h, plan.ProjectID, 30*time.Second)
	p := verifyAndWaitSettled(t, h, plan.ProjectID, 30*time.Second)
	if p.Summary.SucceededItems != 3 || p.Summary.SkippedItems != 3 || !p.Summary.CanAccept {
		t.Fatalf("unexpected rollback results: %+v", p.Summary)
	}
	var report workflow.AcceptanceReport
	h.API(http.MethodPost, base+"/delivery/projects/"+p.ID+"/actions/accept", map[string]any{}, http.StatusOK, &report)
	if report.Version != "1.0.0" || report.VersionID != target.ID || report.ManifestDigest != target.ManifestSHA256 || len(report.Snapshot.Artifacts) != 4 {
		t.Fatal("expected the 1.0.0 manifest and the four referenced auth-svc/order-api artifacts")
	}
	checkRollbackReport(t, h, report, pass, target)
}

func checkRollbackReport(t *testing.T, h *sampleproduct.ClusterHarness, report workflow.AcceptanceReport, secret string, versions ...version.ProductVersion) {
	t.Helper()
	snap := report.Snapshot
	if len(snap.RollbackVersions) != len(versions) || snap.VersionID != report.VersionID || snap.Version != report.Version ||
		snap.ManifestDigest != report.ManifestDigest || report.ReportDigest == "" || snap.EnvID != h.EnvID || snap.ProjectID != report.ProjectID {
		t.Fatal("inconsistent rollback snapshot and report")
	}
	var stored bool
	if err := h.DB.QueryRow(`SELECT version_id=$2 AND version=$3 AND manifest_digest=$4 AND report_digest=$5
 AND snapshot_json->>'version'=$3 AND snapshot_json->>'versionId'=$2 AND snapshot_json->>'manifestDigest'=$4
 FROM delivery_acceptance_reports WHERE project_id=$1`, report.ProjectID, report.VersionID, report.Version, report.ManifestDigest, report.ReportDigest).Scan(&stored); err != nil || !stored {
		t.Fatalf("report storage mismatch: %v", err)
	}
	base := "/api/v1/environments/" + h.EnvID + "/delivery"
	path := base + "/projects/" + report.ProjectID + "/acceptance-report?format="
	export := func(format string) []byte {
		t.Helper()
		resp := h.DoRaw(http.MethodGet, path+format, nil, nil)
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusOK || secret != "" && (bytes.Contains(raw, []byte(secret)) || bytes.Contains(raw, []byte(pdfHex(secret)))) {
			t.Fatalf("invalid or unredacted %s report", format)
		}
		return raw
	}
	raw, err := json.Marshal(report)
	if err != nil || !bytes.Equal(bytes.TrimSpace(export("json")), raw) {
		t.Fatal("JSON export differs from the accepted report")
	}
	pdf := export("pdf")
	f, err := excelize.OpenReader(bytes.NewReader(export("xlsx")))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var workbook strings.Builder
	for _, sheet := range f.GetSheetList() {
		rows, err := f.GetRows(sheet)
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			workbook.WriteString(strings.Join(row, "\n") + "\n")
		}
	}
	if secret != "" && strings.Contains(workbook.String(), secret) {
		t.Fatal("credential in Excel report")
	}
	checkExport := func(s string) {
		t.Helper()
		if !strings.Contains(workbook.String(), s) || !bytes.Contains(pdf, []byte(pdfHex(s))) {
			t.Errorf("rollback evidence missing from Excel or PDF: %s", s)
		}
	}
	checkExport(report.Version)
	var wantArtifacts []workflow.ReportArtifact
	for i, pv := range versions {
		got := snap.RollbackVersions[i]
		if got.VersionID != pv.ID || got.Version != pv.Version || got.ManifestDigest != pv.ManifestSHA256 {
			t.Fatalf("unexpected rollback version at index %d", i)
		}
		checkExport(pv.ID)
		checkExport(pv.ManifestSHA256)
		var ids []string
		refs := map[string]bool{}
		for _, it := range snap.Items {
			if it.Action != workflow.ActionRollback || it.ToVersionID != pv.ID || (it.ExecutionStatus != "succeeded" && it.ExecutionStatus != "succeeded_with_warnings") {
				continue
			}
			ids = append(ids, it.ID)
			for _, svc := range pv.Services {
				if svc.Name == it.ServiceName {
					for _, ref := range svc.ArtifactRefs {
						refs[ref] = true
					}
				}
			}
		}
		if len(ids) == 0 || !slices.Equal(got.PlanItemIDs, ids) || len(refs) == 0 || len(got.Artifacts) != len(refs) {
			t.Fatalf("wrong successful instance or artifact mapping for %s", pv.Version)
		}
		for _, a := range got.Artifacts {
			expected := slices.IndexFunc(pv.Artifacts, func(orig version.ArtifactEntry) bool {
				return orig.ID == a.ArtifactID && orig.ChecksumSHA256 == a.SHA256 && orig.Name == a.Name && orig.ServiceName == a.ServiceName
			})
			if expected < 0 || !refs[a.ArtifactID] {
				t.Fatalf("unrelated or duplicate artifact %s", a.ArtifactID)
			}
			delete(refs, a.ArtifactID)
			checkExport(a.SHA256)
			wantArtifacts = append(wantArtifacts, a.ReportArtifact)
		}
		filter := "?scenario=rollback&version=" + url.QueryEscape(pv.Version)
		for _, ledger := range []string{base + "/ledger" + filter, "/api/v1/system/delivery/ledger" + filter + "&envId=" + h.EnvID} {
			var result struct{ Items []workflow.LedgerEntry }
			h.API(http.MethodGet, ledger, nil, http.StatusOK, &result)
			if len(result.Items) != 1 || result.Items[0].ProjectID != report.ProjectID || result.Items[0].Version != report.Version || result.Items[0].ReportDigest != report.ReportDigest {
				t.Errorf("ledger for %s missing accepted version %s", ledger, pv.Version)
			}
		}
	}
	if !slices.Equal(wantArtifacts, snap.Artifacts) {
		t.Fatal("flattened rollback artifacts differ from version details")
	}
}

func TestD4TierBarrierRollbackOrderAndDigestSensitivity(t *testing.T) {
	services := []version.ServiceSpec{
		{Name: "m3-gateway", Tier: "M3", DependsOn: []string{"m3-order"}},
		{Name: "m3-order", Tier: "M3", DependsOn: []string{"m2-auth"}},
		{Name: "m3-report", Tier: "M3"}, // NO explicit dependsOn, must STILL wait for M1 & M2!
		{Name: "m2-auth", Tier: "M2", DependsOn: []string{"m1-db"}},
		{Name: "m2-token", Tier: "M2", DependsOn: []string{"m2-auth"}},
		{Name: "m1-cfg", Tier: "M1", DependsOn: []string{"m1-db"}},
		{Name: "m1-db", Tier: "M1"},
	}

	// 1. Forward ordering: strict M1 -> M2 -> M3, respecting intra-tier dependsOn.
	fwd, err := version.OrderServices(services, false)
	if err != nil {
		t.Fatal(err)
	}
	var fwdNames []string
	for _, s := range fwd {
		fwdNames = append(fwdNames, s.Name)
	}
	wantFwd := []string{"m1-db", "m1-cfg", "m2-auth", "m2-token", "m3-order", "m3-gateway", "m3-report"}
	if strings.Join(fwdNames, ",") != strings.Join(wantFwd, ",") {
		t.Fatalf("forward D4 order mismatch:\n got: %v\nwant: %v", fwdNames, wantFwd)
	}

	// 2. Rollback ordering: strict M3 -> M2 -> M1, reversed intra-tier dependsOn.
	rev, err := version.OrderServices(services, true)
	if err != nil {
		t.Fatal(err)
	}
	var revNames []string
	for _, s := range rev {
		revNames = append(revNames, s.Name)
	}
	wantRev := []string{"m3-gateway", "m3-order", "m3-report", "m2-token", "m2-auth", "m1-cfg", "m1-db"}
	if strings.Join(revNames, ",") != strings.Join(wantRev, ",") {
		t.Fatalf("rollback D4 order mismatch:\n got: %v\nwant: %v", revNames, wantRev)
	}

	mkItems := func(svcs []version.ServiceSpec) []workflow.PlanItem {
		out := make([]workflow.PlanItem, 0, len(svcs))
		for i, s := range svcs {
			out = append(out, workflow.PlanItem{
				PlanInput: workflow.PlanInput{
					Seq:         i + 1,
					ServiceName: s.Name,
					TargetKey:   "host-1",
					Tier:        s.Tier,
					DependsOn:   s.DependsOn,
				},
				ID: s.Name,
			})
		}
		return out
	}
	fwdItems := mkItems(fwd)

	// 3. ComputePlanDigest includes execution order (Seq).
	d1 := workflow.ComputePlanDigest("d4-erp", workflow.ScenarioDeploy, "v1", fwdItems)
	swapped := append([]workflow.PlanItem(nil), fwdItems...)
	swapped[0].Seq, swapped[1].Seq = swapped[1].Seq, swapped[0].Seq
	d2 := workflow.ComputePlanDigest("d4-erp", workflow.ScenarioDeploy, "v1", swapped)
	if d1 == d2 {
		t.Fatalf("expected ComputePlanDigest to change when execution order changes (got identical %s)", d1)
	}
}

const (
	envLedgerPath = "/api/v1/environments/main/delivery/ledger"
	allLedgerPath = "/api/v1/system/delivery/ledger"
)

type ledgerFixture struct {
	t      *testing.T
	s      *app.Server
	db     *sql.DB
	h      http.Handler
	cookie *http.Cookie
	other  string
}

func (f *ledgerFixture) sql(q string, args ...any) {
	f.t.Helper()
	if _, err := f.db.ExecContext(f.t.Context(), q, args...); err != nil {
		f.t.Fatal(err)
	}
}
func (f *ledgerFixture) request(method, path string, body any, want int) *httptest.ResponseRecorder {
	f.t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		f.t.Fatal(err)
	}
	r := httptest.NewRequest(method, "https://example.invalid"+path, bytes.NewReader(raw))
	if f.cookie != nil {
		r.AddCookie(f.cookie)
	}
	w := httptest.NewRecorder()
	f.h.ServeHTTP(w, r)
	if w.Code != want {
		f.t.Fatalf("%s %s got %d want %d", method, strings.Split(path, "?")[0], w.Code, want)
	}
	return w
}

func setupLedger(t *testing.T) *ledgerFixture {
	t.Helper()
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	db := testkit.FreshDB(t, dsn)
	opts := app.Options{DSN: dsn, AdminPassword: "Isolated-Report-Test-27"}
	s, err := app.New(t.Context(), db, opts)
	if err != nil {
		t.Fatal(err)
	}
	f := &ledgerFixture{t: t, s: s, db: db, h: s.Handler(nil)}
	const api = httpx.APIV1Prefix
	login := f.request("POST", api+"/login", map[string]string{"username": "admin", "password": opts.AdminPassword}, 200)
	f.cookie = login.Result().Cookies()[0]
	create := f.request("POST", api+"/system/environments", map[string]string{"name": "other-ledger", "class": "staging"}, 201)
	var env struct{ ID string }
	if json.Unmarshal(create.Body.Bytes(), &env) != nil || env.ID == "" {
		t.Fatal("environment")
	}
	f.other = env.ID
	// Reports 221..002 deliberately share a timestamp down to the microsecond.
	f.sql(`INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status)
 SELECT 'project-'||lpad(i::text,3,'0'),'main',
 CASE WHEN i=1 THEN '末项工程-Last_100%' ELSE '工程-'||i END,
 CASE WHEN i=1 THEN 'EdgeProduct' ELSE 'Product' END,
 CASE WHEN i=1 THEN 'rollback' ELSE 'deploy' END,'accepted'
 FROM generate_series(1,221) i`)
	f.sql(`INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status)
 VALUES('project-other',$1,'另一环境工程','OtherProduct','upgrade','accepted')`, f.other)
	f.sql(`INSERT INTO delivery_acceptance_reports(id,project_id,environment_id,product,version,scenario,report_digest,plan_digest,accepted_at,accepted_by,snapshot_json)
 SELECT replace(id,'project-','report-'),id,environment_id,product,CASE WHEN id='project-001' THEN 'EdgeVersion' ELSE '2.0' END,
 scenario,repeat('e',64),repeat('b',64),
 CASE id WHEN 'project-other' THEN '2026-12-03T00:00:00Z'::timestamptz WHEN 'project-001' THEN '2026-12-01T00:00:00Z'::timestamptz ELSE '2026-12-02T00:00:00.123456Z'::timestamptz END,'ledgerFixture',
 CASE WHEN scenario='rollback' THEN '{"rollbackVersions":[{"version":"old-only"}]}'::jsonb ELSE '{}'::jsonb END
 FROM delivery_v2_projects WHERE id LIKE 'project-%'`)
	return f
}

func (f *ledgerFixture) read(label, path string, want int) []byte {
	f.t.Helper()
	raw := f.request(http.MethodGet, path, nil, want).Body.Bytes()
	if !json.Valid(raw) || bytes.Contains(raw, []byte("delivery_acceptance_reports")) || bytes.Contains(raw, []byte("pq:")) {
		f.t.Fatalf("invalid public reply %s", label)
	}
	return raw
}
func (f *ledgerFixture) page(label, path string) workflow.DeliveryLedgerPage {
	f.t.Helper()
	raw := f.read(label, path, 200)
	var p workflow.DeliveryLedgerPage
	if err := json.Unmarshal(raw, &p); err != nil || p.Items == nil {
		f.t.Fatalf("page %s: %v", label, err)
	}
	if p.NextCursor == "" && bytes.Contains(raw, []byte(`"nextCursor"`)) {
		f.t.Fatal("last page emitted cursor")
	}
	return p
}

func TestLedgerPagingPostgres(t *testing.T) {
	f := setupLedger(t)
	for _, route := range []struct {
		path, label string
		total       int
	}{{envLedgerPath, "env", 221}, {allLedgerPath, "all", 222}, {allLedgerPath + "?envId=main", "scoped", 221}} {
		path := route.path + "?"
		if strings.Contains(route.path, "?") {
			path = route.path + "&"
		}
		var ids []string
		cursor := ""
		for i := 0; i < 12; i++ {
			u := path + "limit=20"
			if cursor != "" {
				u += "&cursor=" + url.QueryEscape(cursor)
			}
			p := f.page(fmt.Sprintf("%s-%02d", route.label, i+1), u)
			if i < 11 && (len(p.Items) != 20 || p.NextCursor == "") {
				t.Fatal("missed page", i)
			}
			for _, row := range p.Items {
				ids = append(ids, row.ID)
				if row.EnvID != "main" && (route.path != allLedgerPath || row.EnvID != f.other || row.ID != "report-other") {
					t.Fatal("cross-environment row")
				}
			}
			cursor = p.NextCursor
		}
		if len(ids) != route.total || cursor != "" {
			t.Fatal("wrong total or nonterminal", len(ids))
		}
		for i := 0; i < 221; i++ {
			if ids[len(ids)-1-i] != fmt.Sprintf("report-%03d", i+1) {
				t.Fatal("unstable order", i)
			}
		}
		t.Logf("evidence %s rows %d pages 12 stable same-time boundary, no omissions or duplicates", route.label, len(ids))
	}
	first := f.page("first", envLedgerPath+"?limit=200")
	last := f.page("tail", envLedgerPath+"?limit=200&cursor="+first.NextCursor)
	if len(first.Items) != 200 || len(last.Items) != 21 || last.NextCursor != "" || last.Items[20].ID != "report-001" {
		t.Fatal("cap or tail")
	}
	for _, route := range []string{envLedgerPath, allLedgerPath} {
		for _, suffix := range []string{"", "?limit="} {
			if len(f.page("", route+suffix).Items) != 50 {
				t.Fatal("台账默认条数", route, suffix)
			}
		}
	}
	for i, q := range []string{"edgepRODUCt", "EDGEversion", "末项工程", " last_100% ", "%", "_"} {
		p := f.page(fmt.Sprintf("search-%d", i), envLedgerPath+"?q="+url.QueryEscape(q))
		if len(p.Items) != 1 || p.Items[0].ID != "report-001" || p.NextCursor != "" {
			t.Fatal("literal search", i)
		}
	}
	for _, route := range []string{envLedgerPath, allLedgerPath} {
		suffix := "?product=EdgeProduct&scenario=rollback&version=old-only&q=Last"
		if route == allLedgerPath {
			suffix += "&envId=main"
		}
		p := f.page("", route+suffix)
		if len(p.Items) != 1 || p.Items[0].ID != "report-001" || p.Items[0].Version != "EdgeVersion" {
			t.Fatal("rollback version filter")
		}
		if p := f.page("empty", route+"?q=old-only"); len(p.Items) != 0 || p.NextCursor != "" {
			t.Fatal("rollback snapshot text leaked into q")
		}
		if p := f.page("", route+"?product=Product&q=EdgeVersion"); len(p.Items) != 0 {
			t.Fatal("filter intersection")
		}
	}
	filtered := f.page("other", allLedgerPath+"?envId="+f.other)
	if len(filtered.Items) != 1 || filtered.Items[0].ID != "report-other" {
		t.Fatal("platform env filter")
	}
	f.read("env-scope", envLedgerPath+"?envId="+f.other+"&q=OtherProduct", 400)
	row := filtered.Items[0]
	var report workflow.AcceptanceReport
	raw := f.read("report", "/api/v1/environments/"+row.EnvID+"/delivery/projects/"+row.ProjectID+"/acceptance-report", 200)
	if json.Unmarshal(raw, &report) != nil || report.ID != row.ID || report.EnvID != row.EnvID || report.ProjectID != row.ProjectID || report.ReportDigest != row.ReportDigest {
		t.Fatal("wrong target report")
	}
	for _, suffix := range []string{"", "/plan", "/events", "/acceptance-report"} {
		f.read("wrong environment "+suffix, "/api/v1/environments/main/delivery/projects/"+row.ProjectID+suffix, 404)
	}
	t.Log("evidence limit 200 plus 21, default 50, literal product/version/project and wildcard characters, rollback exact version, bound report and wrong env 404")
}

func TestDeliveryListQueryPostgres(t *testing.T) {
	f := setupLedger(t)
	for _, route := range []string{envLedgerPath, allLedgerPath, candidatesPath} {
		if route != candidatesPath {
			f.read("ledger page", route+"?page=1", 400)
			f.read("ledger page size", route+"?pageSize=1", 400)
		}
		for _, suffix := range []string{"limit=0", "limit=201", "limit=bad", "limit=10&limit=1", "cursor=%zz", "q=%zz&cursor=abc", "page=0", "pageSize=201", "limit=10&page=2", "pageSize=10&cursor=x", "page=1&page=2", "before=abc", "wrong=x", "q=%FF", "scenario=%00"} {
			b := f.read("invalid", route+"?"+suffix, 400)
			if suffix == "cursor=%zz" && !bytes.Contains(b, []byte(`"field":"cursor"`)) {
				t.Fatal("游标错误位置")
			}
			if suffix == "q=%zz&cursor=abc" && !bytes.Contains(b, []byte(`"field":"q"`)) {
				t.Fatal("错误位置应指向检索词")
			}
		}
	}
}

func TestLedgerCursorPostgres(t *testing.T) {
	f := setupLedger(t)
	q := "?q=prod&limit=10"
	c := f.page("", envLedgerPath+q).NextCursor
	if c == "" {
		t.Fatal("no cursor")
	}
	for i, path := range []string{envLedgerPath + "?cursor=broken", envLedgerPath + "?cursor=" + c, envLedgerPath + q + "&version=2.0&cursor=" + c, envLedgerPath + q + "&scenario=deploy&cursor=" + c, envLedgerPath + q + "&cursor=" + c + "&cursor=" + c, allLedgerPath + q + "&envId=main&cursor=" + c, envLedgerPath + q + "&cursor=" + c + "x", envLedgerPath + "?cursor=%zz"} {
		raw := f.read(fmt.Sprintf("invalid-%d", i), path, 400)
		if !bytes.Contains(raw, []byte(`"field":"cursor"`)) {
			t.Fatal("cursor field", i)
		}
	}
	// A later acceptance may precede the boundary, without shifting existing pages.
	f.sql(`INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status) VALUES('new','main','new','Product','deploy','accepted');
 INSERT INTO delivery_acceptance_reports(id,project_id,environment_id,product,scenario,report_digest,snapshot_json,accepted_at)
 VALUES('new','new','main','Product','deploy','new','{}','2026-12-04T00:00:00Z')`)
	if p := f.page("", envLedgerPath+q+"&cursor="+c); len(p.Items) != 10 || p.Items[0].ID != "report-211" {
		t.Fatal("page shifted after new acceptance")
	}
	c = f.page("", allLedgerPath+"?limit=1").NextCursor
	f.read("", allLedgerPath+"?envId=main&cursor="+c, 400)
	f.read("", envLedgerPath+"?q=%00", 400)
	f.read("", envLedgerPath+"?q=one&q=two", 400)
	t.Log("evidence malformed, duplicate, changed scope and changed filters rejected")
	// Simulate a failing read in this isolated schema; no server exception text.
	f.sql("ALTER TABLE delivery_acceptance_reports RENAME TO ledgerFixture_unavailable")
	f.read("failure", envLedgerPath, 500)
}

func TestLedgerAccessPostgres(t *testing.T) {
	f := setupLedger(t)
	cursor := f.page("", allLedgerPath+"?limit=2").NextCursor
	f.sql("UPDATE iam_users SET is_admin=false WHERE id='initial-admin'")
	for _, level := range []string{"manage", "operate", "read"} {
		f.sql(`INSERT INTO iam_memberships(environment_id,user_id,level) VALUES('main','initial-admin',$1)
 ON CONFLICT(environment_id,user_id) DO UPDATE SET level=excluded.level`, level)
		f.read("forbidden", allLedgerPath+"?cursor="+cursor, 403)
		f.read("", allLedgerPath+"?envId=main", 403)
		if p := f.page("", envLedgerPath+"?q=EdgeVersion"); len(p.Items) != 1 || p.Items[0].EnvID != "main" {
			t.Fatal("environment access")
		}
	}
	f.sql("DELETE FROM iam_memberships WHERE user_id='initial-admin'")
	f.read("", envLedgerPath, 404)
	f.read("", "/api/v1/environments/"+f.other+"/delivery/projects/project-other/acceptance-report", 404)
	t.Log("evidence downgraded platform cursor 403; manage, operate and read environment-only; removed membership denied")
}

// 验收时间必填，签字时间可空。按真实表结构核对回滚版本和时间边界。
func TestLedgerNullPostgres(t *testing.T) {
	f := setupLedger(t)
	var mandatory bool
	if err := f.db.QueryRowContext(t.Context(), `SELECT attnotnull FROM pg_attribute WHERE attrelid='delivery_acceptance_reports'::regclass AND attname='accepted_at'`).Scan(&mandatory); err != nil || !mandatory {
		t.Fatalf("验收记录必须有时间: %v", err)
	}
	page := f.page("", envLedgerPath+"?product=EdgeProduct&version=old-only&scenario=rollback")
	if len(page.Items) != 1 || page.Items[0].ID != "report-001" || page.Items[0].AcceptedAt.IsZero() || page.Items[0].SignedAt != nil {
		t.Fatalf("未签字回滚报告的时间错误: %+v", page.Items)
	}
	// 同一现场的台账可汇总多个环境，本环境列表不能带入其他环境的验收结果。
	f.sql(`INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status) VALUES('remote',$1,'other','different','deploy','accepted')`, f.other)
	f.sql(`INSERT INTO delivery_acceptance_reports(id,project_id,environment_id,product,scenario,report_digest,snapshot_json) VALUES('remote','remote',$1,'different','deploy','digest','{}')`, f.other)
	if p := f.page("", envLedgerPath+"?product=different"); len(p.Items) != 0 {
		t.Fatal("台账关联了其他环境的工程")
	}
	if p := f.page("", allLedgerPath+"?product=different"); len(p.Items) != 1 || p.Items[0].EnvID != f.other || p.Items[0].ID != "remote" {
		t.Fatal("现场台账没有按原环境显示验收结果")
	}
}

const candidatesPath = "/api/v1/environments/main/delivery/projects"

func (f *ledgerFixture) candidates(label, path string) workflow.DeliveryProjectPage {
	f.t.Helper()
	raw := f.read(label, path, 200)
	var page workflow.DeliveryProjectPage
	if json.Unmarshal(raw, &page) != nil || page.Items == nil || page.NextCursor == "" && bytes.Contains(raw, []byte(`"nextCursor"`)) {
		f.t.Fatal("candidate page", label)
	}
	return page
}

func TestProjectStageSummaryPostgres(t *testing.T) {
	f := setupLedger(t)
	cases := []struct {
		scenario, step, status, label string
		number, total                 int
	}{
		{"deploy", "site_plan_params", "draft", "部署规划", 1, 4},
		{"deploy", "precheck", "planned", "计划与预检", 2, 4},
		{"upgrade", "verify", "verify_failed", "升级与调测", 3, 4},
		{"scaleOut", "deploy_run", "stopped", "执行与调测", 3, 4},
		{"dialingTest", "execute", "running", "服务调测", 2, 3},
		{"rollback", "precheck", "abandoned", "回滚前检查", 2, 4},
		{"deploy", "scene_confirm", "accepted", "验收", 4, 4},
		{"upgrade", "not-in-scenario", "failed", "", 0, 4},
	}
	for i, c := range cases {
		f.sql(`INSERT INTO delivery_v2_projects(id, environment_id, name, product, scenario, current_step, status)
     VALUES($1,'main','stage-check-' || $1,'demo',$2,$3,$4)`, fmt.Sprintf("stage-%d", i), c.scenario, c.step, c.status)
	}
	var page workflow.DeliveryProjectPage
	if err := json.Unmarshal(f.read("stage", candidatesPath+"?q=stage-check", http.StatusOK), &page); err != nil || len(page.Items) != len(cases) {
		t.Fatalf("summaries %d, %v", len(page.Items), err)
	}
	for i, c := range cases {
		id := fmt.Sprintf("stage-%d", i)
		j := slices.IndexFunc(page.Items, func(row workflow.DeliveryProjectItem) bool { return row.ID == id })
		if j < 0 {
			t.Fatalf("missing %s", id)
		}
		row := page.Items[j]
		if row.StageNumber != c.number || row.StageLabel != c.label || row.StageCount != c.total {
			t.Errorf("%s %s: got %d/%d %q, want %d/%d %q", c.scenario, c.step, row.StageNumber, row.StageCount, row.StageLabel, c.number, c.total, c.label)
		}
	}
}

func TestProjectListOmitsDetailPostgres(t *testing.T) {
	f := setupLedger(t)
	const path = candidatesPath + "?limit=200"
	f.sql(`UPDATE delivery_v2_projects SET target_version_id='version-1'`)
	before := f.read("summary", path, http.StatusOK)
	f.sql(`UPDATE delivery_v2_projects SET description=repeat('detail',128),
 selected_services=ARRAY['web','db'], force_reinstall_services=ARRAY['web'],
 plan_digest='plan', param_snapshot_id='snapshot'`)
	after := f.read("summary-after-change", path, http.StatusOK)
	t.Logf("200 project rows: %d bytes before adding detail, %d after", len(before), len(after))
	if !bytes.Equal(before, after) {
		t.Error("detail-only changes should not change project list rows")
	}
	var result struct {
		Items []map[string]json.RawMessage `json:"items"`
	}
	if err := json.Unmarshal(after, &result); err != nil || len(result.Items) != 200 {
		t.Fatal("expected 200 summaries", err)
	}
	row := result.Items[0]
	if string(row["targetVersionId"]) != `"version-1"` {
		t.Error("missing target version for precheck tasks")
	}
	for _, field := range []string{"pauseAfterServices", "selectedServices", "forceReinstallServices", "executionRunId", "verifyRunId", "paramSnapshotId", "planDigest", "planFrozen", "description", "finishedAt"} {
		if _, leaked := row[field]; leaked {
			t.Errorf("detail field on project list: %s", field)
		}
	}
	for _, field := range []string{"id", "envId", "name", "product", "scenario", "scenarioLabel", "stageCount", "stageNumber", "stageLabel", "targetVersion", "status", "currentStep", "readOnly", "createdAt", "createdBy", "updatedAt"} {
		if _, ok := row[field]; !ok {
			t.Errorf("missing project field: %s", field)
		}
	}
}

// 工程和台账只存产品编码。名称取指定版本的清单，没有指定时取最近引入的可用版本，能按名称搜到。
func TestProductNamePostgres(t *testing.T) {
	f := setupLedger(t)
	f.sql(`INSERT INTO delivery_product_versions(id,product,name,version,manifest_sha256,created_at,status) VALUES
 ('edge-old','EdgeProduct','旧名称','1.0','a','2026-01-01','ready'),
 ('edge-new','EdgeProduct','订单中心','2.0','b','2026-02-01','ready'),
 ('edge-wip','EdgeProduct','还在引入','3.0','c','2026-03-01','importing'),
 ('other-new','OtherProduct','别的产品','9.0','d','2026-04-01','ready')`)
	search := func(name string) {
		t.Helper()
		page := f.candidates("projects", candidatesPath+"?q="+url.QueryEscape(name))
		if len(page.Items) != 1 || page.Items[0].ID != "project-001" || page.Items[0].ProductName != name {
			t.Fatalf("search projects by %q: %+v", name, page.Items)
		}
	}
	search("订单中心")
	report := f.page("ledger", envLedgerPath+"?q="+url.QueryEscape("订单中心"))
	if len(report.Items) != 1 || report.Items[0].ID != "report-001" || report.Items[0].ProductName != "订单中心" {
		t.Fatalf("search ledger by product name: %+v", report.Items)
	}
	f.sql(`UPDATE delivery_v2_projects SET target_version_id='edge-old' WHERE id='project-001'`)
	search("旧名称")
	var detail workflow.Project
	raw := f.read("detail", candidatesPath+"/project-001", 200)
	if json.Unmarshal(raw, &detail) != nil || detail.Product != "EdgeProduct" || detail.ProductName != "旧名称" {
		t.Fatalf("project detail %q %q", detail.Product, detail.ProductName)
	}
	if page := f.candidates("no version", candidatesPath+"?q=project-002"); len(page.Items) != 1 || page.Items[0].ProductName != "" {
		t.Fatal("a product without an imported version must not borrow a name")
	}
}

func TestProjectOverviewPostgres(t *testing.T) {
	f := setupLedger(t)
	const path = "/api/v1/environments/main/delivery/project-overview"
	// 最近八个工程之外也有运行和停止的工程。更新时间相差一微秒，完全相同时按创建时间、编号稳定排序。
	f.sql(`UPDATE delivery_v2_projects SET
 status=CASE id WHEN 'project-002' THEN 'running' WHEN 'project-003' THEN 'verifying' WHEN 'project-004' THEN 'stopped' WHEN 'project-other' THEN 'running' ELSE 'accepted' END,
 created_at=CASE WHEN id='project-005' THEN '2026-11-01'::timestamptz ELSE '2026-10-01'::timestamptz END,
 updated_at=CASE id WHEN 'project-other' THEN '2026-12-31'::timestamptz WHEN 'project-001' THEN '2026-12-01T00:00:00.123457Z'::timestamptz ELSE '2026-12-01T00:00:00.123456Z'::timestamptz END`)
	raw := f.read("project overview", path, 200)
	var got workflow.DeliveryProjectOverview
	if err := json.Unmarshal(raw, &got); err != nil || got.Total != 221 || got.Active != 2 || got.Stopped != 1 || len(got.Items) != 8 {
		t.Fatalf("project totals or recent items: %s, %v", raw, err)
	}
	for i, id := range []string{"001", "005", "221", "220", "219", "218", "217", "216"} {
		row := got.Items[i]
		if row.ID != "project-"+id || row.EnvID != "main" || row.StageLabel == "" || row.StageNumber != row.StageCount || len(row.AllowedActions) > 0 {
			t.Fatalf("row %d: %+v", i, row)
		}
	}
	f.read("unfiltered", path+"?limit=1", 400)
	var empty struct{ ID string }
	resp := f.request("POST", "/api/v1/system/environments", map[string]any{"name": "empty-overview", "class": "staging"}, 201)
	if json.Unmarshal(resp.Body.Bytes(), &empty) != nil || empty.ID == "" {
		t.Fatal("empty environment")
	}
	emptyPath := "/api/v1/environments/" + empty.ID + "/delivery/project-overview"
	raw = f.read("empty", emptyPath, 200)
	if err := json.Unmarshal(raw, &got); err != nil || got.Items == nil || len(got.Items) != 0 || got.Total != 0 || got.Active != 0 || got.Stopped != 0 {
		t.Fatalf("empty summary: %s", raw)
	}
	f.sql(`UPDATE iam_users SET is_admin=false WHERE id='initial-admin';
 INSERT INTO iam_memberships(environment_id,user_id,level) VALUES('main','initial-admin','read') ON CONFLICT(environment_id,user_id) DO UPDATE SET level='read'`)
	f.read("read", path, 200)
	f.sql("DELETE FROM iam_memberships WHERE user_id='initial-admin' AND environment_id=$1", empty.ID)
	f.read("out of scope", emptyPath, 404)
}

func TestProjectInProgressPagesPostgres(t *testing.T) {
	f := setupLedger(t)
	f.sql(`UPDATE delivery_v2_projects SET scenario='deploy', status=CASE id
 WHEN 'project-002' THEN 'running' WHEN 'project-003' THEN 'verifying' WHEN 'project-004' THEN 'stopped'
 WHEN 'project-other' THEN 'running' ELSE 'accepted' END, created_at='2026-11-01'::timestamptz`)
	const active = candidatesPath + "?q=PrOjEcT-&scenario=deploy&status=in_progress&limit=1"
	first := f.candidates("running and verifying", active)
	if len(first.Items) != 1 || first.Items[0].ID != "project-003" || first.NextCursor == "" {
		t.Fatal("missing verification project or cursor", first)
	}
	second := f.candidates("next active", active+"&cursor="+first.NextCursor)
	if len(second.Items) != 1 || second.Items[0].ID != "project-002" || second.NextCursor != "" {
		t.Fatal("unexpected deployments", second)
	}
	f.read("changed status", candidatesPath+"?status=running&q=PrOjEcT-&scenario=deploy&limit=1&cursor="+first.NextCursor, 400)
	for _, filter := range []string{"status=running", "status=verifying", "status=stopped"} {
		page := f.candidates(filter, candidatesPath+"?"+filter)
		if len(page.Items) != 1 || "status="+page.Items[0].Status != filter {
			t.Fatal("status mismatch", filter, page)
		}
	}
}

func TestProjectNumberedPagesPostgres(t *testing.T) {
	f := setupLedger(t)
	f.sql(`UPDATE delivery_v2_projects SET scenario='deploy',status=CASE WHEN id<'project-101' THEN 'running' ELSE 'verifying' END,created_at='2026-11-01'::timestamptz`)
	type page struct {
		Items      []workflow.DeliveryProjectItem
		Total      *int
		NextCursor string
	}
	for _, tc := range []struct {
		query string
		total int
		first string
		size  int
	}{
		{"page=1", 221, "project-221", 20},
		{"page=3&pageSize=100", 221, "project-021", 21},
		{"page=2&pageSize=50&q=PROJECT-&scenario=deploy&status=in_progress", 221, "project-171", 50},
		{"page=2&pageSize=10&status=running", 100, "project-090", 10},
		{"pageSize=10&status=verifying", 121, "project-221", 10},
		{"page=6&pageSize=50", 221, "", 0},
		{"page=1&q=project-other", 0, "", 0},
	} {
		var got page
		body := f.read("numbered", candidatesPath+"?"+tc.query, 200)
		if err := json.Unmarshal(body, &got); err != nil || got.Total == nil || *got.Total != tc.total || got.Items == nil || len(got.Items) != tc.size || got.NextCursor != "" || tc.size > 0 && got.Items[0].ID != tc.first {
			t.Fatal("numbered project page", tc, err)
		}
	}
	if body := f.read("candidate cursor", candidatesPath+"?limit=2", 200); bytes.Contains(body, []byte(`"total"`)) || !bytes.Contains(body, []byte(`"nextCursor"`)) {
		t.Fatal("candidate page should use its cursor only")
	}
}

func TestProjectCandidatesPagingPostgres(t *testing.T) {
	f := setupLedger(t)
	f.sql(`UPDATE delivery_v2_projects SET created_at=CASE WHEN id='project-001' THEN '2026-12-01T00:00:00Z'::timestamptz ELSE '2026-12-02T00:00:00.123456Z'::timestamptz END,
 target_version=CASE WHEN id='project-001' THEN 'EdgeVersion' ELSE '2.0' END`)
	first := f.candidates("first", candidatesPath+"?limit=100")
	mid := f.candidates("middle", candidatesPath+"?limit=100&cursor="+first.NextCursor)
	last := f.candidates("last", candidatesPath+"?limit=100&cursor="+mid.NextCursor)
	if len(first.Items) != 100 || len(mid.Items) != 100 || len(last.Items) != 21 || last.NextCursor != "" {
		t.Fatal("page size")
	}
	all := append(append(first.Items, mid.Items...), last.Items...)
	for j, p := range all {
		if p.ID != fmt.Sprintf("project-%03d", 221-j) || p.EnvID != "main" {
			t.Fatal("order", j)
		}
	}
	if len(f.candidates("", candidatesPath).Items) != 50 {
		t.Fatal("工程默认条数")
	}
	for _, count := range []int{10, 50, 200} {
		uri := fmt.Sprintf("%s?limit=%d", candidatesPath, count)
		var got []workflow.DeliveryProjectItem
		cursor := ""
		for part := 0; part < 24; part++ {
			path := uri
			if part > 0 {
				path += "&cursor=" + cursor
			}
			page := f.candidates("", path)
			if part == 0 && len(page.Items) != count {
				t.Fatal("limit", count)
			}
			got = append(got, page.Items...)
			cursor = page.NextCursor
			if cursor == "" {
				break
			}
		}
		expected, _ := json.Marshal(all)
		actual, _ := json.Marshal(got)
		if !bytes.Equal(expected, actual) {
			t.Fatal("project summary mismatch", count)
		}
	}
	for j, q := range []string{"PROJECT-001", "末项工程", "EdgePRODUCT", "edgeversion", "%", "_", "Last_100%"} {
		p := f.candidates(fmt.Sprintf("search%d", j), candidatesPath+"?q="+url.QueryEscape(q))
		if len(p.Items) != 1 || p.Items[0].ID != "project-001" || p.NextCursor != "" {
			t.Fatal("literal", j)
		}
	}
	if len(f.candidates("empty", candidatesPath+"?q=project-other").Items) != 0 {
		t.Fatal("other")
	}
	if p := f.candidates("filtered", candidatesPath+"?status=accepted&scenario=rollback&q=edge"); len(p.Items) != 1 || p.Items[0].ID != "project-001" {
		t.Fatal("intersection")
	}
	for _, q := range []string{"?scenario=deploy&q=EdgeProduct", "?status=draft&q=project-001"} {
		if len(f.candidates("", candidatesPath+q).Items) != 0 {
			t.Fatal("filter")
		}
	}
	f.sql(`INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,created_at) VALUES ('late','main','new','Product','deploy','accepted','2026-12-03T00:00:00Z')`)
	if p := f.candidates("later", candidatesPath+"?limit=100&cursor="+first.NextCursor); p.Items[0].ID != "project-121" || p.NextCursor != mid.NextCursor {
		t.Fatal("boundary shifted")
	}
	t.Log("evidence 221 project summaries 10/50/100/200, seven literal searches, earlier insertion stable")
}

func TestProjectCandidatesScopePostgres(t *testing.T) {
	f := setupLedger(t)
	other := "/api/v1/environments/" + f.other + "/delivery/projects"
	if p := f.candidates("other", other); len(p.Items) != 1 || p.Items[0].ID != "project-other" {
		t.Fatal("other env")
	}
	c := f.candidates("", candidatesPath+"?limit=1").NextCursor
	for _, path := range []string{other + "?cursor=" + c, candidatesPath + "?cursor=bad", candidatesPath + "?status=accepted&cursor=" + c, candidatesPath + "?scenario=deploy&cursor=" + c, candidatesPath + "?q=project&cursor=" + c, candidatesPath + "?cursor=" + c + "&cursor=" + c, candidatesPath + "?cursor=" + f.page("", envLedgerPath+"?limit=1").NextCursor} {
		raw := f.read("invalid", path, 400)
		if !bytes.Contains(raw, []byte(`"field":"cursor"`)) {
			t.Fatal("error location")
		}
	}
	f.read("", candidatesPath+"?q=%00", 400)
	f.read("", candidatesPath+"?q=x&q=y", 400)
	f.sql(`UPDATE iam_users SET is_admin=false WHERE id='initial-admin';
 INSERT INTO iam_memberships(environment_id,user_id,level) VALUES('main','initial-admin','read') ON CONFLICT(environment_id,user_id) DO UPDATE SET level='read'`)
	f.read("", candidatesPath+"?cursor="+c, 200)
	f.sql("DELETE FROM iam_memberships WHERE user_id='initial-admin' AND environment_id=$1", f.other)
	f.read("", other, 404)
	f.sql(`INSERT INTO iam_users(id,username,name,password_hash) VALUES('reader2','reader2','reader2','fixture');
 INSERT INTO iam_memberships(environment_id,user_id,level) VALUES('main','reader2','read');
 UPDATE iam_sessions SET user_id='reader2' WHERE user_id='initial-admin'`)
	f.read("switched", candidatesPath+"?cursor="+c, 400)
	next := f.candidates("", candidatesPath+"?limit=1").NextCursor
	if next == "" || next == c {
		t.Fatal("subject")
	}
	f.sql("DELETE FROM iam_memberships WHERE user_id='reader2'")
	f.read("revoked", candidatesPath+"?cursor="+next, 404)
	f.sql(`INSERT INTO iam_memberships(environment_id,user_id,level) VALUES('main','reader2','read')`)
	f.read("", candidatesPath+"?cursor="+next, 200)
	f.sql("ALTER TABLE delivery_v2_projects RENAME TO unavailable_projects")
	f.read("failure", candidatesPath, 500)
	t.Log("evidence viewer, switched actor, changed environment, cursor, revoked membership and restoration")
}

// Exercise both a previously failed dependency and a dependency whose last
// target failed before its step status was recomputed in this transaction.
func TestBlockedPlanItemRecordsDependencyPostgres(t *testing.T) {
	f := setupLedger(t)
	ctx := t.Context()
	svc := f.s.Execution
	for _, phase := range []string{"failed", "running"} {
		t.Run(phase, func(t *testing.T) {
			run, err := svc.CreateRun(ctx, execution.CreateRunRequest{
				EnvID: "main", Kind: execution.KindDeliveryPlan, SourceRef: phase, ServiceName: "app", Name: "依赖校验", Actor: "admin",
				Steps: []execution.StepSpec{
					{Key: "boot", Name: "启动缓存", ExecutorType: "startStep"},
					{Key: "serve", Name: "启动应用", ExecutorType: "startStep", DependsOn: []string{"boot"}},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			f.sql(`INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,execution_run_id)
 VALUES ($1,'main',$1,'example','deploy','running',$2)`, phase, run.ID)
			targets := run.Steps[1].Targets
			if len(targets) != 1 || targets[0].TargetKind != execution.TargetExternal || targets[0].TargetKey != "control:serve" || targets[0].ServiceName != "app" {
				t.Fatal("下游执行目标与计划实例不一致")
			}
			f.sql(`INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_kind,target_key,action,execution_id,execution_step_id)
 VALUES($1,$1,'main','app','external','control:serve','install',$2,$3)`, phase, run.ID, run.Steps[1].ID)
			f.sql(`UPDATE exec_steps SET status=$2 WHERE id=$1`, run.Steps[0].ID, phase)
			f.sql(`UPDATE exec_targets SET status='failed', attempt_count=max_attempts WHERE step_id=$1`, run.Steps[0].ID)
			if _, err := svc.AdvanceRun(ctx, run.ID); err != nil {
				t.Fatal(err)
			}
			var status, reason string
			if err := f.db.QueryRowContext(ctx, `SELECT execution_status,last_error FROM delivery_v2_plan_items WHERE id=$1`, phase).Scan(&status, &reason); err != nil {
				t.Fatal(err)
			}
			if status != execution.StatusCancelled || !strings.Contains(reason, "启动缓存") || !strings.Contains(reason, "失败") {
				t.Fatalf("downstream plan status=%q reason=%q", status, reason)
			}
		})
	}
}

type d4RecordingExecutor struct {
	mu       sync.Mutex
	failSvcs map[string]bool
	wave     int
	order    []string
	waves    map[string]int
}

func d4Node(service string) string { return "node-" + service }

func (e *d4RecordingExecutor) Type() string       { return "d4Probe" }
func (e *d4RecordingExecutor) TargetsHosts() bool { return true }
func (e *d4RecordingExecutor) Descriptor() execution.ExecutorDescriptor {
	return execution.ExecutorDescriptor{Type: "d4Probe", DisplayName: "D4 顺序探针", Implemented: true, InternalOnly: true}
}
func (e *d4RecordingExecutor) IdempotencyKey(req execution.DispatchRequest) string {
	return execution.DefaultIdempotencyKey(req)
}
func (e *d4RecordingExecutor) Validate(_ context.Context, _ json.RawMessage) error { return nil }
func (e *d4RecordingExecutor) ExpandTargets(_ context.Context, req execution.ExpandRequest) ([]execution.TargetSpec, error) {
	var in struct {
		ServiceName string `json:"serviceName"`
	}
	_ = json.Unmarshal(req.StepInput, &in)
	return []execution.TargetSpec{{Kind: execution.TargetHost, Key: d4Node(in.ServiceName), ServiceName: in.ServiceName}}, nil
}
func (e *d4RecordingExecutor) Dispatch(_ context.Context, req execution.DispatchRequest) (execution.DispatchResult, error) {
	var in struct {
		ServiceName string `json:"serviceName"`
	}
	_ = json.Unmarshal(req.StepInput, &in)
	e.mu.Lock()
	e.order = append(e.order, in.ServiceName)
	e.waves[in.ServiceName] = e.wave
	shouldFail := e.failSvcs[in.ServiceName]
	e.mu.Unlock()
	if shouldFail {
		return execution.DispatchResult{Done: true, Status: execution.StatusFailed, Message: "模拟服务 " + in.ServiceName + " 失败"}, nil
	}
	return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Message: "ok"}, nil
}
func (e *d4RecordingExecutor) Query(_ context.Context, _ execution.QueryRequest) (execution.QueryResult, error) {
	return execution.QueryResult{Done: true, Status: execution.StatusSucceeded}, nil
}
func (e *d4RecordingExecutor) Cancel(_ context.Context, _ execution.CancelRequest) error { return nil }

// TestP520Item1D4TierBarrierM3ParallelFailureAndRollbackPostgres verifies P5-20 #1 (Decision D4)
// end-to-end against real PostgreSQL and the execution kernel:
//   - HTTP product version import rejects M1->M2, M2->M3, M1->M3 and cyclic dependsOn naming offending services;
//   - GroupPlanItemsForExecution preserves M1->M2->M3 barriers even when dependsOn is declared;
//   - M1 and M2 run sequentially and fail-fast;
//   - M3 runs in parallel after M2; failing one M3 service cancels ONLY its dependent M3 service
//     (recording predecessor name & failure reason on delivery_v2_plan_items) while unrelated M3 siblings SUCCEED;
//   - Rollback executes strictly reversed M3->M2->M1 with reversed intra-tier dependency order.
func TestP520Item1D4TierBarrierM3ParallelFailureAndRollbackPostgres(t *testing.T) {
	ctx := t.Context()
	h := sampleproduct.NewClusterHarness(t, 0)
	envID := h.EnvID

	// 1. HTTP product-version import rejects later-tier dependencies & cycles naming services.
	writeManifest := func(relDir, servicesJSON string) string {
		dir := filepath.Join(h.KitRoot, filepath.FromSlash(relDir))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		raw := fmt.Sprintf(`{"formatVersion":2,"product":"d4-http","version":"1.0.0","services":%s}`, servicesJSON)
		if err := os.WriteFile(filepath.Join(dir, "manifest-v2.json"), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		return filepath.ToSlash(filepath.Join(relDir, "manifest-v2.json"))
	}
	for _, tc := range []struct {
		dir, services, wantA, wantB string
	}{
		{"d4-bad-m1-m2", `[{"name":"db","tier":"M1","dependsOn":["auth"],"deployMode":"none"},{"name":"auth","tier":"M2","deployMode":"none"}]`, "db", "auth"},
		{"d4-bad-m2-m3", `[{"name":"auth","tier":"M2","dependsOn":["api"],"deployMode":"none"},{"name":"api","tier":"M3","deployMode":"none"}]`, "auth", "api"},
		{"d4-bad-m1-m3", `[{"name":"db","tier":"M1","dependsOn":["api"],"deployMode":"none"},{"name":"api","tier":"M3","deployMode":"none"}]`, "db", "api"},
		{"d4-bad-cycle", `[{"name":"svc-x","tier":"M3","dependsOn":["svc-y"],"deployMode":"none"},{"name":"svc-y","tier":"M3","dependsOn":["svc-x"],"deployMode":"none"}]`, "svc-x", "svc-y"},
	} {
		rel := writeManifest(tc.dir, tc.services)
		resp := h.DoRaw(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": rel}, nil)
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode < 400 || resp.StatusCode >= 500 || !strings.Contains(string(body), tc.wantA) || !strings.Contains(string(body), tc.wantB) {
			t.Fatalf("import %s: status=%d want 4xx naming %s & %s; body=%s", tc.dir, resp.StatusCode, tc.wantA, tc.wantB, string(body))
		}
	}

	// 2. Real PostgreSQL + execution kernel runs driven by version.OrderServices + GroupPlanItemsForExecution.
	services := []version.ServiceSpec{
		{Name: "m3-dep", Tier: "M3", DependsOn: []string{" m3-core "}},
		{Name: "m3-core", Tier: "M3", DependsOn: []string{"m2-auth"}},
		{Name: "m3-indep", Tier: "M3"},
		{Name: "m2-token", Tier: "M2", DependsOn: []string{"m2-auth"}},
		{Name: "m2-auth", Tier: "M2", DependsOn: []string{"m1-db"}},
		{Name: "m1-cfg", Tier: "M1", DependsOn: []string{"m1-db"}},
		{Name: "m1-db", Tier: "M1"},
	}

	product := version.ManifestV2{FormatVersion: 2, Product: "d4-prod", Version: "1.0.0", Services: services}
	for i := range services {
		services[i].DeployMode = "host"
		name := services[i].Name
		product.Scripts = append(product.Scripts, version.ScriptEntry{Name: name, Service: name, Type: "shell", Action: "install", Path: name + ".sh", SHA256: sampleproduct.Checksum("echo " + name)})
	}
	data, err := json.Marshal(product)
	if err != nil {
		t.Fatal(err)
	}
	m, _, _, err := version.ParseAndValidateManifestV2(data, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	services = m.Services

	runScenario := func(projID string, reverse bool, failSvcs map[string]bool) (*d4RecordingExecutor, map[string]string, map[string]string) {
		t.Helper()
		probe := &d4RecordingExecutor{failSvcs: failSvcs, waves: map[string]int{}}
		execSvc := h.Server.Execution
		execSvc.Registry.MustRegister(probe)

		ordered, err := version.OrderServices(services, reverse)
		if err != nil {
			t.Fatal(err)
		}
		items := make([]workflow.PlanItem, 0, len(ordered))
		for i, sv := range ordered {
			items = append(items, workflow.PlanItem{
				PlanInput: workflow.PlanInput{
					Seq:         i + 1,
					ServiceName: sv.Name,
					TargetKey:   d4Node(sv.Name),
					TargetKind:  execution.TargetHost,
					Action:      workflow.ActionInstall,
					ToVersionID: "v1",
					Tier:        sv.Tier,
					DependsOn:   sv.DependsOn,
				},
				ID:        store.UID(),
				ProjectID: projID,
				EnvID:     envID,
			})
		}
		groups := workflow.GroupPlanItemsForExecution(items, reverse)
		steps := make([]execution.StepSpec, 0, len(groups))
		for _, g := range groups {
			rawIn, _ := json.Marshal(map[string]any{"serviceName": g.ServiceName})
			steps = append(steps, execution.StepSpec{
				Key: g.StepKey, Name: g.ServiceName, ExecutorType: "d4Probe",
				DependsOn: g.DependsOn, Input: rawIn,
			})
		}
		run, err := execSvc.CreateRun(ctx, execution.CreateRunRequest{
			EnvID: envID, Kind: execution.KindDeliveryPlan, SourceRef: projID, Name: projID, Actor: "admin", Steps: steps,
		})
		if err != nil {
			t.Fatalf("%s CreateRun: %v", projID, err)
		}
		stepIDBySvc := map[string]string{}
		for _, st := range run.Steps {
			stepIDBySvc[st.Name] = st.ID
		}
		planExec(t, h.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,execution_run_id)
 VALUES($1,$2,$1,'d4-prod','deploy','running',$3)`, projID, envID, run.ID)
		h.BindReceiptSnapshot(projID)
		for _, it := range items {
			planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,seq,service_name,target_key,target_kind,action,tier,execution_id,execution_step_id,execution_status)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,'pending')`,
				it.ID, projID, envID, it.Seq, it.ServiceName, it.TargetKey, it.TargetKind, it.Action, it.Tier, run.ID, stepIDBySvc[it.ServiceName])
		}
		for pass := 1; pass <= 20; pass++ {
			probe.mu.Lock()
			probe.wave = pass
			probe.mu.Unlock()
			progressed, err := execSvc.AdvanceRun(ctx, run.ID)
			if err != nil {
				t.Fatalf("%s AdvanceRun pass %d: %v", projID, pass, err)
			}
			cur, err := execSvc.GetRun(ctx, envID, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			if execution.IsTerminalStatus(cur.Status) {
				break
			}
			if !progressed {
				t.Fatalf("%s stalled in status %s", projID, cur.Status)
			}
		}
		statusBySvc := map[string]string{}
		errBySvc := map[string]string{}
		rows, err := h.DB.QueryContext(ctx, `SELECT service_name, execution_status, coalesce(last_error,'') FROM delivery_v2_plan_items WHERE project_id=$1`, projID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		for rows.Next() {
			var svc, st, em string
			if err := rows.Scan(&svc, &st, &em); err != nil {
				t.Fatal(err)
			}
			statusBySvc[svc] = st
			errBySvc[svc] = em
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return probe, statusBySvc, errBySvc
	}

	// Case A: Forward 3-tier execution with M3 partial failure (m3-core fails -> ONLY m3-dep skipped, m3-indep SUCCEEDS).
	probeA, stA, errA := runScenario("d4-fwd-m3-fail", false, map[string]bool{"m3-core": true})
	if !(probeA.waves["m1-db"] < probeA.waves["m1-cfg"] &&
		probeA.waves["m1-cfg"] < probeA.waves["m2-auth"] &&
		probeA.waves["m2-auth"] < probeA.waves["m2-token"] &&
		probeA.waves["m2-token"] < probeA.waves["m3-core"] &&
		probeA.waves["m3-core"] == probeA.waves["m3-indep"]) {
		t.Fatalf("Case A wave violation: waves=%+v order=%v", probeA.waves, probeA.order)
	}
	if stA["m3-core"] != execution.StatusFailed || stA["m3-indep"] != execution.StatusSucceeded || stA["m3-dep"] != execution.StatusCancelled {
		t.Fatalf("Case A M3 isolation violation: statuses=%+v", stA)
	}
	if !strings.Contains(errA["m3-dep"], "m3-core") || !strings.Contains(errA["m3-dep"], "失败") {
		t.Fatalf("Case A dependent skip reason missing predecessor/cause: %q", errA["m3-dep"])
	}

	// Case B: M1 fail-fast cancels all subsequent M1/M2/M3 services.
	probeB, stB, _ := runScenario("d4-m1-failfast", false, map[string]bool{"m1-db": true})
	if len(probeB.order) != 1 || probeB.order[0] != "m1-db" {
		t.Fatalf("Case B M1 fail-fast expected only m1-db dispatched, got %v", probeB.order)
	}
	for _, svc := range []string{"m1-cfg", "m2-auth", "m2-token", "m3-core", "m3-dep", "m3-indep"} {
		if stB[svc] != execution.StatusCancelled {
			t.Fatalf("Case B expected %s cancelled, got %s", svc, stB[svc])
		}
	}

	// Case C: M2 fail-fast stops remaining M2 and all M3 services after M1 succeeded.
	probeC, stC, _ := runScenario("d4-m2-failfast", false, map[string]bool{"m2-auth": true})
	if slices.Contains(probeC.order, "m2-token") || slices.Contains(probeC.order, "m3-core") || slices.Contains(probeC.order, "m3-indep") {
		t.Fatalf("Case C M2 fail-fast dispatched downstream steps: %v", probeC.order)
	}
	if stC["m1-db"] != execution.StatusSucceeded || stC["m1-cfg"] != execution.StatusSucceeded || stC["m2-auth"] != execution.StatusFailed || stC["m2-token"] != execution.StatusCancelled || stC["m3-indep"] != execution.StatusCancelled {
		t.Fatalf("Case C unexpected statuses: %+v", stC)
	}

	// Case D: Rollback reverse order executes M3 (m3-dep & m3-indep parallel -> m3-core) -> M2 (m2-token -> m2-auth) -> M1 (m1-cfg -> m1-db).
	probeD, stD, _ := runScenario("d4-rollback-order", true, nil)
	if !(probeD.waves["m3-dep"] == probeD.waves["m3-indep"] &&
		probeD.waves["m3-dep"] < probeD.waves["m3-core"] &&
		probeD.waves["m3-core"] < probeD.waves["m2-token"] &&
		probeD.waves["m2-token"] < probeD.waves["m2-auth"] &&
		probeD.waves["m2-auth"] < probeD.waves["m1-cfg"] &&
		probeD.waves["m1-cfg"] < probeD.waves["m1-db"]) {
		t.Fatalf("Case D rollback wave order violation: waves=%+v order=%v", probeD.waves, probeD.order)
	}
	for svc, st := range stD {
		if st != execution.StatusSucceeded {
			t.Fatalf("Case D expected %s succeeded, got %s", svc, st)
		}
	}
}

func TestDeliveryProjectAndActionG05FieldErrorsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := "/api/v1/environments/" + h.EnvID + "/delivery/projects"

	decodeFields := func(t *testing.T, resp *http.Response, wantStatus int) map[string]string {
		t.Helper()
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != wantStatus {
			t.Fatalf("status=%d want %d body=%s", resp.StatusCode, wantStatus, string(raw))
		}
		var env struct {
			Error struct {
				Code    string `json:"code"`
				Details struct {
					Fields []httpx.FieldError `json:"fields"`
				} `json:"details"`
			} `json:"error"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			t.Fatalf("decode error envelope: %v (%s)", err, string(raw))
		}
		if wantStatus == http.StatusUnprocessableEntity && env.Error.Code != httpx.ErrCodeValidationFailed {
			t.Fatalf("code=%q want %q body=%s", env.Error.Code, httpx.ErrCodeValidationFailed, string(raw))
		}
		out := make(map[string]string, len(env.Error.Details.Fields))
		for _, f := range env.Error.Details.Fields {
			out[f.Field] = f.Message
		}
		return out
	}

	// 1. Deploy project missing both name and targetVersionId returns both fields in one 422 response.
	f1 := decodeFields(t, h.DoRaw(http.MethodPost, base, map[string]any{
		"name":     "",
		"scenario": workflow.ScenarioDeploy,
	}, nil), http.StatusUnprocessableEntity)
	if f1["name"] == "" || f1["targetVersionId"] == "" {
		t.Fatalf("expected name & targetVersionId fields, got %+v", f1)
	}

	// 2. Rollback project without product returns 422 on product.
	f2 := decodeFields(t, h.DoRaw(http.MethodPost, base, map[string]any{
		"name":     "rb-missing-product",
		"scenario": workflow.ScenarioRollback,
	}, nil), http.StatusUnprocessableEntity)
	if f2["product"] == "" {
		t.Fatalf("expected product field error, got %+v", f2)
	}

	// 3. Deploy project with non-existent targetVersionId returns 422 on targetVersionId.
	f3 := decodeFields(t, h.DoRaw(http.MethodPost, base, map[string]any{
		"name":            "deploy-missing-version",
		"scenario":        workflow.ScenarioDeploy,
		"targetVersionId": "ver-missing-1",
	}, nil), http.StatusUnprocessableEntity)
	if f3["targetVersionId"] == "" {
		t.Fatalf("expected targetVersionId field error, got %+v", f3)
	}

	for _, bad := range []string{
		`{"name":"one","name":"two","scenario":"rollback","product":"erp"}`,
		`{"name":"old","scenario":"rollback","product":"erp","targetVersion":"do-not-echo"}`,
		`{"name":"old","scenario":"rollback","product":"erp","currentStep":"do-not-echo"}`,
	} {
		decodeFields(t, h.DoRaw("POST", base, json.RawMessage(bad), nil), 422)
	}
	fields := decodeFields(t, h.DoRaw("POST", base, map[string]string{"name": "test", "scenario": "rollback", "product": "erp", "description": strings.Repeat("字", 501)}, nil), 422)
	if fields["description"] == "" {
		t.Fatal("missing description error")
	}
	// 4. skip / waive / confirm-removed with missing planItemId return 422 with details.fields on planItemId.
	var proj workflow.Project
	h.API(http.MethodPost, base, map[string]any{
		"name":     "g05-action-proj",
		"product":  "demo-prod",
		"scenario": workflow.ScenarioDialingTest,
	}, http.StatusCreated, &proj)
	for _, act := range []string{"skip", "waive", "confirm-removed"} {
		fa := decodeFields(t, h.DoRaw(http.MethodPost, base+"/"+proj.ID+"/actions/"+act, map[string]any{
			"reason": "测试缺项",
		}, nil), http.StatusUnprocessableEntity)
		if fa["planItemId"] == "" {
			t.Fatalf("action %s expected planItemId field error, got %+v", act, fa)
		}
	}
}

func TestP604ProjectPlanReportLedgerInventoryLinkagePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name

	artBody := "p604-linkage-artifact-v1\n"
	tplDoc := `{"version":"tpl-v2.3","steps":[{"type":"startStep"}]}`
	scBody := "#!/bin/sh\nset -eu\necho p604-install-ok\n"
	rel := sampleproduct.WriteManifest(t, h.KitRoot, "p604-link/1.2.0", map[string]any{
		"formatVersion": 2,
		"product":       "p604-link-prod",
		"name":          "同版本关联验收产品",
		"version":       "1.2.0",
		"parameters": []map[string]any{{
			"key": "APP_REGION", "scope": "environment", "type": "string", "required": true, "defaultValue": "ap-northeast",
		}},
		"artifactory": []map[string]any{
			{
				"id": "art-api", "type": "package", "name": "orders.tar.gz", "service_name": "orders-api", "version": "1.2.0",
				"path": "orders.tar.gz", "checksum_sha256": sampleproduct.Checksum(artBody), "size": len(artBody),
			},
			{
				"id": "art-tpl-orders-api", "type": "file", "name": "tpl-orders-api.json", "service_name": "orders-api", "version": "1.2.0",
				"path": "tpl-orders-api.json", "checksum_sha256": sampleproduct.Checksum(tplDoc), "size": len(tplDoc),
			},
		},
		"services": []map[string]any{{
			"name": "orders-api", "app": "p604-link-prod", "tier": "M2", "templateRef": "tpl-orders-api",
			"artifactRefs": []string{"art-api", "art-tpl-orders-api"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120,
			"failurePolicy": map[string]any{"retryCount": 0},
			"checks": []map[string]any{{
				"name": "orders-health", "kind": "script", "execution": "node", "target": "orders-install",
				"timeoutSeconds": 15, "intervalSeconds": 1, "startupWaitSeconds": 0,
			}},
		}},
		"scripts": []map[string]any{
			{
				"name": "orders-install", "service": "orders-api", "action": "install", "type": "shell",
				"path": "install.sh", "sha256": sampleproduct.Checksum(scBody),
			},
		},
	}, map[string]string{"orders.tar.gz": artBody, "tpl-orders-api.json": tplDoc, "install.sh": scBody})

	var ver version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": rel}, http.StatusCreated, &ver)

	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   "p604-link-prod",
		"versionId": ver.ID,
		"bindings": []map[string]any{{
			"serviceName": "orders-api", "hosts": []string{nodeName}, "replicas": 1,
		}},
		"parameters": []map[string]any{{
			"key": "APP_REGION", "scope": "environment", "value": "ap-northeast",
		}},
	}, http.StatusOK, nil)

	var pre site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": ver.ID}, http.StatusCreated, &pre)
	if !pre.GateSatisfied {
		t.Fatalf("expected precheck gate satisfied, got %+v", pre)
	}

	var proj workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "同版本关联工程", "product": "p604-link-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": ver.ID,
	}, http.StatusCreated, &proj)

	var plan workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/plan", map[string]any{}, http.StatusOK, &plan)
	if len(plan.Items) != 1 || plan.Items[0].TemplateVersion != "tpl-v2.3" || plan.Items[0].ArtifactDigest == "" {
		t.Fatalf("expected plan item with templateVersion=tpl-v2.3 and artifactDigest, got %+v", plan.Items)
	}

	// Execute via kernel + real agent, then verify and accept.
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &proj)
	proj = waitProjectSettled(t, h, proj.ID, 30*time.Second)
	if proj.Status != workflow.StatusPendingVerification || proj.ExecutionRunID == "" {
		t.Fatalf("expected pending_verification with executionRunId, got status=%s run=%q", proj.Status, proj.ExecutionRunID)
	}
	proj = verifyAndWaitSettled(t, h, proj.ID, 30*time.Second)
	if proj.Summary == nil || !proj.Summary.CanAccept {
		t.Fatalf("expected CanAccept=true after verify, got %+v", proj.Summary)
	}

	var report workflow.AcceptanceReport
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/accept", map[string]any{}, http.StatusOK, &report)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/acceptance-report/signoff", map[string]any{
		"signedBy": "验收人甲", "signoffNote": "全链路关联核对通过",
	}, http.StatusOK, &report)

	// 1. Project list populates acceptanceReportId matching report.ID.
	var listResp workflow.DeliveryProjectPage
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/projects", nil, http.StatusOK, &listResp)
	var listed *workflow.DeliveryProjectItem
	for i := range listResp.Items {
		if listResp.Items[i].ID == proj.ID {
			listed = &listResp.Items[i]
			break
		}
	}
	if listed == nil || listed.AcceptanceReportID != report.ID {
		t.Fatalf("expected projects list to populate acceptanceReportId=%q, got %+v", report.ID, listed)
	}

	// 2. Acceptance report snapshot, XLSX, and PDF carry exact same-version templateVersion, artifactDigest, executionId.
	if report.PlanDigest != plan.PlanDigest || report.ManifestDigest != ver.ManifestSHA256 || len(report.Snapshot.Items) != 1 {
		t.Fatalf("report digest/items mismatch: %+v", report)
	}
	snapItem := report.Snapshot.Items[0]
	if snapItem.TemplateVersion != "tpl-v2.3" || snapItem.ExecutionID != proj.ExecutionRunID || snapItem.ArtifactDigest != plan.Items[0].ArtifactDigest {
		t.Fatalf("snapshot item linkage mismatch: %+v", snapItem)
	}

	xlsxResp := h.DoRaw(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/acceptance-report?format=xlsx", nil, nil)
	xlsxRaw, _ := io.ReadAll(xlsxResp.Body)
	_ = xlsxResp.Body.Close()
	if xlsxResp.StatusCode != http.StatusOK {
		t.Fatalf("xlsx export status=%d", xlsxResp.StatusCode)
	}
	wb, err := excelize.OpenReader(bytes.NewReader(xlsxRaw))
	if err != nil {
		t.Fatalf("open xlsx: %v", err)
	}
	defer wb.Close()
	itemRows, err := wb.GetRows("服务部署与检查明细")
	if err != nil || len(itemRows) < 2 {
		t.Fatalf("read xlsx detail sheet: err=%v rows=%v", err, itemRows)
	}
	joinedXLSX := strings.Join(itemRows[1], "|")
	if !strings.Contains(joinedXLSX, "tpl-v2.3") || !strings.Contains(joinedXLSX, proj.ExecutionRunID) || !strings.Contains(joinedXLSX, plan.Items[0].ArtifactDigest) {
		t.Fatalf("xlsx missing linkage fields: %s", joinedXLSX)
	}

	pdfResp := h.DoRaw(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/acceptance-report?format=pdf", nil, nil)
	pdfRaw, _ := io.ReadAll(pdfResp.Body)
	_ = pdfResp.Body.Close()
	if pdfResp.StatusCode != http.StatusOK || !bytes.Contains(pdfRaw, []byte(pdfHex("模板版本 tpl-v2.3"))) || !bytes.Contains(pdfRaw, []byte(pdfHex("执行编号 "+proj.ExecutionRunID))) {
		t.Fatalf("pdf missing linkage fields (status=%d)", pdfResp.StatusCode)
	}

	// 3. Env ledger & platform ledger carry exact matching report id, planDigest, reportDigest, signedBy.
	for _, ledgerPath := range []string{
		"/api/v1/environments/" + h.EnvID + "/delivery/ledger",
		"/api/v1/system/delivery/ledger?product=p604-link-prod",
	} {
		var lResp struct {
			Items []workflow.LedgerEntry `json:"items"`
		}
		h.API(http.MethodGet, ledgerPath, nil, http.StatusOK, &lResp)
		if len(lResp.Items) != 1 || lResp.Items[0].ID != report.ID || lResp.Items[0].PlanDigest != plan.PlanDigest ||
			lResp.Items[0].ReportDigest != report.ReportDigest || lResp.Items[0].SignedBy != "验收人甲" {
			t.Fatalf("ledger %s linkage mismatch: %+v", ledgerPath, lResp.Items)
		}
	}

	// 4. Live inventory records exact same version, versionId, templateRef, templateVersion, artifactDigest,
	// paramSnapshotDigest, lastExecutionId, and lastCheckStatus='passed' with timestamp.
	var invResp struct {
		Items []site.LiveInventoryEntry `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory?product=p604-link-prod", nil, http.StatusOK, &invResp)
	if len(invResp.Items) != 1 {
		t.Fatalf("expected 1 live inventory entry, got %+v", invResp.Items)
	}
	inv := invResp.Items[0]
	if inv.ServiceName != "orders-api" || inv.TargetKey != nodeName ||
		inv.Version != "1.2.0" || inv.VersionID != ver.ID ||
		inv.TemplateRef != "tpl-orders-api" || inv.TemplateVersion != "tpl-v2.3" ||
		inv.ArtifactDigest != plan.Items[0].ArtifactDigest ||
		inv.ParamSnapshotDigest == "" ||
		inv.LastExecutionID != proj.ExecutionRunID ||
		inv.LastCheckStatus != "passed" || inv.LastCheckAt == nil {
		t.Fatalf("live inventory linkage mismatch: %+v", inv)
	}

	// 5. Host execution record referenced by lastExecutionId / snapshot item is directly readable via /executions/{id}.
	var runResp struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Steps  []struct {
			Targets []struct {
				TargetKey string `json:"targetKey"`
				Status    string `json:"status"`
			} `json:"targets"`
		} `json:"steps"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/executions/"+inv.LastExecutionID, nil, http.StatusOK, &runResp)
	if runResp.ID != proj.ExecutionRunID || runResp.Status != execution.StatusSucceeded {
		t.Fatalf("linked execution run mismatch: %+v", runResp)
	}
	foundHostTarget := false
	for _, st := range runResp.Steps {
		for _, tg := range st.Targets {
			if tg.TargetKey == nodeName && tg.Status == execution.StatusSucceeded {
				foundHostTarget = true
			}
		}
	}
	if !foundHostTarget {
		t.Fatalf("linked execution run missing succeeded host target %q: %+v", nodeName, runResp)
	}
}

func TestP604ReportExportKeepsExecutionAndBothDigests(t *testing.T) {
	item := workflow.PlanItem{
		PlanInput: workflow.PlanInput{
			Seq:         1,
			ServiceName: "sample-orders",
			TargetKey:   strings.Repeat("node", 12), Port: 8211,
			ArtifactDigest: strings.Repeat("c", 64),
			RenderDigest:   strings.Repeat("e", 64),
		},
		TemplateVersion: "tpl-2.1.0",
		ExecutionID:     strings.Repeat("ab", 16),
	}
	signedAt := time.Date(2026, 12, 22, 15, 41, 9, 0, time.FixedZone("UTC+8", 8*3600))
	r := workflow.AcceptanceReport{
		Snapshot: workflow.AcceptanceSnapshot{Items: []workflow.PlanItem{item}},
		SignedBy: "客户甲", SignedAt: &signedAt,
		SignoffNote: "完成回归\n" + strings.Repeat("核对一致", 90) + "\n第二天复查",
	}
	pdf := string(workflow.RenderReportPDF(r))
	// D-18: report text is written as UCS-2 hex, so decode each line to check
	// its content and its printed width.
	var text strings.Builder
	for _, row := range strings.Split(pdf, "\n") {
		h, ok := strings.CutSuffix(row, "> Tj T*")
		if !ok || !strings.HasPrefix(h, "<") {
			continue
		}
		var line strings.Builder
		for i := 1; i+4 <= len(h); i += 4 {
			var c rune
			if _, err := fmt.Sscanf(h[i:i+4], "%04X", &c); err != nil {
				t.Fatalf("bad PDF text %q", h)
			}
			line.WriteRune(c)
		}
		if n := workflow.ReportPDFUnits(line.String()); n > workflow.ReportPDFLineUnits {
			t.Errorf("PDF report line exceeds printable area: %d units", n)
		}
		text.WriteString(line.String())
	}
	const utc = "2026-12-22T07:41:09Z"
	for _, val := range []string{
		"实例端口 8211", "执行编号 " + item.ExecutionID, "模板版本 " + item.TemplateVersion, item.ArtifactDigest, item.RenderDigest,
		"客户签收人：" + r.SignedBy, "签收时间：" + utc, "签收备注：" + strings.ReplaceAll(r.SignoffNote, "\n", ""),
	} {
		if !strings.Contains(text.String(), val) {
			t.Errorf("PDF missing %.45q", val)
		}
	}
	raw, err := workflow.RenderReportXLSX(r)
	if err != nil {
		t.Fatal(err)
	}
	book, err := excelize.OpenReader(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer book.Close()
	overview, err := book.GetRows("交付总览")
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"客户签收人": r.SignedBy, "签收时间": utc, "签收备注": r.SignoffNote} {
		i := slices.IndexFunc(overview, func(row []string) bool { return len(row) > 0 && row[0] == name })
		if i < 0 || len(overview[i]) < 2 || overview[i][1] != want {
			t.Errorf("%s missing or mismatched", name)
		}
	}
	rows, err := book.GetRows("服务部署与检查明细")
	if err != nil || len(rows) < 2 {
		t.Fatalf("detail sheet: %v", err)
	}
	for name, want := range map[string]string{"实例端口": "8211", "制品摘要": item.ArtifactDigest, "渲染摘要": item.RenderDigest, "执行编号": item.ExecutionID} {
		i := slices.Index(rows[0], name)
		if i < 0 || i >= len(rows[1]) || rows[1][i] != want {
			t.Errorf("%s missing or mismatched", name)
		}
	}
}

// D-18: the acceptance report PDF carries Chinese text through the standard
// STSong-Light font instead of turning it into question marks.
func TestAcceptanceReportPDFKeepsChinese(t *testing.T) {
	r := workflow.AcceptanceReport{ID: "rpt-1", ProjectID: "p-1", EnvID: "main", Executor: "张三", AcceptedBy: "李四", AcceptedAt: time.Now()}
	r.Snapshot.ProjectName = "订单服务升级"
	pdf := string(workflow.RenderReportPDF(r))
	hex := pdfHex
	for _, want := range []string{"/STSong-Light", "/UniGB-UCS2-H", "/ToUnicode", hex("订单服务升级"), hex("执行人：张三")} {
		if !strings.Contains(pdf, want) {
			t.Fatalf("PDF lacks %q", want)
		}
	}
	if strings.Contains(pdf, "????") {
		t.Fatal("Chinese text was replaced with question marks")
	}
}

// pdfHex encodes text the way RenderReportPDF writes it: UCS-2 code units as
// upper-case hex, so tests can look for report text inside the PDF bytes.
func pdfHex(s string) string {
	var b strings.Builder
	for _, c := range s {
		fmt.Fprintf(&b, "%04X", c)
	}
	return b.String()
}

// 同一个服务不同版本的前置条件可能不同。反向边必须恰好对应正向的依赖项。
func TestDeliveryGroupDependencies(t *testing.T) {
	item := func(svc, version, name string, deps ...string) workflow.PlanItem {
		return workflow.PlanItem{PlanInput: workflow.PlanInput{ServiceName: svc, Tier: "M3", TargetKey: name, Action: workflow.ActionInstall, ToVersionID: version, DependsOn: deps}}
	}
	items := []workflow.PlanItem{item("web", "v1", "node-1", "db"), item("web", "v2", "node-2", "queue"), item("db", "v1", "db-1"), item("queue", "v1", "queue-1"), item("web", "v1", "node-3", "db")}
	for _, reverse := range []bool{false, true} {
		groups := workflow.GroupPlanItemsForExecution(items, reverse)
		if len(groups) != 4 || len(groups[0].Items) != 2 || groups[0].Items[1].TargetKey != "node-3" {
			t.Fatal("unexpected grouping or target order")
		}
		for i, g := range groups {
			var want []string
			if reverse && i >= 2 {
				want = []string{groups[i-2].StepKey}
			}
			if !reverse && i < 2 {
				want = []string{groups[i+2].StepKey}
			}
			if got := g.DependsOn; !slices.Equal(got, want) {
				t.Errorf("reverse=%t step=%s depends on %q, want %q", reverse, g.StepKey, got, want)
			}
		}
	}
}

func BenchmarkDeliveryExecutionGroups(b *testing.B) {
	for _, n := range []int{1, 100, 1000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			items := make([]workflow.PlanItem, n)
			for i := range items {
				items[i].ServiceName = fmt.Sprintf("service-%d", i%10)
				items[i].TargetKey = fmt.Sprintf("host-%d", i)
				items[i].ToVersionID = "v1"
				items[i].Tier = "M3"
				items[i].Action = workflow.ActionInstall
			}
			b.ReportAllocs()
			for b.Loop() {
				if groups := workflow.GroupPlanItemsForExecution(items, false); len(groups) != min(n, 10) {
					b.Fatal("group count")
				}
			}
		})
	}
}
