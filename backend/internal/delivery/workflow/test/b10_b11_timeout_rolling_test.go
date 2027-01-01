package workflow_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/iam"
	"hiops/internal/testkit/sampleproduct"
)

// TestB10ComputeOverallTimeoutSeconds verifies B10's dynamic overall timeout formula:
// per-tier max(deployTimeoutSeconds * batchCount), summed across tiers, multiplied by 1.5,
// clamped to [3600, 86400].
func TestB10ComputeOverallTimeoutSeconds(t *testing.T) {
	estimate := func(scenario string, items []workflow.PlanItem, specs map[version.ServiceKey]version.RolloutInput, batchSize int) int {
		timeout, _ := workflow.ComputeRollout(scenario, items, specs, workflow.ExecutionOverrides{BatchSize: &batchSize})
		return timeout
	}
	// 3 tiers x 1800s each -> (1800 + 1800 + 1800) * 1.5 = 8100s.
	items3 := []workflow.PlanItem{
		{PlanInput: workflow.PlanInput{ServiceName: "svc-m1", Tier: "M1", Action: workflow.ActionInstall, TargetKey: "n1"}},
		{PlanInput: workflow.PlanInput{ServiceName: "svc-m2", Tier: "M2", Action: workflow.ActionInstall, TargetKey: "n1"}},
		{PlanInput: workflow.PlanInput{ServiceName: "svc-m3", Tier: "M3", Action: workflow.ActionInstall, TargetKey: "n1"}},
	}
	specs3 := map[version.ServiceKey]version.RolloutInput{
		{Name: "svc-m1"}: {DeployTimeoutSeconds: 1800},
		{Name: "svc-m2"}: {DeployTimeoutSeconds: 1800},
		{Name: "svc-m3"}: {DeployTimeoutSeconds: 1800},
	}
	if got := estimate(workflow.ScenarioDeploy, items3, specs3, 0); got != 8100 {
		t.Fatalf("B10: expected 3 tiers x 1800s => 8100s, got %d", got)
	}

	// Floor clamp: small services -> 3600s.
	smallSpecs := map[version.ServiceKey]version.RolloutInput{
		{Name: "svc-m1"}: {DeployTimeoutSeconds: 300},
	}
	if got := estimate(workflow.ScenarioDeploy, items3[:1], smallSpecs, 0); got != 3600 {
		t.Fatalf("B10: expected floor 3600s, got %d", got)
	}

	// Ceiling clamp: huge timeout -> 86400s.
	hugeSpecs := map[version.ServiceKey]version.RolloutInput{
		{Name: "svc-m1"}: {DeployTimeoutSeconds: 40000},
		{Name: "svc-m2"}: {DeployTimeoutSeconds: 40000},
	}
	if got := estimate(workflow.ScenarioDeploy, items3[:2], hugeSpecs, 0); got != 86400 {
		t.Fatalf("B10: expected ceiling 86400s, got %d", got)
	}

	// Rolling batch multiplier (upgrade with 4 hosts, default batchSize=1 => 4 batches).
	rollingItems := []workflow.PlanItem{
		{PlanInput: workflow.PlanInput{ServiceName: "api", Tier: "M3", Action: workflow.ActionUpgrade, TargetKey: "h1"}},
		{PlanInput: workflow.PlanInput{ServiceName: "api", Tier: "M3", Action: workflow.ActionUpgrade, TargetKey: "h2"}},
		{PlanInput: workflow.PlanInput{ServiceName: "api", Tier: "M3", Action: workflow.ActionUpgrade, TargetKey: "h3"}},
		{PlanInput: workflow.PlanInput{ServiceName: "api", Tier: "M3", Action: workflow.ActionUpgrade, TargetKey: "h4"}},
	}
	rollingSpecs := map[version.ServiceKey]version.RolloutInput{
		{Name: "api"}: {DeployTimeoutSeconds: 1000},
	}
	if got := estimate(workflow.ScenarioUpgrade, rollingItems, rollingSpecs, 0); got != 6000 {
		t.Fatalf("B10: expected 4 batches x 1000s x 1.5 = 6000s, got %d", got)
	}
	if got := estimate(workflow.ScenarioUpgrade, rollingItems, rollingSpecs, 2); got != 3600 {
		t.Fatalf("B10: expected 2 batches x 1000s x 1.5 = 3000s clamped to 3600s, got %d", got)
	}

	// Different actions of the same version are separate execution steps.
	mixed := slices.Clone(rollingItems)
	mixed[0].Action = workflow.ActionRemove
	mixed[0].ScriptName = "remove"
	mixed[1].Action = workflow.ActionRemove // manual removal creates no kernel step
	timeout, policies := workflow.ComputeRollout(workflow.ScenarioUpgrade, mixed, rollingSpecs, workflow.ExecutionOverrides{})
	if timeout != 3600 || len(policies) != 2 || policies[0].Action != workflow.ActionRemove || policies[0].InstanceCount != 1 || policies[1].Action != workflow.ActionUpgrade || policies[1].InstanceCount != 2 {
		t.Fatalf("mixed actions timeout=%d policies=%+v", timeout, policies)
	}
	mixed[0].ToVersionID = "other-version"
	if timeout, policies := workflow.ComputeRollout(workflow.ScenarioUpgrade, mixed, rollingSpecs, workflow.ExecutionOverrides{}); timeout != 0 || len(policies) != 0 {
		t.Fatalf("missing version borrowed policy: %d %+v", timeout, policies)
	}
}

