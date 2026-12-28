package workflow_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/environment/dbconn"
	"hiops/internal/testkit/sampleproduct"
)

// TestB15PrecheckStaleExpiredStrictWaiveAndManifestConnectionsPostgres verifies all 4 B15 requirements:
//  1. Modifying a parameter after precheck causes StartExecution to be rejected with error code "precheck_stale";
//     re-running precheck allows execution to start;
//  2. Backdating precheck created_at to 25 hours ago causes StartExecution to be rejected with "precheck_expired";
//  3. Waiving node_online is allowed (D-05), and fake host_resources / exec_channel checks are gone;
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

	// Case 3: Ghost host fails node_online; host_resources & exec_channel absent; waiving node_online is allowed (D-05)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b15-orders", "versionId": pv.ID,
		"bindings": []map[string]any{
			{"serviceName": "orders-app", "hosts": []string{"offline-ghost"}, "replicas": 1},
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
	// D-05: an offline node no longer holds the whole delivery; the operator may waive it.
	var waivedRun site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks/"+badRun.ID+"/items/"+nodeOnlineID+"/waive",
		map[string]any{"reason": "节点稍后上线"}, http.StatusOK, &waivedRun)
	for _, it := range waivedRun.Items {
		if it.ID == nodeOnlineID && it.Status != site.PrecheckWaived {
			t.Fatalf("D-05: node_online item should be waived, got %+v", it)
		}
	}

	// Fix host binding -> precheck passes using custom "orders-db" connection (ZERO DB_* params!).
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b15-orders", "versionId": pv.ID,
		"bindings": []map[string]any{
			{"serviceName": "orders-app", "hosts": []string{nodeName}, "replicas": 1},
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
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_precheck_runs SET created_at = now() - interval '25 hours' WHERE environment_id=$1 AND version_id=$2`, h.EnvID, pv.ID); err != nil {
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
//  2. When PrecheckInputDigestForTest fails (e.g. cancelled ctx / broken lookup), CheckServicesPrecheckGate rejects instead of passing.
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
	if ok, viols := h.Server.SiteService().CheckServicesPrecheckGate(ctx, h.EnvID, pv.ID, nil); !ok {
		t.Fatalf("B15 audit: TestConnection caused precheck_stale! violations=%+v", viols)
	}

	// 2. Digest calculation error MUST fail closed (NOT pass)!
	brokenSite := &site.Service{
		DB:             h.DB,
		VersionService: nil, // causes PrecheckInputDigestForTest to return error
	}
	if ok, viols := brokenSite.CheckServicesPrecheckGate(ctx, h.EnvID, pv.ID, nil); ok {
		t.Fatalf("B15 audit: expected CheckServicesPrecheckGate to fail closed when PrecheckInputDigestForTest errors, got ok=true")
	} else if len(viols) == 0 || viols[0].Code != "PRECHECK_DIGEST_ERROR" {
		t.Fatalf("B15 audit: expected PRECHECK_DIGEST_ERROR violation, got %+v", viols)
	}
}

func TestD26ProductNamedConnectionsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	src := "CREATE TABLE d26_product(n int); INSERT INTO d26_product VALUES(42);"
	rel := writeManifestFixture(t, h.KitRoot, "d26/1.0.0", map[string]any{
		"formatVersion": 2, "product": "d26", "version": "1.0.0", "name": "名称连接",
		"connections": []map[string]string{{"name": "业务库", "type": "postgres"}, {"name": "报表库"}},
		"artifactory": []map[string]any{{"id": "sql1", "type": "sql", "name": "mig.sql", "service_name": "orders", "version": "1.0.0", "path": "/mig.sql", "checksum_sha256": sha256Hex(src), "size": len(src)}},
		"services": []map[string]any{{"name": "orders", "app": "d26", "tier": "M1", "deployMode": "template", "connection": "业务库", "artifactRefs": []string{"sql1"}, "sqlFile": "/mig.sql", "sqlVersion": "d26-init",
			"checks": []map[string]any{{"name": "业务连通", "kind": "connection", "execution": "platform", "timeoutSeconds": 5}}}},
	}, map[string]string{"/mig.sql": src})
	var pv version.ProductVersion
	h.API("POST", "/api/v1/system/product-versions/import", map[string]string{"manifestRelPath": rel}, 201, &pv)
	if len(pv.Connections) != 2 {
		t.Fatal("missing declarations")
	}
	base := "/api/v1/environments/" + h.EnvID
	h.API("PUT", base+"/site/plan", map[string]any{"product": "d26", "versionId": pv.ID, "bindings": []map[string]any{{"serviceName": "orders", "replicas": 1}}}, 200, nil)
	probe := func(missing int) site.PrecheckRun {
		t.Helper()
		var check site.PrecheckRun
		h.API("POST", base+"/site/prechecks", map[string]any{"versionId": pv.ID}, 201, &check)
		names := map[string]bool{}
		for _, it := range check.Items {
			if it.Category == "database_registration" {
				var v struct{ Connection string }
				if json.Unmarshal(it.Details, &v) != nil || v.Connection == "" || names[v.Connection] || it.Status != site.PrecheckFailed {
					t.Fatal("bad missing entry")
				}
				names[v.Connection] = true
			}
			if it.Status == site.PrecheckFailed && it.Category != "database_registration" {
				t.Errorf("unexpected failed category %s", it.Category)
			}
		}
		if len(names) != missing || check.GateSatisfied != (missing == 0) {
			t.Fatalf("missing=%v gate=%v", names, check.GateSatisfied)
		}
		return check
	}
	registerProductConnection(t, h, "main", "业务库")
	probe(2)
	in, id, schema := registerProductConnection(t, h, h.EnvID, "业务库")
	probe(1)
	_, _, other := registerProductConnection(t, h, h.EnvID, "报表库")
	ok := probe(0)
	single := base + "/database-connections/" + id
	h.API("POST", single+"/test", map[string]int{"revision": 1}, 200, nil)
	digest, err := h.Server.SiteService().PrecheckInputDigestForTest(t.Context(), h.EnvID, pv.ID)
	if err != nil || digest != ok.InputDigest {
		t.Fatal("test invalidated precheck", err)
	}
	var project workflow.Project
	h.API("POST", base+"/delivery/projects", map[string]any{"name": "d26", "product": "d26", "scenario": "deploy", "targetVersionId": pv.ID}, 201, &project)
	actions := base + "/delivery/projects/" + project.ID + "/actions/"
	h.API("POST", actions+"plan", map[string]any{}, 200, nil)
	in.Password = ""
	in.Revision = 1
	in.Settings = append(in.Settings, dbconn.Setting{Key: "connect_timeout", Value: "3"})
	h.API("PUT", single, in, 200, nil)
	var conflict struct{ Error struct{ Code string } }
	h.API("POST", actions+"start", map[string]any{}, 422, &conflict)
	if conflict.Error.Code != "precheck_stale" {
		t.Fatal("unexpected code", conflict.Error.Code)
	}
	probe(0)
	h.API("POST", actions+"start", map[string]any{}, 202, nil)
	if p := waitProjectSettled(t, h, project.ID, 10*time.Second); p.Status != workflow.StatusPendingAcceptance {
		t.Fatal("named SQL execution failed", p.Status)
	}
	var n int
	if err = h.DB.QueryRow(`SELECT count(*) FROM "`+schema+`".d26_product WHERE n=42 AND to_regclass($1) IS NULL`, other+".d26_product").Scan(&n); err != nil || n != 1 {
		t.Fatalf("SQL result %d %v", n, err)
	}
	verified := verifyAndWaitSettled(t, h, project.ID, 10*time.Second)
	if verified.Status != workflow.StatusPendingAcceptance || len(verified.PlanItems) != 1 || verified.PlanItems[0].CheckStatus != "passed" {
		t.Fatal("verification failed", verified.Status)
	}
	t.Log("two declarations, other environment ignored, missing 2 -> 1 -> 0; probe kept digest, edit invalidated precheck 422; fresh start 202, one row on selected schema, service check passed")
}

// TestTerminalProjectStepTreeFrozenAfterPrecheckExpiryPostgres verifies that terminal read-only
// projects (accepted / abandoned) NEVER regress historical prepare/precheck steps back to active
// or blocked when a precheck expires (>24h) or site params change later, while active pre-execution
// plans on the same version remain strictly blocked by precheck expiry.
func TestTerminalProjectStepTreeFrozenAfterPrecheckExpiryPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 2)
	nodeName := h.Agents[0].Name

	art := "scale-artifact\n"
	sc := "#!/bin/sh\nset -eu\necho scale-ok\n"
	rel := writeManifestFixture(t, h.KitRoot, "term-freeze/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "term-freeze-prod",
		"version":       "1.0.0",
		"name":          "终态步骤冻结测试",
		"parameters": []map[string]any{{
			"key": "CLUSTER_REGION", "scope": "environment", "type": "string", "required": true,
		}},
		"services": []map[string]any{{
			"name": "cache-node", "app": "term-freeze-prod", "tier": "M2", "deployMode": "release",
			"artifactRefs": []string{"art-cache"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120,
			"failurePolicy": map[string]any{"retryCount": 0},
			"checks": []map[string]any{{
				"name": "cache-check", "kind": "script", "execution": "node", "target": "cache-install",
				"timeoutSeconds": 15, "intervalSeconds": 1,
			}},
		}},
		"scripts": []map[string]any{{
			"name": "cache-install", "service": "cache-node", "action": "install", "type": "shell",
			"path": "/install.sh", "sha256": sha256Hex(sc),
		}},
		"artifactory": []map[string]any{{
			"id": "art-cache", "type": "package", "name": "cache.tgz", "service_name": "cache-node",
			"version": "1.0.0", "path": "/cache.tgz", "checksum_sha256": sha256Hex(art), "size": len(art),
		}},
	}, map[string]string{"/cache.tgz": art, "/install.sh": sc})

	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &pv)
	base := "/api/v1/environments/" + h.EnvID
	h.API(http.MethodPut, base+"/site/plan", map[string]any{
		"product": "term-freeze-prod", "versionId": pv.ID,
		"bindings":   []map[string]any{{"serviceName": "cache-node", "hosts": []string{nodeName, h.Agents[1].Name}, "replicas": 2}},
		"parameters": []map[string]any{{"key": "CLUSTER_REGION", "scope": "environment", "value": "cn-east"}},
	}, http.StatusOK, nil)

	var pre site.PrecheckRun
	h.API(http.MethodPost, base+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, &pre)
	if !pre.GateSatisfied {
		t.Fatalf("expected precheck pass, got %+v", pre)
	}

	planExec(t, h.DB, `INSERT INTO delivery_live_inventory(environment_id,product,service_name,target_key,version,version_id)
 VALUES($1,'term-freeze-prod','cache-node',$2,$3,$4)`, h.EnvID, nodeName, pv.Version, pv.ID)
	// 1. ScaleOut project runs through plan -> start -> verify -> accept (exact scenario of bab6522b).
	var acceptedProj workflow.Project
	h.API(http.MethodPost, base+"/delivery/projects", map[string]any{
		"name": "已验收扩容工程", "product": "term-freeze-prod", "scenario": workflow.ScenarioScaleOut,
	}, http.StatusCreated, &acceptedProj)
	h.API(http.MethodPost, base+"/delivery/projects/"+acceptedProj.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, base+"/delivery/projects/"+acceptedProj.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	acceptedProj = waitProjectSettled(t, h, acceptedProj.ID, 30*time.Second)
	acceptedProj = verifyAndWaitSettled(t, h, acceptedProj.ID, 30*time.Second)
	h.API(http.MethodPost, base+"/delivery/projects/"+acceptedProj.ID+"/actions/accept", map[string]any{}, http.StatusOK, nil)

	// 2. Second project abandoned after starting execution (planFrozen=true), third project still planned (active).
	var abandonedProj workflow.Project
	h.API(http.MethodPost, base+"/delivery/projects", map[string]any{
		"name": "已放弃工程", "product": "term-freeze-prod", "scenario": workflow.ScenarioScaleOut,
	}, http.StatusCreated, &abandonedProj)
	h.API(http.MethodPost, base+"/delivery/projects/"+abandonedProj.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, base+"/delivery/projects/"+abandonedProj.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	abandonedProj = waitProjectSettled(t, h, abandonedProj.ID, 30*time.Second)
	h.API(http.MethodPost, base+"/delivery/projects/"+abandonedProj.ID+"/actions/abandon", map[string]any{"reason": "测试放弃"}, http.StatusOK, nil)

	var activeProj workflow.Project
	h.API(http.MethodPost, base+"/delivery/projects", map[string]any{
		"name": "活跃待执行工程", "product": "term-freeze-prod", "scenario": workflow.ScenarioScaleOut,
	}, http.StatusCreated, &activeProj)
	h.API(http.MethodPost, base+"/delivery/projects/"+activeProj.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)

	// Expire the precheck (>24h): verify active project gets exact "precheck_expired" 422 BEFORE mutating params!
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_precheck_runs SET created_at = now() - interval '25 hours' WHERE environment_id=$1 AND version_id=$2`, h.EnvID, pv.ID); err != nil {
		t.Fatal(err)
	}
	var startErr struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	h.API(http.MethodPost, base+"/delivery/projects/"+activeProj.ID+"/actions/start", map[string]any{}, http.StatusUnprocessableEntity, &startErr)
	if startErr.Error.Code != "precheck_expired" {
		t.Fatalf("expected active start blocked with exact precheck_expired after 25h backdate, got %+v", startErr)
	}

	var walkNodes func(nodes []workflow.StepNode, fn func(workflow.StepNode))
	walkNodes = func(nodes []workflow.StepNode, fn func(workflow.StepNode)) {
		for _, n := range nodes {
			fn(n)
			walkNodes(n.Children, fn)
		}
	}

	// Active pre-execution project STILL shows blocked precheck ("超过有效期") and active prepare!
	var gotActive workflow.Project
	h.API(http.MethodGet, base+"/delivery/projects/"+activeProj.ID, nil, http.StatusOK, &gotActive)
	var activePrepare, activePrecheck *workflow.StepNode
	walkNodes(gotActive.StepTree, func(n workflow.StepNode) {
		cp := n
		if n.Key == "prepare" {
			activePrepare = &cp
		}
		if n.Key == "precheck" {
			activePrecheck = &cp
		}
	})
	if activePrepare == nil || activePrecheck == nil || activePrepare.GateSatisfied ||
		activePrecheck.Status != workflow.StepStatusBlocked || !strings.Contains(activePrecheck.GateReason, "超过有效期") {
		t.Fatalf("active project must remain blocked with expiry reason after 25h: prepare=%+v precheck=%+v", activePrepare, activePrecheck)
	}

	// Also mutate site plan (changing binding & deleting parameter) to verify later drift never regresses terminal projects either.
	h.API(http.MethodPut, base+"/site/plan", map[string]any{
		"product": "term-freeze-prod", "versionId": pv.ID,
		"parameters": []map[string]any{{"key": "CLUSTER_REGION", "scope": "environment", "value": "cn-west"}},
	}, http.StatusOK, nil)
	if _, err := h.DB.ExecContext(ctx, `DELETE FROM delivery_site_param_values WHERE environment_id=$1 AND product='term-freeze-prod' AND param_key='CLUSTER_REGION'`, h.EnvID); err != nil {
		t.Fatal(err)
	}

	// Accepted project: EVERY step stays done (or skipped if 0 executable deploy_run), ZERO active/blocked/expired!
	var gotAccepted workflow.Project
	h.API(http.MethodGet, base+"/delivery/projects/"+acceptedProj.ID, nil, http.StatusOK, &gotAccepted)
	walkNodes(gotAccepted.StepTree, func(n workflow.StepNode) {
		if n.Status != workflow.StepStatusDone && !(n.Key == "deploy_run" && n.Status == workflow.StepStatusSkipped) {
			t.Fatalf("accepted project step %q regressed to status=%q gateSatisfied=%v reason=%q", n.Key, n.Status, n.GateSatisfied, n.GateReason)
		}
		if !n.GateSatisfied || strings.Contains(n.GateReason, "超过有效期") {
			t.Fatalf("accepted project step %q unexpectedly invalidated: %+v", n.Key, n)
		}
	})

	// Abandoned frozen project: prepare/precheck stay done, ZERO active steps, ZERO precheck-expired regression!
	var gotAbandoned workflow.Project
	h.API(http.MethodGet, base+"/delivery/projects/"+abandonedProj.ID, nil, http.StatusOK, &gotAbandoned)
	walkNodes(gotAbandoned.StepTree, func(n workflow.StepNode) {
		if n.Status == workflow.StepStatusActive || strings.Contains(n.GateReason, "超过有效期") {
			t.Fatalf("abandoned project step %q must not be active or precheck-expired: %+v", n.Key, n)
		}
		if (n.Key == "prepare" || n.Key == "precheck" || n.Key == "site_plan_params") && n.Status != workflow.StepStatusDone {
			t.Fatalf("abandoned frozen project historical step %q expected done, got %+v", n.Key, n)
		}
	})
}

