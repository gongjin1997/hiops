package workflow_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

// TestB15PrecheckStaleExpiredStrictWaiveAndManifestConnectionsPostgres verifies all 4 B15 requirements:
//  1. Modifying a parameter after precheck causes StartExecution to be rejected with error code "precheck_stale";
//     re-running precheck allows execution to start;
//  2. Backdating precheck created_at to 25 hours ago causes StartExecution to be rejected with "precheck_expired";
//  3. Waiving node_online returns HTTP 422 "该项不能豁免", and fake host_resources / exec_channel checks are gone;
//  4. A product version declaring connections=[{name:"orders-db", urlParam:"ORDERS_PG_URL", ...}] (no DB_* params!)
//     succeeds end-to-end across precheck, sqlTool execution, and serviceCheck verification.
func TestB15PrecheckStaleExpiredStrictWaiveAndManifestConnectionsPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	h.AllowLocalOutbound()
	nodeName := h.Agents[0].Name
	jdbcURL, pgUser, pgPass, pgSchema := h.PGTargetSchema()

	art := "orders-app-1.0.0\n"
	sc := "#!/bin/sh\nset -eu\necho ok\n"
	sqlBody := "CREATE TABLE IF NOT EXISTS b15_orders (id int PRIMARY KEY, tag text NOT NULL);\nINSERT INTO b15_orders(id, tag) VALUES(1, 'orders-db-ok') ON CONFLICT DO NOTHING;\n"

	// Manifest declares custom connection "orders-db" with NON-DB_* parameter names!
	rel := writeManifestFixture(t, h.KitRoot, "b15/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b15-orders",
		"name":          "自定义连接预检测试",
		"version":       "1.0.0",
		"connections": []map[string]any{
			{
				"name":          "orders-db",
				"type":          "postgres",
				"urlParam":      "ORDERS_PG_URL",
				"userParam":     "ORDERS_PG_USER",
				"passwordParam": "ORDERS_PG_PASS",
			},
		},
		"artifactory": []map[string]any{
			{"id": "a-app", "type": "package", "name": "app.conf", "service_name": "orders-app", "version": "1.0.0", "path": "/app.conf", "checksum_sha256": sha256Hex(art), "size": len(art)},
		},
		"parameters": []map[string]any{
			{"key": "ORDERS_PG_URL", "scope": "environment", "type": "string", "required": true},
			{"key": "ORDERS_PG_USER", "scope": "environment", "type": "string", "required": true},
			{"key": "ORDERS_PG_PASS", "scope": "environment", "type": "string", "required": true, "sensitive": true},
			{"key": "ORDERS_TAG", "scope": "environment", "type": "string", "required": false, "defaultValue": "alpha"},
		},
		"services": []map[string]any{
			{
				"name":                 "orders-db-svc",
				"app":                  "b15-orders",
				"tier":                 "M1",
				"deployMode":           "template",
				"connection":           "orders-db",
				"sqlFile":              "/init.sql",
				"sqlVersion":           "orders-1.0.0",
				"defaultReplicas":      1,
				"deployTimeoutSeconds": 120,
				"checks": []map[string]any{
					{"name": "orders-db-ping", "kind": "tcp", "execution": "platform", "target": "${ORDERS_PG_URL}", "timeoutSeconds": 10},
				},
			},
			{
				"name":                 "orders-app",
				"app":                  "b15-orders",
				"tier":                 "M2",
				"deployMode":           "release",
				"artifactRefs":         []string{"a-app"},
				"defaultReplicas":      1,
				"deployTimeoutSeconds": 120,
			},
		},
		"scripts": []map[string]any{
			{"name": "b15-app-inst", "service": "orders-app", "action": "install", "type": "shell", "path": "/run.sh", "sha256": sha256Hex(sc)},
		},
	}, map[string]string{
		"/app.conf": art,
		"/init.sql": sqlBody,
		"/run.sh":   sc,
	})

	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &pv)
	if len(pv.Connections) != 1 || pv.Connections[0].Name != "orders-db" {
		t.Fatalf("expected 1 manifest connection 'orders-db', got %+v", pv.Connections)
	}

	// Case 3: Ghost host fails node_online; host_resources & exec_channel absent; waiving node_online returns 422!
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b15-orders", "versionId": pv.ID,
		"bindings": []map[string]any{
			{"serviceName": "orders-app", "targetEnvironment": "staging", "hosts": []string{"offline-ghost"}, "replicas": 1},
		},
		"parameters": []map[string]any{
			{"key": "ORDERS_PG_URL", "scope": "environment", "value": jdbcURL},
			{"key": "ORDERS_PG_USER", "scope": "environment", "value": pgUser},
			{"key": "ORDERS_PG_PASS", "scope": "environment", "value": pgPass, "sensitive": true},
			{"key": "ORDERS_TAG", "scope": "environment", "value": "alpha"},
		},
	}, http.StatusOK, nil)

	var badRun site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, &badRun)
	var nodeOnlineID string
	for _, it := range badRun.Items {
		if it.Category == "host_resources" || it.Category == "exec_channel" {
			t.Fatalf("B15: fake category %q must not exist in precheck items", it.Category)
		}
		if it.Category == "node_online" && it.Status == site.PrecheckFailed {
			nodeOnlineID = it.ID
		}
	}
	if nodeOnlineID == "" {
		t.Fatalf("expected failed node_online item for offline-ghost, got %+v", badRun.Items)
	}
	waiveResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks/"+badRun.ID+"/items/"+nodeOnlineID+"/waive",
		map[string]any{"reason": "试图豁免离线节点"}, nil)
	waiveBody, _ := io.ReadAll(waiveResp.Body)
	_ = waiveResp.Body.Close()
	if waiveResp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(waiveBody), "该项不能豁免") {
		t.Fatalf("B15 Case 3: expected 422 '该项不能豁免' when waiving node_online, got %d: %s", waiveResp.StatusCode, string(waiveBody))
	}

	// Fix host binding -> precheck passes using custom "orders-db" connection (ZERO DB_* params!).
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b15-orders", "versionId": pv.ID,
		"bindings": []map[string]any{
			{"serviceName": "orders-app", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1},
		},
	}, http.StatusOK, nil)
	var okRun site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, &okRun)
	if !okRun.GateSatisfied || okRun.InputDigest == "" {
		t.Fatalf("B15 Case 4: expected orders-db precheck to pass with non-empty inputDigest, got %+v", okRun)
	}

	// Create project & plan.
	var proj workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b15-deploy", "product": "b15-orders", "scenario": workflow.ScenarioDeploy, "targetVersionId": pv.ID,
	}, http.StatusCreated, &proj)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)

	// Case 1: Modify 1 parameter after precheck -> StartExecution MUST fail with code "precheck_stale"!
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b15-orders", "versionId": pv.ID,
		"parameters": []map[string]any{
			{"key": "ORDERS_TAG", "scope": "environment", "value": "beta-changed"},
		},
	}, http.StatusOK, nil)
	staleResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/start", map[string]any{}, nil)
	staleBody, _ := io.ReadAll(staleResp.Body)
	_ = staleResp.Body.Close()
	if staleResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("B15 Case 1: expected 422 precheck_stale after param edit, got %d: %s", staleResp.StatusCode, string(staleBody))
	}
	var errEnv struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	_ = json.Unmarshal(staleBody, &errEnv)
	if errEnv.Error.Code != "precheck_stale" {
		t.Fatalf("B15 Case 1: expected error.code=precheck_stale, got %q (body=%s)", errEnv.Error.Code, string(staleBody))
	}

	// Re-run precheck so input_digest matches current state!
	var freshRun site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, &freshRun)
	if !freshRun.GateSatisfied {
		t.Fatalf("expected refreshed precheck to pass, got %+v", freshRun)
	}

	// Case 2: Backdate precheck created_at by 25 hours -> StartExecution MUST fail with code "precheck_expired"!
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_precheck_runs SET created_at = now() - interval '25 hours' WHERE env_id=$1 AND version_id=$2`, h.EnvID, pv.ID); err != nil {
		t.Fatal(err)
	}
	expResp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/start", map[string]any{}, nil)
	expBody, _ := io.ReadAll(expResp.Body)
	_ = expResp.Body.Close()
	if expResp.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("B15 Case 2: expected 422 precheck_expired after 25h backdate, got %d: %s", expResp.StatusCode, string(expBody))
	}
	_ = json.Unmarshal(expBody, &errEnv)
	if errEnv.Error.Code != "precheck_expired" {
		t.Fatalf("B15 Case 2: expected error.code=precheck_expired, got %q (body=%s)", errEnv.Error.Code, string(expBody))
	}

	// Re-run precheck -> Case 4: Deploy (sqlTool) + Verify (serviceCheck) succeed with custom orders-db connection!
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	settled := waitProjectSettled(t, h, proj.ID, 30*time.Second)
	if settled.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("B15 Case 4: expected deploy with orders-db connection to succeed, got status=%s items=%+v", settled.Status, settled.PlanItems)
	}
	var cnt int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM "`+pgSchema+`".b15_orders WHERE tag='orders-db-ok'`).Scan(&cnt); err != nil || cnt != 1 {
		t.Fatalf("B15 Case 4: expected sqlTool to insert row via orders-db connection, got %d err=%v", cnt, err)
	}

	// VerifyProject executes the DB tcp/ping check using ORDERS_PG_URL + ORDERS_PG_USER + ORDERS_PG_PASS!
	verified := verifyAndWaitSettled(t, h, proj.ID, 30*time.Second)
	if verified.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("B15 Case 4: expected verify with orders-db connection to pass, got status=%s items=%+v", verified.Status, verified.PlanItems)
	}
	foundDBPassed := false
	for _, it := range verified.PlanItems {
		if it.ServiceName == "orders-db-svc" && it.CheckStatus == "passed" {
			foundDBPassed = true
		}
	}
	if !foundDBPassed {
		t.Fatalf("B15 Case 4: expected orders-db-svc checkStatus=passed, got %+v", verified.PlanItems)
	}
}

