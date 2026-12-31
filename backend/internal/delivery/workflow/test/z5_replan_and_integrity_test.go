package workflow_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/ops/jobsapi"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"

	"github.com/lib/pq"
)

// TestZ5ZeroApprovalDeliveryReplanAndAgentDigestIntegrityPostgres verifies all 任务书 Z5 criteria:
//  1. Scenario ① runs end-to-end (import -> plan -> precheck -> generate plan -> start) with ZERO
//     script or plan approval calls; precheck has NO scripts_approved item; plan freezes atomically on start.
//  2. Version upgrade (1.1.0 with changed script digest) auto-registers the new script and executes cleanly.
//  3. Regenerating the plan (POST .../plan) after partial success + failure preserves succeeded items as
//     history, discards failed/pending items, regenerates remaining items from live site plan, unfreezes
//     the plan back to "planned", and records audit delivery.plan.replan.
//  4. A registration changed after admission cannot be dispatched.
func TestZ5ZeroApprovalDeliveryReplanAndAgentDigestIntegrityPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 2)
	h.AllowLocalOutbound()

	// 1. Import 1.0.0 & run Scenario ① with ZERO approval actions.
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var v100 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"sourcePath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &v100)

	checkRegistration := func(want int) {
		t.Helper()
		var n int
		if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action='script.register.from_version'`, h.EnvID).Scan(&n); err != nil || n != want {
			t.Fatalf("script registrations = %d, want %d: %v", n, want, err)
		}
	}
	checkRegistration(0)

	jdbcURL, pgUser, pgPass, _ := h.RegisterSampleERP()
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": v100.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
			{"serviceName": "auth-svc", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
			{"serviceName": "order-api", "hosts": []string{h.Agents[1].Name}, "replicas": 1},
			{"serviceName": "report-worker", "hosts": []string{h.Agents[1].Name}, "replicas": 1},
		},
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": jdbcURL},
			{"key": "DB_USERNAME", "scope": "environment", "value": pgUser},
			{"key": "DB_PASSWORD", "scope": "environment", "value": pgPass, "sensitive": true},
			{"key": "SERVICE_PORT_BASE", "scope": "environment", "value": "18080"},
		},
	}, http.StatusOK, nil)

	// Precheck passes with ZERO scripts_approved items.
	var pre1 site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v100.ID}, http.StatusCreated, &pre1)
	if !pre1.GateSatisfied {
		t.Fatalf("expected precheck passed without any script approval, got %+v", pre1)
	}
	for _, it := range pre1.Items {
		if it.Category == "scripts_approved" {
			t.Fatalf("Z5: precheck must not emit scripts_approved item: %+v", it)
		}
	}

	var proj1 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":            "z5-zero-approval-deploy",
		"product":         sampleproduct.ProductCode,
		"scenario":        workflow.ScenarioDeploy,
		"targetVersionId": v100.ID,
	}, http.StatusCreated, &proj1)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	checkRegistration(1)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &proj1)
	if !proj1.PlanFrozen || proj1.PlanDigest == "" {
		t.Fatalf("Z5: expected plan frozen atomically on StartExecution, got frozen=%v digest=%q", proj1.PlanFrozen, proj1.PlanDigest)
	}
	settled1 := waitProjectSettled(t, h, proj1.ID, 30*time.Second)
	if settled1.Status != workflow.StatusPendingVerification || settled1.Summary == nil || settled1.Summary.SucceededItems != 5 {
		t.Fatalf("Z5: expected all 5 services deployed without approval, got status=%s summary=%+v", settled1.Status, settled1.Summary)
	}

	// 2. Test regenerating the plan (POST .../plan):
	// Create a project, simulate partial success (db-init & cfg-core succeeded) + failure (auth-svc failed),
	// update site plan to move order-api from Agents[1] to Agents[0], call replan -> succeeded items preserved,
	// failed/pending items regenerated from updated site plan, plan unfrozen (status='planned')!
	var projReplan workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":            "z5-replan-test",
		"product":         sampleproduct.ProductCode,
		"scenario":        workflow.ScenarioDeploy,
		"targetVersionId": v100.ID,
	}, http.StatusCreated, &projReplan)
	var origPlan workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projReplan.ID+"/plan", map[string]any{}, http.StatusOK, &origPlan)
	if len(origPlan.Items) < 3 {
		t.Fatalf("expected >=3 plan items, got %d", len(origPlan.Items))
	}
	// Mark first two items succeeded and third item failed, project status=failed & frozen.
	keptID1, keptID2 := origPlan.Items[0].ID, origPlan.Items[1].ID
	failedID := origPlan.Items[2].ID
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_projects SET status='failed', plan_frozen=true WHERE id=$1`, projReplan.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_plan_items SET execution_status='succeeded' WHERE id IN ($1,$2)`, keptID1, keptID2); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_plan_items SET execution_status='failed', last_error='simulated failure' WHERE id=$1`, failedID); err != nil {
		t.Fatal(err)
	}

	// Update site plan: move report-worker onto Agents[0] before replanning.
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": v100.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
			{"serviceName": "auth-svc", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
			{"serviceName": "order-api", "hosts": []string{h.Agents[1].Name}, "replicas": 1},
			{"serviceName": "report-worker", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
		},
	}, http.StatusOK, nil)

	var replanned workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projReplan.ID+"/plan", reviewedPlan(t, h, projReplan.ID), http.StatusOK, &replanned)
	if replanned.Frozen {
		t.Fatalf("Z5: expected replanned project to be unfrozen (frozen=false)")
	}
	var keptFound1, keptFound2, failedStillPresent, movedWorker bool
	for _, it := range replanned.Items {
		if it.ID == keptID1 && it.ExecutionStatus == "succeeded" {
			keptFound1 = true
		}
		if it.ID == keptID2 && it.ExecutionStatus == "succeeded" {
			keptFound2 = true
		}
		if it.ID == failedID {
			failedStillPresent = true
		}
		if it.ServiceName == "report-worker" && it.TargetKey == h.Agents[0].Name && it.ExecutionStatus == "pending" {
			movedWorker = true
		}
	}
	if !keptFound1 || !keptFound2 || failedStillPresent || !movedWorker {
		t.Fatalf("Z5 replan mismatch: kept1=%v kept2=%v failedStillPresent=%v movedWorker=%v items=%+v",
			keptFound1, keptFound2, failedStillPresent, movedWorker, replanned.Items)
	}
	var replanAudit int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action='delivery.plan.replan' AND resource_id=$2`, h.EnvID, projReplan.ID).Scan(&replanAudit); err != nil || replanAudit != 1 {
		t.Fatalf("Z5: expected 1 delivery.plan.replan audit, got count=%d err=%v", replanAudit, err)
	}

	// 3. Import 1.1.0 (changed order-api script digest) & upgrade with ZERO approval actions!
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.1.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var v110 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"sourcePath": "1.1.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &v110)

	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": v110.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "hosts": []string{h.Agents[0].Name}, "replicas": 1, "spec": map[string]string{"cpu": "1", "memory": "512Mi"}},
			{"serviceName": "auth-svc", "hosts": []string{h.Agents[0].Name}, "replicas": 1, "spec": map[string]string{"cpu": "2", "memory": "2Gi"}},
			{"serviceName": "order-api", "hosts": []string{h.Agents[1].Name}, "replicas": 1, "spec": map[string]string{"cpu": "2", "memory": "4Gi"}},
			{"serviceName": "report-worker", "hosts": []string{h.Agents[1].Name}, "replicas": 1, "spec": map[string]string{"cpu": "2", "memory": "4Gi"}},
		},
		"parameters": []map[string]any{
			{"key": "ORDER_RATE_LIMIT", "scope": "service", "service": "order-api", "value": "300"},
		},
	}, http.StatusOK, nil)
	var pre2 site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v110.ID}, http.StatusCreated, &pre2)
	if !pre2.GateSatisfied {
		t.Fatalf("expected 1.1.0 precheck passed without approval, got %+v", pre2)
	}

	var projUpg workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":            "z5-upgrade-1.1.0",
		"product":         sampleproduct.ProductCode,
		"scenario":        workflow.ScenarioUpgrade,
		"targetVersionId": v110.ID,
	}, http.StatusCreated, &projUpg)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projUpg.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projUpg.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	settledUpg := waitProjectSettled(t, h, projUpg.ID, 30*time.Second)
	if settledUpg.Status != workflow.StatusPendingVerification {
		t.Fatalf("Z5: expected 1.1.0 upgrade with changed script digest to succeed, got %s summary=%+v", settledUpg.Status, settledUpg.Summary)
	}

	// 4. The selected registration is verified at admission and again on dispatch.
	// Product deployments can declare connection credentials. Use an ordinary
	// registered operation for the text-only command contract.
	sc := version.ScriptEntry{Name: "z5-standalone", Type: "shell", Content: "#!/bin/sh\necho z5-standalone\n"}
	cfgDigest := agentproto.ScriptContentDigest(sc.Content)
	user := sampleproduct.CurrentOSUser(t)
	ids := h.RegisterApproveAndSyncScripts([]version.ScriptEntry{sc}, user)
	req := jobsapi.OpsCommandRequest{Name: "z5-registration-change", Hosts: []string{h.Agents[0].Name}, ScriptID: ids[sc.Name], ScriptName: sc.Name, ScriptType: sc.Type, ExecuteUser: user, ScriptDigest: cfgDigest}
	ack := h.SubmitCommand("z5-check", req)
	cachePath := filepath.Join(h.Agents[0].RootDir, "script-registry.signed.json")
	rawCache, rerr := os.ReadFile(cachePath)
	if rerr != nil || !strings.Contains(string(rawCache), cfgDigest) {
		t.Fatalf("expected Agent local signed cache at %s containing %s, err=%v", cachePath, cfgDigest, rerr)
	}
	// Corrupt the cached script digest in Agent's local signed-script cache on disk.
	tamperedCache := strings.Replace(string(rawCache), cfgDigest, strings.Repeat("f", 64), 1)
	if err := os.WriteFile(cachePath, []byte(tamperedCache), 0o600); err != nil {
		t.Fatal(err)
	}
	// Also tamper content in env ops_scripts without updating sha256 so the server skips it when re-signing.
	if _, err := h.DB.ExecContext(ctx, `UPDATE ops_scripts SET content = content || E'\n# tampered' WHERE environment_id=$1 AND lower(sha256)=$2`, h.EnvID, cfgDigest); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `UPDATE ops_script_registry_meta SET revision = revision + 1, updated_at = now()`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)

	if done := h.WaitJob(ack.ID); done.Status != execution.StatusFailed {
		t.Fatalf("stale registration dispatched: status=%s", done.Status)
	}
	resp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/commands", req, map[string]string{httpx.IdempotencyKeyHeader: "z5-after-change"})
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("stale registration accepted: HTTP %d", resp.StatusCode)
	}
}

type wfFieldErrEnvelope struct {
	Error struct {
		Code    string `json:"code"`
		Message string `json:"message"`
		Details struct {
			Fields []httpx.FieldError `json:"fields"`
		} `json:"details"`
	} `json:"error"`
}

func doWFRequest(t *testing.T, h *sampleproduct.ClusterHarness, method, path string, payload any, wantStatus int) []byte {
	t.Helper()
	resp := h.DoRaw(method, path, payload, nil)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	if resp.StatusCode != wantStatus {
		t.Fatalf("%s %s status=%d, want %d; body=%s", method, path, resp.StatusCode, wantStatus, string(raw))
	}
	return raw
}

func assertWFFieldErrors(t *testing.T, raw []byte, noEcho string, wantFields ...string) {
	t.Helper()
	if noEcho != "" && strings.Contains(string(raw), noEcho) {
		t.Fatalf("422 body echoed forbidden raw value %q: %s", noEcho, string(raw))
	}
	var env wfFieldErrEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal 422 envelope: %v; body=%s", err, string(raw))
	}
	if env.Error.Code != httpx.ErrCodeValidationFailed || len(env.Error.Details.Fields) == 0 {
		t.Fatalf("expected VALIDATION_FAILED with details.fields, got %s", string(raw))
	}
	got := make([]string, 0, len(env.Error.Details.Fields))
	for _, f := range env.Error.Details.Fields {
		if strings.TrimSpace(f.Message) == "" {
			t.Fatalf("empty message for field %q in %s", f.Field, string(raw))
		}
		got = append(got, f.Field)
	}
	for _, want := range wantFields {
		if !slices.Contains(got, want) {
			t.Fatalf("missing field %q in %v; body=%s", want, got, string(raw))
		}
	}
}

func queryProjectSelectionRow(t *testing.T, db *sql.DB, envID, projID string) (sel []string, desc, status, step string, planItems int) {
	t.Helper()
	if err := db.QueryRowContext(context.Background(), `SELECT selected_services, description, status, current_step
 FROM delivery_v2_projects WHERE environment_id=$1 AND id=$2`, envID, projID).Scan(pq.Array(&sel), &desc, &status, &step); err != nil {
		t.Fatalf("query project %s: %v", projID, err)
	}
	if err := db.QueryRowContext(context.Background(), `SELECT count(*) FROM delivery_v2_plan_items WHERE environment_id=$1 AND project_id=$2`, envID, projID).Scan(&planItems); err != nil {
		t.Fatalf("count plan items %s: %v", projID, err)
	}
	return sel, desc, status, step, planItems
}

func countProjectAudit(t *testing.T, db *sql.DB, envID, action string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(context.Background(), `SELECT count(*) FROM audit_env_events
 WHERE environment_id=$1 AND action=$2`, envID, action).Scan(&n); err != nil {
		t.Fatalf("count audit %s: %v", action, err)
	}
	return n
}

func loginWorkflowUser(t *testing.T, h *sampleproduct.ClusterHarness, username string) (*sampleproduct.ClusterHarness, string) {
	t.Helper()
	var person struct {
		Account           struct{ ID string }
		TemporaryPassword string
	}
	h.API(http.MethodPost, "/api/v1/accounts", map[string]string{"username": username, "name": username}, http.StatusCreated, &person)
	member := *h
	member.AdminCookie, member.CSRFCookie = nil, nil
	doLogin := func(pass string) {
		member.AdminCookie, member.CSRFCookie = nil, nil
		res := member.DoRaw(http.MethodPost, "/api/v1/login", map[string]string{"username": username, "password": pass}, nil)
		defer res.Body.Close()
		for _, cookie := range res.Cookies() {
			switch cookie.Name {
			case httpx.SessionCookieName:
				member.AdminCookie = cookie
			case httpx.CSRFCookieName:
				member.CSRFCookie = cookie
			}
		}
		if res.StatusCode != http.StatusOK || member.AdminCookie == nil || member.CSRFCookie == nil {
			t.Fatalf("login %s failed with status %d", username, res.StatusCode)
		}
	}
	doLogin(person.TemporaryPassword)
	permanent := "WfSel160!" + store.UID()[:16]
	member.API(http.MethodPost, "/api/v1/me/password", map[string]string{"current": person.TemporaryPassword, "new": permanent}, http.StatusOK, nil)
	doLogin(permanent)
	return &member, person.Account.ID
}

// TestSelectedServicesValidationContract verifies the pure selection contract (#160 e1471):
//   - nil (omitted) preserves unspecified/default-all semantics;
//   - non-nil empty, blank-only, control/NUL/UTF-8, and >256-rune entries fail with G05 field "selectedServices";
//   - blank entries beside real services are dropped;
//   - valid entries are trimmed and deduplicated preserving order without echoing invalid values.
func TestSelectedServicesValidationContract(t *testing.T) {
	for _, isUpdate := range []bool{false, true} {
		if got, err := workflow.ValidateSelectedServices(nil, isUpdate); err != nil || got != nil {
			t.Fatalf("nil (isUpdate=%v) = (%v, %v), want (nil, nil)", isUpdate, got, err)
		}
		got, err := workflow.ValidateSelectedServices([]string{" cfg-core ", "auth-svc", "cfg-core", "order-api"}, isUpdate)
		if err != nil || !slices.Equal(got, []string{"cfg-core", "auth-svc", "order-api"}) {
			t.Fatalf("valid normalize (isUpdate=%v) = (%v, %v)", isUpdate, got, err)
		}
		// Blank entries beside real services are dropped, not rejected.
		got, err = workflow.ValidateSelectedServices([]string{"cfg-core", "   ", "", "auth-svc"}, isUpdate)
		if err != nil || !slices.Equal(got, []string{"cfg-core", "auth-svc"}) {
			t.Fatalf("partial-blank (isUpdate=%v) = (%v, %v), want blanks dropped", isUpdate, got, err)
		}
		for _, tc := range []struct {
			name   string
			in     []string
			noEcho string
		}{
			{"empty", []string{}, ""},
			{"blank-only", []string{"", "   "}, ""},
			{"nul-byte", []string{"cfg-core\x00SECRET_160"}, "SECRET_160"},
			{"newline", []string{"cfg-core\nSECRET_160"}, "SECRET_160"},
			{"invalid-utf8", []string{string([]byte{0xff, 0xfe})}, ""},
			{"too-long", []string{strings.Repeat("a", 257)}, ""},
		} {
			out, err := workflow.ValidateSelectedServices(tc.in, isUpdate)
			fe, ok := httpx.AsFieldErrors(err)
			if !ok || out != nil {
				t.Fatalf("%s (isUpdate=%v): expected *httpx.FieldErrors & nil out, got out=%v err=%v", tc.name, isUpdate, out, err)
			}
			fields := fe.List()
			if len(fields) != 1 || fields[0].Field != "selectedServices" {
				t.Fatalf("%s (isUpdate=%v): fields = %+v, want [selectedServices]", tc.name, isUpdate, fields)
			}
			if tc.noEcho != "" && strings.Contains(fields[0].Message, tc.noEcho) {
				t.Fatalf("%s: message echoed raw value %q: %+v", tc.name, tc.noEcho, fields[0])
			}
		}
	}
}

// TestDeliveryProjectSelectionEmptyPartialOmittedAndPreviewPostgres verifies #160 e1471 on isolated PG16:
//   - omitted selectedServices at create preserves default full-selection planning;
//   - explicit empty / null / blank-only / bad-type selectedServices at POST & PATCH (HTTP + public Go API)
//     reject with 422 VALIDATION_FAILED on "selectedServices" and ZERO DB / audit writes;
//   - partial selection persists, cannot be cleared back to [], and previews/plans/replans strictly that subset;
//   - corrupted blank-only or zero-match DB selections fail closed at GeneratePlan/ReplanProject without expanding to all.
func TestDeliveryProjectSelectionEmptyPartialOmittedAndPreviewPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)
	op, opID := loginWorkflowUser(t, h, "wf160-op")
	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+opID, map[string]string{"level": "operate"}, http.StatusOK, nil)

	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"sourcePath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &pv)
	if len(pv.Services) < 3 {
		t.Fatalf("expected synthetic product version with >=3 services, got %d", len(pv.Services))
	}

	// Bind only host services. The database service uses its own connection.
	bindings := make([]map[string]any, 0, len(pv.Services))
	for i, sv := range pv.Services {
		if !sv.Supports("host") {
			continue
		}
		bindings = append(bindings, map[string]any{
			"serviceName": sv.Name,
			"hosts":       []string{"lab-node-" + string(rune('1'+i))},
			"replicas":    1,
		})
	}
	op.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": pv.ID,
		"bindings":  bindings,
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": "jdbc:postgresql://127.0.0.1:5432/demo"},
			{"key": "DB_USERNAME", "scope": "environment", "value": "hiops"},
			{"key": "DB_PASSWORD", "scope": "environment", "value": "synthetic-pass", "sensitive": true},
		},
	}, http.StatusOK, nil)

	base := "/api/v1/environments/" + h.EnvID + "/delivery/projects"
	svcA, svcB := pv.Services[0].Name, pv.Services[1].Name

	// 1. Explicit empty / null / blank / invalid POST -> 422 VALIDATION_FAILED on selectedServices, ZERO DB write!
	createAuditBefore := countProjectAudit(t, h.DB, h.EnvID, "delivery.project.create")
	for _, tc := range []struct {
		name   string
		val    any
		noEcho string
	}{
		{"empty-array", []string{}, ""},
		{"explicit-null", nil, ""},
		{"blank-only", []string{"", "   "}, ""},
		{"wrong-type", svcA, ""},
		{"nul-secret", []string{svcA + "\x00SECRET_CREATE"}, "SECRET_CREATE"},
	} {
		raw := doWFRequest(t, op, http.MethodPost, base, map[string]any{
			"name":             "rej-create-" + tc.name,
			"product":          sampleproduct.ProductCode,
			"scenario":         workflow.ScenarioDeploy,
			"targetVersionId":  pv.ID,
			"selectedServices": tc.val,
		}, http.StatusUnprocessableEntity)
		assertWFFieldErrors(t, raw, tc.noEcho, "selectedServices")
	}
	// Reject the submitted key before decoding into a Go struct can fold its case.
	createAlias := map[string]any{
		"name": "reject-aliased-null", "product": sampleproduct.ProductCode,
		"scenario": workflow.ScenarioDeploy, "targetVersionId": pv.ID, "SelectedServices": nil,
	}
	assertWFFieldErrors(t, doWFRequest(t, op, http.MethodPost, base, createAlias, http.StatusUnprocessableEntity), "", "SelectedServices")

	// Direct public Go API CreateProject with non-nil empty []string{} -> FieldErrors, ZERO DB write!
	if _, err := h.Server.Workflows.CreateProject(ctx, h.EnvID, workflow.CreateProjectRequest{
		Name:             "rej-create-go-empty",
		Product:          sampleproduct.ProductCode,
		Scenario:         workflow.ScenarioDeploy,
		TargetVersionID:  pv.ID,
		SelectedServices: []string{},
	}, opID, "wf160-op", "user"); err == nil {
		t.Fatal("direct CreateProject with []string{} must fail")
	} else if fe, ok := httpx.AsFieldErrors(err); !ok || len(fe.List()) != 1 || fe.List()[0].Field != "selectedServices" {
		t.Fatalf("direct CreateProject error = %v, want FieldErrors[selectedServices]", err)
	}
	var rejProjCnt int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_projects WHERE environment_id=$1`, h.EnvID).Scan(&rejProjCnt); err != nil || rejProjCnt != 0 {
		t.Fatalf("expected 0 project rows after rejected creates, got %d err=%v", rejProjCnt, err)
	}
	if gotAudit := countProjectAudit(t, h.DB, h.EnvID, "delivery.project.create"); gotAudit != createAuditBefore {
		t.Fatalf("expected 0 create audits after rejected creates, before=%d after=%d", createAuditBefore, gotAudit)
	}

	// 2. Omitted selectedServices at create -> 201 Created, default full-selection preserved;
	//    exact #160 e1446/e1471 flow: PATCH {"selectedServices": []} MUST return 422 with ZERO DB write!
	var omittedProj workflow.Project
	op.API(http.MethodPost, base, map[string]any{
		"name":            "omitted-default-all",
		"product":         sampleproduct.ProductCode,
		"scenario":        workflow.ScenarioDeploy,
		"targetVersionId": pv.ID,
		"description":     "initial-desc",
	}, http.StatusCreated, &omittedProj)

	updAuditBefore := countProjectAudit(t, h.DB, h.EnvID, "delivery.project.update")
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"patch-empty-array", map[string]any{"selectedServices": []string{}, "description": "must-not-write"}},
		{"patch-explicit-null", map[string]any{"selectedServices": nil, "description": "must-not-write"}},
		{"patch-blank-only", map[string]any{"selectedServices": []string{"", "  "}, "description": "must-not-write"}},
		{"patch-wrong-type", map[string]any{"selectedServices": svcA}},
	} {
		raw := doWFRequest(t, op, http.MethodPatch, base+"/"+omittedProj.ID, tc.body, http.StatusUnprocessableEntity)
		assertWFFieldErrors(t, raw, "", "selectedServices")
	}
	for _, tc := range []struct{ body, key string }{
		{`{"SELECTEDSERVICES":null,"description":"must-not-write"}`, "SELECTEDSERVICES"},
		{`{"selectedServices":[],"SelectedServices":["do-not-echo"]}`, "SelectedServices"},
		{`{"forceReinstallServices":[],"ForceReinstallServices":["do-not-echo"]}`, "ForceReinstallServices"},
		{`{"selectedServices":null,"selectedServices":["do-not-echo"]}`, "selectedServices"},
	} {
		raw := doWFRequest(t, op, http.MethodPatch, base+"/"+omittedProj.ID, json.RawMessage(tc.body), http.StatusUnprocessableEntity)
		assertWFFieldErrors(t, raw, "do-not-echo", tc.key)
	}
	// Direct public Go API UpdateProjectConfig with []string{} -> FieldErrors, ZERO DB write!
	badDesc := "go-must-not-write"
	if _, err := h.Server.Workflows.UpdateProjectConfig(ctx, h.EnvID, omittedProj.ID, workflow.UpdateProjectConfigRequest{
		Description:      &badDesc,
		SelectedServices: []string{},
	}, opID, "wf160-op", "user"); err == nil {
		t.Fatal("direct UpdateProjectConfig with []string{} must fail")
	} else if fe, ok := httpx.AsFieldErrors(err); !ok || len(fe.List()) != 1 || fe.List()[0].Field != "selectedServices" {
		t.Fatalf("direct UpdateProjectConfig error = %v, want FieldErrors[selectedServices]", err)
	}
	selDB, descDB, statusDB, stepDB, itemsCnt := queryProjectSelectionRow(t, h.DB, h.EnvID, omittedProj.ID)
	if len(selDB) != 0 || descDB != "initial-desc" || statusDB != workflow.StatusDraft || stepDB != "site_plan_params" || itemsCnt != 0 {
		t.Fatalf("omitted project mutated after 422 PATCHes: sel=%v desc=%q status=%s step=%s items=%d", selDB, descDB, statusDB, stepDB, itemsCnt)
	}
	if gotAudit := countProjectAudit(t, h.DB, h.EnvID, "delivery.project.update"); gotAudit != updAuditBefore {
		t.Fatalf("expected 0 update audits after 422 PATCHes, before=%d after=%d", updAuditBefore, gotAudit)
	}

	// PATCH omitting selectedServices (description only) -> 200 OK, preserves default-all semantics;
	// GeneratePlan -> plans ALL services in pv!
	op.API(http.MethodPatch, base+"/"+omittedProj.ID, map[string]any{"description": "updated-desc-only"}, http.StatusOK, nil)
	var fullPlan workflow.DeliveryPlan
	op.API(http.MethodPost, base+"/"+omittedProj.ID+"/plan", map[string]any{}, http.StatusOK, &fullPlan)
	plannedFullSvcs := map[string]bool{}
	for _, it := range fullPlan.Items {
		plannedFullSvcs[it.ServiceName] = true
	}
	if len(plannedFullSvcs) != len(pv.Services) {
		t.Fatalf("omitted selection planned %d services (%v), want all %d", len(plannedFullSvcs), plannedFullSvcs, len(pv.Services))
	}

	// 3. Partial selection via PATCH -> saved trimmed/deduped; clearing back to [] rejected with 422 & zero overwrite;
	//    GeneratePlan, GET /plan, GET /project, and ReplanProject ALL strictly honor ONLY the partial subset!
	var patchedProj workflow.Project
	op.API(http.MethodPatch, base+"/"+omittedProj.ID, map[string]any{
		"selectedServices": []string{" " + svcA + " ", svcB, svcA},
	}, http.StatusOK, &patchedProj)
	if !slices.Equal(patchedProj.SelectedServices, []string{svcA, svcB}) {
		t.Fatalf("normalized partial selection = %v, want [%s %s]", patchedProj.SelectedServices, svcA, svcB)
	}
	if patchedProj.Status != workflow.StatusDraft || patchedProj.PlanDigest != "" || len(patchedProj.PlanItems) != 0 || patchedProj.CurrentStep != "site_plan_params" {
		t.Error("saving a subset must remove the previous full plan before it can be started")
	}
	rawClearPartial := doWFRequest(t, op, http.MethodPatch, base+"/"+omittedProj.ID, map[string]any{
		"selectedServices": []string{},
		"description":      "overwrite-attempt",
	}, http.StatusUnprocessableEntity)
	assertWFFieldErrors(t, rawClearPartial, "", "selectedServices")
	selAfterClear, descAfterClear, _, _, _ := queryProjectSelectionRow(t, h.DB, h.EnvID, omittedProj.ID)
	if !slices.Equal(selAfterClear, []string{svcA, svcB}) || descAfterClear != "updated-desc-only" {
		t.Fatalf("partial selection altered after 422 clear: sel=%v desc=%q", selAfterClear, descAfterClear)
	}

	var partialPlan workflow.DeliveryPlan
	op.API(http.MethodPost, base+"/"+omittedProj.ID+"/plan", map[string]any{}, http.StatusOK, &partialPlan)
	var previewPlan workflow.DeliveryPlan
	op.API(http.MethodGet, base+"/"+omittedProj.ID+"/plan", nil, http.StatusOK, &previewPlan)
	var replanned workflow.DeliveryPlan
	op.API(http.MethodPost, base+"/"+omittedProj.ID+"/plan", map[string]any{}, http.StatusOK, &replanned)
	for label, p := range map[string]workflow.DeliveryPlan{"POST /plan": partialPlan, "GET /plan": previewPlan, "regenerated": replanned} {
		gotSvcs := make([]string, 0, len(p.Items))
		for _, it := range p.Items {
			if !slices.Contains(gotSvcs, it.ServiceName) {
				gotSvcs = append(gotSvcs, it.ServiceName)
			}
		}
		slices.Sort(gotSvcs)
		wantSvcs := []string{svcA, svcB}
		slices.Sort(wantSvcs)
		if !slices.Equal(gotSvcs, wantSvcs) {
			t.Fatalf("%s planned services = %v, want strictly partial %v", label, gotSvcs, wantSvcs)
		}
	}

	// 4. Explicit partial selection at POST create + description-only PATCH preserves it.
	var createdPartial workflow.Project
	op.API(http.MethodPost, base, map[string]any{
		"name":             "explicit-partial-create",
		"product":          sampleproduct.ProductCode,
		"scenario":         workflow.ScenarioDeploy,
		"targetVersionId":  pv.ID,
		"selectedServices": []string{svcA},
	}, http.StatusCreated, &createdPartial)
	op.API(http.MethodPatch, base+"/"+createdPartial.ID, map[string]any{"description": "keep-single"}, http.StatusOK, nil)
	var singlePlan workflow.DeliveryPlan
	op.API(http.MethodPost, base+"/"+createdPartial.ID+"/plan", map[string]any{}, http.StatusOK, &singlePlan)
	if len(singlePlan.Items) == 0 {
		t.Fatal("expected non-empty plan for explicit single selection")
	}
	for _, it := range singlePlan.Items {
		if it.ServiceName != svcA {
			t.Fatalf("explicit single selection leaked unrelated service %q", it.ServiceName)
		}
	}

	// 包含一个有效服务时，失效的选择也不能悄悄消失。
	op.API(http.MethodPatch, base+"/"+createdPartial.ID, map[string]any{"selectedServices": []string{svcA, "not-in-this-version"}}, http.StatusOK, nil)
	assertWFFieldErrors(t, doWFRequest(t, op, http.MethodPost, base+"/"+createdPartial.ID+"/plan", map[string]any{}, 422), "", "selectedServices")

	// 只有省略范围的新建工程默认全选，空白项或未命中的范围不能扩大。
	corruptID := store.UID()
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_projects(
 id, environment_id, name, product, scenario, target_version_id, target_version, status, current_step,
 selected_services, force_reinstall_services, description, created_by
) VALUES($1,$2,'blank-only',$3,'deploy',$4,$5,'draft','site_plan_params',ARRAY['','   '],'{}','corrupted','seed')`,
		corruptID, h.EnvID, sampleproduct.ProductCode, pv.ID, pv.Version); err != nil {
		t.Fatalf("seed blank-only row: %v", err)
	}
	rawCorrupt := doWFRequest(t, op, http.MethodPost, base+"/"+corruptID+"/plan", map[string]any{}, http.StatusUnprocessableEntity)
	assertWFFieldErrors(t, rawCorrupt, "", "selectedServices")
	_, _, cStatus, cStep, cItems := queryProjectSelectionRow(t, h.DB, h.EnvID, corruptID)
	if cStatus != workflow.StatusDraft || cStep != "site_plan_params" || cItems != 0 {
		t.Fatalf("blank-only plan rejection mutated DB: status=%s step=%s items=%d", cStatus, cStep, cItems)
	}

	var unmatchedProj workflow.Project
	op.API(http.MethodPost, base, map[string]any{
		"name":             "unmatched-selected",
		"product":          sampleproduct.ProductCode,
		"scenario":         workflow.ScenarioDeploy,
		"targetVersionId":  pv.ID,
		"selectedServices": []string{"nonexistent-svc-160"},
	}, http.StatusCreated, &unmatchedProj)
	rawUnmatched := doWFRequest(t, op, http.MethodPost, base+"/"+unmatchedProj.ID+"/plan", map[string]any{}, http.StatusUnprocessableEntity)
	assertWFFieldErrors(t, rawUnmatched, "", "selectedServices")
	_, _, uStatus, uStep, uItems := queryProjectSelectionRow(t, h.DB, h.EnvID, unmatchedProj.ID)
	if uStatus != workflow.StatusDraft || uStep != "site_plan_params" || uItems != 0 {
		t.Fatalf("unmatched selection plan rejection mutated DB: status=%s step=%s items=%d", uStatus, uStep, uItems)
	}

	// 6. Missing project -> 404; frozen project -> 409 (status priority preserved even when selectedServices=[]).
	doWFRequest(t, op, http.MethodPatch, base+"/no-such-project-160", map[string]any{"selectedServices": []string{}}, http.StatusNotFound)
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_projects SET plan_frozen=true WHERE environment_id=$1 AND id=$2`, h.EnvID, createdPartial.ID); err != nil {
		t.Fatal(err)
	}
	doWFRequest(t, op, http.MethodPatch, base+"/"+createdPartial.ID, map[string]any{"selectedServices": []string{}}, http.StatusConflict)
}