// A script budget is not a transfer deadline. An explicit overall timeout
// still applies to the full plan including its staging steps.
func TestB10DynamicOverallTimeoutAndOverridePostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name

	artBody := "b10-payload\n"
	scBody := "#!/bin/sh\nset -eu\necho b10-ok\n"
	rel := sampleproduct.WriteManifest(t, h.KitRoot, "b10/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b10-prod",
		"name":          "动态整体超时测试产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{{
			"id": "a1", "type": "package", "name": "pkg.conf", "service_name": "svc-m1", "version": "1.0.0",
			"path": "pkg.conf", "checksum_sha256": sampleproduct.Checksum(artBody), "size": len(artBody),
		}},
		"services": []map[string]any{
			{"name": "svc-m1", "app": "b10-prod", "tier": "M1", "deployMode": "host", "artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 1800},
			{"name": "svc-m2", "app": "b10-prod", "tier": "M2", "deployMode": "host", "artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 1800},
			{"name": "svc-m3", "app": "b10-prod", "tier": "M3", "deployMode": "host", "artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 1800},
		},
		"scripts": []map[string]any{
			{"name": "b10-m1", "service": "svc-m1", "action": "install", "type": "shell", "path": "run.sh", "sha256": sampleproduct.Checksum(scBody)},
			{"name": "b10-m2", "service": "svc-m2", "action": "install", "type": "shell", "path": "run.sh", "sha256": sampleproduct.Checksum(scBody)},
			{"name": "b10-m3", "service": "svc-m3", "action": "install", "type": "shell", "path": "run.sh", "sha256": sampleproduct.Checksum(scBody)},
		},
	}, map[string]string{"pkg.conf": artBody, "run.sh": scBody})

	var ver version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": rel}, http.StatusCreated, &ver)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b10-prod", "versionId": ver.ID,
		"bindings": []map[string]any{
			{"serviceName": "svc-m1", "hosts": []string{nodeName}, "replicas": 1},
			{"serviceName": "svc-m2", "hosts": []string{nodeName}, "replicas": 1},
			{"serviceName": "svc-m3", "hosts": []string{nodeName}, "replicas": 1},
		},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": ver.ID}, http.StatusCreated, nil)

	// Project 1 has a host transfer in every tier.
	var p1 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b10-default", "product": "b10-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": ver.ID,
	}, http.StatusCreated, &p1)
	var plan1 workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p1.ID+"/plan", map[string]any{}, http.StatusOK, &plan1)
	if plan1.SuggestedTimeoutSeconds != 0 || len(plan1.RolloutPolicies) != 3 {
		t.Fatalf("B10: expected three groups without a suggested transfer deadline, got %d", plan1.SuggestedTimeoutSeconds)
	}
	var started1 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p1.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &started1)
	var policyRaw1 []byte
	if err := h.DB.QueryRowContext(ctx, `SELECT policy_json FROM exec_runs WHERE id=$1`, started1.ExecutionRunID).Scan(&policyRaw1); err != nil {
		t.Fatalf("query exec_runs policy_json: %v", err)
	}
	var pol1 struct {
		OverallTimeoutSeconds int `json:"overallTimeoutSeconds"`
	}
	_ = json.Unmarshal(policyRaw1, &pol1)
	if pol1.OverallTimeoutSeconds != 0 {
		t.Fatalf("B10: expected exec_runs without a transfer deadline, got %d (%s)", pol1.OverallTimeoutSeconds, policyRaw1)
	}
	var good bool
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*)=3 AND bool_and(coalesce((policy_json->>'timeoutSeconds')::int,0)=0 AND NOT input_json?'timeout')
 FROM exec_steps WHERE run_id=$1 AND executor_type='sendArtifact'`, started1.ExecutionRunID).Scan(&good); err != nil || !good {
		t.Fatal("staging inherited script timeout", err)
	}
	_ = waitProjectSettled(t, h, p1.ID, 30*time.Second)

	// Project 2: operator overrides timeout to 9900s -> applied to exec_runs and logged in execution.started event!
	var p2 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b10-override", "product": "b10-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": ver.ID,
	}, http.StatusCreated, &p2)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p2.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	var started2 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p2.ID+"/actions/start", map[string]any{
		"overallTimeoutSeconds": 9900,
	}, http.StatusAccepted, &started2)
	var policyRaw2 []byte
	if err := h.DB.QueryRowContext(ctx, `SELECT policy_json FROM exec_runs WHERE id=$1`, started2.ExecutionRunID).Scan(&policyRaw2); err != nil {
		t.Fatalf("query exec_runs policy_json: %v", err)
	}
	var pol2 struct {
		OverallTimeoutSeconds int `json:"overallTimeoutSeconds"`
	}
	_ = json.Unmarshal(policyRaw2, &pol2)
	if pol2.OverallTimeoutSeconds != 9900 {
		t.Fatalf("B10: expected overridden exec_runs overallTimeoutSeconds=9900, got %d (%s)", pol2.OverallTimeoutSeconds, policyRaw2)
	}
	var evPayload string
	if err := h.DB.QueryRowContext(ctx, `SELECT payload::text FROM delivery_v2_events WHERE project_id=$1 AND event_type='execution.started' ORDER BY seq DESC LIMIT 1`, p2.ID).Scan(&evPayload); err != nil {
		t.Fatalf("query execution.started event: %v", err)
	}
	var evMap map[string]any
	_ = json.Unmarshal([]byte(evPayload), &evMap)
	if int(evMap["overallTimeoutSeconds"].(float64)) != 9900 || evMap["overallTimeoutOverridden"] != true {
		t.Fatalf("B10: expected event payload to record 9900 & overridden=true, got %s", evPayload)
	}
	_ = waitProjectSettled(t, h, p2.ID, 30*time.Second)
}

// TestB11RollingBatchesFailStopAndBatchSize2Postgres verifies all 3 B11 requirements:
//  1. Upgrading a 4-host service merges into ONE sendArtifact step (parallel) + ONE rolling script step
//     (default batchSize=1), showing "共 4 台，每批 1 台，失败超过 0% 停止" and running hosts strictly one-by-one;
//  2. When host 2 fails, hosts 3 and 4 do NOT run and receive status=cancelled + error="因前批失败未执行";
//  3. Manifest batchSize=2 runs 2 hosts per batch (batch_index 0,0,1,1).
func TestB11RollingBatchesFailStopAndBatchSize2Postgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 4)
	hosts := h.AgentNames()
	markerDir := t.TempDir()

	// Base 1.0.0 deploy (parallel across 4 hosts).
	art100 := "order-api-1.0.0\n"
	sc100 := "#!/bin/sh\nset -eu\necho install-1.0.0\n"
	rel100 := sampleproduct.WriteManifest(t, h.KitRoot, "b11/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b11-prod",
		"name":          "滚动分批测试产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{{
			"id": "a1", "type": "package", "name": "order-api.conf", "service_name": "order-api", "version": "1.0.0",
			"path": "order-api.conf", "checksum_sha256": sampleproduct.Checksum(art100), "size": len(art100),
		}},
		"services": []map[string]any{{
			"name": "order-api", "app": "b11-prod", "tier": "M3", "deployMode": "host",
			"artifactRefs": []string{"a1"}, "defaultReplicas": 4, "deployTimeoutSeconds": 120,
			"failurePolicy": map[string]any{"retryCount": 0},
		}},
		"scripts": []map[string]any{{
			"name": "b11-order-install", "service": "order-api", "action": "install", "type": "shell",
			"path": "install.sh", "sha256": sampleproduct.Checksum(sc100),
		}},
	}, map[string]string{"order-api.conf": art100, "install.sh": sc100})

	var v100 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": rel100}, http.StatusCreated, &v100)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b11-prod", "versionId": v100.ID,
		"bindings": []map[string]any{{
			"serviceName": "order-api", "hosts": hosts, "replicas": 4,
		}},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v100.ID}, http.StatusCreated, nil)

	var pInit workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b11-init-1.0.0", "product": "b11-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": v100.ID,
	}, http.StatusCreated, &pInit)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pInit.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pInit.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	if sInit := waitProjectSettled(t, h, pInit.ID, 45*time.Second); sInit.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("B11 init deploy failed: status=%s items=%+v", sInit.Status, sInit.PlanItems)
	}

	// ---- Case 1: 4-host rolling upgrade (default batchSize=1) runs strictly one-by-one ----
	art110 := "order-api-1.1.0\n"
	sc110 := fmt.Sprintf("#!/bin/sh\nset -eu\nS=$(date +%%s%%3N)\nsleep 0.35\nE=$(date +%%s%%3N)\nprintf '%%s %%s %%s\\n' \"$HIOPS_HOST\" \"$S\" \"$E\" >> %s/roll1.log\n", markerDir)
	rel110 := sampleproduct.WriteManifest(t, h.KitRoot, "b11/1.1.0", map[string]any{
		"formatVersion": 2,
		"product":       "b11-prod",
		"name":          "滚动分批测试产品",
		"version":       "1.1.0",
		"artifactory": []map[string]any{{
			"id": "a1", "type": "package", "name": "order-api.conf", "service_name": "order-api", "version": "1.1.0",
			"path": "order-api.conf", "checksum_sha256": sampleproduct.Checksum(art110), "size": len(art110),
		}},
		"services": []map[string]any{{
			"name": "order-api", "app": "b11-prod", "tier": "M3", "deployMode": "host",
			"artifactRefs": []string{"a1"}, "defaultReplicas": 4, "deployTimeoutSeconds": 120,
			"failurePolicy": map[string]any{"retryCount": 0},
		}},
		"scripts": []map[string]any{
			{"name": "b11-order-inst-110", "service": "order-api", "action": "install", "type": "shell", "path": "install.sh", "sha256": sampleproduct.Checksum(sc100)},
			{"name": "b11-order-upg-110", "service": "order-api", "action": "upgrade", "type": "shell", "path": "upgrade.sh", "sha256": sampleproduct.Checksum(sc110)},
		},
	}, map[string]string{"order-api.conf": art110, "install.sh": sc100, "upgrade.sh": sc110})

	var v110 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": rel110}, http.StatusCreated, &v110)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v110.ID}, http.StatusCreated, nil)

	var pRoll workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b11-roll-1.1.0", "product": "b11-prod", "scenario": workflow.ScenarioUpgrade, "targetVersionId": v110.ID,
	}, http.StatusCreated, &pRoll)
	var planRoll workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pRoll.ID+"/plan", map[string]any{}, http.StatusOK, &planRoll)
	if len(planRoll.RolloutPolicies) != 1 || planRoll.RolloutPolicies[0].Summary != "共 4 台，每批 1 台，失败超过 0% 停止" {
		t.Fatalf("B11 Case 1: unexpected rollout summary: %+v", planRoll.RolloutPolicies)
	}
	var startedRoll workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pRoll.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &startedRoll)

	// Assert merged steps: 1 sendArtifact (batchSize=0) + 1 script (batchSize=1) across 4 targets!
	var stepCount, artStepCount int
	_ = h.DB.QueryRowContext(ctx, `SELECT count(*) FROM exec_steps WHERE run_id=$1 AND executor_type='script'`, startedRoll.ExecutionRunID).Scan(&stepCount)
	_ = h.DB.QueryRowContext(ctx, `SELECT count(*) FROM exec_steps WHERE run_id=$1 AND executor_type='sendArtifact'`, startedRoll.ExecutionRunID).Scan(&artStepCount)
	if stepCount != 1 || artStepCount != 1 {
		t.Fatalf("B11 Case 1: expected 1 merged script step + 1 merged sendArtifact step, got script=%d sendArtifact=%d", stepCount, artStepCount)
	}
	settledRoll := waitProjectSettled(t, h, pRoll.ID, 60*time.Second)
	if settledRoll.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("B11 Case 1: rolling upgrade failed: %+v", settledRoll.PlanItems)
	}
	// Verify sequential non-overlapping target start/finish times across the 4 hosts!
	rows, err := h.DB.QueryContext(ctx, `SELECT t.ordinal, t.batch_index, t.started_at, t.finished_at