// TestB15AuditTestConnectionPreservesPrecheckAndDigestErrorFailsClosedPostgres verifies the two B15 audit findings:
//  1. Running TestConnection on k8s_cluster does NOT change updated_at/updated_by and does NOT make a passing precheck stale;
//  2. When ComputePrecheckInputDigest fails (e.g. cancelled ctx / broken lookup), CheckPrecheckGate rejects instead of passing.
func TestB15AuditTestConnectionPreservesPrecheckAndDigestErrorFailsClosedPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	h.AllowLocalOutbound()
	nodeName := h.Agents[0].Name

	// Fake K8s healthz server so k8s_cluster TestConnection succeeds.
	fakeK8s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"major":"1","minor":"30"}`))
	}))
	defer fakeK8s.Close()

	// Configure environment-scoped k8s_cluster integration.
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/integrations/k8s_cluster", map[string]any{
		"enabled": true,
		"config": map[string]any{
			"apiServer": fakeK8s.URL,
			"namespace": "default",
		},
		"credentials": map[string]any{
			"bearerToken": "test-token",
		},
	}, http.StatusOK, nil)

	var beforeUpdatedAt time.Time
	var beforeUpdatedBy string
	if err := h.DB.QueryRowContext(ctx, `SELECT updated_at, updated_by FROM env_integrations WHERE scope=$1 AND kind='k8s_cluster'`, h.EnvID).Scan(&beforeUpdatedAt, &beforeUpdatedBy); err != nil {
		t.Fatalf("read before updated_at: %v", err)
	}

	// Import simple host product version & run precheck.
	sc := "#!/bin/sh\nset -eu\necho ok\n"
	art := "b15-audit-app\n"
	manifest := map[string]any{
		"formatVersion": 2,
		"product":       "b15-audit-prod",
		"version":       "1.0.0",
		"name":          "B15 审计测试",
		"services": []map[string]any{
			{"name": "app-svc", "app": "b15-audit-prod", "tier": "M3", "deployMode": "release", "artifactRefs": []string{"art-app"}, "defaultReplicas": 1},
		},
		"scripts": []map[string]any{
			{"name": "app-install", "service": "app-svc", "action": "install", "type": "shell", "path": "scripts/install.sh", "sha256": sha256Hex(sc)},
		},
		"artifactory": []map[string]any{
			{"id": "art-app", "type": "package", "name": "app.bin", "service_name": "app-svc", "version": "1.0.0", "path": "artifacts/app.bin", "checksum_sha256": sha256Hex(art), "size": len(art)},
		},
	}
	rel := writeManifestFixture(t, h.KitRoot, "b15-audit-1.0.0", manifest, map[string]string{
		"scripts/install.sh": sc,
		"artifacts/app.bin":  art,
	})
	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &pv)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b15-audit-prod", "versionId": pv.ID,
		"bindings": []map[string]any{
			{"serviceName": "app-svc", "hosts": []string{nodeName}, "replicas": 1},
		},
	}, http.StatusOK, nil)

	var run site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, &run)
	if !run.GateSatisfied {
		t.Fatalf("expected precheck pass, got %+v", run)
	}

	// Sleep briefly so now() advances, then invoke TestConnection on k8s_cluster!
	time.Sleep(25 * time.Millisecond)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/integrations/k8s_cluster/test", map[string]any{}, http.StatusOK, nil)

	var afterUpdatedAt time.Time
	var afterUpdatedBy string
	if err := h.DB.QueryRowContext(ctx, `SELECT updated_at, updated_by FROM env_integrations WHERE scope=$1 AND kind='k8s_cluster'`, h.EnvID).Scan(&afterUpdatedAt, &afterUpdatedBy); err != nil {
		t.Fatalf("read after updated_at: %v", err)
	}
	if !afterUpdatedAt.Equal(beforeUpdatedAt) || afterUpdatedBy != beforeUpdatedBy {
		t.Fatalf("B15 audit: TestConnection must NOT alter updated_at/updated_by: before=(%s,%q) after=(%s,%q)",
			beforeUpdatedAt.Format(time.RFC3339Nano), beforeUpdatedBy, afterUpdatedAt.Format(time.RFC3339Nano), afterUpdatedBy)
	}

	// Precheck MUST still be valid (NOT stale)!
	if ok, viols := h.Server.SiteService().CheckPrecheckGate(ctx, h.EnvID, pv.ID); !ok {
		t.Fatalf("B15 audit: TestConnection caused precheck_stale! violations=%+v", viols)
	}

	// 2. Digest calculation error MUST fail closed (NOT pass)!
	brokenSite := &site.Service{
		DB:             h.DB,
		VersionService: nil, // causes ComputePrecheckInputDigest to return error
	}
	if ok, viols := brokenSite.CheckPrecheckGate(ctx, h.EnvID, pv.ID); ok {
		t.Fatalf("B15 audit: expected CheckPrecheckGate to fail closed when ComputePrecheckInputDigest errors, got ok=true")
	} else if len(viols) == 0 || viols[0].Code != "PRECHECK_DIGEST_ERROR" {
		t.Fatalf("B15 audit: expected PRECHECK_DIGEST_ERROR violation, got %+v", viols)
	}
}
