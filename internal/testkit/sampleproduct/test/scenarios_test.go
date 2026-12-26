package sampleproduct_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/delivery/engineering"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/testkit/sampleproduct"
)

func legacySuccess(resp map[string]any) bool {
	if resp == nil {
		return false
	}
	if ok, exists := resp["success"].(bool); exists {
		return ok
	}
	return fmt.Sprint(resp["code"]) == "200"
}

func TestSampleProductFixtureAndManifestIntegrity(t *testing.T) {
	pub, priv, err := sampleproduct.GenerateSigningKeyPair()
	if err != nil {
		t.Fatalf("GenerateSigningKeyPair: %v", err)
	}
	root := t.TempDir()
	v100, err := sampleproduct.BuildVersion(root, "1.0.0", sampleproduct.BuildOptions{
		LargeArtifactBytes: 2 << 20,
		SigningKey:         priv,
		IncludeContainer:   true,
	})
	if err != nil {
		t.Fatalf("BuildVersion 1.0.0: %v", err)
	}
	v110, err := sampleproduct.BuildVersion(root, "1.1.0", sampleproduct.BuildOptions{
		LargeArtifactBytes: 2 << 20,
		SigningKey:         priv,
		IncludeContainer:   true,
	})
	if err != nil {
		t.Fatalf("BuildVersion 1.1.0: %v", err)
	}

	// Verify 5 base services + 1 optional container service across M1/M2/M3.
	if len(v100.ManifestV2.Services) != 6 {
		t.Fatalf("expected 6 services with container enabled, got %d", len(v100.ManifestV2.Services))
	}
	tierCounts := map[string]int{}
	for _, s := range v100.ManifestV2.Services {
		tierCounts[s.Tier]++
	}
	if tierCounts["M1"] != 2 || tierCounts["M2"] != 1 || tierCounts["M3"] != 3 {
		t.Fatalf("unexpected tier distribution: %+v", tierCounts)
	}

	// Verify 1.0.0 -> 1.1.0 diff: base services changed = auth-svc, order-api (+ gateway-k8s when container enabled).
	changed := sampleproduct.DiffServiceChanges(v100.ManifestV2, v110.ManifestV2)
	slices.Sort(changed)
	wantChanged := []string{"auth-svc", "gateway-k8s", "order-api"}
	if !slices.Equal(changed, wantChanged) {
		t.Fatalf("DiffServiceChanges = %v, want %v", changed, wantChanged)
	}

	// Without container enabled, exactly 5 services and exact 2 changed services (auth-svc, order-api).
	rootBase := t.TempDir()
	b100, err := sampleproduct.BuildVersion(rootBase, "1.0.0", sampleproduct.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	b110, err := sampleproduct.BuildVersion(rootBase, "1.1.0", sampleproduct.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(b100.ManifestV2.Services) != 5 {
		t.Fatalf("expected 5 base services, got %d", len(b100.ManifestV2.Services))
	}
	baseChanged := sampleproduct.DiffServiceChanges(b100.ManifestV2, b110.ManifestV2)
	slices.Sort(baseChanged)
	if !slices.Equal(baseChanged, []string{"auth-svc", "order-api"}) {
		t.Fatalf("base DiffServiceChanges = %v, want [auth-svc order-api]", baseChanged)
	}

	// Verify 1.1.0 changes exact 1 script (order-api-deploy) and adds exact 1 param (ORDER_RATE_LIMIT).
	var changedScripts []string
	for name, sc := range b110.Scripts {
		if prev, ok := b100.Scripts[name]; !ok || prev.SHA256 != sc.SHA256 {
			changedScripts = append(changedScripts, name)
		}
	}
	if !slices.Equal(changedScripts, []string{"order-api-deploy"}) {
		t.Fatalf("changed scripts = %v, want [order-api-deploy]", changedScripts)
	}
	if len(b110.ManifestV2.Parameters) != len(b100.ManifestV2.Parameters)+1 ||
		b110.ManifestV2.Parameters[len(b110.ManifestV2.Parameters)-1].Key != "ORDER_RATE_LIMIT" {
		t.Fatalf("expected ORDER_RATE_LIMIT added in 1.1.0, got %+v", b110.ManifestV2.Parameters)
	}

	// Verify Ed25519 signature and 1-byte tamper rejection.
	if !sampleproduct.VerifyManifestV2Signature(v100.ManifestV2, pub) {
		t.Fatal("expected valid Ed25519 signature on 1.0.0 manifest")
	}
	tampered := v100.ManifestV2
	tampered.Description += "!"
	if sampleproduct.VerifyManifestV2Signature(tampered, pub) {
		t.Fatal("expected tampered manifest signature verification to fail")
	}
}

// TestScenario1FullDeployBaselinePostgres executes Scenario ① end-to-end against 3 real
// hiops-agent OS subprocesses and a randomized environment on the existing Track-1 APIs.
// It validates real PostgreSQL sqlTool execution, real hiops-agent script execution, real
// service checks, Track-1 minimum protections (问题 39c / P5-14), and logs the exact
// Track-1 manual-bookkeeping gaps to be replaced by P5-15..P5-18 & P5-03.
func TestScenario1FullDeployBaselinePostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewPreviousClusterHarness(t, 3)
	h.AllowLocalOutbound()

	built, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{
		LargeArtifactBytes: 512 << 10,
	})
	if err != nil {
		t.Fatalf("BuildVersion 1.0.0: %v", err)
	}

	execUser := sampleproduct.CurrentOSUser(t)
	// 报表作业的版本脚本读 ${HIOPS_ARTIFACT_DIR} 下的制品（B02 第 2 步，只有交付主线下发制品并设这个变量）。
	// 第 1 轨的部署堆栈把 ${…} 当平台参数解析，也不下发制品，这里另登记一段不依赖制品目录的脚本给它用。
	track1ReportScript := "#!/bin/sh\nset -eu\necho \"report-worker-ready v1.0.0\"\n"
	scripts := append([]sampleproduct.ScriptEntry(nil), built.ManifestV2.Scripts...)
	scripts = append(scripts, sampleproduct.ScriptEntry{Name: "report-worker-track1", Service: "report-worker", Type: "shell", Content: track1ReportScript})
	h.RegisterApproveAndSyncScripts(scripts, execUser)

	jdbcURL, pgUser, pgPass, targetSchema := h.PGTargetSchema()
	envDB := h.EnvDB()
	appID := h.EnvServer().LegacyAppID()

	// Health endpoint used by platform HTTP service checks on deployed services.
	var probeHits atomic.Int32
	healthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probeHits.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("sample-erp-ok:" + r.URL.Path))
	}))
	defer healthSrv.Close()

	// 1. Save 5 real deployment templates covering all 3 tiers (M1: db-init[sqlTool] & cfg-core; M2: auth-svc; M3: order-api & report-worker).
	saveModel := func(amName string, steps []map[string]any) string {
		t.Helper()
		var out map[string]any
		h.API(http.MethodPost, contract.Prefix+"/save", map[string]any{
			"amName":    amName,
			"amVersion": "1.0.0",
			"amType":    "app",
			"share":     "N",
			"steps":     steps,
		}, http.StatusOK, &out)
		id, _ := out["data"].(string)
		if !legacySuccess(out) || id == "" {
			t.Fatalf("save template %s failed: %+v", amName, out)
		}
		return id
	}

	dbModelID := saveModel("sample-db-init", []map[string]any{
		{
			"stepName":      "初始化业务表",
			"stepType":      "sqlTool",
			"connectionUrl": jdbcURL,
			"username":      pgUser,
			"password":      pgPass,
			"sqlFile":       "1.0.0/" + sampleproduct.ProductCode + "/db-init/1.0.0/001_init.sql",
			"sqlVersion":    "1.0.0",
		},
	})
	scriptStep := func(scriptName string, hosts []string) map[string]any {
		return map[string]any{
			"stepName":   "部署脚本 " + scriptName,
			"stepType":   "script",
			"scriptType": "shell",
			"execUser":   execUser,
			"script":     built.Scripts[scriptName].Content,
			"hosts":      hosts,
		}
	}
	cfgModelID := saveModel("sample-cfg-core", []map[string]any{scriptStep("cfg-core-deploy", []string{h.Agents[0].Name})})
	authModelID := saveModel("sample-auth-svc", []map[string]any{scriptStep("auth-svc-deploy", []string{h.Agents[1].Name})})
	orderModelID := saveModel("sample-order-api", []map[string]any{scriptStep("order-api-deploy", []string{h.Agents[1].Name, h.Agents[2].Name})})
	reportStep := scriptStep("report-worker-deploy", []string{h.Agents[2].Name})
	reportStep["stepName"], reportStep["script"] = "部署脚本 report-worker-track1", track1ReportScript
	reportModelID := saveModel("sample-report-worker", []map[string]any{reportStep})

	// 2. Create Track-1 delivery project and seed services across M1/M2/M3.
	projectAPI := httpx.LegacyPrefix + "/model/api/deploy/project"
	var createdProj map[string]any
	h.API(http.MethodPost, projectAPI, map[string]any{
		"name":        "样例产品基线全量部署",
		"version":     "1.0.0",
		"type":        "deploy",
		"description": "P5-14 场景① 基线验收（3 真实 hiops-agent + 随机环境）",
	}, http.StatusOK, &createdProj)
	projectID, _ := createdProj["data"].(string)
	if !legacySuccess(createdProj) || projectID == "" {
		t.Fatalf("create project failed: %+v", createdProj)
	}

	// Track-1 baseline gap #1: preparation stage currently written manually by client.
	h.API(http.MethodPost, projectAPI+"/progress/preparation", map[string]any{
		"id":              projectID,
		"stage":           "prepare",
		"stageStatus":     "ok",
		"stageProperties": map[string]any{"version": "1.0.0", "hosts": h.AgentNames()},
	}, http.StatusOK, nil)

	// Register services + self-hosted HTTP checks for verification.
	svcDefs := []struct {
		logID   string
		svcID   string
		name    string
		tier    string
		modelID string
	}{
		{"log-db-init", "svc-db-init", "db-init", "M1", dbModelID},
		{"log-cfg-core", "svc-cfg-core", "cfg-core", "M1", cfgModelID},
		{"log-auth-svc", "svc-auth-svc", "auth-svc", "M2", authModelID},
		{"log-order-api", "svc-order-api", "order-api", "M3", orderModelID},
		{"log-report-worker", "svc-report-worker", "report-worker", "M3", reportModelID},
	}
	var checkIDs []string
	for _, sd := range svcDefs {
		if _, err := envDB.ExecContext(ctx, `INSERT INTO delivery_services(id,service_name,app_id,template_match) VALUES($1,$2,$3,$4)`,
			sd.svcID, sd.name, appID, sd.modelID); err != nil {
			t.Fatal(err)
		}
		if _, err := envDB.ExecContext(ctx, `INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,stage,deploy_parameter,start_result,dialing_test)
 VALUES($1,$2,$3,$4,$4,$5,'appDeploy',$6,1,'suspend','','{}','{"config":{}}','{"config":{"scriptTestConfig":"skip"}}')`,
			sd.logID, projectID, sd.modelID, sd.name, appID, sd.tier); err != nil {
			t.Fatal(err)
		}
		var createdCheck observe.CheckDefinition
		h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/checks", map[string]any{
			"scopeType":            observe.ScopeService,
			"scopeId":              sd.svcID,
			"stage":                "test",
			"name":                 sd.name + "-health",
			"checkType":            observe.CheckTypeHTTP,
			"executor":             observe.ExecutorPlatform,
			"config":               map[string]any{"url": healthSrv.URL + "/" + sd.name, "expectBodyContains": "sample-erp-ok:" + "/" + sd.name},
			"timeoutSeconds":       5,
			"attempts":             1,
			"intervalSeconds":      1,
			"passThresholdPercent": 100,
		}, http.StatusCreated, &createdCheck)
		checkIDs = append(checkIDs, createdCheck.ID)
	}

	// Start the real unified scheduler to drive engineering + template + agent operations.
	stopSched := h.StartScheduler("scenario1-worker")
	defer stopSched()

	engAPI := engineering.EngineeringAPI
	runTierBatch := func(tier string, logIDs []string, verifyInFlightGuard bool) {
		t.Helper()
		var out map[string]any
		h.API(http.MethodPost, engAPI+"/start/deploy/batch?projectId="+projectID+"&deployLevel="+tier, logIDs, http.StatusOK, &out)
		if !legacySuccess(out) {
			t.Fatalf("start %s batch failed: %+v", tier, out)
		}
		if verifyInFlightGuard {
			// Track-1 minimum protection (问题 39c): finishing while an engineering run is in-flight MUST be rejected.
			var blocked map[string]any
			h.API(http.MethodPost, projectAPI+"/progress/cancel?id="+projectID, nil, http.StatusOK, &blocked)
			if legacySuccess(blocked) {
				t.Fatalf("expected cancel while %s batch is in-flight to be rejected, got %+v", tier, blocked)
			}
		}
		deadline := time.Now().Add(45 * time.Second)
		for time.Now().Before(deadline) {
			var pending int
			var failed []string
			rows, err := envDB.QueryContext(ctx, `SELECT id, status, coalesce(callback_parameter::text,'') FROM delivery_service_logs WHERE project_id=$1 AND deploy_level=$2`, projectID, tier)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var id, st, msg string
				if err := rows.Scan(&id, &st, &msg); err != nil {
					t.Fatal(err)
				}
				switch st {
				case "success", "sucess":
				case "fail", "failed", "cancel":
					failed = append(failed, fmt.Sprintf("%s=%s(%s)", id, st, msg))
				default:
					pending++
				}
			}
			rows.Close()
			if len(failed) > 0 {
				var taskDump, logDump string
				_ = envDB.QueryRowContext(ctx, `SELECT coalesce(string_agg(payload::text, ' | ' ORDER BY seq DESC), '') FROM deploy_stack_tasks`).Scan(&taskDump)
				_ = envDB.QueryRowContext(ctx, `SELECT coalesce(string_agg(payload::text, ' | ' ORDER BY seq DESC), '') FROM deploy_stack_logs`).Scan(&logDump)
				t.Fatalf("tier %s service deployment failed: %v\ntasks=%s\nlogs=%s", tier, failed, taskDump, logDump)
			}
			if pending == 0 {
				// Also wait for run ended timestamp so next batch starts cleanly.
				var activeRuns int
				if err := envDB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_engineering_runs WHERE project=$1 AND ended IS NULL`, projectID).Scan(&activeRuns); err != nil {
					t.Fatal(err)
				}
				if activeRuns == 0 {
					return
				}
			}
			time.Sleep(150 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for tier %s batch %v to finish", tier, logIDs)
	}

	// 3. Execute M1 (db-init + cfg-core) -> M2 (auth-svc) -> M3 (order-api + report-worker).
	runTierBatch("M1", []string{"log-db-init", "log-cfg-core"}, true)
	runTierBatch("M2", []string{"log-auth-svc"}, false)
	runTierBatch("M3", []string{"log-order-api", "log-report-worker"}, false)

	// 4. Verify real PostgreSQL sqlTool results in targetSchema.
	var seedCount, verCount int
	if err := h.DB.QueryRowContext(ctx, fmt.Sprintf(`SELECT count(*) FROM "%s".sample_erp_orders WHERE id='seed-1.0.0'`, targetSchema)).Scan(&seedCount); err != nil || seedCount != 1 {
		t.Fatalf("expected sqlTool to create sample_erp_orders seed row in %s, got count=%d err=%v", targetSchema, seedCount, err)
	}
	if err := h.DB.QueryRowContext(ctx, fmt.Sprintf(`SELECT count(*) FROM "%s".hiops_sql_versions WHERE sql_version='1.0.0'`, targetSchema)).Scan(&verCount); err != nil || verCount != 1 {
		t.Fatalf("expected sqlTool to record version 1.0.0 in hiops_sql_versions, got count=%d err=%v", verCount, err)
	}

	// 5. Execute real service checks for all 5 services and assert PASS.
	for _, cid := range checkIDs {
		var run observe.CheckRun
		h.API(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/checks/%s/run", h.EnvID, cid), map[string]any{}, http.StatusOK, &run)
		if run.Status != "passed" {
			t.Fatalf("service check %s did not pass: %+v", cid, run)
		}
	}
	if probeHits.Load() < 5 {
		t.Fatalf("expected at least 5 real HTTP health probes, got %d", probeHits.Load())
	}

	// Track-1 baseline gaps #2 & #3: deploy/check stage progress written manually by client.
	h.API(http.MethodPost, projectAPI+"/progress/deploy", map[string]any{
		"id": projectID, "stage": "deploy", "stageStatus": "ok", "stageProperties": map[string]any{"deployedServices": 5},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, projectAPI+"/progress/check", map[string]any{
		"id": projectID, "stage": "check", "stageStatus": "ok", "stageProperties": map[string]any{"passed": 5},
	}, http.StatusOK, nil)

	// 6. Accept/finish project (passes because all 5 services have real status='success' and zero in-flight runs).
	var fin map[string]any
	h.API(http.MethodPost, projectAPI+"/progress/success?id="+projectID, nil, http.StatusOK, &fin)
	if !legacySuccess(fin) {
		t.Fatalf("finish project failed after all 5 services succeeded: %+v", fin)
	}

	// 7. Track-1 minimum protection (问题 39c): finished project MUST reject any new execution.
	var reExec map[string]any
	h.API(http.MethodPost, engAPI+"/start/deploy/single?projectId="+projectID+"&deployLevel=M1&id=log-cfg-core", nil, http.StatusOK, &reExec)
	if legacySuccess(reExec) {
		t.Fatalf("expected new execution on finished project to be rejected, got %+v", reExec)
	}

	// Record Track-1 baseline gap inventory for P5-15..P5-18 & P5-03 tracking.
	t.Log("P5-14 Scenario ① Track-1 baseline passed with 3 real hiops-agent subprocesses; manual-bookkeeping gaps to replace in P5-15..P5-18/P5-03: " +
		"[1] /progress/preparation client-written; [2] /progress/deploy client-written; [3] /progress/check client-written; " +
		"[4] service catalog/logs seeded manually without Manifest v2 product version & site plan; [5] no immutable acceptance report snapshot or live inventory ledger.")
}

// TestScenario4FailureRecoveryAndConcurrencyPostgres exercises Scenario ④ across 3 real
// hiops-agent OS subprocesses and a randomized environment:
//   - Step failure -> retry succeeds
//   - Worker mid-flight restart -> resumes cleanly
//   - Node disconnect -> wait timeout -> unconfirmed without cancelling healthy sibling -> reconnect -> late terminal writeback
//   - Corrupt task isolated to manualIntervention without stalling healthy sibling
//   - Concurrent full service check + real agent heartbeats + software release with zero PG deadlocks
func TestScenario4FailureRecoveryAndConcurrencyPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewPreviousClusterHarness(t, 3)
	h.AllowLocalOutbound()

	execUser := sampleproduct.CurrentOSUser(t)
	envDB := h.EnvDB()
	appID := h.EnvServer().LegacyAppID()
	sentinelDir := t.TempDir()
	retrySentinel := filepath.Join(sentinelDir, "retry-once.marker")
	slowGate := filepath.Join(sentinelDir, "slow-agent.release")

	flakyScript := fmt.Sprintf("#!/bin/sh\nset -eu\nif [ ! -f %q ]; then\n  touch %q\n  echo \"first-attempt-failed\" >&2\n  exit 1\nfi\necho \"retry-succeeded\"\n", retrySentinel, retrySentinel)
	fastScript := "#!/bin/sh\nset -eu\necho \"fast-ok\"\n"
	// Blocks briefly until sentinel exists (max 15s) so worker restart & agent stop happen cleanly mid-flight.
	slowScript := fmt.Sprintf("#!/bin/sh\nset -eu\ni=0\nwhile [ $i -lt 150 ]; do\n  if [ -f %q ]; then\n    echo \"slow-released\"\n    exit 0\n  fi\n  sleep 0.1\n  i=$((i+1))\ndone\necho \"slow-finished\"\n", slowGate)

	h.RegisterApproveAndSyncScripts([]sampleproduct.ScriptEntry{
		{Name: "s4-flaky", Service: "s4", Type: "shell", Content: flakyScript},
		{Name: "s4-fast", Service: "s4", Type: "shell", Content: fastScript},
		{Name: "s4-slow", Service: "s4", Type: "shell", Content: slowScript},
	}, execUser)

	saveModel := func(name, script, host string) string {
		t.Helper()
		var out map[string]any
		h.API(http.MethodPost, contract.Prefix+"/save", map[string]any{
			"amName": name, "amVersion": "1.0.0", "amType": "app", "share": "N",
			"steps": []map[string]any{
				{"stepName": "run-" + name, "stepType": "script", "scriptType": "shell", "execUser": execUser, "script": script, "hosts": []string{host}},
			},
		}, http.StatusOK, &out)
		id, _ := out["data"].(string)
		if !legacySuccess(out) || id == "" {
			t.Fatalf("save model %s failed: %+v", name, out)
		}
		return id
	}

	flakyModel := saveModel("s4-flaky-model", flakyScript, h.Agents[0].Name)
	fastModelNode2 := saveModel("s4-fast-node2", fastScript, h.Agents[1].Name)
	fastModelNode3 := saveModel("s4-fast-node3", fastScript, h.Agents[2].Name)
	slowModelNode1 := saveModel("s4-slow-node1", slowScript, h.Agents[0].Name)

	projectAPI := httpx.LegacyPrefix + "/model/api/deploy/project"
	engAPI := engineering.EngineeringAPI
	engSvcAPI := engineering.EngineeringServiceAPI

	createProj := func(name string) string {
		var out map[string]any
		h.API(http.MethodPost, projectAPI, map[string]any{"name": name, "version": "1.0.0", "type": "deploy"}, http.StatusOK, &out)
		id, _ := out["data"].(string)
		if !legacySuccess(out) || id == "" {
			t.Fatalf("create project %s: %+v", name, out)
		}
		return id
	}
	seedSvcLog := func(logID, projID, modelID, svcName, tier string) {
		t.Helper()
		if _, err := envDB.ExecContext(ctx, `INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,stage,deploy_parameter,start_result,dialing_test)
 VALUES($1,$2,$3,$4,$4,$5,'appDeploy',$6,1,'suspend','','{}','{"config":{}}','{"config":{"scriptTestConfig":"skip"}}')`,
			logID, projID, modelID, svcName, appID, tier); err != nil {
			t.Fatal(err)
		}
	}
	waitLogStatus := func(logID string, want []string, timeout time.Duration) string {
		t.Helper()
		deadline := time.Now().Add(timeout)
		var last string
		for time.Now().Before(deadline) {
			if err := envDB.QueryRowContext(ctx, `SELECT status FROM delivery_service_logs WHERE id=$1`, logID).Scan(&last); err == nil {
				if slices.Contains(want, last) {
					return last
				}
			}
			time.Sleep(120 * time.Millisecond)
		}
		var itemSt, itemDetail, cb string
		_ = envDB.QueryRowContext(ctx, `SELECT coalesce(state,''), coalesce(detail,'') FROM delivery_engineering_items WHERE service=$1 LIMIT 1`, logID).Scan(&itemSt, &itemDetail)
		_ = envDB.QueryRowContext(ctx, `SELECT coalesce(callback_parameter::text,'') FROM delivery_service_logs WHERE id=$1`, logID).Scan(&cb)
		var opSt, opMsg string
		_ = h.DB.QueryRowContext(ctx, `SELECT coalesce(status,''), coalesce(message,'') FROM node_operations WHERE project_id=$1 ORDER BY created_at DESC LIMIT 1`, h.EnvID).Scan(&opSt, &opMsg)
		var jobPayload, taskDump, basicDump string
		_ = envDB.QueryRowContext(ctx, `SELECT coalesce(payload::text,'') FROM deploy_stacks WHERE family='dp_appmodel_job_t' ORDER BY seq DESC LIMIT 1`).Scan(&jobPayload)
		_ = envDB.QueryRowContext(ctx, `SELECT coalesce(string_agg(payload::text, ' | ' ORDER BY seq DESC), '') FROM deploy_stack_tasks`).Scan(&taskDump)
		_ = envDB.QueryRowContext(ctx, `SELECT coalesce(string_agg(format('%s:%s:%s:%s', job, node_name, status, coalesce(receipt::text,'')), ' | '), '') FROM ops_basic_targets`).Scan(&basicDump)
		t.Fatalf("timed out waiting for %s status in %v (last=%q item=%q detail=%q cb=%s op=%q/%q basic=%s agent0_err=%q job=%s tasks=%s)", logID, want, last, itemSt, itemDetail, cb, opSt, opMsg, basicDump, h.Agents[0].StderrText(), jobPayload, taskDump)
		return last
	}

	// --- Sub-case A: Step failure -> retry succeeds ---
	stopWorkerA := h.StartScheduler("scenario4-worker-A")
	projRetry := createProj("场景4-失败重试")
	seedSvcLog("s4-log-flaky", projRetry, flakyModel, "flaky-svc", "M1")
	var startRes map[string]any
	h.API(http.MethodPost, engAPI+"/start/deploy/single?projectId="+projRetry+"&deployLevel=M1&id=s4-log-flaky", nil, http.StatusOK, &startRes)
	if !legacySuccess(startRes) {
		t.Fatalf("start flaky service failed: %+v", startRes)
	}
	waitLogStatus("s4-log-flaky", []string{"fail"}, 30*time.Second)

	var retryRes map[string]any
	h.API(http.MethodPost, engSvcAPI+"/retry?id=s4-log-flaky", nil, http.StatusOK, &retryRes)
	if !legacySuccess(retryRes) {
		t.Fatalf("retry flaky service failed: %+v", retryRes)
	}
	waitLogStatus("s4-log-flaky", []string{"success"}, 30*time.Second)

	// --- Sub-case B: Worker mid-flight restart -> resumes cleanly ---
	projRestart := createProj("场景4-Worker重启续跑")
	seedSvcLog("s4-log-restart", projRestart, slowModelNode1, "restart-svc", "M2")
	h.API(http.MethodPost, engAPI+"/start/deploy/single?projectId="+projRestart+"&deployLevel=M2&id=s4-log-restart", nil, http.StatusOK, &startRes)
	if !legacySuccess(startRes) {
		t.Fatalf("start restart service failed: %+v", startRes)
	}
	waitLogStatus("s4-log-restart", []string{"run", "running", "create"}, 15*time.Second)
	// Stop worker-A mid-flight, release the script, and boot a fresh worker-B!
	stopWorkerA()
	if err := os.WriteFile(slowGate, []byte("go\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stopWorkerB := h.StartScheduler("scenario4-worker-B")
	defer stopWorkerB()
	waitLogStatus("s4-log-restart", []string{"success"}, 30*time.Second)
	_ = os.Remove(slowGate)

	// --- Sub-case C: Node disconnect -> timeout unconfirmed without cancelling sibling -> reconnect late writeback ---
	projUnconf := createProj("场景4-节点失联待核对")
	seedSvcLog("s4-log-offline", projUnconf, fastModelNode2, "offline-svc", "M3")
	seedSvcLog("s4-log-sibling", projUnconf, fastModelNode3, "sibling-svc", "M3")
	// Stop agent-2 (sample-node-2) before deploying M3 so s4-log-offline cannot finish until reconnect!
	h.StopAgent(h.Agents[1])
	h.API(http.MethodPost, engAPI+"/start/deploy/batch?projectId="+projUnconf+"&deployLevel=M3", []string{"s4-log-offline", "s4-log-sibling"}, http.StatusOK, &startRes)
	if !legacySuccess(startRes) {
		t.Fatalf("start M3 offline batch failed: %+v", startRes)
	}
	// Sibling on healthy sample-node-3 finishes cleanly even while sample-node-2 is stopped.
	waitLogStatus("s4-log-sibling", []string{"success"}, 30*time.Second)
	// Wait until offline item is watching, then fast-forward its deadline so wait timeout transitions it to unconfirmed.
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var st string
		if err := envDB.QueryRowContext(ctx, `SELECT state FROM delivery_engineering_items WHERE service='s4-log-offline'`).Scan(&st); err == nil && st == "watch" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if _, err := envDB.ExecContext(ctx, `UPDATE delivery_engineering_items SET deadline=clock_timestamp()-interval '5 seconds', due=clock_timestamp()-interval '1 second' WHERE service='s4-log-offline' AND state='watch'`); err != nil {
		t.Fatal(err)
	}
	waitLogStatus("s4-log-offline", []string{"unconfirmed"}, 20*time.Second)
	// Confirm sibling was NOT cancelled by unconfirmed!
	var siblingSt string
	if err := envDB.QueryRowContext(ctx, `SELECT status FROM delivery_service_logs WHERE id='s4-log-sibling'`).Scan(&siblingSt); err != nil || siblingSt != "success" {
		t.Fatalf("expected healthy sibling to remain success while peer unconfirmed, got %q err=%v", siblingSt, err)
	}
	// Reconnect sample-node-2 -> agent claims & completes queued operation -> worker writes back late terminal success!
	h.StartAgent(h.Agents[1])
	h.WaitAgentsOnline(20 * time.Second)
	// Nudge due time so reconciliation runs promptly instead of waiting for backoff.
	_, _ = envDB.ExecContext(ctx, `UPDATE delivery_engineering_items SET due=clock_timestamp()-interval '1 second' WHERE service='s4-log-offline' AND state='unconfirmed'`)
	waitLogStatus("s4-log-offline", []string{"success"}, 30*time.Second)

	// --- Sub-case D: Corrupt task isolated to manualIntervention without slowing healthy sibling ---
	projCorrupt := createProj("场景4-坏数据隔离")
	if _, err := envDB.ExecContext(ctx, `INSERT INTO delivery_projects(id,name,version) VALUES($1,'corrupt-check','1') ON CONFLICT DO NOTHING`, projCorrupt); err != nil {
		t.Fatal(err)
	}
	// Seed a corrupt engineering run item (corrupt JSON inputs -> repeated parse error -> manualIntervention) plus a healthy sibling project.
	seedSvcLog("s4-missing", projCorrupt, fastModelNode3, "corrupt-svc", "M1")
	if _, err := envDB.ExecContext(ctx, `INSERT INTO delivery_engineering_runs(id,project,task_key,stage,level,actor,state) VALUES('s4-bad-run',$1,'singleTaskId_s4-missing','deploy','M1','admin','running')`, projCorrupt); err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.ExecContext(ctx, `INSERT INTO delivery_engineering_items(run_id,service,position,state,inputs,receipt,error_count,due) VALUES('s4-bad-run','s4-missing',0,'dispatch','[]','{}',4,clock_timestamp()-interval '1 second')`); err != nil {
		t.Fatal(err)
	}
	projHealthy := createProj("场景4-健康并行工程")
	seedSvcLog("s4-log-healthy", projHealthy, fastModelNode3, "healthy-svc", "M3")
	h.API(http.MethodPost, engAPI+"/start/deploy/single?projectId="+projHealthy+"&deployLevel=M3&id=s4-log-healthy", nil, http.StatusOK, &startRes)
	if !legacySuccess(startRes) {
		t.Fatalf("start healthy sibling failed: %+v", startRes)
	}
	waitLogStatus("s4-log-healthy", []string{"success"}, 20*time.Second)
	// Confirm corrupt item transitioned to unconfirmed + manualIntervention=true.
	deadline = time.Now().Add(20 * time.Second)
	var badState, badManual string
	for time.Now().Before(deadline) {
		_ = envDB.QueryRowContext(ctx, `SELECT state, coalesce(receipt->>'manualIntervention','') FROM delivery_engineering_items WHERE run_id='s4-bad-run' AND service='s4-missing'`).Scan(&badState, &badManual)
		if badState == "unconfirmed" && badManual == "true" {
			break
		}
		_, _ = envDB.ExecContext(ctx, `UPDATE delivery_engineering_items SET due=clock_timestamp()-interval '1 second' WHERE run_id='s4-bad-run' AND service='s4-missing' AND state='dispatch'`)
		time.Sleep(150 * time.Millisecond)
	}
	if badState != "unconfirmed" || badManual != "true" {
		t.Fatalf("expected corrupt item isolated to unconfirmed+manualIntervention, got state=%q manualIntervention=%q", badState, badManual)
	}

	// --- Sub-case E: Same-environment concurrency (service checks + 3 real agent heartbeats + software release) -> ZERO deadlocks ---
	healthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("conc-ok"))
	}))
	defer healthSrv.Close()
	var concCheck observe.CheckDefinition
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/checks", map[string]any{
		"scopeType":            observe.ScopeService,
		"scopeId":              "conc-svc",
		"stage":                "test",
		"name":                 "conc-http-check",
		"checkType":            observe.CheckTypeHTTP,
		"executor":             observe.ExecutorPlatform,
		"config":               map[string]any{"url": healthSrv.URL + "/ping", "expectBodyContains": "conc-ok"},
		"timeoutSeconds":       5,
		"attempts":             1,
		"intervalSeconds":      1,
		"passThresholdPercent": 100,
	}, http.StatusCreated, &concCheck)

	// Upload a real executable software package via multipart API + create config version,
	// then trigger a release across all 3 real agents concurrently with 6 parallel check runs.
	pkgBody := "#!/bin/sh\necho conc-release-ok\n"
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("name", "conc-bin")
	_ = mw.WriteField("version", "1.0.0")
	part, err := mw.CreateFormFile("file", "conc-bin-1.0.0.sh")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write([]byte(pkgBody)); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	artReq, err := http.NewRequest(http.MethodPost, h.HTTP.URL+"/api/v1/environments/"+h.EnvID+"/artifacts", &mpBuf)
	if err != nil {
		t.Fatal(err)
	}
	artReq.Header.Set("Content-Type", mw.FormDataContentType())
	artReq.AddCookie(h.AdminCookie)
	artReq.AddCookie(h.CSRFCookie)
	artReq.Header.Set("X-CSRF-Token", h.CSRFCookie.Value)
	artResp, err := h.HTTP.Client().Do(artReq)
	if err != nil {
		t.Fatal(err)
	}
	artRaw, _ := io.ReadAll(artResp.Body)
	_ = artResp.Body.Close()
	if artResp.StatusCode != http.StatusCreated {
		t.Fatalf("upload artifact HTTP %d: %s", artResp.StatusCode, string(artRaw))
	}
	var artifact struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(artRaw, &artifact); err != nil || artifact.ID == "" {
		t.Fatalf("decode artifact: %v (%s)", err, string(artRaw))
	}
	var cfgResp struct {
		VersionID string `json:"versionId"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/configs", map[string]any{
		"name":        "conc-bin-cfg",
		"environment": "staging",
		"content":     "CONC_MODE=true\n",
	}, http.StatusCreated, &cfgResp)

	var wg sync.WaitGroup
	errCh := make(chan error, 12)
	// Concurrent check runs (6 goroutines).
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			resp := h.DoRaw(http.MethodPost, fmt.Sprintf("/api/v1/environments/%s/checks/%s/run", h.EnvID, concCheck.ID), map[string]any{}, nil)
			defer resp.Body.Close()
			raw, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != http.StatusOK {
				errCh <- fmt.Errorf("check run %d HTTP %d: %s", idx, resp.StatusCode, string(raw))
				return
			}
			var run observe.CheckRun
			if err := json.Unmarshal(raw, &run); err != nil || run.Status != "passed" {
				errCh <- fmt.Errorf("check run %d unexpected result: %s", idx, string(raw))
			}
		}(i)
	}
	// Concurrent software release to all 3 real agents.
	var relID string
	wg.Add(1)
	go func() {
		defer wg.Done()
		resp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/releases", map[string]any{
			"name":            "conc-release-1.0.0",
			"application":     "conc-bin",
			"environment":     "staging",
			"artifactId":      artifact.ID,
			"configVersionId": cfgResp.VersionID,
			"nodeIds":         []string{h.Agents[0].NodeID, h.Agents[1].NodeID, h.Agents[2].NodeID},
		}, map[string]string{"Idempotency-Key": "s4-conc-rel-1"})
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusAccepted {
			errCh <- fmt.Errorf("create release HTTP %d: %s", resp.StatusCode, string(raw))
			return
		}
		var out struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &out); err != nil || out.ID == "" {
			errCh <- fmt.Errorf("decode release: %s", string(raw))
			return
		}
		relID = out.ID
	}()
	// Concurrent node list polling while agents actively heartbeat.
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := 0; j < 4; j++ {
				resp := h.DoRaw(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/nodes", nil, nil)
				raw, _ := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if resp.StatusCode != http.StatusOK {
					errCh <- fmt.Errorf("node list %d/%d HTTP %d: %s", idx, j, resp.StatusCode, string(raw))
					return
				}
				time.Sleep(50 * time.Millisecond)
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("concurrent execution error (possible deadlock/timeout): %v", e)
	}
	if relID != "" {
		deadline = time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			var rel struct {
				Status string `json:"status"`
			}
			h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/releases/"+relID, nil, http.StatusOK, &rel)
			if rel.Status == "succeeded" {
				break
			}
			if rel.Status == "failed" {
				t.Fatalf("concurrent release %s failed", relID)
			}
			time.Sleep(150 * time.Millisecond)
		}
	}
}