FROM exec_targets t JOIN exec_steps s ON s.id=t.step_id
WHERE s.run_id=$1 AND s.executor_type='script' ORDER BY t.ordinal ASC`, startedRoll.ExecutionRunID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var prevFinish time.Time
	var count int
	for rows.Next() {
		var ord, bIdx int
		var st, fn time.Time
		if err := rows.Scan(&ord, &bIdx, &st, &fn); err != nil {
			t.Fatal(err)
		}
		if bIdx != ord {
			t.Fatalf("B11 Case 1: expected batch_index=%d for ordinal=%d (batchSize=1), got %d", ord, ord, bIdx)
		}
		if count > 0 && st.Before(prevFinish) {
			t.Fatalf("B11 Case 1: host ordinal %d started (%s) BEFORE previous host finished (%s)!", ord, st, prevFinish)
		}
		prevFinish = fn
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if count != 4 {
		t.Fatalf("B11 Case 1: expected 4 targets, got %d", count)
	}

	// ---- Case 2: Host 2 fails -> hosts 3 & 4 never run & status=cancelled + "因前批失败未执行" ----
	failHost := hosts[1]
	art120 := "order-api-1.2.0\n"
	sc120 := fmt.Sprintf("#!/bin/sh\nset -eu\ntouch %s/ran-$HIOPS_HOST\nif [ \"$HIOPS_HOST\" = \"%s\" ]; then echo boom >&2; exit 1; fi\necho ok-$HIOPS_HOST\n", markerDir, failHost)
	rel120 := sampleproduct.WriteManifest(t, h.KitRoot, "b11/1.2.0", map[string]any{
		"formatVersion": 2,
		"product":       "b11-prod",
		"name":          "滚动分批测试产品",
		"version":       "1.2.0",
		"artifactory": []map[string]any{{
			"id": "a1", "type": "package", "name": "order-api.conf", "service_name": "order-api", "version": "1.2.0",
			"path": "order-api.conf", "checksum_sha256": sampleproduct.Checksum(art120), "size": len(art120),
		}},
		"services": []map[string]any{{
			"name": "order-api", "app": "b11-prod", "tier": "M3", "deployMode": "host",
			"artifactRefs": []string{"a1"}, "defaultReplicas": 4, "deployTimeoutSeconds": 120,
			"failurePolicy": map[string]any{"retryCount": 0, "failureTolerancePercent": 0},
		}},
		"scripts": []map[string]any{
			{"name": "b11-order-inst-120", "service": "order-api", "action": "install", "type": "shell", "path": "install.sh", "sha256": sampleproduct.Checksum(sc100)},
			{"name": "b11-order-upg-120", "service": "order-api", "action": "upgrade", "type": "shell", "path": "upgrade.sh", "sha256": sampleproduct.Checksum(sc120)},
		},
	}, map[string]string{"order-api.conf": art120, "install.sh": sc100, "upgrade.sh": sc120})

	var v120 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": rel120}, http.StatusCreated, &v120)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v120.ID}, http.StatusCreated, nil)

	var pFail workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b11-fail-stop-1.2.0", "product": "b11-prod", "scenario": workflow.ScenarioUpgrade, "targetVersionId": v120.ID,
	}, http.StatusCreated, &pFail)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pFail.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pFail.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	settledFail := waitProjectSettled(t, h, pFail.ID, 60*time.Second)
	if settledFail.Status != workflow.StatusFailed {
		t.Fatalf("B11 Case 2: expected failed project, got %s", settledFail.Status)
	}
	byHost := map[string]workflow.PlanItem{}
	for _, it := range settledFail.PlanItems {
		byHost[it.TargetKey] = it
	}
	if byHost[hosts[0]].ExecutionStatus != "succeeded" || byHost[hosts[1]].ExecutionStatus != "failed" {
		t.Fatalf("B11 Case 2: expected host0=succeeded, host1=failed; got h0=%s h1=%s", byHost[hosts[0]].ExecutionStatus, byHost[hosts[1]].ExecutionStatus)
	}
	for _, host := range hosts[:2] {
		it := byHost[host]
		if len(it.Attempts) != 1 || it.Attempts[0].Status != it.ExecutionStatus {
			t.Fatalf("B11 Case 2: host %s expected only its %s attempt, got %+v", host, it.ExecutionStatus, it.Attempts)
		}
	}
	for _, hSkipped := range []string{hosts[2], hosts[3]} {
		it := byHost[hSkipped]
		if it.ExecutionStatus != "cancelled" || !strings.Contains(it.LastError, "因前批失败未执行") {
			t.Fatalf("B11 Case 2: expected %s cancelled with '因前批失败未执行', got status=%q err=%q", hSkipped, it.ExecutionStatus, it.LastError)
		}
		if len(it.Attempts) != 0 {
			t.Errorf("B11 Case 2: skipped host %s inherited %d attempts from other hosts", hSkipped, len(it.Attempts))
		}
		if _, err := os.Stat(filepath.Join(markerDir, "ran-"+hSkipped)); err == nil {
			t.Fatalf("B11 Case 2: host %s MUST NOT have executed after batch 2 failed!", hSkipped)
		}
	}

	// ---- Case 3: Manifest batchSize=2 runs 2 hosts per batch (batch_index 0,0,1,1) ----
	art130 := "order-api-1.3.0\n"
	sc130 := fmt.Sprintf("#!/bin/sh\nset -eu\nprintf '%%s\\n' \"$HIOPS_FROM_VERSION\" > %s/from-$HIOPS_HOST\necho ok-1.3.0\n", markerDir)
	rel130 := sampleproduct.WriteManifest(t, h.KitRoot, "b11/1.3.0", map[string]any{
		"formatVersion": 2,
		"product":       "b11-prod",
		"name":          "滚动分批测试产品",
		"version":       "1.3.0",
		"artifactory": []map[string]any{{
			"id": "a1", "type": "package", "name": "order-api.conf", "service_name": "order-api", "version": "1.3.0",
			"path": "order-api.conf", "checksum_sha256": sampleproduct.Checksum(art130), "size": len(art130),
		}},
		"services": []map[string]any{{
			"name": "order-api", "app": "b11-prod", "tier": "M3", "deployMode": "host",
			"artifactRefs": []string{"a1"}, "defaultReplicas": 4, "deployTimeoutSeconds": 120,
			"failurePolicy": map[string]any{"retryCount": 0, "batchSize": 2},
		}},
		"scripts": []map[string]any{
			{"name": "b11-order-inst-130", "service": "order-api", "action": "install", "type": "shell", "path": "install.sh", "sha256": sampleproduct.Checksum(sc100)},
			{"name": "b11-order-upg-130", "service": "order-api", "action": "upgrade", "type": "shell", "path": "upgrade.sh", "sha256": sampleproduct.Checksum(sc130)},
		},
	}, map[string]string{"order-api.conf": art130, "install.sh": sc100, "upgrade.sh": sc130})

	var v130 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": rel130}, http.StatusCreated, &v130)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v130.ID}, http.StatusCreated, nil)

	var pB2 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b11-batch2-1.3.0", "product": "b11-prod", "scenario": workflow.ScenarioUpgrade, "targetVersionId": v130.ID,
	}, http.StatusCreated, &pB2)
	var planB2 workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pB2.ID+"/plan", map[string]any{}, http.StatusOK, &planB2)
	if len(planB2.RolloutPolicies) != 1 || planB2.RolloutPolicies[0].Summary != "共 4 台，每批 2 台，失败超过 0% 停止" {
		t.Fatalf("B11 Case 3: unexpected batchSize=2 summary: %+v", planB2.RolloutPolicies)
	}
	var startedB2 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pB2.ID+"/actions/start", map[string]any{}, http.StatusAccepted, &startedB2)
	settledB2 := waitProjectSettled(t, h, pB2.ID, 45*time.Second)
	if settledB2.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("B11 Case 3: batchSize=2 upgrade failed: %+v", settledB2.PlanItems)
	}
	// Only the first host got 1.2.0 in case 2. All four still share
	// one upgrade step, but their scripts must see different sources.
	for i, host := range hosts {
		want := v110.Version
		if i == 0 {
			want = v120.Version
		}
		got, err := os.ReadFile(filepath.Join(markerDir, "from-"+host))
		if err != nil || strings.TrimSpace(string(got)) != want {
			t.Errorf("HIOPS_FROM_VERSION for %s = %q, want %q (err=%v)", host, string(got), want, err)
		}
	}
	bRows, err := h.DB.QueryContext(ctx, `SELECT batch_index FROM exec_targets t JOIN exec_steps s ON s.id=t.step_id