// TestDeliveryProjectSelectionPermissionsAndCrossEnvPostgres verifies RBAC and environment isolation
// on POST/PATCH/POST /plan for project service selection (401/403/404/200/422, zero cross-env leakage).
func TestDeliveryProjectSelectionPermissionsAndCrossEnvPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)
	var envB struct{ ID string }
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]string{
		"name": "wf160-env-b-" + store.UID()[:8], "class": "staging", "stageRoot": t.TempDir(),
	}, http.StatusCreated, &envB)

	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"sourcePath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &pv)
	svcA := "cfg-core"
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": pv.ID,
		"bindings":  []map[string]any{{"serviceName": svcA, "hosts": []string{"h1"}, "replicas": 1}},
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": "jdbc:postgresql://127.0.0.1:5432/demo"},
			{"key": "DB_USERNAME", "scope": "environment", "value": "hiops"},
			{"key": "DB_PASSWORD", "scope": "environment", "value": "synthetic-pass", "sensitive": true},
		},
	}, http.StatusOK, nil)

	viewer, viewerID := loginWorkflowUser(t, h, "wf160-viewer")
	opA, opAID := loginWorkflowUser(t, h, "wf160-op-a")
	opB, opBID := loginWorkflowUser(t, h, "wf160-op-b")
	outsider, _ := loginWorkflowUser(t, h, "wf160-outsider")

	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+viewerID, map[string]string{"level": "read"}, http.StatusOK, nil)
	h.API(http.MethodPut, "/api/v1/system/environments/"+h.EnvID+"/members/"+opAID, map[string]string{"level": "operate"}, http.StatusOK, nil)
	h.API(http.MethodPut, "/api/v1/system/environments/"+envB.ID+"/members/"+opBID, map[string]string{"level": "operate"}, http.StatusOK, nil)

	baseA := "/api/v1/environments/" + h.EnvID + "/delivery/projects"
	baseB := "/api/v1/environments/" + envB.ID + "/delivery/projects"

	var projA workflow.Project
	opA.API(http.MethodPost, baseA, map[string]any{
		"name":             "rbac-proj-a",
		"product":          sampleproduct.ProductCode,
		"scenario":         workflow.ScenarioDeploy,
		"targetVersionId":  pv.ID,
		"selectedServices": []string{svcA},
	}, http.StatusCreated, &projA)

	// Anonymous -> 401 on create, patch, plan.
	anon := *h
	anon.AdminCookie, anon.CSRFCookie = nil, nil
	doWFRequest(t, &anon, http.MethodPost, baseA, map[string]any{"name": "anon", "product": sampleproduct.ProductCode, "scenario": workflow.ScenarioDeploy, "targetVersionId": pv.ID}, http.StatusUnauthorized)
	doWFRequest(t, &anon, http.MethodPatch, baseA+"/"+projA.ID, map[string]any{"selectedServices": []string{}}, http.StatusUnauthorized)
	doWFRequest(t, &anon, http.MethodPost, baseA+"/"+projA.ID+"/plan", map[string]any{}, http.StatusUnauthorized)

	// Non-member outsider -> 404.
	doWFRequest(t, outsider, http.MethodPost, baseA, map[string]any{"name": "out", "product": sampleproduct.ProductCode, "scenario": workflow.ScenarioDeploy, "targetVersionId": pv.ID}, http.StatusNotFound)
	doWFRequest(t, outsider, http.MethodPatch, baseA+"/"+projA.ID, map[string]any{"selectedServices": []string{svcA}}, http.StatusNotFound)

	// Viewer -> 200 on GET, 403 on POST/PATCH/POST /plan (both valid and empty selection).
	viewer.API(http.MethodGet, baseA+"/"+projA.ID, nil, http.StatusOK, nil)
	viewer.API(http.MethodGet, baseA+"/"+projA.ID+"/plan", nil, http.StatusOK, nil)
	doWFRequest(t, viewer, http.MethodPost, baseA, map[string]any{"name": "v-create", "product": sampleproduct.ProductCode, "scenario": workflow.ScenarioDeploy, "targetVersionId": pv.ID, "selectedServices": []string{}}, http.StatusForbidden)
	doWFRequest(t, viewer, http.MethodPatch, baseA+"/"+projA.ID, map[string]any{"selectedServices": []string{}}, http.StatusForbidden)
	doWFRequest(t, viewer, http.MethodPatch, baseA+"/"+projA.ID, map[string]any{"selectedServices": []string{svcA}}, http.StatusForbidden)
	doWFRequest(t, viewer, http.MethodPost, baseA+"/"+projA.ID+"/plan", map[string]any{}, http.StatusForbidden)

	// Cross-env operator (opB on envA, opA on envB) -> 404 with zero writes.
	doWFRequest(t, opB, http.MethodPatch, baseA+"/"+projA.ID, map[string]any{"selectedServices": []string{}}, http.StatusNotFound)
	doWFRequest(t, opB, http.MethodPost, baseA+"/"+projA.ID+"/plan", map[string]any{}, http.StatusNotFound)
	doWFRequest(t, opA, http.MethodPost, baseB, map[string]any{"name": "cross", "product": sampleproduct.ProductCode, "scenario": workflow.ScenarioDeploy, "targetVersionId": pv.ID}, http.StatusNotFound)

	// Authorized opA: empty PATCH -> 422 (zero overwrite); plan -> 200 isolated to envA.
	rawEmpty := doWFRequest(t, opA, http.MethodPatch, baseA+"/"+projA.ID, map[string]any{"selectedServices": []string{}}, http.StatusUnprocessableEntity)
	assertWFFieldErrors(t, rawEmpty, "", "selectedServices")
	var planA workflow.DeliveryPlan
	opA.API(http.MethodPost, baseA+"/"+projA.ID+"/plan", map[string]any{}, http.StatusOK, &planA)
	if len(planA.Items) != 1 || planA.Items[0].ServiceName != svcA {
		t.Fatalf("expected 1 plan item for %s in envA, got %+v", svcA, planA.Items)
	}
	var envBCount int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_projects WHERE environment_id=$1`, envB.ID).Scan(&envBCount); err != nil || envBCount != 0 {
		t.Fatalf("expected 0 projects in envB, got %d err=%v", envBCount, err)
	}

	// Revoked opA -> immediate 404.
	h.API(http.MethodDelete, "/api/v1/system/environments/"+h.EnvID+"/members/"+opAID, nil, http.StatusOK, nil)
	doWFRequest(t, opA, http.MethodPatch, baseA+"/"+projA.ID, map[string]any{"selectedServices": []string{svcA}}, http.StatusNotFound)
}

// Each synthetic host has its own prior version. Import into a different
// environment first so the plan must register both versions in this one.
type planRegistryFixture struct {
	h        *sampleproduct.ClusterHarness
	project  workflow.Project
	versions []version.ProductVersion
	path     string
}

func planExec(t testing.TB, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func newPlanRegistry(t *testing.T, sharedDigest bool) planRegistryFixture {
	t.Helper()
	h := sampleproduct.NewClusterHarness(t, 0)
	const product = "plan-synthetic"
	f := planRegistryFixture{h: h}
	for i, ver := range []string{"1.0", "1.1", "2.0"} {
		body := "# synthetic " + ver + "\n"
		if sharedDigest && i < 2 {
			body = "# shared synthetic body\n"
		}
		art := "fixture-" + ver
		sc := map[string]any{"name": "install-" + ver, "service": "lab", "type": "shell", "action": "install", "sha256": sampleproduct.Checksum(body), "path": "sample.sh"}
		if sharedDigest && i == 1 {
			sc["params"] = []string{"LAB_OPTION"}
		}
		scripts := []map[string]any{sc}
		files := map[string]string{"sample.sh": body, "pkg.txt": art}
		if i == 2 {
			files["removed.sh"] = "# synthetic removal\n"
			scripts = append(scripts, map[string]any{"name": "remove-lab", "service": "lab", "type": "shell", "action": "uninstall", "sha256": sampleproduct.Checksum(files["removed.sh"]), "path": "removed.sh"})
		}
		rel := sampleproduct.WriteManifest(t, h.KitRoot, product+"/"+ver, map[string]any{
			"formatVersion": 2, "product": product, "version": ver, "name": "合成登记",
			"services":    []map[string]any{{"name": "lab", "app": product, "tier": "M3", "deployMode": "host", "artifactRefs": []string{"pkg"}}},
			"artifactory": []map[string]any{{"id": "pkg", "name": "pkg.txt", "service_name": "lab", "type": "package", "version": ver, "path": "pkg.txt", "size": len(art), "checksum_sha256": sampleproduct.Checksum(art)}},
			"scripts":     scripts,
		}, files)
		var pv version.ProductVersion
		h.API("POST", "/api/v1/system/product-versions/import", version.ImportRequest{SourcePath: rel}, 201, &pv)
		h.API("POST", "/api/v1/environments/main/product-versions/"+pv.ID+"/scripts/register", map[string]string{"executeUser": "other-account"}, 200, nil)
		f.versions = append(f.versions, pv)
	}
	for i, name := range []string{"lab-a", "lab-b"} {
		for _, v := range []version.ProductVersion{f.versions[i], f.versions[2]} {
			entry := site.LiveInventoryEntry{EnvID: h.EnvID, Product: product, TargetKey: name, ServiceName: "lab", VersionID: v.ID, Version: v.Version}
			h.SeedInventory(t, entry)
		}
	}
	base := "/api/v1/environments/" + h.EnvID + "/delivery/projects"
	h.API("POST", base, map[string]any{"name": "rollback-two", "scenario": "rollback", "product": product}, 201, &f.project)
	f.path = base + "/" + f.project.ID
	return f
}

func planOperator(id string) httpx.Actor {
	return httpx.Actor{ID: id, Username: "admin", SubjectType: "user"}
}

func planState(t *testing.T, h *sampleproduct.ClusterHarness) string {
	t.Helper()
	return testkit.StateDigest(t, h.DB, "ops_scripts", "ops_script_registry_meta", "delivery_v2_projects", "delivery_v2_plan_items", "delivery_v2_events", "delivery_v2_param_snapshots", "delivery_live_inventory", "delivery_version_script_links", "delivery_product_versions", "exec_runs", "exec_steps", "exec_targets", "exec_events", "exec_attempts", "exec_target_locks",
		"audit_env_events WHERE outcome='success' AND (action='script.register.from_version' OR action LIKE 'delivery.plan.%' OR action LIKE 'delivery.project.%')")
}

func (f planRegistryFixture) injectSecond(t *testing.T) {
	t.Helper()
	// nextval is not rolled back with the failed registration. Each fixture
	// owns a fresh schema so the count proves which fault was reached.
	planExec(t, f.h.DB, `CREATE SEQUENCE second_version_hits;
 CREATE FUNCTION fail_second_plan_version() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
 IF EXISTS(SELECT 1 FROM delivery_version_script_links WHERE environment_id=NEW.environment_id AND version_id<>NEW.version_id)
 THEN
 PERFORM nextval('second_version_hits');
 RAISE EXCEPTION 'private-marker';
 END IF;
 RETURN NEW; END $$;
 CREATE TRIGGER reject_second BEFORE INSERT ON delivery_version_script_links FOR EACH ROW EXECUTE FUNCTION fail_second_plan_version()`)
}

func (f planRegistryFixture) rejected(t *testing.T, action string, body map[string]any, status int) {
	t.Helper()
	before := planState(t, f.h)
	var old, current workflow.DeliveryPlan
	f.h.API("GET", f.path+"/plan", nil, 200, &old)
	res := f.h.DoRaw("POST", f.path+action, body, nil)
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	f.h.API("GET", f.path+"/plan", nil, 200, &current)
	identical := before == planState(t, f.h)
	if res.StatusCode != status || !identical || current.PlanDigest != old.PlanDigest || len(current.Items) != len(old.Items) {
		var n int
		if err := f.h.DB.QueryRow(`SELECT count(DISTINCT version_id) FROM delivery_version_script_links WHERE environment_id=$1`, f.h.EnvID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		t.Fatalf("expected HTTP %d with no changes, got %d, identical=%t, plan rows %d -> %d, registered versions=%d", status, res.StatusCode, identical, len(old.Items), len(current.Items), n)
	}
	for _, marker := range []string{"pq:", "private-marker", "other-account", "# synthetic"} {
		if strings.Contains(string(raw), marker) {
			t.Fatal("raw error or registration data leaked")
		}
	}
	var envelope httpx.ErrorEnvelope
	if json.Unmarshal(raw, &envelope) != nil || envelope.Error.Code != httpx.ErrCodeGateUnsatisfied {
		t.Fatal("expected GATE_UNSATISFIED for rejected registration")
	}
	if status == http.StatusInternalServerError {
		var hits, links int
		if err := f.h.DB.QueryRowContext(t.Context(), `SELECT CASE WHEN is_called THEN last_value ELSE 0 END,
 (SELECT count(*) FROM delivery_version_script_links WHERE environment_id=$1)
 FROM second_version_hits`, f.h.EnvID).Scan(&hits, &links); err != nil || hits != 1 || links != 0 {
			t.Fatalf("expected exactly one second-version fault and no remaining links, hits=%d links=%d err=%v", hits, links, err)
		}
		// The public 500 contract discloses only the correlation ID. The
		// independent database probe above identifies the failing operation.
		ids := res.Header.Values("X-Request-Id")
		details := envelope.Error.Details
		if len(ids) != 1 || !regexp.MustCompile(`^req_[0-9a-f]{24}$`).MatchString(ids[0]) || len(details) != 1 || details["requestId"] != ids[0] {
			t.Fatal("expected one full request ID shared by the response header and details")
		}
		if strings.Contains(string(raw), "violations") || strings.Contains(string(raw), "scripts_register_error") || strings.Contains(string(raw), "version_scripts") {
			t.Fatal("internal registration reason exposed on HTTP 500")
		}
		t.Logf("%s HTTP=500 code=GATE_UNSATISFIED secondVersionHits=%d links=%d snapshotUnchanged=true planUnchanged=true headerCount=1 requestIDMatches=true violations=false", action, hits, links)
		return
	}
	var gate struct {
		Error struct {
			Details struct {
				Violations []httpx.GateViolation `json:"violations"`
			} `json:"details"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &gate) != nil {
		t.Fatal("invalid registration gate response")
	}
	violations := gate.Error.Details.Violations
	if len(violations) != 1 || violations[0].Gate != "version_scripts" || violations[0].Code != "scripts_register_error" {
		t.Fatal("registration gate missing")
	}
	t.Logf("%s HTTP=%d version_scripts/scripts_register_error snapshotUnchanged=true planUnchanged=true", action, status)
}