func registerProductConnection(t *testing.T, h *sampleproduct.ClusterHarness, env, name string) (dbconn.DatabaseConnectionInput, string, string) {
	t.Helper()
	jdbc, user, pw, schema := h.PGTargetSchema()
	u, err := url.Parse(strings.TrimPrefix(jdbc, "jdbc:"))
	if err != nil || u.Hostname() != "127.0.0.1" {
		t.Fatal("private PostgreSQL required")
	}
	port, _ := strconv.Atoi(u.Port())
	in := dbconn.DatabaseConnectionInput{Name: name, DBName: strings.TrimPrefix(u.Path, "/"), Password: pw, Config: dbconn.Config{
		Host: u.Hostname(), Port: port, Username: user, Settings: []dbconn.Setting{{Key: "sslmode", Value: "disable"}, {Key: "currentSchema", Value: schema}},
	}}
	var d dbconn.DatabaseConnectionDetail
	h.API("POST", "/api/v1/environments/"+env+"/database-connections", in, 201, &d)
	return in, d.ID, schema
}

func TestD26PrecheckConnectionSnapshotPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	s := h.Server.SiteService()
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_product_versions(id,product,version,status,manifest_sha256,connections)
 VALUES('v','shop','1','ready',repeat('a',64),'[{"name":"sales"},{"name":"backup"}]')`); err != nil {
		t.Fatal(err)
	}
	_, primary, _ := registerProductConnection(t, h, h.EnvID, "sales")
	_, backup, _ := registerProductConnection(t, h, h.EnvID, "backup")
	_, unused, _ := registerProductConnection(t, h, h.EnvID, "admin")
	_, other, _ := registerProductConnection(t, h, "main", "sales")

	type outcome struct {
		run site.PrecheckRun
		err error
	}
	start := func() <-chan outcome {
		done := make(chan outcome, 1)
		go func() {
			run, err := s.RunProjectPrecheck(ctx, h.EnvID, "v", "", "actor", "operator", "user")
			done <- outcome{run, err}
		}()
		return done
	}
	// Delay the final insert after all network calls. Only the two referenced
	// rows should now block writers, until the report is safely persisted.
	barrier, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer barrier.Rollback()
	if _, err := barrier.ExecContext(ctx, "LOCK TABLE delivery_precheck_runs IN SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	done := start()
	waitForLockWaiterOnTable(t, h.DB, "delivery_precheck_runs", 15*time.Second)
	for _, test := range []struct {
		id        string
		available bool
	}{{primary, false}, {backup, false}, {unused, true}, {other, true}} {
		var available bool
		if err := barrier.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM env_database_connections WHERE id=$1 FOR NO KEY UPDATE SKIP LOCKED)`, test.id).Scan(&available); err != nil {
			t.Fatal(err)
		}
		if available != test.available {
			t.Errorf("row writable=%t want=%t while saving report", available, test.available)
		}
	}
	if err := barrier.Commit(); err != nil {
		t.Fatal(err)
	}
	result := <-done
	if result.err != nil || !result.run.GateSatisfied {
		t.Fatalf("valid report: gate=%t err=%v", result.run.GateSatisfied, result.err)
	}
	if t.Failed() {
		return
	}

	// An uncommitted edit is invisible to the initial read. The final
	// comparison must wait and reject the change without saving a result.
	editor, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer editor.Rollback()
	if _, err := editor.ExecContext(ctx, "UPDATE env_database_connections SET revision=revision+1 WHERE id=$1", primary); err != nil {
		t.Fatal(err)
	}
	done = start()
	waitForLockWaiterOnTable(t, h.DB, "env_database_connections", 15*time.Second)
	if err := editor.Commit(); err != nil {
		t.Fatal(err)
	}
	if result := <-done; result.err == nil || !strings.Contains(result.err.Error(), "数据库连接已更新") {
		t.Fatalf("concurrent edit accepted: %v", result.err)
	}
	var runs int
	if err := h.DB.QueryRowContext(ctx, "SELECT count(*) FROM delivery_precheck_runs WHERE environment_id=$1 AND version_id='v'", h.EnvID).Scan(&runs); err != nil || runs != 1 {
		t.Fatalf("reports=%d err=%v", runs, err)
	}
}