WHERE s.run_id=$1 AND s.executor_type='script' ORDER BY ordinal ASC`, startedB2.ExecutionRunID)
	if err != nil {
		t.Fatal(err)
	}
	defer bRows.Close()
	var batches []int
	for bRows.Next() {
		var b int
		_ = bRows.Scan(&b)
		batches = append(batches, b)
	}
	if err := bRows.Err(); err != nil {
		t.Fatal(err)
	}
	wantBatches := []int{0, 0, 1, 1}
	if len(batches) != 4 || batches[0] != wantBatches[0] || batches[1] != wantBatches[1] || batches[2] != wantBatches[2] || batches[3] != wantBatches[3] {
		t.Fatalf("B11 Case 3: expected batch_index=%v, got %v", wantBatches, batches)
	}
}

// Both script targets share a step, with another merged step for staging.
// An operator decision only affects one host, never the whole service.
func failedRollingGroup(t *testing.T) (planRegistryFixture, workflow.Project) {
	t.Helper()
	f := newPlanRegistry(t, false)
	h := f.h
	planExec(t, h.DB, `UPDATE delivery_live_inventory SET previous_version=$2,previous_version_id=$3
 WHERE environment_id=$1 AND target_key='lab-b'`, h.EnvID, f.versions[0].Version, f.versions[0].ID)
	f.register(t, 0, "lab-runner")
	h.API("POST", f.path+"/plan", map[string]any{}, 200, nil)
	f.stageAdmission(t)
	var out workflow.Project
	h.API("POST", f.path+"/actions/start", map[string]any{}, 202, &out)
	if len(out.PlanItems) != 2 || out.PlanItems[0].ExecutionStepID == "" || out.PlanItems[0].ExecutionStepID != out.PlanItems[1].ExecutionStepID {
		t.Fatal("expected one rolling service step")
	}
	failRollingAttempt(t, h, out)
	return f, out
}

func failRollingAttempt(t *testing.T, h *sampleproduct.ClusterHarness, out workflow.Project) {
	t.Helper()
	for _, q := range []string{
		"UPDATE exec_targets SET status='failed',attempt_count=1 WHERE run_id=$1",
		"UPDATE exec_steps SET status='failed' WHERE run_id=$1",
		"UPDATE exec_runs SET status='failed' WHERE id=$1",
		"DELETE FROM exec_target_locks WHERE run_id=$1",
		"UPDATE delivery_v2_plan_items SET execution_status='failed' WHERE execution_id=$1",
		"UPDATE delivery_v2_projects SET status='failed' WHERE execution_run_id=$1",
	} {
		planExec(t, h.DB, q, out.ExecutionRunID)
	}
}

func TestDeliveryRetryMissingSnapshotPostgres(t *testing.T) {
	f, original := failedRollingGroup(t)
	if original.ParamSnapshotID == "" {
		t.Fatal("start must freeze the parameters")
	}
	planExec(t, f.h.DB, "UPDATE delivery_v2_projects SET param_snapshot_id='' WHERE id=$1", original.ID)
	// A previous execution must still match, even when new parameters are requested.
	f.expectRollback(t, "/actions/retry", map[string]any{"useLatestParams": true}, http.StatusConflict)
	// Exercise a new run without previous bindings. A change in batch size
	// does not opt in to a new parameter snapshot.
	planExec(t, f.h.DB, "UPDATE delivery_v2_projects SET execution_run_id='' WHERE id=$1", original.ID)
	planExec(t, f.h.DB, "UPDATE delivery_v2_plan_items SET execution_id='',execution_step_id='' WHERE project_id=$1", original.ID)
	for _, req := range []map[string]any{{"batchSize": 2}, {}} {
		f.expectRollback(t, "/actions/retry", req, http.StatusUnprocessableEntity)
	}
	var retry workflow.Project
	f.h.API(http.MethodPost, f.path+"/actions/retry", map[string]any{"useLatestParams": true}, http.StatusAccepted, &retry)
	if retry.ParamSnapshotID == "" || retry.ParamSnapshotID == original.ParamSnapshotID || retry.ExecutionRunID == "" || retry.ExecutionRunID == original.ExecutionRunID {
		t.Fatal("explicit refresh requires a new snapshot and run")
	}
}

func TestDeliveryRetryScopePostgres(t *testing.T) {
	for _, mode := range []string{"waive", "skip", "warnings", "full"} {
		t.Run(mode, func(t *testing.T) {
			f, first := failedRollingGroup(t)
			h := f.h
			keep := first.PlanItems[1]
			switch mode {
			case "waive", "skip":
				h.API("POST", f.path+"/actions/"+mode, map[string]string{"planItemId": keep.ID, "reason": "此节点不重试"}, 200, nil)
			case "warnings":
				planExec(t, h.DB, "UPDATE exec_targets SET status='succeeded_with_warnings' WHERE run_id=$1 AND target_key=$2", first.ExecutionRunID, keep.TargetKey)
				planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET execution_status='succeeded_with_warnings' WHERE id=$1", keep.ID)
			}
			// The previous attempt may have health-check evidence, including
			// a pass. Only a new attempt invalidates it for that instance.
			planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET duration_ms=321,
 check_status=CASE WHEN waived THEN check_status ELSE 'passed' END,
 check_details='{"message":"previous"}' WHERE execution_id=$1`, first.ExecutionRunID)
			var retry workflow.Project
			h.API("POST", f.path+"/actions/retry", map[string]any{}, 202, &retry)
			if retry.ParamSnapshotID != first.ParamSnapshotID || retry.ExecutionRunID == "" || len(retry.PlanItems) != 2 {
				t.Fatal("retry lost original frozen parameters or plan bindings")
			}
			remaining := 2
			if mode == "full" {
				remaining = 4
				if retry.ExecutionRunID != first.ExecutionRunID {
					t.Error("exact retry did not preserve the original run")
				}
			}
			for _, it := range retry.PlanItems {
				if mode != "full" && it.ID == keep.ID {
					if it.ExecutionID != first.ExecutionRunID || it.AttemptCount != 1 || it.ExecutionStatus == "pending" || (mode != "warnings" && !it.Waived) {
						t.Errorf("changed excluded host: status=%s attempt=%d", it.ExecutionStatus, it.AttemptCount)
					}
					if it.DurationMS != 321 || it.CheckDetails == nil || it.CheckDetails.Message != "previous" || mode == "warnings" && it.CheckStatus != "passed" {
						t.Error("excluded host lost its own check or duration")
					}
				} else if it.ExecutionID != retry.ExecutionRunID || it.ExecutionStatus != "pending" || it.AttemptCount != 2 {
					t.Errorf("unbound retry: status=%s attempt=%d", it.ExecutionStatus, it.AttemptCount)
				} else if it.CheckStatus != "unconfigured" || it.CheckDetails != nil || it.DurationMS != 0 {
					t.Errorf("new attempt inherited check=%s details=%+v duration=%d", it.CheckStatus, it.CheckDetails, it.DurationMS)
				}
			}
			var pending, excluded, locks int
			if err := h.DB.QueryRowContext(t.Context(), `SELECT count(*) FILTER (WHERE t.status='pending'),
 count(*) FILTER (WHERE t.status='pending' AND t.target_key=$2),
 (SELECT count(*) FROM exec_target_locks WHERE target_key=$2 AND run_id=$1)
 FROM exec_targets t WHERE t.run_id=$1`, retry.ExecutionRunID, keep.TargetKey).Scan(&pending, &excluded, &locks); err != nil {
				t.Fatal(err)
			}
			if pending != remaining || mode != "full" && (excluded != 0 || locks != 0) {
				t.Errorf("kernel pending=%d excluded=%d locked=%d want=%d", pending, excluded, locks, remaining)
			}
		})
	}
}

