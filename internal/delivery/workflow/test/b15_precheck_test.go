package workflow_test

import (
	"context"
	"encoding/json"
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
	var verified workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+proj.ID+"/actions/verify", map[string]any{}, http.StatusOK, &verified)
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