func reviewedPlan(t *testing.T, h *sampleproduct.ClusterHarness, projectID string) map[string]any {
	t.Helper()
	var updatedAt time.Time
	if err := h.DB.QueryRowContext(t.Context(), "SELECT updated_at FROM delivery_v2_projects WHERE environment_id=$1 AND id=$2", h.EnvID, projectID).Scan(&updatedAt); err != nil {
		t.Fatal(err)
	}
	return map[string]any{"expectedProjectUpdatedAt": updatedAt}
}

func (f planRegistryFixture) plan(t *testing.T) workflow.DeliveryPlan {
	t.Helper()
	var plan, read workflow.DeliveryPlan
	f.h.API("POST", f.path+"/plan", reviewedPlan(t, f.h, f.project.ID), 200, &plan)
	f.h.API("GET", f.path+"/plan", nil, 200, &read)
	stored, err := f.h.Server.Workflows.GetPlan(t.Context(), f.h.EnvID, f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	// Empty resource specs are omitted on the wire. Recompute the canonical
	// server digest from the stored rows, then compare both HTTP responses.
	if stored.PlanDigest != read.PlanDigest || plan.PlanDigest == "" || plan.PlanDigest != read.PlanDigest || len(read.Items) != 2 || read.Items[0].ToVersionID == read.Items[1].ToVersionID ||
		workflow.ComputePlanDigest(stored.Product, stored.Scenario, stored.TargetVersionID, stored.Items) != read.PlanDigest {
		t.Fatalf("mixed-version plan readback mismatch planned=%s saved=%s recalculated=%s items=%d", plan.PlanDigest, read.PlanDigest, workflow.ComputePlanDigest(stored.Product, stored.Scenario, stored.TargetVersionID, stored.Items), len(read.Items))
	}
	return read
}

func TestPlanRegistrationAtomicPostgres(t *testing.T) {
	for _, mode := range []string{"draft", "after-failure"} {
		t.Run(mode, func(t *testing.T) {
			f := newPlanRegistry(t, false)
			if mode == "after-failure" {
				planExec(t, f.h.DB, `UPDATE delivery_live_inventory SET previous_version='',previous_version_id=''`)
				var prior workflow.DeliveryPlan
				f.h.API("POST", f.path+"/plan", map[string]any{}, 200, &prior)
				if prior.SkippedCount != 2 {
					t.Fatal("expected initial all-skip plan")
				}
				planExec(t, f.h.DB, `UPDATE delivery_v2_projects SET status='failed',plan_frozen=true WHERE id=$1`, f.project.ID)
				for i, k := range []string{"lab-a", "lab-b"} {
					planExec(t, f.h.DB, `UPDATE delivery_live_inventory SET previous_version_id=$1,previous_version=$2 WHERE target_key=$3`, f.versions[i].ID, f.versions[i].Version, k)
				}
			}
			f.injectSecond(t)
			f.rejected(t, "/plan", reviewedPlan(t, f.h, f.project.ID), 500)
			planExec(t, f.h.DB, `DROP TRIGGER reject_second ON delivery_version_script_links`)
			f.plan(t)
			if countProjectAudit(t, f.h.DB, f.h.EnvID, "script.register.from_version") != 2 {
				t.Fatal("expected two registration audits")
			}
		})
	}
}

func TestPlanRegistrationSharedContentPostgres(t *testing.T) {
	f := newPlanRegistry(t, true)
	f.plan(t)
	f.assertAccounts(t, map[int]string{0: "", 1: ""})
	var digests, registrations, rules int
	err := f.h.DB.QueryRowContext(t.Context(), `SELECT count(DISTINCT l.sha256), count(DISTINCT ops_script_id),count(DISTINCT s.param_rules)
 FROM delivery_version_script_links l JOIN ops_scripts s ON s.environment_id=l.environment_id AND s.id=l.ops_script_id
 WHERE l.environment_id=$1 AND l.version_id IN ($2,$3)`, f.h.EnvID, f.versions[0].ID, f.versions[1].ID).Scan(&digests, &registrations, &rules)
	if err != nil || digests != 1 || registrations != 2 || rules != 2 {
		t.Fatalf("mixed rollback versions: digests=%d registrations=%d rules=%d err=%v", digests, registrations, rules, err)
	}
}

func (f planRegistryFixture) register(t *testing.T, idx int, account string) {
	t.Helper()
	var view version.VersionScriptsView
	f.h.API("POST", "/api/v1/environments/"+f.h.EnvID+"/product-versions/"+f.versions[idx].ID+"/scripts/register", map[string]string{"executeUser": account}, 200, &view)
	if !view.AllApproved || len(view.Items) != 1 || view.Items[0].ExecuteUser != account {
		t.Fatal("registration identity mismatch")
	}
}

func (f planRegistryFixture) assertAccounts(t *testing.T, expected map[int]string) {
	t.Helper()
	for _, env := range []string{f.h.EnvID, "main"} {
		for i, pv := range f.versions {
			var view version.VersionScriptsView
			f.h.API("GET", "/api/v1/environments/"+env+"/product-versions/"+pv.ID+"/scripts", nil, 200, &view)
			want, registered := expected[i]
			if env == "main" {
				want, registered = "other-account", true
			}
			if len(view.Items) != len(pv.Scripts) || view.AllApproved != registered {
				t.Fatal("unexpected environment or version registration", i)
			}
			if !registered {
				continue
			}
			sc := view.Items[0]
			source := "registered"
			if want == "" {
				source = "agent_process"
			}
			if sc.ExecuteUser != want || sc.ExecuteUserSource != source || sc.SHA256 != pv.Scripts[0].SHA256 || sc.OpsScriptID == "" {
				t.Fatal("saved identity, digest or source changed")
			}
		}
	}
}

// 只有节点心跳是合成数据。按工程中各回滚版本的实际目标执行预检。
func (f planRegistryFixture) stageAdmission(t *testing.T) {
	t.Helper()
	for i, host := range []string{"lab-a", "lab-b"} {
		planExec(t, f.h.DB, `INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen) VALUES($1,$2,$1,$3,$1,now())`,
			host, f.h.EnvID, fmt.Sprintf("192.0.2.%d", i+1))
	}
	runRollbackPrechecks(t, f.h, f.project.ID)
}

func runRollbackPrechecks(t *testing.T, h *sampleproduct.ClusterHarness, projectID string) {
	t.Helper()
	var plan workflow.DeliveryPlan
	h.API("GET", "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projectID+"/plan", nil, 200, &plan)
	checked := map[string]bool{}
	for _, it := range plan.Items {
		if it.Action != workflow.ActionRollback || checked[it.ToVersionID] {
			continue
		}
		run, err := h.Server.Sites.RunProjectPrecheck(t.Context(), h.EnvID, it.ToVersionID, projectID, "initial-admin", "admin", "user")
		if err != nil || !run.GateSatisfied {
			t.Fatalf("rollback precheck: %v %v", err, run.Items)
		}
		checked[it.ToVersionID] = true
	}
}

func (f planRegistryFixture) clearFixtureRegistrations(t *testing.T) {
	t.Helper()
	// Model a pre-fix plan saved without registrations in the current environment.
	planExec(t, f.h.DB, `DELETE FROM delivery_version_script_links WHERE environment_id=$1`, f.h.EnvID)
	planExec(t, f.h.DB, `DELETE FROM ops_scripts WHERE environment_id=$1`, f.h.EnvID)
}

func (f planRegistryFixture) failWrites(t *testing.T, table, action string) func() {
	t.Helper()
	field := "event_type"
	if table == "audit_env_events" {
		field = "action"
	}
	planExec(t, f.h.DB, `CREATE OR REPLACE FUNCTION inject_plan_failure() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RAISE EXCEPTION 'private-marker'; END $$;
 CREATE TRIGGER injected BEFORE INSERT ON `+table+` FOR EACH ROW WHEN (NEW.`+field+`='`+action+`') EXECUTE FUNCTION inject_plan_failure()`)
	return func() { planExec(t, f.h.DB, "DROP TRIGGER injected ON "+table) }
}

func (f planRegistryFixture) expectRollback(t *testing.T, action string, req map[string]any, status int) {
	t.Helper()
	// A typed nil map would be encoded as JSON null and fail before the
	// transaction under test. Exercise the command with an empty object.
	if req == nil {
		req = map[string]any{}
	}
	before := planState(t, f.h)
	resp := f.h.DoRaw("POST", f.path+action, req, nil)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != status || planState(t, f.h) != before || strings.Contains(string(raw), "private-marker") || strings.Contains(string(raw), "pq:") {
		t.Fatalf("%s expected %d unchanged, got %d unchanged=%v", action, status, resp.StatusCode, before == planState(t, f.h))
	}
}

func TestPlanRegistrationEventsPostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	for _, tc := range []struct{ table, action string }{
		{"delivery_v2_events", "plan.generated"}, {"audit_env_events", "delivery.plan.generate"}, {"audit_env_events", "script.register.from_version"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			restore := f.failWrites(t, tc.table, tc.action)
			defer restore()
			f.expectRollback(t, "/plan", nil, 500)
		})
	}
	f.register(t, 0, "local-user")
	f.plan(t)
	f.assertAccounts(t, map[int]string{0: "local-user", 1: ""})
	for _, tc := range []struct{ table, action string }{{"delivery_v2_events", "plan.replanned"}, {"audit_env_events", "delivery.plan.replan"}} {
		t.Run(tc.action, func(t *testing.T) {
			restore := f.failWrites(t, tc.table, tc.action)
			defer restore()
			f.expectRollback(t, "/plan", nil, 500)
		})
	}
	f.plan(t)
	f.assertAccounts(t, map[int]string{0: "local-user", 1: ""})
	if countProjectAudit(t, f.h.DB, f.h.EnvID, "script.register.from_version") != 2 {
		t.Fatal("duplicate registration success")
	}
}

func TestPlanRegistrationStartPostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	f.plan(t)
	f.stageAdmission(t)
	f.clearFixtureRegistrations(t)
	f.injectSecond(t)
	f.rejected(t, "/actions/start", map[string]any{}, 500)
	planExec(t, f.h.DB, `DROP TRIGGER reject_second ON delivery_version_script_links`)
	for _, tc := range []struct{ table, action string }{{"delivery_v2_events", "execution.started"}, {"audit_env_events", "delivery.project.start"}} {
		t.Run(tc.action, func(t *testing.T) {
			restore := f.failWrites(t, tc.table, tc.action)
			defer restore()
			f.expectRollback(t, "/actions/start", nil, 500)
		})
	}
	// A suppressed update is not a SQL error. Admission must still roll back
	// if it cannot bind every approved plan item to its execution step.
	planExec(t, f.h.DB, `CREATE FUNCTION skip_plan_link() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
   IF OLD.seq=(SELECT max(seq) FROM delivery_v2_plan_items WHERE project_id=OLD.project_id) THEN RETURN NULL; END IF;
   RETURN NEW;
 END $$;
 CREATE TRIGGER skip_link BEFORE UPDATE OF execution_id ON delivery_v2_plan_items
 FOR EACH ROW EXECUTE FUNCTION skip_plan_link()`)
	f.expectRollback(t, "/actions/start", nil, 500)
	planExec(t, f.h.DB, `DROP TRIGGER skip_link ON delivery_v2_plan_items;
 CREATE TABLE plan_links(n int);
 CREATE FUNCTION count_plan_links() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN INSERT INTO plan_links VALUES(1); RETURN NULL; END $$;
 CREATE TRIGGER count_links AFTER UPDATE OF execution_id ON delivery_v2_plan_items
 FOR EACH STATEMENT EXECUTE FUNCTION count_plan_links()`)
	f.register(t, 0, "local-user")
	var got workflow.Project
	f.h.API("POST", f.path+"/actions/start", map[string]any{}, 202, &got)
	if !got.PlanFrozen || got.ExecutionRunID == "" || got.ParamSnapshotID == "" {
		t.Fatal("missing kernel admission or snapshot")
	}
	var writes int
	if err := f.h.DB.QueryRow(`SELECT count(*) FROM plan_links`).Scan(&writes); err != nil || writes != 1 || len(got.PlanItems) != 2 {
		t.Fatalf("expected one binding statement for two plan items, got %d statements, %d items: %v", writes, len(got.PlanItems), err)
	}
	for _, item := range got.PlanItems {
		if item.ExecutionID != got.ExecutionRunID || item.ExecutionStepID == "" || item.AttemptCount != 1 || item.ExecutionStatus != "pending" {
			t.Fatalf("plan item %s was not bound once to its queued execution", item.ID)
		}
	}
	f.assertAccounts(t, map[int]string{0: "local-user", 1: ""})
	var n int
	// The delivery task does not supply an account. Dispatch uses the active
	// registration, and leaves the field empty for Agent process identity.
	if err := f.h.DB.QueryRow(`SELECT count(*) FROM exec_steps WHERE run_id=$1 AND executor_type='script' AND coalesce(input_json->>'executeUser','')='' AND input_json->>'scriptDigest' IN ($2,$3)`, got.ExecutionRunID, f.versions[0].Scripts[0].SHA256, f.versions[1].Scripts[0].SHA256).Scan(&n); err != nil || n != 2 {
		t.Fatal("script input or identity mismatch", err)
	}
}

func TestPlanRegistrationNewRetryPostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	f.plan(t)
	// D-06: a retry passes the same precheck gate as a start.
	f.stageAdmission(t)
	f.clearFixtureRegistrations(t)
	planExec(t, f.h.DB, `UPDATE delivery_v2_projects SET status='failed',plan_frozen=true WHERE id=$1`, f.project.ID)
	planExec(t, f.h.DB, `UPDATE delivery_v2_plan_items SET execution_status='failed' WHERE project_id=$1`, f.project.ID)
	f.injectSecond(t)
	// 缺少原快照时先拒绝派发，不应进入第二个版本的登记。换用最新参数后再验证登记失败的原子性。
	f.expectRollback(t, "/actions/retry", nil, http.StatusUnprocessableEntity)
	req := map[string]any{"useLatestParams": true}
	f.rejected(t, "/actions/retry", req, 500)
	planExec(t, f.h.DB, `DROP TRIGGER reject_second ON delivery_version_script_links`)
	for _, tc := range []struct{ table, action string }{{"delivery_v2_events", "execution.retried"}, {"audit_env_events", "delivery.project.retry"}} {
		t.Run(tc.action, func(t *testing.T) {
			restore := f.failWrites(t, tc.table, tc.action)
			defer restore()
			f.expectRollback(t, "/actions/retry", req, 500)
		})
	}
	var got workflow.Project
	f.h.API("POST", f.path+"/actions/retry", req, 202, &got)
	if got.ExecutionRunID == "" || !got.PlanFrozen {
		t.Fatal("new retry was not admitted")
	}
	f.assertAccounts(t, map[int]string{0: "", 1: ""})
}