// Changing parameters or narrowing the plan is not permission to duplicate a
// job that a node still reports as active. Probe only the selected hosts.
func TestDeliveryRetryReplacementPostgres(t *testing.T) {
	f, first := failedRollingGroup(t)
	h := f.h
	retry, ignore := first.PlanItems[0], first.PlanItems[1]
	h.API("POST", f.path+"/actions/waive", map[string]string{"planItemId": ignore.ID, "reason": "本轮排除"}, 200, nil)
	reg := h.Server.Execution.Registry
	original, ok := reg.Get("script")
	if !ok {
		t.Fatal("missing script executor")
	}
	probe := &planQueryProbe{StepExecutor: original}
	reg.MustRegister(probe)
	defer reg.MustRegister(original)
	setRef := func(target, ref string) {
		planExec(t, h.DB, `UPDATE exec_targets SET external_ref=$3 WHERE step_id=$1 AND target_key=$2`, retry.ExecutionStepID, target, ref)
	}
	setRef(retry.TargetKey, "active")
	for _, tc := range []struct {
		name string
		body map[string]any
	}{
		{"subset", nil}, {"parameters", map[string]any{"useLatestParams": true}}, {"policy", map[string]any{"batchSize": 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe.seen = false
			f.expectRollback(t, "/actions/retry", tc.body, 409)
			if !probe.seen {
				t.Error("retry did not check the external job")
			}
		})
	}
	setRef(retry.TargetKey, "")
	setRef(ignore.TargetKey, "excluded")
	probe.seen = false
	planExec(t, h.DB, `UPDATE exec_targets SET status='succeeded' WHERE step_id=$1 AND target_key=$2`, retry.ExecutionStepID, retry.TargetKey)
	f.expectRollback(t, "/actions/retry", nil, 409)
	planExec(t, h.DB, `UPDATE exec_targets SET status='failed' WHERE step_id=$1 AND target_key=$2`, retry.ExecutionStepID, retry.TargetKey)
	for _, tc := range []struct{ table, action string }{
		{"delivery_v2_events", "execution.retried"}, {"audit_env_events", "delivery.project.retry"},
	} {
		restore := f.failWrites(t, tc.table, tc.action)
		f.expectRollback(t, "/actions/retry", nil, 500)
		restore()
	}
	var out workflow.Project
	h.API("POST", f.path+"/actions/retry", map[string]any{}, 202, &out)
	if probe.seen || out.ExecutionRunID == first.ExecutionRunID || out.ParamSnapshotID != first.ParamSnapshotID {
		t.Fatalf("wrong scoped retry: excluded job probed=%t original run reused=%t", probe.seen, out.ExecutionRunID == first.ExecutionRunID)
	}
	var bound bool
	if err := h.DB.QueryRowContext(t.Context(), `SELECT EXISTS(SELECT FROM delivery_v2_events
 WHERE project_id=$1 AND event_type='execution.retried' AND payload->>'runId'=$2 AND payload->>'previousRunId'=$3
 AND payload->>'scopeChanged'='true' AND payload->>'retryCount'='1')`, out.ID, out.ExecutionRunID, first.ExecutionRunID).Scan(&bound); err != nil || !bound {
		t.Fatalf("retry event did not identify both executions: %v", err)
	}
}

