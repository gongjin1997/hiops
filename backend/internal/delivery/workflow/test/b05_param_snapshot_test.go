package workflow_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/testkit/sampleproduct"
)

type workflowGateResponse struct {
	Error struct {
		Code    string
		Details struct{ Violations []httpx.GateViolation }
	}
}

// A rejected command must leave the original project, attempts, snapshots and runs intact.
func checkB05Rejection(t *testing.T, h *sampleproduct.ClusterHarness, id, action string, body map[string]any, code string, forbidden ...string) {
	t.Helper()
	state := func() string {
		t.Helper()
		var data string
		err := h.DB.QueryRow(`SELECT jsonb_build_array(status, current_step, plan_frozen, param_snapshot_id, execution_run_id, verify_run_id,
 (SELECT count(*) FROM delivery_v2_param_snapshots WHERE project_id=$1),
 (SELECT count(*) FROM exec_runs WHERE source_ref=$1),
 (SELECT sum(attempt_count) FROM delivery_v2_plan_items WHERE project_id=$1),
 (SELECT count(*) FROM delivery_v2_events WHERE project_id=$1 AND event_type IN ('params.snapshot_refreshed','execution.retried')))::text
 FROM delivery_v2_projects WHERE id=$1`, id).Scan(&data)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	before := state()
	var logs bytes.Buffer
	status, raw := func() (int, []byte) {
		defer log.SetOutput(log.Writer())
		log.SetOutput(&logs)
		resp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+id+"/actions/"+action, body, nil)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, data
	}()
	var records string
	if err := h.DB.QueryRow(`SELECT coalesce(string_agg(record, ''), '') FROM (
 SELECT message || payload::text AS record FROM delivery_v2_events WHERE project_id=$1
 UNION ALL SELECT detail::text FROM audit_env_events WHERE environment_id=$2
 UNION ALL SELECT detail::text FROM audit_platform_logs
) AS records`, id, h.EnvID).Scan(&records); err != nil {
		t.Fatal(err)
	}
	for _, value := range forbidden {
		if value != "" && (bytes.Contains(raw, []byte(value)) || strings.Contains(logs.String(), value) || strings.Contains(records, value)) {
			t.Fatalf("%s exposed parameter or storage details in the response, logs, events or audit", action)
		}
	}
	if after := state(); after != before {
		t.Fatalf("%s changed execution state on rejection: before=%s after=%s", action, before, after)
	}
	if status != http.StatusUnprocessableEntity {
		t.Fatalf("%s: expected 422, got %d", action, status)
	}
	var result workflowGateResponse
	if err := json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}
	wantCode, gate := httpx.ErrCodeGateUnsatisfied, "precheck"
	if code == "params_unavailable" {
		wantCode, gate = code, "params"
	}
	v := result.Error.Details.Violations
	if result.Error.Code != wantCode || len(v) != 1 || v[0].Gate != gate || v[0].Code != code || v[0].Message == "" {
		t.Fatalf("%s: expected 422 %s with %s/%s, got %s", action, wantCode, gate, code, result.Error.Code)
	}
}