func (f planRegistryFixture) failedRun(t *testing.T) string {
	t.Helper()
	f.register(t, 0, "lab-runner")
	f.plan(t)
	f.stageAdmission(t)
	var got workflow.Project
	f.h.API("POST", f.path+"/actions/start", map[string]any{}, 202, &got)
	id := got.ExecutionRunID
	if id == "" {
		t.Fatal("no admitted run")
	}
	// No executor advances. Model a terminal failed run with an unmodified
	// frozen input, original run ID and a target attempt to preserve.
	for _, q := range []string{
		`UPDATE exec_targets SET status='failed',attempt_count=1 WHERE run_id=$1`,
		`UPDATE exec_steps SET status='failed' WHERE run_id=$1`,
		`UPDATE exec_runs SET status='failed' WHERE id=$1`,
		`DELETE FROM exec_target_locks WHERE run_id=$1`,
		`UPDATE delivery_v2_plan_items SET execution_status='failed' WHERE execution_id=$1`,
		`UPDATE delivery_v2_projects SET status='failed' WHERE execution_run_id=$1`,
	} {
		planExec(t, f.h.DB, q, id)
	}
	return id
}

func (f planRegistryFixture) checkReuse(t *testing.T, id string, code int, runStatus, projectStatus string) {
	t.Helper()
	resp := f.h.DoRaw("POST", f.path+"/actions/retry", map[string]any{}, nil)
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != code || !strings.Contains(string(raw), id) || strings.Contains(string(raw), "private-marker") {
		t.Fatalf("expected %d with original run reference, got %d, bound=%v", code, resp.StatusCode, strings.Contains(string(raw), id))
	}
	var ok bool
	if err := f.h.DB.QueryRow(`SELECT r.status=$1 AND p.status=$2 AND (SELECT count(*) FROM exec_runs WHERE source_ref=p.id)=1
 FROM exec_runs r JOIN delivery_v2_projects p ON p.execution_run_id=r.id WHERE p.id=$3 AND r.id=$4`, runStatus, projectStatus, f.project.ID, id).Scan(&ok); err != nil || !ok {
		t.Fatal("original run/project mismatch", err)
	}
}

func TestPlanRegistrationReusePostgres(t *testing.T) {
	t.Run("scriptVersionAndAction", func(t *testing.T) {
		f := newPlanRegistry(t, false)
		id := f.failedRun(t)
		var count int
		if err := f.h.DB.QueryRow(`SELECT count(DISTINCT i.to_version_id)
 FROM delivery_v2_plan_items i JOIN exec_steps s ON s.id=i.execution_step_id AND s.run_id=i.execution_id
 WHERE i.execution_id=$1 AND s.executor_type='script' AND s.input_json->>'versionId'=i.to_version_id`, id).Scan(&count); err != nil || count != 2 {
			t.Errorf("two instances of one service require distinct script version bindings, got %d, err=%v", count, err)
		}
		planExec(t, f.h.DB, `CREATE TABLE retry_script_inputs AS SELECT id,input_json FROM exec_steps WHERE run_id=$1 AND executor_type='script'`, id)
		for _, field := range []string{"versionId", "version", "action", "scriptName", "scriptType", "scriptDigest", "serviceName", "product", "sources", "paramSnapshotId"} {
			for _, change := range []string{"remove", "replace"} {
				planExec(t, f.h.DB, `UPDATE exec_steps s SET input_json=CASE WHEN $2='remove' THEN original.input_json-$1::text
 ELSE jsonb_set(original.input_json,ARRAY[$1::text],'"different"') END FROM retry_script_inputs original WHERE original.id=s.id`, field, change)
				before := planState(t, f.h)
				f.checkReuse(t, id, 409, "failed", "failed")
				if before != planState(t, f.h) {
					t.Fatalf("%s %s changed the failed run", change, field)
				}
			}
		}
		planExec(t, f.h.DB, `UPDATE exec_steps s SET input_json=original.input_json FROM retry_script_inputs original WHERE original.id=s.id`)
		f.checkReuse(t, id, 202, "running", "running")
	})
	t.Run("kernelRefusalNeverFallsBack", func(t *testing.T) {
		f := newPlanRegistry(t, false)
		id := f.failedRun(t)
		restore := f.failWrites(t, "exec_events", "run.retried")
		before := planState(t, f.h)
		f.checkReuse(t, id, 409, "failed", "failed")
		if before != planState(t, f.h) {
			t.Fatal("kernel refusal left writes")
		}
		restore()
		planExec(t, f.h.DB, `CREATE TABLE retry_writes(n int);
 CREATE FUNCTION count_retry_writes() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN INSERT INTO retry_writes VALUES(1); RETURN NULL; END $$;
 CREATE TRIGGER count_writes AFTER UPDATE OF attempt_count ON delivery_v2_plan_items
 FOR EACH STATEMENT EXECUTE FUNCTION count_retry_writes()`)
		f.checkReuse(t, id, 202, "running", "running")
		f.assertAccounts(t, map[int]string{0: "lab-runner", 1: ""})
		var writes, items int
		if err := f.h.DB.QueryRow(`SELECT (SELECT count(*) FROM retry_writes),count(*) FROM delivery_v2_plan_items
 WHERE execution_id=$1 AND attempt_count=2 AND execution_status='pending'`, id).Scan(&writes, &items); err != nil || writes != 1 || items != 2 {
			t.Fatalf("retry writes=%d items=%d err=%v", writes, items, err)
		}
	})
	t.Run("externalWorkStillRunning", func(t *testing.T) {
		f := newPlanRegistry(t, false)
		id := f.failedRun(t)
		registry := f.h.Server.Workflows.ExecutionService.Registry
		original, ok := registry.Get("script")
		if !ok {
			t.Fatal("script executor unavailable")
		}
		query := &planQueryProbe{StepExecutor: original, before: func(ctx context.Context) {
			tx, err := f.h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Error(err)
				return
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, "SELECT id FROM delivery_v2_projects WHERE id=$1 FOR UPDATE NOWAIT", f.project.ID); err != nil {
				t.Errorf("external query held the project lock: %v", err)
			}
		}}
		registry.MustRegister(query)
		defer registry.MustRegister(original)
		planExec(t, f.h.DB, `UPDATE exec_targets SET external_ref='synthetic' WHERE run_id=$1 AND step_id IN (SELECT id FROM exec_steps WHERE run_id=$1 AND executor_type='script')`, id)
		before := planState(t, f.h)
		f.checkReuse(t, id, 409, "failed", "failed")
		if !query.seen || before != planState(t, f.h) {
			t.Fatal("in-flight work check bypassed")
		}
	})
	t.Run("storedTaskAccountCannotOverrideRegistration", func(t *testing.T) {
		f := newPlanRegistry(t, false)
		id := f.failedRun(t)
		planExec(t, f.h.DB, `UPDATE exec_steps SET input_json=input_json||'{"executeUser":"private-marker"}'::jsonb WHERE run_id=$1 AND executor_type='script'`, id)
		before := planState(t, f.h)
		f.checkReuse(t, id, 409, "failed", "failed")
		if before != planState(t, f.h) {
			t.Fatal("changed task identity was accepted")
		}
	})
	t.Run("missingRegistrationNoRepair", func(t *testing.T) {
		f := newPlanRegistry(t, false)
		f.failedRun(t)
		f.clearFixtureRegistrations(t)
		f.rejected(t, "/actions/retry", map[string]any{}, 409)
		f.assertAccounts(t, nil)
	})
	for _, tc := range []struct{ name, trigger string }{
		{"missingRetryProject", `CREATE TRIGGER omit BEFORE UPDATE OF status ON delivery_v2_projects
 FOR EACH ROW WHEN (NEW.status='running') EXECUTE FUNCTION omit_retry()`},
		{"missingRetryItem", `CREATE TRIGGER omit BEFORE UPDATE OF attempt_count ON delivery_v2_plan_items
 FOR EACH ROW WHEN (NEW.execution_status='pending') EXECUTE FUNCTION omit_retry()`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPlanRegistry(t, false)
			id := f.failedRun(t)
			planExec(t, f.h.DB, `CREATE FUNCTION omit_retry() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RETURN NULL; END $$;`+tc.trigger)
			before := planState(t, f.h)
			f.checkReuse(t, id, 409, "failed", "failed")
			if before != planState(t, f.h) {
				t.Fatal("missing project binding committed part of the retry")
			}
			var changed int
			if err := f.h.DB.QueryRow(`SELECT count(*) FROM delivery_v2_plan_items WHERE execution_id=$1 AND
 (execution_status<>'failed' OR attempt_count<>1)`, id).Scan(&changed); err != nil || changed != 0 {
				t.Fatalf("partially updated %d retry items: %v", changed, err)
			}
			if countProjectAudit(t, f.h.DB, f.h.EnvID, "delivery.project.retry") != 0 {
				t.Fatal("false success audit")
			}
		})
	}
	t.Run("auditAndEventFailuresRollbackBoth", func(t *testing.T) {
		f := newPlanRegistry(t, false)
		id := f.failedRun(t)
		for _, fault := range []struct{ table, action string }{
			{"audit_env_events", "delivery.project.retry"},
			{"audit_env_events", "execution.retry"},
			{"delivery_v2_events", "execution.retried"},
		} {
			restore := f.failWrites(t, fault.table, fault.action)
			before := planState(t, f.h)
			f.checkReuse(t, id, 409, "failed", "failed")
			restore()
			if before != planState(t, f.h) || countProjectAudit(t, f.h.DB, f.h.EnvID, "execution.retry") != 0 {
				t.Fatalf("retry evidence %s was lost without rolling back the run", fault.action)
			}
		}
		f.checkReuse(t, id, 202, "running", "running")
		if countProjectAudit(t, f.h.DB, f.h.EnvID, "delivery.project.retry") != 1 ||
			countProjectAudit(t, f.h.DB, f.h.EnvID, "execution.retry") != 1 {
			t.Fatal("missing or repeated retry audit")
		}
		// Recovery must not submit the same still-running task again.
		before := planState(t, f.h)
		f.expectRollback(t, "/actions/retry", map[string]any{"useLatestParams": true}, 409)
		if before != planState(t, f.h) {
			t.Fatal("second submission left changes")
		}
	})
	t.Run("runLockConflict", func(t *testing.T) {
		f := newPlanRegistry(t, false)
		id := f.failedRun(t)
		lock, err := f.h.DB.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Rollback()
		if err := execution.LockRunTx(t.Context(), lock, f.h.EnvID, id); err != nil {
			t.Fatal(err)
		}
		before := planState(t, f.h)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		_, err = f.h.Server.Workflows.RetryFailed(ctx, f.h.EnvID, f.project.ID, planOperator(iam.FirstAdminID), workflow.ExecutionOverrides{})
		var gate *workflow.GateError
		if !errors.As(err, &gate) || gate.Status != 409 || len(gate.Violations) != 1 ||
			gate.Violations[0].Code != "retry_requires_reconciliation" || ctx.Err() != nil || before != planState(t, f.h) {
			t.Errorf("retry waited while holding project locks: context=%v err=%v", ctx.Err(), err)
		}
	})
	t.Run("unreadableFrozenParameters", func(t *testing.T) {
		f := newPlanRegistry(t, false)
		f.failedRun(t)
		var digest string
		if err := f.h.DB.QueryRowContext(t.Context(), `SELECT digest FROM delivery_v2_param_snapshots WHERE project_id=$1`, f.project.ID).Scan(&digest); err != nil || digest == "" {
			t.Fatal("missing original digest", err)
		}
		planExec(t, f.h.DB, `UPDATE delivery_v2_param_snapshots SET digest='' WHERE project_id=$1`, f.project.ID)
		f.expectRollback(t, "/actions/retry", nil, 422)
		planExec(t, f.h.DB, `UPDATE delivery_v2_param_snapshots SET digest=$2 WHERE project_id=$1`, f.project.ID, digest)
		for _, bad := range []string{"invalid", "{}", `{"environment||MODE":"private-marker"}`} {
			planExec(t, f.h.DB, `UPDATE delivery_v2_param_snapshots SET values_enc=$2 WHERE project_id=$1`, f.project.ID, bad)
			f.expectRollback(t, "/actions/retry", nil, 422)
		}
	})
}