// A retry must not hold the last database connection while asking the pool
// for a second one. Both the in-place and replacement paths check prechecks.
func TestDeliveryRetrySingleConnectionPostgres(t *testing.T) {
	for _, latest := range []bool{false, true} {
		t.Run(fmt.Sprintf("latest=%t", latest), func(t *testing.T) {
			f, first := failedRollingGroup(t)
			h := f.h
			before := h.DB.Stats().MaxOpenConnections
			h.DB.SetMaxOpenConns(1)
			defer h.DB.SetMaxOpenConns(before)
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			got, err := h.Server.Workflows.RetryFailed(ctx, h.EnvID, first.ID, planOperator(iam.FirstAdminID), workflow.ExecutionOverrides{UseLatestParams: latest})
			if err != nil || got.Status != workflow.StatusRunning || len(got.PlanItems) != 2 {
				t.Fatalf("retry with one connection: %v (context=%v) status=%q items=%d", err, ctx.Err(), got.Status, len(got.PlanItems))
			}
			if got.ExecutionRunID == "" || got.ParamSnapshotID == "" || (first.ExecutionRunID != got.ExecutionRunID) != latest || (first.ParamSnapshotID != got.ParamSnapshotID) != latest {
				t.Fatalf("unexpected run or snapshot reuse for latest=%t", latest)
			}
			for _, it := range got.PlanItems {
				if it.AttemptCount != 2 || it.ExecutionID != got.ExecutionRunID || it.ExecutionStatus != "pending" {
					t.Fatalf("retry snapshot is missing admitted attempt: status=%q attempt=%d", it.ExecutionStatus, it.AttemptCount)
				}
			}
		})
	}
}

