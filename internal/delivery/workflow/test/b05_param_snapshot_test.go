package workflow_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

// TestB05ParamSnapshotFreezeNoPlaintextAndRetryLatestPostgres verifies all 4 B05 requirements:
// 1) Parameter decryption failure -> StartExecution returns 422 params_unavailable and creates 0 exec_runs;
// 2) Mutating site params after StartExecution does not affect frozen snapshot, live inventory digest, or acceptance report;
// 3) exec_steps.input_json never stores plaintext params or passwords (only paramSnapshotId);
// 4) RetryFailed with useLatestParams=true creates a new snapshot and logs old & new digests in events.
func TestB05ParamSnapshotFreezeNoPlaintextAndRetryLatestPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 2)
	h.AllowLocalOutbound()

	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var v100 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &v100)

	// Approve scripts in env so precheck passes.
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/product-versions/"+v100.ID+"/scripts/approve", map[string]any{
		"executeUser": sampleproduct.CurrentOSUser(t),
		"comment":     "B05 测试批准",
	}, http.StatusOK, nil)

	jdbcURL, pgUser, pgPass, _ := h.PGTargetSchema()
	saveParams := func(portBase string) {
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
				{"key": "SERVICE_PORT_BASE", "scope": "environment", "value": portBase},
			},
		}, http.StatusOK, nil)
	}
	saveParams("18080")

	// Run precheck so gate is satisfied.
	var pre site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{
		"versionId": v100.ID,
	}, http.StatusCreated, &pre)
	if !pre.GateSatisfied {
		t.Fatalf("expected precheck gate satisfied, got %+v", pre)
	}

	// ---- Case 1: Simulate parameter decrypt failure (wrong credential key) -> 422 params_unavailable & 0 exec_runs ----
	var projFail workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":            "b05-decrypt-fail",
		"product":         sampleproduct.ProductCode,
		"scenario":        workflow.ScenarioDeploy,
		"targetVersionId": v100.ID,
	}, http.StatusCreated, &projFail)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projFail.ID+"/plan", map[string]any{}, http.StatusOK, nil)

	origKey := h.Server.SiteService().CredentialKey
	h.Server.SiteService().CredentialKey = strings.Repeat("ff", 32)
	failResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projFail.ID+"/actions/start", map[string]any{}, nil)
	failBody, _ := io.ReadAll(failResp.Body)
	_ = failResp.Body.Close()
	h.Server.SiteService().CredentialKey = origKey

	if failResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("Case 1: expected 422 on param decrypt failure, got %d body=%s", failResp.StatusCode, string(failBody))
	}
	if !strings.Contains(string(failBody), "params_unavailable") {
		t.Fatalf("Case 1: expected params_unavailable in 422 response, got %s", string(failBody))
	}
	var runCount int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM exec_runs WHERE source_ref=$1`, projFail.ID).Scan(&runCount); err != nil || runCount != 0 {
		t.Fatalf("Case 1: expected 0 exec_runs created on param decrypt failure, got %d err=%v", runCount, err)
	}

	// ---- Case 2 & 3: Normal StartExecution freezes snapshot, exec_steps.input_json has no plaintext params/password,
	//                  mutating params right after start does not alter ledger digest or acceptance report ----
	var proj workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":            "b05-freeze-proj",
		"product":         sampleproduct.ProductCode,
		"scenario":        workflow.ScenarioDeploy,
		"targetVersionId": v100.ID,
	}, http.StatusCreated, &proj)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/plan", map[string]any{}, http.StatusOK, nil)

	var started workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &started)
	if started.ParamSnapshotID == "" {
		t.Fatal("Case 2: expected non-empty paramSnapshotId on started project")
	}

	// Immediately mutate SERVICE_PORT_BASE to 29999 after execution starts!
	saveParams("29999")

	settled := waitProjectSettled(t, h, proj.ID, 30*time.Second)
	if settled.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("Case 2: expected project pending_acceptance, got %s (%+v)", settled.Status, settled.Summary)
	}

	// Case 3: Check exec_steps.input_json contains NO plaintext param values or passwords!
	rows, err := h.DB.QueryContext(ctx, `SELECT executor_type, input_json::text FROM exec_steps WHERE run_id=$1`, settled.ExecutionRunID)
	if err != nil {
		t.Fatal(err)
	}
	stepCount := 0
	for rows.Next() {
		var exType, inputText string
		if err := rows.Scan(&exType, &inputText); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		stepCount++
		if !strings.Contains(inputText, "paramSnapshotId") {
			rows.Close()
			t.Fatalf("Case 3: step (%s) input_json missing paramSnapshotId: %s", exType, inputText)
		}
		for _, forbidden := range []string{`"params"`, `"password"`, pgPass, "18080", "29999"} {
			if forbidden != "" && strings.Contains(inputText, forbidden) {
				rows.Close()
				t.Fatalf("Case 3: step (%s) input_json leaked forbidden token %q: %s", exType, forbidden, inputText)
			}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatal(err)
	}
	rows.Close()
	if stepCount == 0 {
		t.Fatal("Case 3: expected >0 exec_steps")
	}

	// Verify snapshot digest matches live inventory param_snapshot_digest.
	var snapDigest string
	if err := h.DB.QueryRowContext(ctx, `SELECT digest FROM delivery_v2_param_snapshots WHERE id=$1`, started.ParamSnapshotID).Scan(&snapDigest); err != nil || snapDigest == "" {
		t.Fatalf("Case 2: expected snapshot row %s in delivery_v2_param_snapshots, err=%v", started.ParamSnapshotID, err)
	}
	var liveResp struct {
		Items []site.LiveInventoryEntry `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory?product="+sampleproduct.ProductCode, nil, http.StatusOK, &liveResp)
	if len(liveResp.Items) == 0 {
		t.Fatal("Case 2: expected live inventory rows")
	}
	for _, it := range liveResp.Items {
		if it.ParamSnapshotDigest != snapDigest {
			t.Fatalf("Case 2: live inventory %s@%s param_snapshot_digest=%q, want frozen snapshot digest %q",
				it.ServiceName, it.TargetKey, it.ParamSnapshotDigest, snapDigest)
		}
	}

	// Verify & Accept -> acceptance report must record OLD frozen value (18080), not mutated 29999, and DB_PASSWORD redacted!
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/verify", map[string]any{}, http.StatusOK, nil)
	var report workflow.AcceptanceReport
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/accept", map[string]any{}, http.StatusOK, &report)

	snap := report.Snapshot
	foundPort := ""
	foundPwd := ""
	for _, p := range snap.RedactedParams {
		if p.Key == "SERVICE_PORT_BASE" {
			foundPort = p.Value
		}
		if p.Key == "DB_PASSWORD" {
			foundPwd = p.Value
		}
	}
	if foundPort != "18080" {
		t.Fatalf("Case 2: acceptance report SERVICE_PORT_BASE=%q, want frozen value 18080", foundPort)
	}
	if foundPwd != "已设置" {
		t.Fatalf("Case 2: acceptance report DB_PASSWORD=%q, want redacted '已设置'", foundPwd)
	}

	// ---- Case 4: Retry with useLatestParams=true creates a new snapshot and records old & new digests in events ----
	saveParams("18080")
	var projRetry workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name":            "b05-retry-latest",
		"product":         sampleproduct.ProductCode,
		"scenario":        workflow.ScenarioDeploy,
		"targetVersionId": v100.ID,
	}, http.StatusCreated, &projRetry)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projRetry.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	var startedRetry workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projRetry.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &startedRetry)
	oldSnapID := startedRetry.ParamSnapshotID
	_ = waitProjectSettled(t, h, projRetry.ID, 30*time.Second)

	// Mark one kernel step + plan item + project failed to test RetryFailed with useLatestParams=true.
	if _, err := h.DB.ExecContext(ctx, `UPDATE exec_steps SET status='failed' WHERE id IN (SELECT execution_step_id FROM delivery_v2_plan_items WHERE project_id=$1 AND service_name='cfg-core')`, projRetry.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `UPDATE exec_runs SET status='failed' WHERE id=(SELECT execution_run_id FROM delivery_v2_projects WHERE id=$1)`, projRetry.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_plan_items SET execution_status='failed' WHERE project_id=$1 AND service_name='cfg-core'`, projRetry.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_projects SET status='failed' WHERE id=$1`, projRetry.ID); err != nil {
		t.Fatal(err)
	}
	saveParams("31337")

	var retried workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projRetry.ID+"/actions/retry", map[string]any{
		"useLatestParams": true,
	}, http.StatusAccepted, &retried)
	if retried.ParamSnapshotID == "" || retried.ParamSnapshotID == oldSnapID {
		t.Fatalf("Case 4: expected new paramSnapshotId after retry with useLatestParams=true, old=%q new=%q", oldSnapID, retried.ParamSnapshotID)
	}
	_ = waitProjectSettled(t, h, projRetry.ID, 30*time.Second)

	var oldDig, newDig string
	_ = h.DB.QueryRowContext(ctx, `SELECT digest FROM delivery_v2_param_snapshots WHERE id=$1`, oldSnapID).Scan(&oldDig)
	_ = h.DB.QueryRowContext(ctx, `SELECT digest FROM delivery_v2_param_snapshots WHERE id=$1`, retried.ParamSnapshotID).Scan(&newDig)
	if oldDig == "" || newDig == "" || oldDig == newDig {
		t.Fatalf("Case 4: expected distinct non-empty snapshot digests, old=%q new=%q", oldDig, newDig)
	}

	var evCount int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_events WHERE project_id=$1 AND payload::text LIKE '%'||$2||'%' AND payload::text LIKE '%'||$3||'%'`,
		projRetry.ID, oldDig, newDig).Scan(&evCount); err != nil || evCount == 0 {
		t.Fatalf("Case 4: expected retry event containing both old (%s) and new (%s) snapshot digests, got count=%d err=%v", oldDig, newDig, evCount, err)
	}

	// Verify v154 migration replay cleanly scrubs any legacy plaintext params/password from exec_steps.input_json.
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO exec_runs(id,env_id,kind,name,status) VALUES('b05-legacy-run','main','delivery_plan','legacy','succeeded')`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO exec_steps(id,run_id,step_key,name,executor_type,input_json)
 VALUES('b05-legacy-step','b05-legacy-run','s1','legacy','sqlTool','{"sqlFile":"/a.sql","password":"leaked","params":{"k":"v"}}'::jsonb)`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, workflow.ParamSnapshotSchema); err != nil {
		t.Fatalf("replay v154 ParamSnapshotSchema failed: %v", err)
	}
	var scrubbed string
	if err := h.DB.QueryRowContext(ctx, `SELECT input_json::text FROM exec_steps WHERE id='b05-legacy-step'`).Scan(&scrubbed); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(scrubbed, "leaked") || strings.Contains(scrubbed, `"password"`) || strings.Contains(scrubbed, `"params"`) {
		t.Fatalf("v154 migration failed to scrub legacy exec_steps.input_json: %s", scrubbed)
	}
}