func TestPlanSnapshotRebindPostgres(t *testing.T) {
	for _, keep := range []bool{false, true} {
		t.Run(fmt.Sprintf("keep=%t", keep), func(t *testing.T) {
			f := newPlanRegistry(t, false)
			runID := f.failedRun(t)
			var original workflow.Project
			f.h.API("GET", f.path, nil, 200, &original)
			if !original.PlanFrozen || original.ParamSnapshotID == "" {
				t.Fatal("missing original snapshot")
			}
			if !slices.Contains(original.AllowedActions, "replan") || slices.Contains(original.AllowedActions, "plan") {
				t.Errorf("failed project plan actions = %v", original.AllowedActions)
			}
			f.expectRollback(t, "/plan", nil, 409)
			f.expectRollback(t, "/plan", map[string]any{"expectedProjectUpdatedAt": original.UpdatedAt.Add(-time.Second)}, 409)
			if keep {
				planExec(t, f.h.DB, "UPDATE delivery_v2_plan_items SET execution_status='succeeded' WHERE id=$1", original.PlanItems[0].ID)
			}
			f.plan(t)
			var current workflow.Project
			f.h.API("GET", f.path, nil, 200, &current)
			if slices.Contains(current.AllowedActions, "replan") != keep || slices.Contains(current.AllowedActions, "plan") == keep {
				t.Errorf("new proposal does not reflect retained history: %v", current.AllowedActions)
			}
			want := ""
			if keep {
				want = original.ParamSnapshotID
				if current.PlanItems[0].ExecutionID != runID {
					t.Error("replan lost successful execution")
				}
			}
			if current.ParamSnapshotID != want || current.PlanFrozen || current.ExecutionRunID != "" || current.VerifyRunID != "" {
				t.Error("new draft did not match its retained history")
			}
			if _, err := readStoredSnapshot(t.Context(), f.h.DB, f.h.Server.Workflows.CredentialKey, f.h.EnvID, original.ParamSnapshotID); err != nil {
				t.Fatal("replan lost original receipt parameters", err)
			}
		})
	}
}

func TestPlanRegistrationHistoryPostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	plan := f.plan(t)
	f.clearFixtureRegistrations(t)
	// A successful target at sequence two must not be renumbered to one.
	kept := plan.Items[1]
	for i, status := range []string{"succeeded_with_warnings", "succeeded"} {
		planExec(t, f.h.DB, `UPDATE delivery_v2_plan_items SET execution_status=$1, execution_id='old-run',execution_step_id='old-step',
 attempt_count=7,check_details='{"evidence":1}',finished_at=now() WHERE id=$2`, status, kept.ID)
		var before, after string
		snapshot := func(dest *string) {
			t.Helper()
			if err := f.h.DB.QueryRow(`SELECT md5(row_to_json(i)::text) FROM delivery_v2_plan_items i WHERE id=$1`, kept.ID).Scan(dest); err != nil {
				t.Fatal(err)
			}
		}
		snapshot(&before)
		plan = f.plan(t)
		snapshot(&after)
		if before != after {
			t.Fatal("successful history or sequence changed")
		}
		f.expectRollback(t, "/plan", nil, 409)
		if i == 0 {
			if plan.Items[0].ID != kept.ID || plan.Items[0].Seq != 2 || plan.Items[1].Seq != 3 {
				t.Fatal("kept history lost original sequence")
			}
			// The remaining fresh item is the next successful fixture.
			kept = plan.Items[1]
			f.clearFixtureRegistrations(t)
		}
	}
	f.assertAccounts(t, nil)
}

func TestPlanRegistrationEmptyScopePostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	for _, scene := range []string{"rollback", "dialingTest"} {
		t.Run(scene, func(t *testing.T) {
			h := f.h
			var p workflow.Project
			base := "/api/v1/environments/" + h.EnvID + "/delivery/projects"
			in := map[string]any{"scenario": scene, "name": scene + "-empty", "product": f.versions[2].Product, "targetVersionId": f.versions[2].ID}
			if scene == workflow.ScenarioDialingTest {
				h.API("POST", base, in, 422, nil)
				delete(in, "targetVersionId")
			}
			h.API("POST", base, in, 201, &p)
			var plan workflow.DeliveryPlan
			h.API("POST", base+"/"+p.ID+"/plan", map[string]any{}, 200, &plan)
			want := workflow.ActionSkip
			if scene == workflow.ScenarioDialingTest {
				want = workflow.ActionCheck
			}
			if len(plan.Items) != 2 || plan.Items[0].Action != want || plan.Items[1].Action != want {
				t.Fatal("unexpected plan action")
			}
			f.assertAccounts(t, nil)
		})
	}
	plan := f.plan(t)
	f.stageAdmission(t)
	f.clearFixtureRegistrations(t)
	planExec(t, f.h.DB, `UPDATE delivery_v2_plan_items SET waived=true WHERE id=$1`, plan.Items[0].ID)
	var started workflow.Project
	f.h.API("POST", f.path+"/actions/start", map[string]any{}, 202, &started)
	for i, pv := range f.versions {
		if plan.Items[1].ToVersionID == pv.ID {
			f.assertAccounts(t, map[int]string{i: ""})
		}
	}
}

func TestPlanRegistrationFinalIdentityPostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	// Change an earlier row during the second registration without changing
	// its digest, ID or rules. Only final identity verification can catch it.
	planExec(t, f.h.DB, `CREATE FUNCTION inject_account_drift() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN UPDATE ops_scripts SET execute_user='different' WHERE environment_id=NEW.environment_id AND id<>NEW.id; RETURN NEW; END $$;
 CREATE TRIGGER drift AFTER INSERT ON ops_scripts FOR EACH ROW EXECUTE FUNCTION inject_account_drift()`)
	f.rejected(t, "/plan", reviewedPlan(t, f.h, f.project.ID), 409)
	f.assertAccounts(t, nil)
}

func TestPlanRegistrationScopePostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	h := f.h
	op, uid := loginWorkflowUser(t, h, "scope-op")
	h.API("PUT", "/api/v1/system/environments/main/members/"+uid, map[string]string{"level": "operate"}, 200, nil)
	before := planState(t, h)
	doWFRequest(t, op, "POST", f.path+"/plan", map[string]any{}, 404)
	h.API("PUT", "/api/v1/system/environments/"+h.EnvID+"/members/"+uid, map[string]string{"level": "read"}, 200, nil)
	doWFRequest(t, op, "POST", f.path+"/plan", map[string]any{}, 403)
	svc := h.Server.Workflows
	for _, kind := range []string{"service_account", "user"} {
		if _, err := svc.GeneratePlan(t.Context(), h.EnvID, f.project.ID, workflow.ProjectPlanRequest{}, httpx.Actor{ID: uid, Username: "scope-op", SubjectType: kind}); err == nil {
			t.Fatal("insufficient authority accepted")
		}
	}
	if before != planState(t, h) {
		t.Fatal("unauthorized call wrote data")
	}
	h.API("PUT", "/api/v1/system/environments/"+h.EnvID+"/members/"+uid, map[string]string{"level": "operate"}, 200, nil)
	if _, err := svc.GeneratePlan(t.Context(), h.EnvID, f.project.ID, workflow.ProjectPlanRequest{}, httpx.Actor{ID: uid, Username: "scope-op", SubjectType: "service_account"}); err == nil {
		t.Fatal("service account gained member access")
	}
	planExec(t, h.DB, `UPDATE delivery_product_versions SET status='importing' WHERE id=$1`, f.versions[2].ID)
	f.expectRollback(t, "/plan", nil, 404)
	planExec(t, h.DB, `UPDATE delivery_product_versions SET status='ready' WHERE id=$1`, f.versions[2].ID)
	doWFRequest(t, op, "POST", f.path+"/plan", map[string]any{}, 200)
	f.assertAccounts(t, map[int]string{0: "", 1: ""})
	planExec(t, h.DB, `UPDATE ops_scripts SET script_status='revoked' WHERE environment_id=$1 AND sha256=$2`, h.EnvID, f.versions[0].Scripts[0].SHA256)
	f.rejected(t, "/plan", reviewedPlan(t, f.h, f.project.ID), 409)
}