// A successful preflight is not a permanent admission. While the registry
// is busy, another operator may run a newer precheck or change its inputs.
func TestDeliveryPrecheckWaitPostgres(t *testing.T) {
	for _, action := range []string{"start", "retry"} {
		t.Run(action, func(t *testing.T) {
			var f planRegistryFixture
			if action == "start" {
				f = newPlanRegistry(t, false)
				f.plan(t)
				f.stageAdmission(t)
			} else {
				f, _ = failedRollingGroup(t)
			}
			h := f.h
			path := "/actions/" + action
			for _, change := range []string{"newlyFailed", "expired", "nodeChanged"} {
				t.Run(change, func(t *testing.T) {
					before := planState(t, h)
					pv := f.versions[0]
					codes := f.behindWriter(t, h, path, 1, func() {
						switch change {
						case "newlyFailed":
							planExec(t, h.DB, `INSERT INTO delivery_precheck_runs(id,environment_id,product,version_id,input_digest,project_id,services,status,gate_satisfied,created_at)
 SELECT 'new-failure',environment_id,product,version_id,input_digest,project_id,services,'failed',false,now() FROM delivery_precheck_runs WHERE environment_id=$1 AND version_id=$2`, h.EnvID, pv.ID)
						case "expired":
							planExec(t, h.DB, "UPDATE delivery_precheck_runs SET created_at=now()-interval '2 days' WHERE environment_id=$1 AND version_id=$2", h.EnvID, pv.ID)
						case "nodeChanged":
							planExec(t, h.DB, `UPDATE node_agents SET disabled_at=now() WHERE environment_id=$1 AND id='lab-a'`, h.EnvID)
						}
					})
					if len(codes) != 1 || codes[0] != http.StatusUnprocessableEntity || before != planState(t, h) {
						t.Fatalf("%s passed stale admission or left writes: codes=%v", action, codes)
					}
					switch change {
					case "newlyFailed":
						planExec(t, h.DB, "DELETE FROM delivery_precheck_runs WHERE id='new-failure'")
					case "expired":
						planExec(t, h.DB, "UPDATE delivery_precheck_runs SET created_at=now() WHERE environment_id=$1 AND version_id=$2", h.EnvID, pv.ID)
					case "nodeChanged":
						planExec(t, h.DB, "UPDATE node_agents SET disabled_at=NULL WHERE id='lab-a'")
					}
				})
				if t.Failed() {
					return
				}
			}
			// Group membership lives in the environment's CMDB. The binding
			// itself stays untouched while a matching host is added.
			base := "/api/v1/environments/" + h.EnvID
			add := func(name, address string) {
				t.Helper()
				h.API("POST", base+"/hosts", map[string]string{"hostName": name, "address": address, "lifecycleStatus": "active"}, 201, nil)
			}
			add("aux-group-1", "192.0.2.40")
			var group struct{ ID string }
			h.API("POST", base+"/cmdb/dynamic-groups", map[string]any{
				"name": "分组变化", "conditions": []map[string]string{{"field": "hostName", "op": "contains", "value": "aux-group-"}},
			}, 201, &group)
			if group.ID == "" {
				t.Fatal("missing group ID")
			}
			planExec(t, h.DB, `INSERT INTO delivery_site_service_bindings(id,environment_id,product,service_name,dynamic_group_id)
 VALUES('dynamic',$1,$2,'lab',$3)`, h.EnvID, f.versions[0].Product, group.ID)
			// 下一轮现场规划已改绑动态组，回滚仍然核对原工程的实际节点。
			codes := f.behindWriter(t, h, path, 1, func() {
				add("aux-group-2", "192.0.2.41")
			})
			if len(codes) != 1 || codes[0] != http.StatusAccepted {
				t.Fatalf("unrelated group change blocked rollback: codes=%v", codes)
			}
			var targets bool
			if err := h.DB.QueryRow(`SELECT count(*)=2 AND bool_and(target_key IN ('lab-a','lab-b') AND execution_id<>'')
 FROM delivery_v2_plan_items WHERE project_id=$1`, f.project.ID).Scan(&targets); err != nil || !targets {
				t.Fatalf("rollback changed targets: %v", err)
			}
		})
	}
}

// A retry may change its parameters or batching, never the frozen targets
// or their resources. A planning error that was not waived also blocks it.
func TestDeliveryRetryPlanDriftPostgres(t *testing.T) {
	for _, change := range []struct {
		name, update, code string
		status             int
	}{
		{"resources", "replicas=replicas+1", "plan_digest_mismatch", 409},
		{"dependencies", "depends_on=ARRAY['dependency']", "plan_digest_mismatch", 409},
		{"script", "script_name='changed'", "plan_digest_mismatch", 409},
		{"artifact", "artifact_ref='changed'", "plan_digest_mismatch", 409},
		{"issue", "plan_issue='缺少执行定义'", "PLAN_ITEM_ISSUE", 422},
	} {
		t.Run(change.name, func(t *testing.T) {
			f, first := failedRollingGroup(t)
			h := f.h
			planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET "+change.update+" WHERE id=$1", first.PlanItems[0].ID)
			before := planState(t, h)
			f.expectRollback(t, "/actions/start", nil, http.StatusConflict)
			for _, cmd := range []string{"retry", "latest", "strategy"} {
				action := cmd
				body := map[string]any{}
				if cmd == "strategy" {
					action = "retry"
					body["maxConcurrency"] = 2
				}
				if cmd == "latest" {
					action = "retry"
					body["useLatestParams"] = true
				}
				response := h.DoRaw("POST", f.path+"/actions/"+action, body, nil)
				var result workflowGateResponse
				err := json.NewDecoder(response.Body).Decode(&result)
				response.Body.Close()
				if response.StatusCode != change.status || err != nil || len(result.Error.Details.Violations) != 1 || result.Error.Details.Violations[0].Code != change.code || before != planState(t, h) {
					t.Fatalf("%s: status=%d want=%d code=%s changed=%t", cmd, response.StatusCode, change.status, change.code, before != planState(t, h))
				}
			}
		})
	}
}