// TestB05ParamSnapshotFreezeNoPlaintextAndRetryLatestPostgres verifies all 4 B05 requirements:
// 1) Parameter decryption failure -> StartExecution returns 422 params_unavailable and creates 0 exec_runs;
// 2) Mutating site params after StartExecution does not affect frozen snapshot, live inventory digest, or acceptance report;
// 3) exec_steps.input_json never stores plaintext params or passwords (only paramSnapshotId);
// 4) RetryFailed with useLatestParams=true creates a new snapshot and logs old & new digests in events.
func TestB05ParamSnapshotFreezeNoPlaintextAndRetryLatestPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 2)
	h.AllowLocalOutbound()

	kit, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	kit.ManifestV2.Parameters = append(kit.ManifestV2.Parameters, version.ParamDefinition{
		Key: "LEGACY_LABEL", Scope: "service", Service: "auth-svc", Type: "secret",
	}, version.ParamDefinition{
		Key: "SITE_TITLE", Scope: "environment", Type: "string", DefaultValue: "frozen-site-title",
	}, version.ParamDefinition{
		Key: "PROTECTED_LABEL", Scope: "service", Service: "auth-svc", Type: "secret", DefaultValue: "frozen-hidden-label",
	})
	raw, err := json.Marshal(kit.ManifestV2)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kit.ManifestV2Path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	var v100 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"sourcePath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &v100)

	jdbcURL, pgUser, pgPass, _ := h.RegisterSampleERP()
	saveParams := func(portBase string) {
		h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
			"product":   sampleproduct.ProductCode,
			"versionId": v100.ID,
			"bindings": []map[string]any{
				{"serviceName": "cfg-core", "hosts": []string{h.Agents[0].Name, h.Agents[1].Name}, "replicas": 1},
				{"serviceName": "auth-svc", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
				{"serviceName": "order-api", "hosts": []string{h.Agents[1].Name}, "replicas": 1},
				{"serviceName": "report-worker", "hosts": []string{h.Agents[1].Name}, "replicas": 1},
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

	// The previous version stored both values as ordinary text. The new
	// version protects just the service override, without another plan save.
	planExec(t, h.DB, `INSERT INTO delivery_site_param_values
 (id,environment_id,product,scope,service_name,param_key,value_text) VALUES
 ('b05-global',$1,$2,'environment','','LEGACY_LABEL','public-label'),
 ('b05-service',$1,$2,'service','auth-svc','LEGACY_LABEL','retained-label')`, h.EnvID, sampleproduct.ProductCode)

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

	var encrypted string
	if err := h.DB.QueryRow(`SELECT value_text FROM delivery_site_param_values WHERE environment_id=$1 AND product=$2 AND param_key='DB_PASSWORD'`,
		h.EnvID, sampleproduct.ProductCode).Scan(&encrypted); err != nil || encrypted == "" || encrypted == pgPass {
		t.Fatalf("expected an encrypted password fixture, err=%v", err)
	}
	forbidden := []string{pgPass, encrypted, "jdbc:postgresql://", "delivery_site_param_values"}
	badKey := func(t *testing.T, key *string) {
		origKey := *key
		*key = strings.Repeat("ff", 32)
		t.Cleanup(func() { *key = origKey })
	}
	t.Run("decrypt", func(t *testing.T) {
		badKey(t, &h.Server.Sites.CredentialKey)
		checkB05Rejection(t, h, projFail.ID, "start", map[string]any{}, "params_unavailable", forbidden...)
	})
	t.Run("snapshot_seal", func(t *testing.T) {
		wf := h.Server.Workflows
		orig := wf.CredentialKey
		wf.CredentialKey = "invalid-test-key"
		t.Cleanup(func() { wf.CredentialKey = orig })
		checkB05Rejection(t, h, projFail.ID, "start", map[string]any{}, "params_unavailable", forbidden...)
	})
	t.Run("snapshot_missing_after_insert", func(t *testing.T) {
		planExec(t, h.DB, `CREATE FUNCTION omit_b05() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
 CREATE TRIGGER omit_b05 BEFORE INSERT ON delivery_v2_param_snapshots FOR EACH ROW EXECUTE FUNCTION omit_b05()`)
		defer planExec(t, h.DB, "DROP TRIGGER omit_b05 ON delivery_v2_param_snapshots")
		checkB05Rejection(t, h, projFail.ID, "start", map[string]any{}, "params_unavailable", forbidden...)
	})
	// Break the two reads in the same planning view independently, in this test's private schema.
	for _, tc := range []struct{ table, code string }{
		{"delivery_site_param_values", "params_unavailable"},
		{"config_certificates", "PRECHECK_DIGEST_ERROR"},
	} {
		t.Run(tc.table, func(t *testing.T) {
			if _, err := h.DB.Exec("ALTER TABLE " + tc.table + " RENAME TO b05_unavailable"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if _, err := h.DB.Exec("ALTER TABLE b05_unavailable RENAME TO " + tc.table); err != nil {
					t.Fatal(err)
				}
			})
			checkB05Rejection(t, h, projFail.ID, "start", map[string]any{}, tc.code, forbidden...)
		})
	}
	var runCount int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM exec_runs WHERE source_ref=$1`, projFail.ID).Scan(&runCount); err != nil || runCount != 0 {
		t.Fatalf("Case 1: expected 0 exec_runs created on param decrypt failure, got %d err=%v", runCount, err)
	}
	var snapshotCount int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_param_snapshots WHERE project_id=$1`, projFail.ID).Scan(&snapshotCount); err != nil || snapshotCount != 0 {
		t.Fatalf("Case 1: expected 0 snapshots after rejection, got %d err=%v", snapshotCount, err)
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
	var protected bool
	if err := h.DB.QueryRowContext(ctx, `SELECT redacted_json::text NOT LIKE '%retained-label%'
 AND redacted_json::text LIKE '%public-label%'
 AND redacted_json::text NOT LIKE '%frozen-hidden-label%'
 AND redacted_json::text LIKE '%frozen-site-title%' FROM delivery_v2_param_snapshots WHERE id=$1`,
		started.ParamSnapshotID).Scan(&protected); err != nil || !protected {
		t.Errorf("snapshot did not apply version protection by scope: %v", err)
	}

	// Immediately mutate SERVICE_PORT_BASE to 29999 after execution starts!
	saveParams("29999")

	settled := waitProjectSettled(t, h, proj.ID, 30*time.Second)
	if settled.Status != workflow.StatusPendingVerification {
		t.Fatalf("Case 2: expected project pending_verification, got %s (%+v)", settled.Status, settled.Summary)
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
		if exType != "sendArtifact" && !strings.Contains(inputText, "paramSnapshotId") {
			rows.Close()
			t.Fatalf("Case 3: step (%s) input_json missing paramSnapshotId", exType)
		}
		for _, forbidden := range []string{`"params"`, `"password"`, pgPass, "18080", "29999", "frozen-site-title", "frozen-hidden-label"} {
			if forbidden != "" && strings.Contains(inputText, forbidden) {
				rows.Close()
				t.Fatalf("Case 3: step (%s) input_json leaked parameter data", exType)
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

	// A stand-alone verification has to capture parameters inside the verify transaction.
	t.Run("dialing_verify_decrypt", func(t *testing.T) {
		base := "/api/v1/environments/" + h.EnvID + "/delivery/projects"
		var dial workflow.Project
		h.API(http.MethodPost, base, map[string]any{
			"name": "b05-dial", "product": sampleproduct.ProductCode,
			"scenario": workflow.ScenarioDialingTest,
		}, http.StatusCreated, &dial)
		h.API(http.MethodPost, base+"/"+dial.ID+"/plan", map[string]any{}, http.StatusOK, nil)
		badKey(t, &h.Server.Sites.CredentialKey)
		checkB05Rejection(t, h, dial.ID, "verify", map[string]any{}, "params_unavailable", forbidden...)
	})

	// Verify & Accept -> acceptance report must record OLD frozen value (18080), not mutated 29999, and DB_PASSWORD redacted!
	t.Run("verify_frozen_decrypt", func(t *testing.T) {
		badKey(t, &h.Server.Workflows.CredentialKey)
		checkB05Rejection(t, h, proj.ID, "verify", map[string]any{}, "params_unavailable", forbidden...)
	})
	verifyAndWaitSettled(t, h, proj.ID, 30*time.Second)
	var report workflow.AcceptanceReport
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/accept", map[string]any{}, http.StatusOK, &report)

	snap := report.Snapshot
	foundPort := ""
	foundPwd := ""
	legacySeen := 0
	var title, hidden string
	for _, p := range snap.RedactedParams {
		if p.Key == "SITE_TITLE" && !p.Sensitive {
			title = p.Value
		}
		if p.Key == "PROTECTED_LABEL" && p.Sensitive {
			hidden = p.Value
		}
		if p.Key == "LEGACY_LABEL" {
			legacySeen++
			if p.Scope == "service" && (!p.Sensitive || p.Value != "已设置") ||
				p.Scope == "environment" && (p.Sensitive || p.Value != "public-label") {
				t.Error("acceptance lost version-specific protection")
			}
		}
		if p.Key == "SERVICE_PORT_BASE" {
			foundPort = p.Value
		}
		if p.Key == "DB_PASSWORD" {
			foundPwd = p.Value
		}
	}
	if title != "frozen-site-title" || hidden != "已设置" {
		t.Error("defaults missing or incorrectly masked in acceptance")
	}
	if foundPort != "18080" {
		t.Fatalf("Case 2: acceptance report SERVICE_PORT_BASE=%q, want frozen value 18080", foundPort)
	}
	if foundPwd != "已设置" {
		t.Fatal("Case 2: acceptance report DB_PASSWORD must be redacted as '已设置'")
	}
	if legacySeen != 2 {
		t.Errorf("legacy parameter scopes in acceptance=%d", legacySeen)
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
	if done := waitProjectSettled(t, h, projRetry.ID, 30*time.Second); done.Status != workflow.StatusPendingVerification || oldSnapID == "" {
		t.Fatalf("Case 4: expected successful initial execution with a snapshot, got %s", done.Status)
	}

	// Model a failed deployment, including the concrete target. A successful
	// target with a failed plan item is conflicting evidence, not a retry.
	// A failed target also leaves the preceding successful deployment in inventory.
	for _, previous := range liveResp.Items {
		if previous.ServiceName == "cfg-core" && previous.TargetKey == h.Agents[0].Name {
			h.SeedInventory(t, previous)
		}
	}
	planExec(t, h.DB, `UPDATE exec_targets SET status='failed',external_ref='' WHERE target_key=$2 AND step_id IN
 (SELECT execution_step_id FROM delivery_v2_plan_items WHERE project_id=$1 AND service_name='cfg-core' AND target_key=$2)`, projRetry.ID, h.Agents[0].Name)
	if _, err := h.DB.ExecContext(ctx, `UPDATE exec_steps SET status='failed' WHERE id IN (SELECT execution_step_id FROM delivery_v2_plan_items WHERE project_id=$1 AND service_name='cfg-core' AND target_key=$2)`, projRetry.ID, h.Agents[0].Name); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `UPDATE exec_runs SET status='failed' WHERE id=(SELECT execution_run_id FROM delivery_v2_projects WHERE id=$1)`, projRetry.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_plan_items SET execution_status='failed' WHERE project_id=$1 AND service_name='cfg-core' AND target_key=$2`, projRetry.ID, h.Agents[0].Name); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_projects SET status='failed' WHERE id=$1`, projRetry.ID); err != nil {
		t.Fatal(err)
	}
	saveParams("31337")
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": sampleproduct.ProductCode, "versionId": v100.ID,
		"parameters": []map[string]any{{"key": "SITE_TITLE", "scope": "environment", "value": "updated-title"}},
	}, http.StatusOK, nil)

	t.Run("retry_latest_decrypt", func(t *testing.T) {
		badKey(t, &h.Server.Sites.CredentialKey)
		checkB05Rejection(t, h, projRetry.ID, "retry", map[string]any{"useLatestParams": true}, "params_unavailable", forbidden...)
	})
	t.Run("retry_frozen_decrypt", func(t *testing.T) {
		badKey(t, &h.Server.Workflows.CredentialKey)
		checkB05Rejection(t, h, projRetry.ID, "retry", map[string]any{"overallTimeoutSeconds": 300}, "params_unavailable", forbidden...)
	})
	t.Run("retry_original_run_decrypt", func(t *testing.T) {
		badKey(t, &h.Server.Workflows.CredentialKey)
		checkB05Rejection(t, h, projRetry.ID, "retry", map[string]any{}, "params_unavailable", forbidden...)
	})

	// D-06: retrying with changed parameters dispatches a new input, so the
	// precheck has to be run again for it, as for a start.
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v100.ID}, http.StatusCreated, nil)
	var retried workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projRetry.ID+"/actions/retry", map[string]any{
		"useLatestParams": true,
	}, http.StatusAccepted, &retried)
	if retried.ParamSnapshotID == "" || retried.ParamSnapshotID == oldSnapID || retried.ExecutionRunID == startedRetry.ExecutionRunID {
		t.Fatalf("Case 4: expected new paramSnapshotId after retry with useLatestParams=true, old=%q new=%q", oldSnapID, retried.ParamSnapshotID)
	}
	if done := waitProjectSettled(t, h, projRetry.ID, 30*time.Second); done.Status != workflow.StatusPendingVerification {
		t.Fatalf("Case 4: retry failed with status %s", done.Status)
	}
	req := execution.DispatchRequest{EnvID: h.EnvID, RunID: retried.ExecutionRunID, TargetKey: h.Agents[0].Name, TargetKind: execution.TargetHost}
	src := site.ParameterSource{Product: sampleproduct.ProductCode, VersionID: v100.ID, Version: v100.Version, ServiceName: "cfg-core", SnapshotID: retried.ParamSnapshotID}
	if params, err := h.Server.Sites.StepParameters(ctx, req, src); err != nil || params["SERVICE_PORT_BASE"] != "31337" {
		t.Fatalf("cannot read parameters of retried step: %v", err)
	}
	stale := req
	stale.RunID = startedRetry.ExecutionRunID
	if _, err := h.Server.Sites.StepParameters(ctx, stale, src); err == nil {
		t.Error("previous run accessed new parameters")
	}
	src.SnapshotID = oldSnapID
	if _, err := h.Server.Sites.StepParameters(ctx, req, src); err == nil {
		t.Error("retry accessed previous parameters")
	}
	refreshed, err := readStoredSnapshot(ctx, h.DB, h.Server.Workflows.CredentialKey, h.EnvID, retried.ParamSnapshotID)
	if err != nil || site.ParamsForService(refreshed.Plain, v100.ID, "cfg-core", "host")["SERVICE_PORT_BASE"] != "31337" || refreshed.Plain["environment||SITE_TITLE"] != "updated-title" {
		t.Fatal("Case 4: refreshed snapshot did not capture the new service port")
	}
	if params := site.ParamsForService(refreshed.Plain, v100.ID, "auth-svc", "host"); params["PROTECTED_LABEL"] != "" || params["LEGACY_LABEL"] == "retained-label" {
		t.Fatal("retry captured service values for an already successful instance")
	}

	frozen, err := readStoredSnapshot(ctx, h.DB, h.Server.Workflows.CredentialKey, h.EnvID, oldSnapID)
	original := site.ParamsForService(frozen.Plain, v100.ID, "auth-svc", "host")
	if err != nil || original["SITE_TITLE"] != "frozen-site-title" || original["PROTECTED_LABEL"] != "frozen-hidden-label" {
		t.Fatal("retry changed original defaults")
	}
	if raw, err := json.Marshal(frozen); err != nil || strings.Contains(string(raw), "frozen-hidden-label") {
		t.Error("plain snapshot map leaked to JSON")
	}
	var oldDig, newDig string
	_ = h.DB.QueryRowContext(ctx, `SELECT digest FROM delivery_v2_param_snapshots WHERE id=$1`, oldSnapID).Scan(&oldDig)
	_ = h.DB.QueryRowContext(ctx, `SELECT digest FROM delivery_v2_param_snapshots WHERE id=$1`, retried.ParamSnapshotID).Scan(&newDig)
	if oldDig == "" || newDig == "" || oldDig == newDig {
		t.Fatalf("Case 4: expected distinct non-empty snapshot digests, old=%q new=%q", oldDig, newDig)
	}

	var evCount int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_events WHERE project_id=$1 AND event_type='params.snapshot_refreshed'
 AND payload->>'oldDigest'=$2 AND payload->>'newDigest'=$3 AND payload->>'oldSnapshotId'=$4 AND payload->>'newSnapshotId'=$5`,
		projRetry.ID, oldDig, newDig, oldSnapID, retried.ParamSnapshotID).Scan(&evCount); err != nil || evCount != 1 {
		t.Fatalf("Case 4: expected retry event containing both old (%s) and new (%s) snapshot digests, got count=%d err=%v", oldDig, newDig, evCount, err)
	}
	// Only cfg-core on the first host was retried. The second host and auth-svc retain their deployment values.
	verified := verifyAndWaitSettled(t, h, projRetry.ID, 30*time.Second)
	if verified.Status != workflow.StatusPendingAcceptance || verified.VerifyRunID == "" {
		t.Fatalf("verification did not settle after retry: %s", verified.Status)
	}
	for _, tc := range []struct{ service, host, want string }{
		{"cfg-core", h.Agents[0].Name, retried.ParamSnapshotID},
		{"cfg-core", h.Agents[1].Name, oldSnapID},
		{"auth-svc", h.Agents[0].Name, oldSnapID},
	} {
		var snapshot string
		if err := h.DB.QueryRowContext(ctx, `SELECT s.input_json->>'paramSnapshotId' FROM exec_steps s
 JOIN exec_targets t ON t.run_id=s.run_id AND t.step_id=s.id
 WHERE s.run_id=$1 AND t.service_name=$2 AND t.target_key=$3`, verified.VerifyRunID, tc.service, tc.host).Scan(&snapshot); err != nil || snapshot != tc.want {
			t.Errorf("%s on %s was checked with a different snapshot than it was deployed with (err=%v)", tc.service, tc.host, err)
		}
	}
	req.RunID = verified.VerifyRunID
	src.VerifyProjectID = verified.ID
	src.ServiceName = "auth-svc"
	if params, err := h.Server.Sites.StepParameters(ctx, req, src); err != nil || params["SERVICE_PORT_BASE"] != "18080" {
		t.Errorf("retained service lost deployment values: %v", err)
	}
	src.SnapshotID = retried.ParamSnapshotID
	if _, err := h.Server.Sites.StepParameters(ctx, req, src); err == nil {
		t.Error("verification accepted another service's retry snapshot")
	}

	checkSnapshots := func(entries []site.RedactedParamEntry) {
		t.Helper()
		ports := map[string]string{}
		for _, e := range entries {
			switch e.Key {
			case "SERVICE_PORT_BASE":
				ports[e.SnapshotID] = e.Value
			case "DB_PASSWORD", "PROTECTED_LABEL":
				if !e.Sensitive || e.Value != "已设置" {
					t.Fatal("snapshot lost protection")
				}
			}
			if e.ServiceName == "auth-svc" && e.SnapshotID != oldSnapID {
				t.Fatal("showed unused service parameters for retry")
			}
		}
		if len(ports) != 2 || ports[oldSnapID] != "18080" || ports[retried.ParamSnapshotID] != "31337" {
			t.Error("missing mixed environment values")
		}
	}
	var plan site.SitePlanView
	env := "/api/v1/environments/" + h.EnvID
	h.API("GET", env+"/site/plan?versionId="+v100.ID+"&projectId="+verified.ID, nil, 200, &plan)
	if plan.Snapshot == nil || plan.Snapshot.ID != retried.ParamSnapshotID {
		t.Fatal("missing deployment snapshots")
	}
	checkSnapshots(plan.Snapshot.Entries)
	var accepted workflow.AcceptanceReport
	h.API("POST", env+"/delivery/projects/"+verified.ID+"/actions/accept", map[string]any{}, 200, &accepted)
	checkSnapshots(accepted.Snapshot.RedactedParams)
	for _, it := range accepted.Snapshot.Items {
		if it.Action == workflow.ActionSkip {
			continue
		}
		var logID string
		err := h.DB.QueryRowContext(ctx, `SELECT id FROM exec_targets WHERE run_id=$1 AND step_id=$2 AND target_key=$3 AND service_name=$4`, it.ExecutionID, it.ExecutionStepID, it.TargetKey, it.ServiceName).Scan(&logID)
		if err != nil || it.LogTargetID != logID || len(it.Attempts) != 0 {
			t.Errorf("report target for %s/%s = %q want %q, attempts=%d err=%v", it.ServiceName, it.TargetKey, it.LogTargetID, logID, len(it.Attempts), err)
		}
		want := oldSnapID
		if it.ServiceName == "cfg-core" && it.TargetKey == h.Agents[0].Name {
			want = retried.ParamSnapshotID
		}
		if it.ParamSnapshotID != want {
			t.Errorf("report lost snapshot for %s", it.ServiceName)
		}
	}
}

// The same service is rolling back on two hosts to distinct versions.
// Their shared site values are identical. Their defaults are not.
func TestSnapshotMultiVersionDefaultsPostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	h, ctx := f.h, t.Context()
	for i, pv := range f.versions[:2] {
		planExec(t, h.DB, `INSERT INTO delivery_version_params(id,version_id,param_key,scope,service_name,param_type,default_value) VALUES
 ($1||'a',$1,'TITLE','environment','','string',$2),
 ($1||'b',$1,'TITLE','service','lab',$3,$4),
 ($1||'c',$1,'EXPLICIT','environment','','string','ignored')`, pv.ID, "environment-"+pv.Version, []string{"secret", "string"}[i], "private-"+pv.Version)
	}
	planExec(t, h.DB, `INSERT INTO delivery_site_param_values(id,environment_id,product,scope,service_name,param_key,value_text)
 VALUES('common',$1,$2,'environment','','EXPLICIT','shared')`, h.EnvID, f.project.Product)

	// 单版本快照也只能给对应版本补默认值。现场保存的值由所有版本共用。
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	one, err := h.Server.Sites.FreezeParametersTx(ctx, tx, h.EnvID, f.project.Product, []string{f.versions[0].ID}, nil)
	tx.Rollback()
	if err != nil {
		t.Fatal(err)
	}
	own := site.ParamsForService(one.Plain, f.versions[0].ID, "lab", "host")
	other := site.ParamsForService(one.Plain, f.versions[1].ID, "lab", "host")
	if own["TITLE"] != "private-"+f.versions[0].Version || other["TITLE"] != "" || other["EXPLICIT"] != "shared" {
		t.Error("a single-version snapshot must not lend its defaults to another version")
	}
	for _, entry := range one.Entries {
		if entry.Key == "TITLE" && (entry.VersionID != f.versions[0].ID || entry.ServiceName == "lab" && (!entry.Sensitive || entry.Value != "已设置")) {
			t.Error("default display must identify its version and respect sensitivity")
		}
	}
	f.plan(t)
	f.stageAdmission(t)
	var started workflow.Project
	h.API("POST", f.path+"/actions/start", map[string]any{}, 202, &started)
	if len(started.PlanItems) != 2 || started.ParamSnapshotID == "" {
		t.Fatal("missing two-version snapshot")
	}
	var redacted, encrypted, steps string
	if err := h.DB.QueryRowContext(ctx, `SELECT redacted_json::text,values_enc,
 (SELECT string_agg(input_json::text,'') FROM exec_steps WHERE run_id=$2)
 FROM delivery_v2_param_snapshots WHERE id=$1`, started.ParamSnapshotID, started.ExecutionRunID).Scan(&redacted, &encrypted, &steps); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(encrypted, "sealed:") || strings.Contains(encrypted+redacted+steps, "private-") || strings.Contains(steps, "environment-") {
		t.Fatal("version defaults must stay out of execution input and preserve the strictest classification")
	}
	var entries []struct {
		VersionID, Scope, ServiceName, Key, Value string
		Sensitive                                 bool
	}
	if err := json.Unmarshal([]byte(redacted), &entries); err != nil || len(entries) != 5 {
		t.Fatalf("expected one shared value and two defaults per version, got %d", len(entries))
	}
	for _, pv := range f.versions[:2] {
		var env, service bool
		for _, e := range entries {
			if e.Key != "TITLE" || e.VersionID != pv.ID {
				continue
			}
			switch e.Scope {
			case "environment":
				env = e.Value == "environment-"+pv.Version && !e.Sensitive
			case "service":
				service = e.ServiceName == "lab" && e.Sensitive && e.Value == "已设置"
			}
		}
		if !env || !service {
			t.Errorf("incorrect display entries for %s", pv.Version)
		}
	}
	planExec(t, h.DB, `UPDATE delivery_version_params SET default_value='later' WHERE param_key='TITLE'`)
	planExec(t, h.DB, `UPDATE delivery_site_param_values SET value_text='later' WHERE id='common'`)
	snap, err := readStoredSnapshot(ctx, h.DB, h.Server.Workflows.CredentialKey, h.EnvID, started.ParamSnapshotID)
	if err != nil || snap.Digest == "" || snap.Plain["environment||EXPLICIT"] != "shared" {
		t.Fatal("later edits changed the shared frozen value")
	}
	for _, pv := range f.versions[:2] {
		own := site.ParamsForService(snap.Plain, pv.ID, "lab", "host")
		other := site.ParamsForService(snap.Plain, pv.ID, "other", "host")
		if own["TITLE"] != "private-"+pv.Version || other["TITLE"] != "environment-"+pv.Version || own["EXPLICIT"] != "shared" || len(own) != 2 {
			t.Errorf("incorrect frozen service or environment defaults for %s", pv.Version)
		}
	}
	if _, ok := site.ParamsForService(snap.Plain, "another-version", "lab", "host")["TITLE"]; ok {
		t.Error("defaults from a different version were applied")
	}
}

// Execution and a later verification must read exactly the values frozen
// by this project, including a legitimately empty set of parameters.
func TestDeliveryFrozenValuesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc := h.Server.Workflows
	seedCheckVersion(t, h)
	checks, err := json.Marshal(readyHTTPChecks(t, h))
	if err != nil {
		t.Fatal(err)
	}
	planExec(t, h.DB, `UPDATE delivery_version_services SET checks=$1 WHERE id='web'`, checks)
	id, _ := prepareVerification(t, h, "空参数调测", true)
	p := verifyAndWaitSettled(t, h, id, 20*time.Second)
	if p.Summary == nil || p.Summary.ChecksPassed != 1 {
		t.Fatalf("initial check: %s %+v", p.Status, p.Summary)
	}
	ref := p.ParamSnapshotID
	if snap, err := readStoredSnapshot(t.Context(), h.DB, svc.CredentialKey, "main", ref); !errors.Is(err, sql.ErrNoRows) || snap.Plain != nil {
		t.Fatal("a snapshot ID from another environment must not resolve")
	}
	var sealed, digest string
	if err := h.DB.QueryRowContext(t.Context(), "SELECT values_enc,digest FROM delivery_v2_param_snapshots WHERE id=$1 AND project_id=$2", ref, id).Scan(&sealed, &digest); err != nil {
		t.Fatal(err)
	}
	load := func() (workflow.ParamSnapshot, error) {
		return readStoredSnapshot(t.Context(), h.DB, svc.CredentialKey, h.EnvID, ref)
	}
	checkEmpty := func() {
		t.Helper()
		snap, err := load()
		if err != nil || !strings.HasPrefix(sealed, "sealed:") || digest == "" || snap.ID != ref || snap.Digest != digest || snap.Plain == nil || len(snap.Plain) != 0 {
			t.Fatal("could not read the original sealed empty snapshot")
		}
	}
	checkEmpty()
	for _, tc := range []struct{ name, values, digest string }{
		{"plain", `{"environment||LABEL":"fixture-marker"}`, digest},
		{"plain-empty", "{}", digest},
		{"blank", "", digest},
		{"missing-digest", sealed, ""},
		{"different-digest", sealed, strings.Repeat("1", 64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			planExec(t, h.DB, "UPDATE delivery_v2_param_snapshots SET values_enc=$2,digest=$3 WHERE id=$1", ref, tc.values, tc.digest)
			if _, err := load(); err == nil || strings.Contains(err.Error(), "fixture-marker") {
				t.Error("dispatch accepted or exposed invalid inputs")
			}
			checkB05Rejection(t, h, id, "verify", map[string]any{}, "params_unavailable", "fixture-marker", sealed)
		})
	}
	planExec(t, h.DB, "UPDATE delivery_v2_param_snapshots SET values_enc=$2,digest=$3 WHERE id=$1", ref, sealed, digest)
	checkEmpty()
	p = verifyAndWaitSettled(t, h, id, 20*time.Second)
	if p.ParamSnapshotID != ref || !p.Summary.CanAccept || p.Summary.ChecksPassed != 1 {
		t.Fatal("valid verification replaced the snapshot or failed the gate")
	}
}

func readyHTTPChecks(t *testing.T, h *sampleproduct.ClusterHarness) []version.CheckSpec {
	t.Helper()
	h.AllowLocalOutbound()
	ready := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ready")) }))
	t.Cleanup(ready.Close)
	return []version.CheckSpec{{Name: "就绪", Kind: "http", Execution: "platform", Target: ready.URL, ExpectedCode: 200, ExpectedContent: "ready", TimeoutSeconds: 5}}
}

// Also inspect historical snapshots after a retry switched to new parameters.
func readStoredSnapshot(ctx context.Context, db *sql.DB, key, envID, id string) (workflow.ParamSnapshot, error) {
	var snap workflow.ParamSnapshot
	var enc string
	if err := db.QueryRowContext(ctx, `SELECT s.id,s.digest,s.values_enc
 FROM delivery_v2_param_snapshots s JOIN delivery_v2_projects p ON p.id=s.project_id
 WHERE p.environment_id=$1 AND s.id=$2`, envID, id).Scan(&snap.ID, &snap.Digest, &enc); err != nil {
		return workflow.ParamSnapshot{}, err
	}
	var err error
	snap.Plain, err = site.OpenSnapshotValues(key, snap.ID, enc, snap.Digest)
	return snap, err
}