// TestScenario6LargeArtifactStreamingMemoryPostgres verifies Scenario ⑥:
// generating, SHA-256 verifying, and streaming a large artifact keeps Go heap allocation
// bounded O(1) instead of growing linearly with artifact size.
// Set HIOPS_E2E_LARGE_ARTIFACT=1 to run with a full 1 GiB artifact in daily E2E.
func TestScenario6LargeArtifactStreamingMemoryPostgres(t *testing.T) {
	artifactBytes := int64(32 << 20) // 32 MiB in standard CI
	if os.Getenv("HIOPS_E2E_LARGE_ARTIFACT") == "1" {
		artifactBytes = int64(1 << 30) // 1 GiB in daily E2E
	} else if raw := strings.TrimSpace(os.Getenv("HIOPS_SAMPLE_LARGE_BYTES")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			artifactBytes = n
		}
	}

	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)

	root := t.TempDir()
	built, err := sampleproduct.BuildVersion(root, "1.0.0", sampleproduct.BuildOptions{
		LargeArtifactBytes: artifactBytes,
	})
	if err != nil {
		t.Fatalf("BuildVersion large artifact (%d bytes): %v", artifactBytes, err)
	}

	// Stream-verify SHA-256 of the large binary from disk with a fixed 256 KiB buffer.
	var largeArt sampleproduct.ArtifactEntry
	for _, a := range built.ManifestV2.Artifactory {
		if a.ID == "art-report-worker" {
			largeArt = a
			break
		}
	}
	if largeArt.Size != artifactBytes {
		t.Fatalf("large artifact size = %d, want %d", largeArt.Size, artifactBytes)
	}
	fullPath := filepath.Join(built.ProductDir, filepath.FromSlash(strings.TrimPrefix(largeArt.Path, "/")))
	f, err := os.Open(fullPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	hasher := sha256.New()
	buf := make([]byte, 256<<10)
	copied, err := io.CopyBuffer(hasher, f, buf)
	if err != nil {
		t.Fatal(err)
	}
	if copied != artifactBytes {
		t.Fatalf("streamed %d bytes, want %d", copied, artifactBytes)
	}
	if got := hex.EncodeToString(hasher.Sum(nil)); got != largeArt.ChecksumSHA256 {
		t.Fatalf("streamed SHA-256 mismatch: got %s want %s", got, largeArt.ChecksumSHA256)
	}

	runtime.GC()
	var after runtime.MemStats
	runtime.ReadMemStats(&after)
	var heapGrowth uint64
	if after.HeapAlloc > before.HeapAlloc {
		heapGrowth = after.HeapAlloc - before.HeapAlloc
	}
	// Heap growth must stay bounded well under 32 MiB regardless of 32 MiB or 1 GiB artifact size.
	const maxAllowedGrowth = 32 << 20
	if heapGrowth > maxAllowedGrowth {
		t.Fatalf("large artifact (%d MiB) caused excessive heap growth: %d MiB (limit %d MiB)",
			artifactBytes>>20, heapGrowth>>20, maxAllowedGrowth>>20)
	}
	t.Logf("Scenario ⑥ streaming artifact (%d MiB) verified with O(1) heap growth: %d KiB", artifactBytes>>20, heapGrowth>>10)
}

