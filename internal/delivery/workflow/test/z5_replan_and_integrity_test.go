package workflow_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

// TestZ5ZeroApprovalDeliveryReplanAndAgentDigestIntegrityPostgres verifies all 任务书 Z5 criteria:
//  1. Scenario ① runs end-to-end (import -> plan -> precheck -> generate plan -> start) with ZERO
//     script or plan approval calls; precheck has NO scripts_approved item; plan freezes atomically on start.
//  2. Version upgrade (1.1.0 with changed script digest) auto-registers the new script and executes cleanly.
//  3. ReplanProject (POST .../actions/replan) after partial success + failure preserves succeeded items as
//     history, discards failed/pending items, regenerates remaining items from live site plan, unfreezes
//     the plan back to "planned", and records audit delivery.plan.replan.
//  4. Tampering with the Agent's local signed script registry digest causes the real hiops-agent to REJECT
//     execution (Agent-side signature/digest integrity check remains intact).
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
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &v100)

	// Verify script.register.from_version audit was recorded automatically upon import.
	var regAudit int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND action='script.register.from_version'`, h.EnvID).Scan(&regAudit); err != nil || regAudit < 1 {
		t.Fatalf("expected script.register.from_version audit on import, got count=%d err=%v", regAudit, err)
	}

	jdbcURL, pgUser, pgPass, _ := h.PGTargetSchema()
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": v100.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
			{"serviceName": "auth-svc", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
			{"serviceName": "order-api", "targetEnvironment": "staging", "hosts": []string{h.Agents[1].Name}, "replicas": 1},
			{"serviceName": "report-worker", "targetEnvironment": "staging", "hosts": []string{h.Agents[1].Name}, "replicas": 1},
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
	// Start execution directly without /actions/approve; plan freezes atomically!
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj1.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &proj1)
	if !proj1.PlanFrozen || proj1.PlanDigest == "" {
		t.Fatalf("Z5: expected plan frozen atomically on StartExecution, got frozen=%v digest=%q", proj1.PlanFrozen, proj1.PlanDigest)
	}
	settled1 := waitProjectSettled(t, h, proj1.ID, 30*time.Second)
	if settled1.Status != workflow.StatusPendingAcceptance || settled1.Summary == nil || settled1.Summary.SucceededItems != 5 {
		t.Fatalf("Z5: expected all 5 services deployed without approval, got status=%s summary=%+v", settled1.Status, settled1.Summary)
	}

	// 2. Test ReplanProject (POST .../actions/replan):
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
			{"serviceName": "cfg-core", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
			{"serviceName": "auth-svc", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
			{"serviceName": "order-api", "targetEnvironment": "staging", "hosts": []string{h.Agents[1].Name}, "replicas": 1},
			{"serviceName": "report-worker", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
		},
	}, http.StatusOK, nil)

	var replanned workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projReplan.ID+"/actions/replan", map[string]any{}, http.StatusOK, &replanned)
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
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND action='delivery.plan.replan' AND resource_id=$2`, h.EnvID, projReplan.ID).Scan(&replanAudit); err != nil || replanAudit != 1 {
		t.Fatalf("Z5: expected 1 delivery.plan.replan audit, got count=%d err=%v", replanAudit, err)
	}

	// 3. Import 1.1.0 (changed order-api script digest) & upgrade with ZERO approval actions!
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.1.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var v110 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.1.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &v110)

	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": v110.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1, "spec": map[string]string{"cpu": "1", "memory": "512Mi"}},
			{"serviceName": "auth-svc", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1, "spec": map[string]string{"cpu": "2", "memory": "2Gi"}},
			{"serviceName": "order-api", "targetEnvironment": "staging", "hosts": []string{h.Agents[1].Name}, "replicas": 1, "spec": map[string]string{"cpu": "2", "memory": "4Gi"}},
			{"serviceName": "report-worker", "targetEnvironment": "staging", "hosts": []string{h.Agents[1].Name}, "replicas": 1, "spec": map[string]string{"cpu": "2", "memory": "4Gi"}},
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
	if settledUpg.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("Z5: expected 1.1.0 upgrade with changed script digest to succeed, got %s summary=%+v", settledUpg.Status, settledUpg.Summary)
	}

	// 4. Tamper with Agent local signed script cache (script-registry.signed.json) AND ops_scripts content
	// without updating sha256 -> verify real Agent refuses execution on digest/signature tamper!
	var cfgDigest string
	for _, sc := range v110.Scripts {
		if sc.Service == "cfg-core" {
			cfgDigest = strings.ToLower(sc.SHA256)
			break
		}
	}
	if cfgDigest == "" {
		t.Fatal("missing cfg-core script digest in v110")
	}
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
	if _, err := h.EnvDB().ExecContext(ctx, `UPDATE ops_scripts SET content = content || E'\n# tampered' WHERE lower(sha256)=$1`, cfgDigest); err != nil {
		t.Fatal(err)
	}
	if _, err := h.EnvDB().ExecContext(ctx, `UPDATE ops_script_registry_meta SET revision = revision + 1, updated_at = now()`); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)

	var cmdOut map[string]any
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/commands", map[string]any{
		"name":         "z5-tampered-script-check",
		"hosts":        []string{h.Agents[0].Name},
		"scriptDigest": cfgDigest,
		"scriptType":   "shell",
	}, http.StatusAccepted, &cmdOut)
	runID, _ := cmdOut["runId"].(string)
	if runID == "" {
		runID, _ = cmdOut["id"].(string)
	}
	if runID == "" {
		t.Fatalf("expected runId from ops/commands, got %+v", cmdOut)
	}
	deadline := time.Now().Add(15 * time.Second)
	var finalStatus, lastErr string
	for time.Now().Before(deadline) {
		_, _ = h.Server.ExecutionService().AdvanceRun(ctx, runID)
		var runView struct {
			Status string `json:"status"`
			Error  string `json:"errorMessage"`
		}
		h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/executions/"+runID, nil, http.StatusOK, &runView)
		finalStatus, lastErr = runView.Status, runView.Error
		if finalStatus == "failed" || finalStatus == "succeeded" || finalStatus == "succeeded_with_warnings" {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if finalStatus != "failed" {
		t.Fatalf("Z5: expected real Agent to REJECT tampered script digest, got status=%s err=%q", finalStatus, lastErr)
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
	var selRaw []byte
	if err := db.QueryRowContext(context.Background(), `SELECT selected_services, description, status, current_step
 FROM delivery_v2_projects WHERE env_id=$1 AND id=$2`, envID, projID).Scan(&selRaw, &desc, &status, &step); err != nil {
		t.Fatalf("query project %s: %v", projID, err)
	}
	if err := json.Unmarshal(selRaw, &sel); err != nil {
		t.Fatalf("unmarshal selected_services %q: %v", string(selRaw), err)
	}
	if err := db.QueryRowContext(context.Background(), `SELECT count(*) FROM delivery_v2_plan_items WHERE env_id=$1 AND project_id=$2`, envID, projID).Scan(&planItems); err != nil {
		t.Fatalf("count plan items %s: %v", projID, err)
	}
	return sel, desc, status, step, planItems
}

func countProjectAudit(t *testing.T, db *sql.DB, envID, action string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(context.Background(), `SELECT count(*) FROM audit_env_events
 WHERE project_id=$1 AND action=$2`, envID, action).Scan(&n); err != nil {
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
//   - non-nil empty, blank-only, partial-blank, control/NUL/UTF-8, and >256-rune entries fail with G05 field "selectedServices";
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
		for _, tc := range []struct {
			name   string
			in     []string
			noEcho string
		}{
			{"empty", []string{}, ""},
			{"blank-only", []string{"", "   "}, ""},
			{"partial-blank", []string{"cfg-core", "   "}, ""},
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
//   - omitted selectedServices at create & pre-existing DB rows with [] preserve default full-selection planning;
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
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &pv)
	if len(pv.Services) < 3 {
		t.Fatalf("expected synthetic product version with >=3 services, got %d", len(pv.Services))
	}

	// Bind every service in pv to a synthetic host so planning produces deterministic items for every service.
	bindings := make([]map[string]any, 0, len(pv.Services))
	for i, sv := range pv.Services {
		bindings = append(bindings, map[string]any{
			"serviceName":       sv.Name,
			"targetEnvironment": "staging",
			"hosts":             []string{"lab-node-" + string(rune('1'+i))},
			"replicas":          1,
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
		{"partial-blank", []string{svcA, ""}, ""},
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
	// Go also matches JSON keys case-insensitively. Explicit null must never
	// become an omitted selection, even with older clients' field casing.
	createAlias := map[string]any{
		"name": "reject-aliased-null", "product": sampleproduct.ProductCode,
		"scenario": workflow.ScenarioDeploy, "targetVersionId": pv.ID, "SelectedServices": nil,
	}
	assertWFFieldErrors(t, doWFRequest(t, op, http.MethodPost, base, createAlias, http.StatusUnprocessableEntity), "", "selectedServices")

	// Direct public Go API CreateProject with non-nil empty []string{} -> FieldErrors, ZERO DB write!
	if _, err := h.Server.WorkflowService().CreateProject(ctx, h.EnvID, workflow.CreateProjectRequest{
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
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_projects WHERE env_id=$1`, h.EnvID).Scan(&rejProjCnt); err != nil || rejProjCnt != 0 {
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
		{"patch-partial-blank", map[string]any{"selectedServices": []string{svcA, ""}, "description": "must-not-write"}},
		{"patch-wrong-type", map[string]any{"selectedServices": svcA}},
	} {
		raw := doWFRequest(t, op, http.MethodPatch, base+"/"+omittedProj.ID, tc.body, http.StatusUnprocessableEntity)
		assertWFFieldErrors(t, raw, "", "selectedServices")
	}
	for _, body := range []string{
		`{"SELECTEDSERVICES":null,"description":"must-not-write"}`,
		`{"selectedServices":[],"SelectedServices":["do-not-echo"]}`,
		`{"selectedServices":null,"selectedServices":["do-not-echo"]}`,
	} {
		raw := doWFRequest(t, op, http.MethodPatch, base+"/"+omittedProj.ID, json.RawMessage(body), http.StatusUnprocessableEntity)
		assertWFFieldErrors(t, raw, "do-not-echo", "selectedServices")
	}
	// Direct public Go API UpdateProjectConfig with []string{} -> FieldErrors, ZERO DB write!
	badDesc := "go-must-not-write"
	if _, err := h.Server.WorkflowService().UpdateProjectConfig(ctx, h.EnvID, omittedProj.ID, workflow.UpdateProjectConfigRequest{
		Description:      &badDesc,
		SelectedServices: []string{},
	}, opID, "wf160-op", "user"); err == nil {
		t.Fatal("direct UpdateProjectConfig with []string{} must fail")
	} else if fe, ok := httpx.AsFieldErrors(err); !ok || len(fe.List()) != 1 || fe.List()[0].Field != "selectedServices" {
		t.Fatalf("direct UpdateProjectConfig error = %v, want FieldErrors[selectedServices]", err)
	}
	selDB, descDB, statusDB, stepDB, itemsCnt := queryProjectSelectionRow(t, h.DB, h.EnvID, omittedProj.ID)
	if len(selDB) != 0 || descDB != "initial-desc" || statusDB != workflow.StatusDraft || stepDB != "scene_confirm" || itemsCnt != 0 {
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
	op.API(http.MethodPost, base+"/"+omittedProj.ID+"/actions/replan", map[string]any{}, http.StatusOK, &replanned)
	for label, p := range map[string]workflow.DeliveryPlan{"POST /plan": partialPlan, "GET /plan": previewPlan, "POST /actions/replan": replanned} {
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
	op.API(http.MethodPost, base+"/"+createdPartial.ID+"/actions/plan", map[string]any{}, http.StatusOK, &singlePlan)
	if len(singlePlan.Items) == 0 {
		t.Fatal("expected non-empty plan for explicit single selection")
	}
	for _, it := range singlePlan.Items {
		if it.ServiceName != svcA {
			t.Fatalf("explicit single selection leaked unrelated service %q", it.ServiceName)
		}
	}

	// 5. Legacy DB row preservation & planner fail-closed guards (no silent expansion on corrupted/unmatched selections).
	legacyID := store.UID()
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_projects(
 id, env_id, name, product, scenario, target_version_id, target_version, status, current_step,
 selected_services, force_reinstall_services, description, created_by
) VALUES($1,$2,'legacy-unspecified',$3,'deploy',$4,$5,'draft','scene_confirm','[]'::jsonb,'[]'::jsonb,'pre-existing','seed')`,
		legacyID, h.EnvID, sampleproduct.ProductCode, pv.ID, pv.Version); err != nil {
		t.Fatalf("seed legacy unspecified row: %v", err)
	}
	var legacyPlan workflow.DeliveryPlan
	op.API(http.MethodPost, base+"/"+legacyID+"/plan", map[string]any{}, http.StatusOK, &legacyPlan)
	legacySvcs := map[string]bool{}
	for _, it := range legacyPlan.Items {
		legacySvcs[it.ServiceName] = true
	}
	if len(legacySvcs) != len(pv.Services) {
		t.Fatalf("legacy unspecified row planned %d services, want default all %d", len(legacySvcs), len(pv.Services))
	}

	corruptID := store.UID()
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_projects(
 id, env_id, name, product, scenario, target_version_id, target_version, status, current_step,
 selected_services, force_reinstall_services, description, created_by
) VALUES($1,$2,'legacy-blank-only',$3,'deploy',$4,$5,'draft','scene_confirm','["","   "]'::jsonb,'[]'::jsonb,'corrupted','seed')`,
		corruptID, h.EnvID, sampleproduct.ProductCode, pv.ID, pv.Version); err != nil {
		t.Fatalf("seed blank-only row: %v", err)
	}
	rawCorrupt := doWFRequest(t, op, http.MethodPost, base+"/"+corruptID+"/plan", map[string]any{}, http.StatusUnprocessableEntity)
	assertWFFieldErrors(t, rawCorrupt, "", "selectedServices")
	_, _, cStatus, cStep, cItems := queryProjectSelectionRow(t, h.DB, h.EnvID, corruptID)
	if cStatus != workflow.StatusDraft || cStep != "scene_confirm" || cItems != 0 {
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
	if uStatus != workflow.StatusDraft || uStep != "scene_confirm" || uItems != 0 {
		t.Fatalf("unmatched selection plan rejection mutated DB: status=%s step=%s items=%d", uStatus, uStep, uItems)
	}

	// 6. Missing project -> 404; frozen project -> 409 (status priority preserved even when selectedServices=[]).
	doWFRequest(t, op, http.MethodPatch, base+"/no-such-project-160", map[string]any{"selectedServices": []string{}}, http.StatusNotFound)
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_projects SET plan_frozen=true WHERE env_id=$1 AND id=$2`, h.EnvID, createdPartial.ID); err != nil {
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
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &pv)
	svcA := pv.Services[0].Name
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": pv.ID,
		"bindings":  []map[string]any{{"serviceName": svcA, "targetEnvironment": "staging", "hosts": []string{"h1"}, "replicas": 1}},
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
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_projects WHERE env_id=$1`, envB.ID).Scan(&envBCount); err != nil || envBCount != 0 {
		t.Fatalf("expected 0 projects in envB, got %d err=%v", envBCount, err)
	}

	// Revoked opA -> immediate 404.
	h.API(http.MethodDelete, "/api/v1/system/environments/"+h.EnvID+"/members/"+opAID, nil, http.StatusOK, nil)
	doWFRequest(t, opA, http.MethodPatch, baseA+"/"+projA.ID, map[string]any{"selectedServices": []string{svcA}}, http.StatusNotFound)
}