// Wait for a real PG lock waiter; timing alone must never decide the race.
func (f planRegistryFixture) behindWriter(t *testing.T, client *sampleproduct.ClusterHarness, action string, n int, change func()) []int {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	holder, err := f.h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback()
	var pid int
	if err := store.LockScripts(t.Context(), holder, f.h.EnvID, false); err != nil {
		t.Fatal(err)
	}
	if err := holder.QueryRow("SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	body := map[string]any{}
	if action == "/plan" {
		body = reviewedPlan(t, f.h, f.project.ID)
	}
	results := make(chan int, n)
	for range n {
		go func() {
			res := client.DoRaw("POST", f.path+action, body, nil)
			_ = res.Body.Close()
			results <- res.StatusCode
		}()
	}
	for {
		var waiting int
		if err := f.h.DB.QueryRowContext(ctx, `SELECT count(*) FROM pg_locks a JOIN pg_locks b USING(locktype,database,classid,objid,objsubid) WHERE a.locktype='advisory' AND a.pid=$1 AND a.granted AND NOT b.granted`, pid).Scan(&waiting); err != nil {
			t.Fatal("registry lock waiter not reached")
		}
		if waiting == n {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if change != nil {
		change()
	}
	if err := holder.Commit(); err != nil {
		t.Fatal(err)
	}
	codes := make([]int, 0, n)
	for range n {
		select {
		case code := <-results:
			codes = append(codes, code)
		case <-ctx.Done():
			t.Fatal("workflow lock wait timeout")
		}
	}
	slices.Sort(codes)
	return codes
}

func TestPlanRegistrationConcurrentPostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	h := f.h
	op, uid := loginWorkflowUser(t, h, "locking-op")
	h.API("PUT", "/api/v1/system/environments/"+h.EnvID+"/members/"+uid, map[string]string{"level": "operate"}, 200, nil)
	t.Run("revokedWhileWaiting", func(t *testing.T) {
		before := planState(t, h)
		codes := f.behindWriter(t, op, "/plan", 1, func() {
			planExec(t, h.DB, `UPDATE iam_memberships SET level='read' WHERE user_id=$1 AND environment_id=$2`, uid, h.EnvID)
		})
		if codes[0] != 403 || planState(t, h) != before {
			t.Fatal("member revocation ignored", codes)
		}
	})
	t.Run("oneWriter", func(t *testing.T) {
		codes := f.behindWriter(t, h, "/plan", 4, nil)
		if !slices.Equal(codes, []int{200, 409, 409, 409}) || countProjectAudit(t, h.DB, h.EnvID, "script.register.from_version") != 2 || countProjectAudit(t, h.DB, h.EnvID, "delivery.plan.generate") != 1 {
			t.Fatal("concurrent plans overwrote a winner", codes)
		}
		f.assertAccounts(t, map[int]string{0: "", 1: ""})
	})
	t.Run("itemChangedWhileWaiting", func(t *testing.T) {
		var before string
		codes := f.behindWriter(t, h, "/plan", 1, func() {
			planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET attempt_count=3 WHERE project_id=$1 AND seq=1`, f.project.ID)
			before = planState(t, h)
		})
		if codes[0] != 409 || before != planState(t, h) {
			t.Fatal("intervening attempt overwritten", codes)
		}
	})
	t.Run("sourceChangedWhileWaiting", func(t *testing.T) {
		var before string
		codes := f.behindWriter(t, h, "/plan", 1, func() {
			planExec(t, h.DB, `UPDATE delivery_live_inventory SET previous_version_id=$1,previous_version=$2 WHERE environment_id=$3 AND target_key='lab-a'`, f.versions[1].ID, f.versions[1].Version, h.EnvID)
			before = planState(t, h)
		})
		if codes[0] != 409 || before != planState(t, h) {
			t.Fatal("stale rollback source accepted", codes)
		}
	})
}

type planQueryProbe struct {
	execution.StepExecutor
	seen   bool
	before func(context.Context)
}

func (p *planQueryProbe) Query(ctx context.Context, _ execution.QueryRequest) (execution.QueryResult, error) {
	p.seen = true
	if p.before != nil {
		p.before(ctx)
	}
	return execution.QueryResult{Status: execution.StatusRunning, Done: false}, nil
}

func TestPlanRegistrationRemovalPostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	h := f.h
	base := "/api/v1/environments/" + h.EnvID
	h.API("PUT", base+"/site/plan", map[string]any{"product": f.project.Product, "versionId": f.versions[0].ID, "bindings": []map[string]any{{"serviceName": "lab", "hosts": []string{"lab-a"}, "replicas": 1}}}, 200, nil)
	var p workflow.Project
	h.API("POST", base+"/delivery/projects", map[string]any{"name": "mixed-removal", "scenario": "deploy", "targetVersionId": f.versions[0].ID}, 201, &p)
	f.project = p
	f.path = base + "/delivery/projects/" + p.ID
	var before string
	codes := f.behindWriter(t, h, "/plan", 1, func() {
		planExec(t, h.DB, `UPDATE delivery_live_inventory SET version_id=$1 WHERE environment_id=$2 AND target_key='lab-b'`, f.versions[1].ID, h.EnvID)
		before = planState(t, h)
	})
	if codes[0] != 409 || before != planState(t, h) {
		t.Fatal("changed removal source was accepted", codes)
	}
	planExec(t, h.DB, `UPDATE delivery_live_inventory SET version_id=$1 WHERE environment_id=$2 AND target_key='lab-b'`, f.versions[2].ID, h.EnvID)
	plan := f.plan(t)
	if it := findPlanItem(t, plan.Items, "lab", "lab-b"); it.Action != workflow.ActionRemove || it.ScriptName != "remove-lab" || it.ToVersionID != f.versions[2].ID {
		t.Fatal("removal script did not bind live version")
	}
	f.assertAccounts(t, map[int]string{0: "", 2: ""})
}

// A stopped project can still own a live execution or verification. Replan
// must keep its only binding until the last outstanding result is known.
func TestDeliveryNewPlanInFlightPostgres(t *testing.T) {
	for _, action := range []string{"/plan", "/actions/retry"} {
		t.Run(strings.TrimPrefix(action, "/"), func(t *testing.T) {
			f := newPlanRegistry(t, false)
			h := f.h
			id := f.failedRun(t)
			refused := func() {
				t.Helper()
				var body map[string]any
				if action == "/plan" {
					body = reviewedPlan(t, h, f.project.ID)
				}
				f.expectRollback(t, action, body, 409)
			}
			planExec(t, h.DB, `UPDATE delivery_v2_projects SET status='stopped' WHERE id=$1`, f.project.ID)
			planExec(t, h.DB, `UPDATE exec_runs SET status='unconfirmed' WHERE id=$1`, id)
			refused()
			planExec(t, h.DB, `UPDATE exec_runs SET status='failed' WHERE id=$1`, id)
			planExec(t, h.DB, `UPDATE exec_targets SET status='unconfirmed' WHERE run_id=$1`, id)
			planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET execution_status='unconfirmed' WHERE project_id=$1`, f.project.ID)
			refused()
			planExec(t, h.DB, `UPDATE exec_targets SET status='failed' WHERE run_id=$1`, id)
			planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET execution_status='failed' WHERE project_id=$1`, f.project.ID)
			planExec(t, h.DB, `INSERT INTO exec_runs(id,environment_id,source_ref,kind,status) VALUES ('prior-verify',$1,$2,'delivery_verify','unconfirmed')`, h.EnvID, f.project.ID)
			planExec(t, h.DB, `UPDATE delivery_v2_projects SET verify_run_id='prior-verify' WHERE id=$1`, f.project.ID)
			refused()
			planExec(t, h.DB, `UPDATE exec_runs SET status='cancelled' WHERE id='prior-verify'`)
			switch action {
			case "/actions/retry":
				h.API("POST", f.path+"/actions/retry", map[string]any{"useLatestParams": true}, 202, nil)
			case "/plan":
				f.plan(t)
			}
			var v, r string
			if err := h.DB.QueryRowContext(t.Context(), "SELECT execution_run_id,verify_run_id FROM delivery_v2_projects WHERE id=$1", f.project.ID).Scan(&r, &v); err != nil || v != "" || r == id || action == "/actions/retry" && r == "" {
				t.Errorf("old run still bound: run=%s verify=%s err=%v", r, v, err)
			}
		})
	}
}

func TestDeliveryResumeOnlyByRetryPostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	id := f.failedRun(t)
	for _, state := range []string{workflow.StatusFailed, workflow.StatusStopped} {
		planExec(t, f.h.DB, `UPDATE delivery_v2_projects SET status=$2 WHERE id=$1`, f.project.ID, state)
		var got workflow.Project
		f.h.API("GET", f.path, nil, 200, &got)
		if slices.Contains(got.AllowedActions, "start") || !slices.Contains(got.AllowedActions, "retry") {
			t.Errorf("%s recovery choices: %v", state, got.AllowedActions)
		}
		f.expectRollback(t, "/actions/start", nil, 409)
	}
	var dispatched workflow.Project
	f.h.API("POST", f.path+"/actions/retry", map[string]any{"maxConcurrency": 2, "batchSize": 1}, 202, &dispatched)
	if dispatched.ExecutionRunID == id || dispatched.ExecutionRunID == "" || dispatched.ParamSnapshotID == "" {
		t.Fatal("changed strategy needs a new run with a frozen snapshot")
	}
}

func TestDeliveryRetryUpdatedPolicyProbePostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	h := f.h
	id := f.failedRun(t)
	reg := h.Server.Execution.Registry
	original, ok := reg.Get("script")
	if !ok {
		t.Fatal("missing executor")
	}
	probe := &planQueryProbe{StepExecutor: original}
	reg.MustRegister(probe)
	defer reg.MustRegister(original)
	planExec(t, h.DB, `UPDATE exec_targets SET external_ref='running' WHERE run_id=$1 AND step_id IN
 (SELECT id FROM exec_steps WHERE run_id=$1 AND executor_type='script')`, id)
	f.expectRollback(t, "/actions/retry", map[string]any{"batchSize": 1}, 409)
	if !probe.seen {
		t.Error("retry with a new strategy did not probe previous jobs")
	}
}

func TestDeliveryRetryHostGatePostgres(t *testing.T) {
	f, first := failedRollingGroup(t)
	h := f.h
	h.API("POST", f.path+"/actions/waive", map[string]string{"planItemId": first.PlanItems[1].ID, "reason": "排除此项"}, 200, nil)
	service := *h.Server.Workflows
	var checked []string
	service.VerifyHosts = func(_ context.Context, env string, hosts []string) error {
		if env != h.EnvID {
			t.Error("wrong target scope")
		}
		checked = hosts
		return errors.New("主机所在环境已经改变")
	}
	for _, cmd := range []string{"retry", "latest", "strategy"} {
		t.Run(cmd, func(t *testing.T) {
			checked = nil
			before := planState(t, h)
			ov := workflow.ExecutionOverrides{UseLatestParams: cmd == "latest"}
			if cmd == "strategy" {
				ov.OverallTimeoutSeconds = 600
			}
			_, err := service.RetryFailed(t.Context(), h.EnvID, first.ID, planOperator(iam.FirstAdminID), ov)
			var gate *workflow.GateError
			if !errors.As(err, &gate) || gate.Status != 422 || len(checked) != 1 || checked[0] != first.PlanItems[0].TargetKey || before != planState(t, h) {
				t.Errorf("target gate: checked=%v err=%v changed=%t", checked, err, before != planState(t, h))
			}
		})
	}
}

// Rows can share a version but never share a source identity. A change to
// one target while the registry is busy must roll back the whole replan.
func TestDeliveryRollbackSourcesPostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	h := f.h
	planExec(t, h.DB, `INSERT INTO delivery_live_inventory
 (environment_id,product,service_name,target_key,target_kind,version,version_id,previous_version,previous_version_id)
 SELECT environment_id,product,service_name,'cluster,'||n,target_kind,version,version_id,previous_version,previous_version_id
 FROM delivery_live_inventory CROSS JOIN generate_series(1,64) n WHERE environment_id=$1 AND target_key='lab-a'`, h.EnvID)
	for _, missing := range []string{"previous_version", "previous_version_id"} {
		planExec(t, h.DB, "UPDATE delivery_live_inventory SET "+missing+"='' WHERE target_key='cluster,2'")
		before := planState(t, h)
		h.API("POST", f.path+"/plan", map[string]any{}, 422, nil)
		if planState(t, h) != before {
			t.Fatalf("missing %s changed plan", missing)
		}
		planExec(t, h.DB, "UPDATE delivery_live_inventory SET previous_version=$1,previous_version_id=$2 WHERE target_key='cluster,2'", f.versions[0].Version, f.versions[0].ID)
	}
	var p workflow.DeliveryPlan
	h.API("POST", f.path+"/plan", map[string]any{}, 200, &p)
	if len(p.Items) != 66 || p.ExecutableCount != 66 {
		t.Fatalf("items=%d executable=%d", len(p.Items), p.ExecutableCount)
	}
	for _, it := range p.Items {
		want := f.versions[0].ID
		if it.TargetKey == "lab-b" {
			want = f.versions[1].ID
		}
		if it.ToVersionID != want || it.Action != workflow.ActionRollback || it.TargetKind != "host" {
			t.Fatalf("incorrect previous version for %s", it.TargetKey)
		}
	}
	for _, tc := range []struct{ name, change string }{
		{"kind", "target_kind='container'"},
		{"label", "previous_version='not-the-previous'"},
		{"priorID", "previous_version_id='wrong-id'"},
		{"current", "version='changed'"},
		{"current-id", "version_id=''"}, {"prior-empty", "previous_version_id=''"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer planExec(t, h.DB, `UPDATE delivery_live_inventory SET target_kind='host',version=$1,previous_version=$2,previous_version_id=$3,version_id=$4
 WHERE target_key='cluster,64'`, f.versions[2].Version, f.versions[0].Version, f.versions[0].ID, f.versions[2].ID)
			var before string
			codes := f.behindWriter(t, h, "/plan", 1, func() {
				planExec(t, h.DB, "UPDATE delivery_live_inventory SET "+tc.change+" WHERE target_key='cluster,64'")
				before = planState(t, h)
			})
			if codes[0] != 409 || before != planState(t, h) {
				t.Fatalf("changed source accepted or partial write: %v", codes)
			}
		})
	}
	t.Run("missing", func(t *testing.T) {
		var before string
		codes := f.behindWriter(t, h, "/plan", 1, func() {
			planExec(t, h.DB, "DELETE FROM delivery_live_inventory WHERE target_key='cluster,64'")
			before = planState(t, h)
		})
		if codes[0] != 409 || before != planState(t, h) {
			t.Fatalf("missing source accepted or partial write: %v", codes)
		}
	})
}

// Only a previous version or successful receipt with both matching ID and label proves deployment.
func TestDeliveryRollbackVersionIdentityPostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	h := f.h
	target, other, different := f.versions[0], f.versions[1], f.versions[2]
	planExec(t, h.DB, `UPDATE delivery_live_inventory SET previous_version=$1,previous_version_id=$2 WHERE target_key='lab-a'`, other.Version, other.ID)
	planExec(t, h.DB, `UPDATE delivery_live_inventory SET version=$1,version_id=$2,previous_version=$3,previous_version_id=$4 WHERE target_key='lab-b'`, other.Version, other.ID, different.Version, different.ID)
	planExec(t, h.DB, `INSERT INTO delivery_live_inventory
 (environment_id,product,service_name,target_key,target_kind,version,version_id,previous_version,previous_version_id)
 SELECT environment_id,product,service_name,n,target_kind,version,version_id,
 CASE WHEN n IN ('prior','label-prior') THEN $2 ELSE previous_version END,
 CASE WHEN n IN ('prior','bad-prior') THEN $1 WHEN n='label-prior' THEN '' ELSE previous_version_id END
 FROM delivery_live_inventory CROSS JOIN unnest(ARRAY['prior','label-prior','bad-prior','history','bad-history','label','waived','other','same']) n WHERE target_key='lab-b'`, target.ID, target.Version)
	planExec(t, h.DB, "UPDATE delivery_live_inventory SET version=$1,version_id=$2 WHERE target_key='same'", target.Version, target.ID)
	planExec(t, h.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status)
 VALUES('past',$1,'past',$2,'deploy','accepted')`, h.EnvID, target.Product)
	planExec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,seq,service_name,target_key,action,to_version,to_version_id,execution_status,waived)
 SELECT n,'past',$1,k,'lab',n,'install',CASE WHEN n='bad-history' THEN $5 ELSE $2 END,
 CASE n WHEN 'label' THEN '' WHEN 'other' THEN $3 ELSE $4 END, 'succeeded',n='waived'
 FROM unnest(ARRAY['history','bad-history','label','waived','other']) WITH ORDINALITY v(n,k)`, h.EnvID, target.Version, different.ID, target.ID, different.Version)

	p := makeRegressionPlan(t, h, target, "version-identity", workflow.ScenarioRollback, "lab")
	const warnings = 8
	if len(p.Warnings) != warnings {
		t.Errorf("warnings=%d want=%d", len(p.Warnings), warnings)
	}
	for _, key := range []string{"lab-a", "lab-b", "prior", "label-prior", "bad-prior", "history", "bad-history", "label", "waived", "other", "same"} {
		it := findPlanItem(t, p.Items, "lab", key)
		if key == "same" {
			if it.Action != workflow.ActionSkip {
				t.Error("instance already on the requested ID must be skipped")
			}
			continue
		}
		known := key == "prior" || key == "history"
		warned := strings.HasPrefix(it.Reason, "警告：")
		if it.Action != workflow.ActionRollback || it.ToVersionID != target.ID || warned == known {
			t.Errorf("%s action=%s warned=%t, want rollback warned=%t", key, it.Action, warned, !known)
		}
	}
	planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET check_status='waived' WHERE id='waived'")
	checked := makeRegressionPlan(t, h, target, "only-check-waived", workflow.ScenarioRollback, "lab")
	it := findPlanItem(t, checked.Items, "lab", "waived")
	if it.Action != workflow.ActionRollback || strings.HasPrefix(it.Reason, "警告：") || len(checked.Warnings) != warnings-1 {
		t.Error("successful execution was lost after waiving just the health check")
	}
}
