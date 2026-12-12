package workflow_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

// TestB10ComputeOverallTimeoutSeconds verifies B10's dynamic overall timeout formula:
// per-tier max(deployTimeoutSeconds * batchCount), summed across tiers, multiplied by 1.5,
// clamped to [3600, 86400].
func TestB10ComputeOverallTimeoutSeconds(t *testing.T) {
	// 3 tiers x 1800s each -> (1800 + 1800 + 1800) * 1.5 = 8100s.
	items3 := []workflow.PlanItem{
		{ServiceName: "svc-m1", Tier: "M1", Action: workflow.ActionInstall, TargetKey: "n1"},
		{ServiceName: "svc-m2", Tier: "M2", Action: workflow.ActionInstall, TargetKey: "n1"},
		{ServiceName: "svc-m3", Tier: "M3", Action: workflow.ActionInstall, TargetKey: "n1"},
	}
	specs3 := map[string]version.ServiceSpec{
		"svc-m1": {Name: "svc-m1", Tier: "M1", DeployTimeoutSeconds: 1800},
		"svc-m2": {Name: "svc-m2", Tier: "M2", DeployTimeoutSeconds: 1800},
		"svc-m3": {Name: "svc-m3", Tier: "M3", DeployTimeoutSeconds: 1800},
	}
	if got := workflow.ComputeOverallTimeoutSeconds(workflow.ScenarioDeploy, items3, specs3, 0); got != 8100 {
		t.Fatalf("B10: expected 3 tiers x 1800s => 8100s, got %d", got)
	}

	// Floor clamp: small services -> 3600s.
	smallSpecs := map[string]version.ServiceSpec{
		"svc-m1": {Name: "svc-m1", Tier: "M1", DeployTimeoutSeconds: 300},
	}
	if got := workflow.ComputeOverallTimeoutSeconds(workflow.ScenarioDeploy, items3[:1], smallSpecs, 0); got != 3600 {
		t.Fatalf("B10: expected floor 3600s, got %d", got)
	}

	// Ceiling clamp: huge timeout -> 86400s.
	hugeSpecs := map[string]version.ServiceSpec{
		"svc-m1": {Name: "svc-m1", Tier: "M1", DeployTimeoutSeconds: 40000},
		"svc-m2": {Name: "svc-m2", Tier: "M2", DeployTimeoutSeconds: 40000},
	}
	if got := workflow.ComputeOverallTimeoutSeconds(workflow.ScenarioDeploy, items3[:2], hugeSpecs, 0); got != 86400 {
		t.Fatalf("B10: expected ceiling 86400s, got %d", got)
	}

	// Rolling batch multiplier (upgrade with 4 hosts, default batchSize=1 => 4 batches).
	rollingItems := []workflow.PlanItem{
		{ServiceName: "api", Tier: "M3", Action: workflow.ActionUpgrade, TargetKey: "h1"},
		{ServiceName: "api", Tier: "M3", Action: workflow.ActionUpgrade, TargetKey: "h2"},
		{ServiceName: "api", Tier: "M3", Action: workflow.ActionUpgrade, TargetKey: "h3"},
		{ServiceName: "api", Tier: "M3", Action: workflow.ActionUpgrade, TargetKey: "h4"},
	}
	rollingSpecs := map[string]version.ServiceSpec{
		"api": {Name: "api", Tier: "M3", DeployTimeoutSeconds: 1000},
	}
	if got := workflow.ComputeOverallTimeoutSeconds(workflow.ScenarioUpgrade, rollingItems, rollingSpecs, 0); got != 6000 {
		t.Fatalf("B10: expected 4 batches x 1000s x 1.5 = 6000s, got %d", got)
	}
	if got := workflow.ComputeOverallTimeoutSeconds(workflow.ScenarioUpgrade, rollingItems, rollingSpecs, 2); got != 3600 {
		t.Fatalf("B10: expected 2 batches x 1000s x 1.5 = 3000s clamped to 3600s, got %d", got)
	}
}

// TestB10DynamicOverallTimeoutAndOverridePostgres verifies that a 3-tier x 1800s plan
// exposes suggestedTimeoutSeconds=8100, applies 8100 to exec_runs by default, and respects
// an explicit operator override in POST /actions/start while recording it in project events.
func TestB10DynamicOverallTimeoutAndOverridePostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name

	artBody := "b10-payload\n"
	scBody := "#!/bin/sh\nset -eu\necho b10-ok\n"
	rel := writeManifestFixture(t, h.KitRoot, "b10/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b10-prod",
		"name":          "动态整体超时测试产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{{
			"id": "a1", "type": "package", "name": "pkg.conf", "service_name": "svc-m1", "version": "1.0.0",
			"path": "/pkg.conf", "checksum_sha256": sha256Hex(artBody), "size": len(artBody),
		}},
		"services": []map[string]any{
			{"name": "svc-m1", "app": "b10-prod", "tier": "M1", "deployMode": "release", "artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 1800},
			{"name": "svc-m2", "app": "b10-prod", "tier": "M2", "deployMode": "release", "artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 1800},
			{"name": "svc-m3", "app": "b10-prod", "tier": "M3", "deployMode": "release", "artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 1800},
		},
		"scripts": []map[string]any{
			{"name": "b10-m1", "service": "svc-m1", "action": "install", "type": "shell", "path": "/run.sh", "sha256": sha256Hex(scBody)},
			{"name": "b10-m2", "service": "svc-m2", "action": "install", "type": "shell", "path": "/run.sh", "sha256": sha256Hex(scBody)},
			{"name": "b10-m3", "service": "svc-m3", "action": "install", "type": "shell", "path": "/run.sh", "sha256": sha256Hex(scBody)},
		},
	}, map[string]string{"/pkg.conf": artBody, "/run.sh": scBody})

	var ver version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &ver)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b10-prod", "versionId": ver.ID,
		"bindings": []map[string]any{
			{"serviceName": "svc-m1", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1},
			{"serviceName": "svc-m2", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1},
			{"serviceName": "svc-m3", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1},
		},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": ver.ID}, http.StatusCreated, nil)

	// Project 1: default computed timeout = 8100s.
	var p1 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b10-default", "product": "b10-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": ver.ID,
	}, http.StatusCreated, &p1)
	var plan1 workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p1.ID+"/actions/plan", map[string]any{}, http.StatusOK, &plan1)
	if plan1.SuggestedTimeoutSeconds != 8100 {
		t.Fatalf("B10: expected plan suggestedTimeoutSeconds=8100, got %d", plan1.SuggestedTimeoutSeconds)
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
	if pol1.OverallTimeoutSeconds != 8100 {
		t.Fatalf("B10: expected exec_runs overallTimeoutSeconds=8100, got %d (%s)", pol1.OverallTimeoutSeconds, policyRaw1)
	}
	_ = waitProjectSettled(t, h, p1.ID, 30*time.Second)

	// Project 2: operator overrides timeout to 9900s -> applied to exec_runs and logged in execution.started event!
	var p2 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b10-override", "product": "b10-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": ver.ID,
	}, http.StatusCreated, &p2)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p2.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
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