// The HTTP request begins while the last retry still owns the project row.
// Its replacement can also be terminal by the time SyncExecution gets in.
func TestDeliveryRetryRunChangePostgres(t *testing.T) {
	f, first := failedRollingGroup(t)
	h := f.h
	var second workflow.Project
	h.API("POST", f.path+"/actions/retry", map[string]any{"useLatestParams": true}, 202, &second)
	if second.ExecutionRunID == "" || first.ExecutionRunID == second.ExecutionRunID || len(second.PlanItems) != 2 {
		t.Fatal("expected distinct runs")
	}
	failRollingAttempt(t, h, second)
	want := planState(t, h)
	// Replay just the change of the project bindings, preserving both runs.
	bind := func(p workflow.Project) *sql.Tx {
		t.Helper()
		tx, err := h.DB.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback() })
		if _, err := tx.ExecContext(t.Context(), "UPDATE delivery_v2_projects SET execution_run_id=$2,param_snapshot_id=$3 WHERE id=$1", p.ID, p.ExecutionRunID, p.ParamSnapshotID); err != nil {
			t.Fatal(err)
		}
		for _, it := range p.PlanItems {
			if _, err := tx.ExecContext(t.Context(), "UPDATE delivery_v2_plan_items SET execution_id=$2,execution_step_id=$3,attempt_count=$4 WHERE id=$1", it.ID, it.ExecutionID, it.ExecutionStepID, it.AttemptCount); err != nil {
				t.Fatal(err)
			}
		}
		return tx
	}
	if err := bind(first).Commit(); err != nil {
		t.Fatal(err)
	}
	writer := bind(second)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := h.Server.Workflows.RetryFailed(ctx, h.EnvID, first.ID, planOperator(iam.FirstAdminID), workflow.ExecutionOverrides{})
		done <- err
	}()
	waitForLockWaiterOnTable(t, h.DB, "delivery_v2_projects", 8*time.Second)
	if err := writer.Commit(); err != nil {
		t.Fatal(err)
	}
	gate, ok := errors.AsType[*workflow.GateError](<-done)
	if !ok || gate.Status != 409 || len(gate.Violations) != 1 || gate.Violations[0].Code != "retry_requires_reconciliation" ||
		gate.Violations[0].Target != first.ExecutionRunID || want != planState(t, h) {
		t.Fatal("a queued request followed the replacement run or lost the original reference")
	}
}

// The rolling step is shared, but each host retains its own source for
// both an in-place retry and a retry taking a fresh parameter snapshot.
func TestDeliveryMixedScriptSourcesPostgres(t *testing.T) {
	for _, latest := range []bool{false, true} {
		t.Run(fmt.Sprintf("latest=%t", latest), func(t *testing.T) {
			f := newPlanRegistry(t, false)
			h := f.h
			planExec(t, h.DB, `UPDATE delivery_live_inventory SET version=$1,version_id=$2,previous_version=$3,previous_version_id=$4
 WHERE target_key='lab-b'`, f.versions[1].Version, f.versions[1].ID, f.versions[0].Version, f.versions[0].ID)
			f.register(t, 0, "lab-runner")
			h.API("POST", f.path+"/plan", map[string]any{}, 200, nil)
			f.stageAdmission(t)
			var start workflow.Project
			h.API("POST", f.path+"/actions/start", map[string]any{}, 202, &start)
			check := func(p workflow.Project) string {
				t.Helper()
				if len(p.PlanItems) != 2 || p.PlanItems[0].ExecutionStepID == "" || p.PlanItems[0].ExecutionStepID != p.PlanItems[1].ExecutionStepID {
					t.Fatal("expected a merged script")
				}
				var raw string
				err := h.DB.QueryRowContext(t.Context(), `SELECT input_json FROM exec_steps WHERE id=$1`, p.PlanItems[0].ExecutionStepID).Scan(&raw)
				var input workflow.ScriptTargets
				if err != nil || json.Unmarshal([]byte(raw), &input) != nil {
					t.Fatal("script input missing", err)
				}
				for host, want := range map[string]string{"lab-a": "2.0", "lab-b": "1.1"} {
					if got, ok := input.Sources[host]; !ok || got.FromVersion != want {
						t.Fatalf("source on %s: %+v, want %q", host, got, want)
					}
				}
				if _, ok := input.Sources["other"]; ok {
					t.Fatal("unrelated host received a source")
				}
				return raw
			}
			original := check(start)
			failRollingAttempt(t, h, start)
			step := start.PlanItems[0].ExecutionStepID
			body := map[string]any{"useLatestParams": latest}
			for _, mutation := range []string{
				`input_json #- '{sources,lab-b}'`,
				`jsonb_set(input_json,'{sources,lab-b,fromVersion}','"2.0"')`,
				`jsonb_set(input_json,'{sources,lab-b,port}','9876')`,
			} {
				planExec(t, h.DB, "UPDATE exec_steps SET input_json="+mutation+" WHERE id=$1", step)
				before := planState(t, h)
				resp := h.DoRaw("POST", f.path+"/actions/retry", body, nil)
				resp.Body.Close()
				if resp.StatusCode != 409 || before != planState(t, h) {
					t.Fatalf("changed source: %d", resp.StatusCode)
				}
				planExec(t, h.DB, "UPDATE exec_steps SET input_json=$1::jsonb WHERE id=$2", original, step)
			}
			var retry workflow.Project
			h.API("POST", f.path+"/actions/retry", body, 202, &retry)
			check(retry)
			if (retry.ExecutionRunID == start.ExecutionRunID) == latest {
				t.Fatal("wrong retry path")
			}
		})
	}
}
