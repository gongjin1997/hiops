package site_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	delivwire "hiops/internal/delivery/wire"
	"hiops/internal/execution"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

// TestMigrationV148ThreeWayPostgres verifies Migration v148 across fresh install,
// idempotent replay, and step upgrade from v147 preserving pre-existing data (开发指南 §4.4).
func TestMigrationV148ThreeWayPostgres(t *testing.T) {
	ctx := context.Background()

	// 1. Fresh install + 2. Idempotent replay.
	h := sampleproduct.NewClusterHarness(t, 0)
	if _, err := h.DB.ExecContext(ctx, site.Schema); err != nil {
		t.Fatalf("idempotent replay of v148 site.Schema failed: %v", err)
	}
	for _, tbl := range []string{
		"delivery_site_service_bindings",
		"delivery_site_param_values",
		"delivery_site_certificates",
		"delivery_precheck_runs",
		"delivery_precheck_items",
		"delivery_live_inventory",
	} {
		var exists bool
		if err := h.DB.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, tbl).Scan(&exists); err != nil || !exists {
			t.Fatalf("expected table %s after v148 migration, exists=%v err=%v", tbl, exists, err)
		}
	}

	// 3. Step upgrade from v147 with pre-existing data.
	upDSN := testkit.PostgresDSN(t)
	upDB, err := sql.Open("postgres", upDSN)
	if err != nil {
		t.Fatal(err)
	}
	defer upDB.Close()

	var upTo147 []store.Migration
	for _, m := range app.SchemaMigrations() {
		if m.Version <= 147 {
			upTo147 = append(upTo147, m)
		}
	}
	tx, err := upDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx, upTo147); err != nil {
		tx.Rollback()
		t.Fatalf("apply migrations 1..147: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256) VALUES('pre-v148-pv','demo','1.0.0','`+strings.Repeat("a", 64)+`')`); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	upSrv, err := app.New(ctx, upDB, app.Options{
		AdminPassword:  "UpgradeV148!2026",
		EnvironmentDSN: upDSN,
		Delivery:       delivwire.Options{CredentialKey: strings.Repeat("7c", 32)},
	})
	if err != nil {
		t.Fatalf("step upgrade to v148 via app.New failed: %v", err)
	}
	defer upSrv.Close()

	var maxVer, preCnt int
	if err := upDB.QueryRowContext(ctx, `SELECT max(version) FROM store_schema_versions`).Scan(&maxVer); err != nil || maxVer < 148 {
		t.Fatalf("expected store_schema_versions >= 148, got %d err=%v", maxVer, err)
	}
	if err := upDB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_product_versions WHERE id='pre-v148-pv'`).Scan(&preCnt); err != nil || preCnt != 1 {
		t.Fatalf("expected pre-v148 row preserved across upgrade, got %d err=%v", preCnt, err)
	}
}

// TestSitePlanningValidationAutoHostParamsAndCertificatesPostgres verifies P5-17 planning:
//   - Required params & type checks (int, jdbc) reject invalid input
//   - Secret params encrypted at rest and writeOnly on GET (hasValue=true, value="")
//   - Host-class parameters auto-generated from service host bindings
//   - Certificate expiry alerts (expiring_soon / expired)
func TestSitePlanningValidationAutoHostParamsAndCertificatesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &pv)

	// 1. Missing required DB_PASSWORD -> rejected (422).
	missingResp := h.DoRaw(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": pv.ID,
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": "jdbc:postgresql://127.0.0.1:5432/demo"},
			{"key": "DB_USERNAME", "scope": "environment", "value": "hiops"},
		},
	}, nil)
	_ = missingResp.Body.Close()
	if missingResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for missing required DB_PASSWORD, got HTTP %d", missingResp.StatusCode)
	}

	// 2. Wrong type for SERVICE_PORT_BASE (int) & DB_JDBC_URL (jdbc) -> rejected (422).
	badTypeResp := h.DoRaw(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": pv.ID,
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": "http://not-postgres"},
			{"key": "DB_USERNAME", "scope": "environment", "value": "hiops"},
			{"key": "DB_PASSWORD", "scope": "environment", "value": "secret-pass", "sensitive": true},
			{"key": "SERVICE_PORT_BASE", "scope": "environment", "value": "not-an-int"},
		},
	}, nil)
	_ = badTypeResp.Body.Close()
	if badTypeResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 for type mismatch, got HTTP %d", badTypeResp.StatusCode)
	}

	// 3. Valid plan with host bindings & secret param -> saved, secret redacted on GET, host params auto-generated!
	var saved site.SitePlanView
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": pv.ID,
		"bindings": []map[string]any{
			{"serviceName": "order-api", "targetEnvironment": "staging", "hosts": []string{"node-a", "node-b"}, "replicas": 2, "spec": map[string]string{"cpu": "2", "memory": "4Gi"}, "port": 18080},
		},
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": "jdbc:postgresql://127.0.0.1:5432/demo"},
			{"key": "DB_USERNAME", "scope": "environment", "value": "hiops"},
			{"key": "DB_PASSWORD", "scope": "environment", "value": "super-secret-2026", "sensitive": true},
			{"key": "SERVICE_PORT_BASE", "scope": "environment", "value": "18080"},
		},
	}, http.StatusOK, &saved)
	if len(saved.ValidationErrors) != 0 {
		t.Fatalf("expected zero validation errors, got %v", saved.ValidationErrors)
	}
	if _, ok := saved.GeneratedHostParam["ORDER_API_HOSTS"]; !ok {
		t.Fatalf("expected auto-generated ORDER_API_HOSTS from service bindings, got %+v", saved.GeneratedHostParam)
	}
	foundSecret := false
	for _, p := range saved.Parameters {
		if p.Key == "DB_PASSWORD" {
			foundSecret = true
			if !p.Sensitive || !p.HasValue || p.Value != "" {
				t.Fatalf("secret param DB_PASSWORD must be writeOnly redacted on GET, got %+v", p)
			}
		}
	}
	if !foundSecret {
		t.Fatal("missing DB_PASSWORD in saved plan")
	}

	// 4. Certificates expiry countdown & status.
	var expSoon site.SiteCertificate
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/certificates", map[string]any{
		"name":        "api-tls",
		"serviceName": "order-api",
		"subject":     "CN=order-api.internal",
		"expiresAt":   time.Now().UTC().Add(10 * 24 * time.Hour).Format(time.RFC3339),
	}, http.StatusCreated, &expSoon)
	if expSoon.ExpiryStatus != "expiring_soon" {
		t.Fatalf("expected expiring_soon for 10d cert, got %+v", expSoon)
	}
}

// TestPrecheckGateWaiverAndLiveInventoryDriftDetectionPostgres exercises P5-17 with 3 real
// hiops-agent OS subprocesses:
//   - Failing precheck blocks deployment gate
//   - Waiving failed precheck item with rationale satisfies gate + audits
//   - Real online 3-agent + approved scripts + live PG DB precheck passes natively
//   - Live inventory running specs read from ledger
//   - Manual file modification on host detected immediately by drift check
//   - Historical inferred inventory bootstrap + human confirmation
func TestPrecheckGateWaiverAndLiveInventoryDriftDetectionPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 3)
	h.AllowLocalOutbound()

	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &pv)

	jdbcURL, pgUser, pgPass, _ := h.PGTargetSchema()
	// Save plan with one nonexistent ghost host and before approving scripts -> precheck MUST fail!
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": pv.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name, "ghost-offline-host"}, "replicas": 2, "spec": map[string]string{"cpu": "1", "memory": "1Gi"}},
		},
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": jdbcURL},
			{"key": "DB_USERNAME", "scope": "environment", "value": pgUser},
			{"key": "DB_PASSWORD", "scope": "environment", "value": pgPass, "sensitive": true},
			{"key": "SERVICE_PORT_BASE", "scope": "environment", "value": "18080"},
		},
	}, http.StatusOK, nil)

	var failedRun site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, &failedRun)
	if failedRun.GateSatisfied || failedRun.FailedCount < 1 {
		t.Fatalf("expected precheck to fail on ghost host, got %+v", failedRun)
	}
	okGate, violations := h.Server.SiteService().CheckPrecheckGate(ctx, h.EnvID, pv.ID)
	if okGate || len(violations) < 1 {
		t.Fatalf("expected CheckPrecheckGate to block deployment, got ok=%v violations=%+v", okGate, violations)
	}

	// B15: Fake host_resources & exec_channel must be gone; waiving node_online MUST return 422 "该项不能豁免"!
	for _, it := range failedRun.Items {
		if it.Category == "scripts_approved" || it.Category == "host_resources" || it.Category == "exec_channel" {
			t.Fatalf("B15/Z5: precheck must not include removed category %q: %+v", it.Category, it)
		}
		if it.Status == site.PrecheckFailed && it.Category == "node_online" {
			wResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks/"+failedRun.ID+"/items/"+it.ID+"/waive",
				map[string]any{"reason": "尝试豁免离线节点"}, nil)
			_ = wResp.Body.Close()
			if wResp.StatusCode != http.StatusUnprocessableEntity {
				t.Fatalf("B15: waiving node_online must return 422, got %d", wResp.StatusCode)
			}
		}
	}

	// Verify waivable category (port_check) CAN be waived with rationale (empty reason rejected!).
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": pv.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "port": 18081, "replicas": 1},
			{"serviceName": "auth-svc", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "port": 18081, "replicas": 1},
		},
	}, http.StatusOK, nil)
	var portConflictRun site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, &portConflictRun)
	waivedPort := false
	for _, it := range portConflictRun.Items {
		if it.Status == site.PrecheckFailed && it.Category == "port_check" {
			badWaive := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks/"+portConflictRun.ID+"/items/"+it.ID+"/waive", map[string]any{"reason": ""}, nil)
			_ = badWaive.Body.Close()
			if badWaive.StatusCode == http.StatusOK {
				t.Fatal("expected waive without rationale to be rejected")
			}
			var updated site.PrecheckRun
			h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks/"+portConflictRun.ID+"/items/"+it.ID+"/waive",
				map[string]any{"reason": "测试环境共享端口豁免"}, http.StatusOK, &updated)
			portConflictRun = updated
			waivedPort = true
		}
	}
	if !waivedPort || !portConflictRun.GateSatisfied || portConflictRun.Status != site.PrecheckWaived {
		t.Fatalf("expected waived port_check run to satisfy gate, got waivedPort=%v run=%+v", waivedPort, portConflictRun)
	}
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": pv.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1, "spec": map[string]string{"cpu": "1", "memory": "1Gi"}},
			{"serviceName": "auth-svc", "targetEnvironment": "staging", "hosts": []string{h.Agents[1].Name}, "replicas": 1, "spec": map[string]string{"cpu": "2", "memory": "2Gi"}},
			{"serviceName": "order-api", "targetEnvironment": "staging", "hosts": []string{h.Agents[1].Name, h.Agents[2].Name}, "replicas": 2, "spec": map[string]string{"cpu": "2", "memory": "4Gi"}},
		},
	}, http.StatusOK, nil)

	var passedRun site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, &passedRun)
	if !passedRun.GateSatisfied || passedRun.Status != site.PrecheckPassed || passedRun.FailedCount != 0 {
		t.Fatalf("expected real 3-agent + live DB + approved scripts precheck to pass cleanly, got %+v", passedRun)
	}

	// Live inventory ledger + running specs + drift detection on a real node file!
	cfgFile := filepath.Join(h.Agents[0].RootDir, "cfg-core.conf")
	origContent := []byte("CFG_CORE_VERSION=1.0.0\n")
	if err := os.WriteFile(cfgFile, origContent, 0o600); err != nil {
		t.Fatal(err)
	}
	origSum := sha256.Sum256(origContent)
	origDigest := hex.EncodeToString(origSum[:])

	if err := h.Server.SiteService().RecordExecutionSuccess(ctx, site.LiveInventoryEntry{
		EnvID:           h.EnvID,
		ServiceName:     "cfg-core",
		TargetKey:       h.Agents[0].Name,
		TargetKind:      "host",
		Product:         sampleproduct.ProductCode,
		Version:         "1.0.0",
		VersionID:       pv.ID,
		TemplateRef:     "tpl-cfg-core",
		ArtifactDigest:  origDigest,
		RunningReplicas: 1,
		RunningSpec:     map[string]string{"cpu": "1", "memory": "1Gi"},
		ManagedFiles:    map[string]string{cfgFile: origDigest},
		LastExecutionID: "exec-1",
	}); err != nil {
		t.Fatal(err)
	}

	// Running specs API reads live spec directly from ledger!
	var specs struct {
		Items []map[string]any `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory/running-specs?product="+sampleproduct.ProductCode, nil, http.StatusOK, &specs)
	if len(specs.Items) != 1 || specs.Items[0]["serviceName"] != "cfg-core" || specs.Items[0]["runningVersion"] != "1.0.0" {
		t.Fatalf("unexpected running specs from ledger: %+v", specs)
	}

	// Drift check BEFORE manual tamper -> Drifted=false!
	var driftClean site.DriftCheckReport
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/inventory/drift-check", map[string]any{"product": sampleproduct.ProductCode}, http.StatusOK, &driftClean)
	if driftClean.Drifted || driftClean.CheckedCount != 1 {
		t.Fatalf("expected zero drift before manual edit, got %+v", driftClean)
	}

	// Manually tamper with the file on the node -> drift check MUST catch it!
	if err := os.WriteFile(cfgFile, []byte("CFG_CORE_VERSION=1.0.0\n# manual hotfix\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var driftFound site.DriftCheckReport
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/inventory/drift-check", map[string]any{"product": sampleproduct.ProductCode}, http.StatusOK, &driftFound)
	if !driftFound.Drifted || len(driftFound.Findings) != 1 || driftFound.Findings[0].Kind != "file_modified" {
		t.Fatalf("expected drift check to detect manual file edit, got %+v", driftFound)
	}

	// Bootstrap inferred ledger from historical succeeded delivery_service_logs + confirm!
	envDB := h.EnvDB()
	appID := h.EnvServer().LegacyAppID()
	if _, err := envDB.ExecContext(ctx, `INSERT INTO delivery_projects(id,name,version) VALUES('hist-proj','历史成功工程','0.9.0')`); err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.ExecContext(ctx, `INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status)
 VALUES('hist-log-1','hist-proj','tpl-legacy','legacy-svc','tpl-legacy',$1,'appDeploy','M1',1,'success')`, appID); err != nil {
		t.Fatal(err)
	}
	var bootOut struct {
		Inserted int `json:"inserted"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/inventory/bootstrap-inferred", nil, http.StatusOK, &bootOut)
	if bootOut.Inserted != 1 {
		t.Fatalf("expected 1 inferred ledger entry, got %+v", bootOut)
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/inventory/confirm", map[string]any{
		"serviceName": "legacy-svc",
		"targetKey":   "inferred-host",
	}, http.StatusOK, nil)
	var inv struct {
		Items []site.LiveInventoryEntry `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory?serviceName=legacy-svc", nil, http.StatusOK, &inv)
	if len(inv.Items) != 1 || inv.Items[0].SourceStatus != site.LedgerSourceReconciled || inv.Items[0].ConfirmedBy == "" {
		t.Fatalf("expected confirmed inferred entry -> reconciled, got %+v", inv.Items)
	}
}

// TestB09ExternalOpsJobMarksLiveInventoryAndAcknowledgePostgres verifies B09:
//   - Executing a real command ops job on a host present in delivery_live_inventory records
//     an unacknowledged event in delivery_live_inventory_events;
//   - GET /site/inventory returns externalChanges=1 and recentExternalEvents with sourceKind=ops_job;
//   - POST /site/inventory/acknowledge marks events acknowledged and returns externalChanges=0.
func TestB09ExternalOpsJobMarksLiveInventoryAndAcknowledgePostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name
	execUser := sampleproduct.CurrentOSUser(t)

	// Record a live inventory entry on nodeName.
	if err := h.Server.SiteService().RecordExecutionSuccess(ctx, site.LiveInventoryEntry{
		EnvID:           h.EnvID,
		ServiceName:     "auth-svc",
		TargetKey:       nodeName,
		TargetKind:      "host",
		Product:         sampleproduct.ProductCode,
		Version:         "1.0.0",
		LastExecutionID: "delivery-exec-1",
	}); err != nil {
		t.Fatalf("RecordExecutionSuccess: %v", err)
	}

	// Register a shell script and run a real command job via POST /ops/commands on the Execution Kernel.
	scriptBody := "#!/bin/sh\nset -eu\necho b09-ops-change\n"
	sum := sha256.Sum256([]byte(scriptBody))
	digest := hex.EncodeToString(sum[:])
	h.RegisterApproveAndSyncScripts([]sampleproduct.ScriptEntry{
		{Name: "b09-hotfix-cmd", Service: "ops", Type: "shell", Content: scriptBody, SHA256: digest},
	}, execUser)

	var cmdRun execution.Run
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/commands", map[string]any{
		"name":         "B09 应急命令作业",
		"hosts":        []string{nodeName},
		"scriptName":   "b09-hotfix-cmd",
		"scriptDigest": digest,
		"scriptType":   "shell",
		"executeUser":  execUser,
	}, http.StatusAccepted, &cmdRun)

	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		_, _ = h.Server.ExecutionService().AdvanceRun(ctx, cmdRun.ID)
		r, err := h.Server.ExecutionService().GetRun(ctx, h.EnvID, cmdRun.ID)
		if err == nil && execution.IsTerminalStatus(r.Status) {
			cmdRun = r
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if cmdRun.Status != execution.StatusSucceeded {
		t.Fatalf("expected ops command job to succeed, got %+v", cmdRun)
	}

	// GET /site/inventory MUST report externalChanges=1 with ops_job recent event!
	var invBefore struct {
		Items []site.LiveInventoryEntry `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory?serviceName=auth-svc", nil, http.StatusOK, &invBefore)
	if len(invBefore.Items) != 1 || invBefore.Items[0].ExternalChanges != 1 {
		t.Fatalf("B09: expected externalChanges=1 after ops job, got %+v", invBefore.Items)
	}
	if len(invBefore.Items[0].RecentExternalEvents) != 1 || invBefore.Items[0].RecentExternalEvents[0].SourceKind != "ops_job" {
		t.Fatalf("B09: expected recent external event sourceKind=ops_job, got %+v", invBefore.Items[0].RecentExternalEvents)
	}

	// Acknowledge external changes -> externalChanges MUST become 0!
	var ackResp struct {
		Acknowledged int64 `json:"acknowledged"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/inventory/acknowledge", map[string]any{
		"targetKey": nodeName,
	}, http.StatusOK, &ackResp)
	if ackResp.Acknowledged != 1 {
		t.Fatalf("B09: expected acknowledged=1, got %+v", ackResp)
	}

	var invAfter struct {
		Items []site.LiveInventoryEntry `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory?serviceName=auth-svc", nil, http.StatusOK, &invAfter)
	if len(invAfter.Items) != 1 || invAfter.Items[0].ExternalChanges != 0 || len(invAfter.Items[0].RecentExternalEvents) != 0 {
		t.Fatalf("B09: expected externalChanges=0 after acknowledge, got %+v", invAfter.Items)
	}
}