// A release artifact uploaded through the catalog above the inline limit is kept as a
// file under software.package_root and still reaches a real agent through a release.
func TestCatalogFileArtifactReleasesToRealAgent(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	script := "#!/bin/sh\necho file-artifact-ok\n" + strings.Repeat("# padding to move the upload past the inline limit\n", 3000)
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	_ = mw.WriteField("name", "file-bin")
	_ = mw.WriteField("version", "1.0.0")
	part, err := mw.CreateFormFile("file", "file-bin.sh")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = part.Write([]byte(script))
	_ = mw.Close()
	req, err := http.NewRequest(http.MethodPost, h.HTTP.URL+"/api/v1/environments/"+h.EnvID+"/artifacts", &mpBuf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.AddCookie(h.AdminCookie)
	req.AddCookie(h.CSRFCookie)
	req.Header.Set("X-CSRF-Token", h.CSRFCookie.Value)
	resp, err := h.HTTP.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	var artifact struct {
		ID string `json:"id"`
	}
	if resp.StatusCode != http.StatusCreated || json.Unmarshal(raw, &artifact) != nil || artifact.ID == "" {
		t.Fatalf("upload artifact HTTP %d: %s", resp.StatusCode, raw)
	}
	var kind string
	var hasBody bool
	if err := h.EnvDB().QueryRow(`SELECT storage_kind, body IS NOT NULL FROM software_artifacts WHERE id=$1`, artifact.ID).Scan(&kind, &hasBody); err != nil || kind != "local" || hasBody {
		t.Fatalf("catalog upload storage kind=%s body=%v err=%v", kind, hasBody, err)
	}
	var cfgResp struct {
		VersionID string `json:"versionId"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/configs", map[string]any{
		"name": "file-bin-cfg", "environment": "staging", "content": "MODE=file\n",
	}, http.StatusCreated, &cfgResp)
	rel := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/releases", map[string]any{
		"name": "file-bin-1.0.0", "application": "file-bin", "environment": "staging",
		"artifactId": artifact.ID, "configVersionId": cfgResp.VersionID, "nodeIds": []string{h.Agents[0].NodeID},
	}, map[string]string{httpx.IdempotencyKeyHeader: "file-artifact-rel-1"})
	relRaw, _ := io.ReadAll(rel.Body)
	_ = rel.Body.Close()
	if rel.StatusCode != http.StatusCreated && rel.StatusCode != http.StatusAccepted {
		t.Fatalf("create release HTTP %d: %s", rel.StatusCode, relRaw)
	}
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		var list []struct {
			Status string `json:"status"`
		}
		h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/releases", nil, http.StatusOK, &list)
		if len(list) > 0 && list[0].Status == "succeeded" {
			return
		}
		if len(list) > 0 && list[0].Status == "failed" {
			t.Fatalf("release of file-stored artifact failed: %+v", list[0])
		}
		time.Sleep(150 * time.Millisecond)
	}
	t.Fatal("timed out waiting for the agent to install the file-stored artifact")
}
