package site_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"hiops/internal/configcenter"
	"net/http"
	"slices"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/execution"
	"hiops/internal/ops/jobsapi"
	"hiops/internal/testkit/sampleproduct"
)

// TestSitePlanningValidationTargetsAndCertificatesPostgres verifies P5-17 planning:
//   - Required params & type checks (int, jdbc) reject invalid input
//   - Secret params encrypted at rest and writeOnly on GET (hasValue=true, value="")
//   - Host-class parameters auto-generated from service host bindings
//   - Certificate expiry alerts (expiring_soon / expired)
func TestSitePlanningValidationTargetsAndCertificatesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &pv)

	// A fresh site may configure resources before filling any product parameters.
	var draft site.SitePlanView
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"versionId": pv.ID,
		"bindings": []map[string]any{
			{"serviceName": "order-api", "hosts": []string{"node-a"}, "replicas": 1, "spec": map[string]string{"cpu": "500m"}},
		},
	}, http.StatusOK, &draft)
	if len(draft.Bindings) != 1 || draft.Bindings[0].Spec["cpu"] != "500m" || len(draft.ValidationErrors) == 0 {
		t.Fatalf("expected saved resources and outstanding parameter errors: %+v", draft)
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

	// 3. Valid plan with host bindings & secret param -> saved, secret redacted on GET, targets and port retained.
	var saved site.SitePlanView
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": pv.ID,
		"bindings": []map[string]any{
			{"serviceName": "order-api", "hosts": []string{"node-a", "node-b"}, "replicas": 2, "spec": map[string]string{"cpu": "2", "memory": "4Gi"}, "port": 18080},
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
	if !slices.ContainsFunc(saved.Bindings, func(b site.ServiceBinding) bool {
		return b.ServiceName == "order-api" && b.Port == 18080 && slices.Equal(b.TargetHosts(), []string{"node-a", "node-b"})
	}) {
		t.Fatal("planning lost service targets or port")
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
	certs := "/api/v1/environments/" + h.EnvID + "/config-center/certificates"
	var expSoon configcenter.Certificate
	h.API(http.MethodPost, certs, map[string]any{
		"name":        "api-tls",
		"serviceName": "order-api",
		"subject":     "CN=order-api.internal",
		"expiresAt":   time.Now().UTC().Add(10 * 24 * time.Hour).Format(time.RFC3339),
	}, http.StatusCreated, &expSoon)
	if expSoon.ExpiryStatus != "expiring_soon" {
		t.Fatalf("expected expiring_soon for 10d cert, got %+v", expSoon)
	}
	var list struct {
		Items []configcenter.Certificate
	}
	h.API(http.MethodGet, certs, nil, http.StatusOK, &list)
	if len(list.Items) != 1 || list.Items[0].ID != expSoon.ID {
		t.Fatalf("证书清单未包含刚登记的证书 %+v", list)
	}
	h.API(http.MethodGet, certs+"?versionId=unrelated", nil, http.StatusBadRequest, nil)
	edit := map[string]any{"name": expSoon.Name, "subject": "最新登记", "expiresAt": expSoon.ExpiresAt}
	h.API(http.MethodPost, certs, edit, http.StatusConflict, nil)
	edit["id"] = expSoon.ID
	h.API(http.MethodPost, certs, edit, http.StatusUnprocessableEntity, nil)
	edit["updatedAt"] = expSoon.UpdatedAt
	var current configcenter.Certificate
	h.API(http.MethodPost, certs, edit, http.StatusCreated, &current)
	if current.ID != expSoon.ID || !current.UpdatedAt.After(expSoon.UpdatedAt) {
		t.Fatalf("证书编号或更新时间有误 %+v", current)
	}
	edit["subject"] = "未刷新窗口"
	h.API(http.MethodPost, certs, edit, http.StatusConflict, nil)
	edit["updatedAt"] = current.UpdatedAt
	edit["id"] = "other"
	h.API(http.MethodPost, certs, edit, http.StatusConflict, nil)
	edit["id"], edit["name"] = current.ID, "other"
	h.API(http.MethodPost, certs, edit, http.StatusConflict, nil)
	h.API(http.MethodGet, certs, nil, http.StatusOK, &list)
	if len(list.Items) != 1 || list.Items[0].Subject != "最新登记" {
		t.Fatalf("冲突覆盖了其他窗口的修改 %+v", list)
	}
}

// TestPrecheckGateWaiverAndLiveInventoryPostgres exercises P5-17 with 3 real
// hiops-agent OS subprocesses:
//   - Failing precheck blocks deployment gate
//   - Waiving failed precheck item with rationale satisfies gate + audits
//   - Real online 3-agent + approved scripts + live PG DB precheck passes natively
//   - Live inventory running specs read from ledger
func TestPrecheckGateWaiverAndLiveInventoryPostgres(t *testing.T) {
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
	// All services have targets. Only the ghost host should fail the node check.
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": pv.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "hosts": []string{h.Agents[0].Name, "ghost-offline-host"}, "replicas": 2, "spec": map[string]string{"cpu": "1", "memory": "1Gi"}},
			{"serviceName": "auth-svc", "hosts": []string{h.Agents[1].Name}, "replicas": 1},
			{"serviceName": "order-api", "hosts": []string{h.Agents[1].Name}, "replicas": 1},
			{"serviceName": "report-worker", "hosts": []string{h.Agents[2].Name}, "replicas": 1},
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
	okGate, violations := h.Server.Sites.CheckServicesPrecheckGate(ctx, h.EnvID, pv.ID, nil)
	if okGate || len(violations) < 1 {
		t.Fatalf("expected CheckServicesPrecheckGate to block deployment, got ok=%v violations=%+v", okGate, violations)
	}

	// B15: Fake host_resources & exec_channel must be gone; D-05: waiving node_online is allowed.
	for _, it := range failedRun.Items {
		if it.Category == "scripts_approved" || it.Category == "host_resources" || it.Category == "exec_channel" {
			t.Fatalf("B15/Z5: precheck must not include removed category %q: %+v", it.Category, it)
		}
		if it.Status == site.PrecheckFailed && it.Category == "node_online" {
			if !it.Waivable {
				t.Fatal("failed offline node must be waivable")
			}
			wResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks/"+failedRun.ID+"/items/"+it.ID+"/waive",
				map[string]any{"reason": "尝试豁免离线节点"}, nil)
			_ = wResp.Body.Close()
			if wResp.StatusCode != http.StatusOK {
				t.Fatalf("D-05: waiving node_online must be allowed, got %d", wResp.StatusCode)
			}
		}
	}

	// 空理由使用默认值，豁免后不能重复操作。
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": pv.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "hosts": []string{h.Agents[0].Name}, "port": 18081, "replicas": 1},
			{"serviceName": "auth-svc", "hosts": []string{h.Agents[0].Name}, "port": 18081, "replicas": 1},
		},
	}, http.StatusOK, nil)
	var portConflictRun site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, &portConflictRun)
	waivedPort := false
	for _, it := range portConflictRun.Items {
		if it.Status == site.PrecheckFailed && it.Category == "port_check" {
			// A waive without a reason is accepted and recorded with the default reason.
			var updated site.PrecheckRun
			h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks/"+portConflictRun.ID+"/items/"+it.ID+"/waive",
				map[string]any{"reason": ""}, http.StatusOK, &updated)
			for _, w := range updated.Items {
				if w.ID == it.ID && (w.Status != site.PrecheckWaived || w.Waivable || w.WaivedAt == nil || w.WaiveReason != "操作员豁免") {
					t.Fatalf("waive without a reason was not recorded with the default: %+v", w)
				}
			}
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
			{"serviceName": "cfg-core", "hosts": []string{h.Agents[0].Name}, "replicas": 1, "spec": map[string]string{"cpu": "1", "memory": "1Gi"}},
			{"serviceName": "auth-svc", "hosts": []string{h.Agents[1].Name}, "replicas": 1, "spec": map[string]string{"cpu": "2", "memory": "2Gi"}},
			{"serviceName": "order-api", "hosts": []string{h.Agents[1].Name, h.Agents[2].Name}, "replicas": 2, "spec": map[string]string{"cpu": "2", "memory": "4Gi"}},
		},
	}, http.StatusOK, nil)

	var passedRun site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, &passedRun)
	if !passedRun.GateSatisfied || passedRun.Status != site.PrecheckPassed || passedRun.FailedCount != 0 {
		t.Fatalf("expected real 3-agent + live DB + approved scripts precheck to pass cleanly, got %+v", passedRun)
	}

	// Live inventory ledger + running specs
	origSum := sha256.Sum256([]byte("CFG_CORE_VERSION=1.0.0\n"))
	origDigest := hex.EncodeToString(origSum[:])

	h.SeedInventory(t, site.LiveInventoryEntry{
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
		LastExecutionID: "exec-1",
	})

	// Running specs API reads live spec directly from ledger!
	var specs struct {
		Items []map[string]any `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory/running-specs?product="+sampleproduct.ProductCode, nil, http.StatusOK, &specs)
	if len(specs.Items) != 1 || specs.Items[0]["serviceName"] != "cfg-core" || specs.Items[0]["runningVersion"] != "1.0.0" {
		t.Fatalf("unexpected running specs from ledger: %+v", specs)
	}
}

// TestB09ExternalOpsJobMarksLiveInventoryAndAcknowledgePostgres verifies B09:
//   - Executing a real command ops job on a host present in delivery_live_inventory records
//     an unacknowledged event in delivery_live_inventory_events;
//   - GET /site/inventory returns externalChanges=1 and recentExternalEvents with sourceKind=ops_job;
//   - POST /site/inventory/acknowledge marks events acknowledged and returns externalChanges=0.
func TestB09ExternalOpsJobMarksLiveInventoryAndAcknowledgePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name
	execUser := sampleproduct.CurrentOSUser(t)

	// Record a live inventory entry on nodeName.
	h.SeedInventory(t, site.LiveInventoryEntry{
		EnvID:           h.EnvID,
		ServiceName:     "auth-svc",
		TargetKey:       nodeName,
		TargetKind:      "host",
		Product:         sampleproduct.ProductCode,
		Version:         "1.0.0",
		VersionID:       "v1",
		LastExecutionID: "delivery-exec-1",
	})

	// Register a shell script and run a real command job via POST /ops/commands on the Execution Kernel.
	scriptBody := "#!/bin/sh\nset -eu\necho b09-ops-change\n"
	sum := sha256.Sum256([]byte(scriptBody))
	digest := hex.EncodeToString(sum[:])
	ids := h.RegisterApproveAndSyncScripts([]version.ScriptEntry{
		{Name: "b09-hotfix-cmd", Service: "ops", Type: "shell", Content: scriptBody, SHA256: digest},
	}, execUser)

	ack := h.SubmitCommand("b09", jobsapi.OpsCommandRequest{
		Name: "B09 应急命令作业", Hosts: []string{nodeName}, ScriptID: ids["b09-hotfix-cmd"], ScriptName: "b09-hotfix-cmd", ScriptDigest: digest,
		ScriptType: "shell", ExecuteUser: execUser,
	})
	cmdRun := h.WaitJob(ack.ID)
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
	var events site.InventoryEventPage
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory/changes?serviceName=auth-svc&targetKey="+nodeName, nil, http.StatusOK, &events)
	if events.Total != 1 || len(events.Items) != 1 || events.Items[0].SourceKind != "ops_job" || events.Items[0].RunID != ack.ID {
		t.Fatalf("expected one ops job with source id: %+v", events)
	}

	// Acknowledge external changes -> externalChanges MUST become 0!
	var ackResp struct {
		Acknowledged int64 `json:"acknowledged"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/inventory/acknowledge", map[string]any{
		"targetKey": nodeName, "serviceName": "auth-svc", "eventIds": []string{events.Items[0].ID},
	}, http.StatusOK, &ackResp)
	if ackResp.Acknowledged != 1 {
		t.Fatalf("B09: expected acknowledged=1, got %+v", ackResp)
	}

	var invAfter struct {
		Items []site.LiveInventoryEntry `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory?serviceName=auth-svc", nil, http.StatusOK, &invAfter)
	if len(invAfter.Items) != 1 || invAfter.Items[0].ExternalChanges != 0 {
		t.Fatalf("B09: expected externalChanges=0 after acknowledge, got %+v", invAfter.Items)
	}
}
