package workflow_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

// TestB12PerInstanceRollbackAndDatabaseRollbackScriptPostgres verifies all 3 B12 requirements:
//  1. Two services on 1.0.0 (never upgraded) and 1.1.0 (upgraded from 1.0.0) -> rollback rolls back ONLY the upgraded one;
//  2. Database service without sqlRollbackFile is skipped ("数据库不自动回退：版本未提供回退脚本"), listed in
//     skippedRollbackDatabases, and its live inventory version remains 1.1.0;
//  3. Database service WITH sqlRollbackFile executes the rollback SQL script against real PostgreSQL,
//     reverts the database change, and updates live inventory back to 1.0.0.
func TestB12PerInstanceRollbackAndDatabaseRollbackScriptPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name
	jdbcURL, pgUser, pgPass, pgSchema := h.PGTargetSchema()

	art100 := "b12-1.0.0\n"
	sc100 := "#!/bin/sh\nset -eu\necho ok-1.0.0\n"
	sql100 := "CREATE TABLE IF NOT EXISTS b12_items (id int PRIMARY KEY, tag text NOT NULL);\nINSERT INTO b12_items(id, tag) VALUES(1, 'v100') ON CONFLICT DO NOTHING;\n"
	rel100 := writeManifestFixture(t, h.KitRoot, "b12/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b12-prod",
		"name":          "回滚专项测试产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a-stay", "type": "package", "name": "stay.conf", "service_name": "svc-stay", "version": "1.0.0", "path": "/stay.conf", "checksum_sha256": sha256Hex(art100), "size": len(art100)},
			{"id": "a-upg", "type": "package", "name": "upg.conf", "service_name": "svc-upg", "version": "1.0.0", "path": "/upg.conf", "checksum_sha256": sha256Hex(art100), "size": len(art100)},
			{"id": "a-sql", "type": "sql", "name": "init.sql", "service_name": "db-with-rb", "version": "1.0.0", "path": "/init.sql", "checksum_sha256": sha256Hex(sql100), "size": len(sql100)},
		},
		"services": []map[string]any{
			{"name": "db-no-rb", "app": "b12-prod", "tier": "M1", "deployMode": "template", "artifactRefs": []string{"a-sql"}, "sqlFile": "/init.sql", "sqlVersion": "no-rb-1.0.0", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			{"name": "db-with-rb", "app": "b12-prod", "tier": "M1", "deployMode": "template", "artifactRefs": []string{"a-sql"}, "sqlFile": "/init.sql", "sqlVersion": "with-rb-1.0.0", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			{"name": "svc-stay", "app": "b12-prod", "tier": "M2", "deployMode": "release", "artifactRefs": []string{"a-stay"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			{"name": "svc-upg", "app": "b12-prod", "tier": "M3", "deployMode": "release", "artifactRefs": []string{"a-upg"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120},
		},
		"scripts": []map[string]any{
			{"name": "b12-stay-inst", "service": "svc-stay", "action": "install", "type": "shell", "path": "/run.sh", "sha256": sha256Hex(sc100)},
			{"name": "b12-upg-inst", "service": "svc-upg", "action": "install", "type": "shell", "path": "/run.sh", "sha256": sha256Hex(sc100)},
		},
	}, map[string]string{"/stay.conf": art100, "/upg.conf": art100, "/init.sql": sql100, "/run.sh": sc100})

	// 1.1.0 upgrades svc-upg, db-no-rb (no sqlRollbackFile), and db-with-rb (WITH sqlRollbackFile); svc-stay is unchanged!
	art110 := "b12-1.1.0\n"
	sc110 := "#!/bin/sh\nset -eu\necho ok-1.1.0\n"
	sql110NoRB := "INSERT INTO b12_items(id, tag) VALUES(2, 'v110-norb') ON CONFLICT DO NOTHING;\n"
	sql110WithRB := "INSERT INTO b12_items(id, tag) VALUES(3, 'v110-withrb') ON CONFLICT DO NOTHING;\n"
	sql110Rollback := "DELETE FROM b12_items WHERE id = 3;\n"
	rel110 := writeManifestFixture(t, h.KitRoot, "b12/1.1.0", map[string]any{
		"formatVersion": 2,
		"product":       "b12-prod",
		"name":          "回滚专项测试产品",
		"version":       "1.1.0",
		"artifactory": []map[string]any{
			{"id": "a-stay", "type": "package", "name": "stay.conf", "service_name": "svc-stay", "version": "1.0.0", "path": "/stay.conf", "checksum_sha256": sha256Hex(art100), "size": len(art100)},
			{"id": "a-upg", "type": "package", "name": "upg.conf", "service_name": "svc-upg", "version": "1.1.0", "path": "/upg.conf", "checksum_sha256": sha256Hex(art110), "size": len(art110)},
			{"id": "a-sql-norb", "type": "sql", "name": "upg_norb.sql", "service_name": "db-no-rb", "version": "1.1.0", "path": "/upg_norb.sql", "checksum_sha256": sha256Hex(sql110NoRB), "size": len(sql110NoRB)},
			{"id": "a-sql-rb", "type": "sql", "name": "upg_rb.sql", "service_name": "db-with-rb", "version": "1.1.0", "path": "/upg_rb.sql", "checksum_sha256": sha256Hex(sql110WithRB), "size": len(sql110WithRB)},
		},
		"services": []map[string]any{
			{"name": "db-no-rb", "app": "b12-prod", "tier": "M1", "deployMode": "template", "artifactRefs": []string{"a-sql-norb"}, "sqlFile": "/upg_norb.sql", "sqlVersion": "no-rb-1.1.0", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			{"name": "db-with-rb", "app": "b12-prod", "tier": "M1", "deployMode": "template", "artifactRefs": []string{"a-sql-rb"}, "sqlFile": "/upg_rb.sql", "sqlRollbackFile": "/rollback_rb.sql", "sqlVersion": "with-rb-1.1.0", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			{"name": "svc-stay", "app": "b12-prod", "tier": "M2", "deployMode": "release", "artifactRefs": []string{"a-stay"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			{"name": "svc-upg", "app": "b12-prod", "tier": "M3", "deployMode": "release", "artifactRefs": []string{"a-upg"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120},
		},
		"scripts": []map[string]any{
			{"name": "b12-stay-inst", "service": "svc-stay", "action": "install", "type": "shell", "path": "/run100.sh", "sha256": sha256Hex(sc100)},
			{"name": "b12-upg-inst-110", "service": "svc-upg", "action": "install", "type": "shell", "path": "/run110.sh", "sha256": sha256Hex(sc110)},
		},
	}, map[string]string{
		"/stay.conf": art100, "/upg.conf": art110, "/upg_norb.sql": sql110NoRB,
		"/upg_rb.sql": sql110WithRB, "/rollback_rb.sql": sql110Rollback,
		"/run100.sh": sc100, "/run110.sh": sc110,
	})

	var v100, v110 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel100}, http.StatusCreated, &v100)
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel110}, http.StatusCreated, &v110)

	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b12-prod", "versionId": v100.ID,
		"bindings": []map[string]any{
			{"serviceName": "svc-stay", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1},
			{"serviceName": "svc-upg", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1},
		},
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": jdbcURL},
			{"key": "DB_USERNAME", "scope": "environment", "value": pgUser},
			{"key": "DB_PASSWORD", "scope": "environment", "value": pgPass, "sensitive": true},
		},
	}, http.StatusOK, nil)

	// Step 1: Full deploy 1.0.0.
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v100.ID}, http.StatusCreated, nil)
	var pDeploy workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b12-deploy-1.0.0", "product": "b12-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": v100.ID,
	}, http.StatusCreated, &pDeploy)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pDeploy.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pDeploy.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	if s := waitProjectSettled(t, h, pDeploy.ID, 30*time.Second); s.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("deploy 1.0.0 failed: %+v", s.PlanItems)
	}

	// Step 2: Patch upgrade to 1.1.0 (upgrades db-no-rb, db-with-rb, svc-upg; skips svc-stay!).
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v110.ID}, http.StatusCreated, nil)
	var pUpg workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b12-upgrade-1.1.0", "product": "b12-prod", "scenario": workflow.ScenarioUpgrade, "targetVersionId": v110.ID,
	}, http.StatusCreated, &pUpg)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pUpg.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pUpg.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	if s := waitProjectSettled(t, h, pUpg.ID, 30*time.Second); s.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("upgrade 1.1.0 failed: %+v", s.PlanItems)
	}

	// Confirm row 3 exists in target PostgreSQL schema before rollback!
	var row3Before int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM "`+pgSchema+`".b12_items WHERE id=3`).Scan(&row3Before); err != nil || row3Before != 1 {
		t.Fatalf("expected row 3 inserted by 1.1.0 SQL, got count=%d err=%v", row3Before, err)
	}

	// Step 3: Rollback WITHOUT specifying targetVersionId -> per-instance previous_version_id!
	var pRB workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b12-rollback", "product": "b12-prod", "scenario": workflow.ScenarioRollback,
	}, http.StatusCreated, &pRB)
	var planRB workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pRB.ID+"/actions/plan", map[string]any{}, http.StatusOK, &planRB)

	// Verify skippedRollbackDatabases lists ONLY db-no-rb!
	if len(planRB.SkippedRollbackDatabases) != 1 || planRB.SkippedRollbackDatabases[0] != "db-no-rb" {
		t.Fatalf("B12: expected skippedRollbackDatabases=[db-no-rb], got %+v", planRB.SkippedRollbackDatabases)
	}
	bySvc := map[string]workflow.PlanItem{}
	for _, it := range planRB.Items {
		bySvc[it.ServiceName] = it
	}
	if bySvc["svc-stay"].Action != workflow.ActionSkip || !strings.Contains(bySvc["svc-stay"].Reason, "无可回滚的版本") {
		t.Fatalf("B12 Case 1: expected svc-stay skipped with '无可回滚的版本', got %+v", bySvc["svc-stay"])
	}
	if bySvc["svc-upg"].Action != workflow.ActionRollback || bySvc["svc-upg"].ToVersion != "1.0.0" {
		t.Fatalf("B12 Case 1: expected svc-upg rollback -> 1.0.0, got %+v", bySvc["svc-upg"])
	}
	if bySvc["db-no-rb"].Action != workflow.ActionSkip || !strings.Contains(bySvc["db-no-rb"].Reason, "数据库不自动回退：版本未提供回退脚本") {
		t.Fatalf("B12 Case 2: expected db-no-rb skipped with DB no-rollback reason, got %+v", bySvc["db-no-rb"])
	}
	if bySvc["db-with-rb"].Action != workflow.ActionRollback || bySvc["db-with-rb"].ScriptName != "/rollback_rb.sql" {
		t.Fatalf("B12 Case 3: expected db-with-rb rollback with /rollback_rb.sql, got %+v", bySvc["db-with-rb"])
	}

	// Execute rollback!
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pRB.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	if s := waitProjectSettled(t, h, pRB.ID, 30*time.Second); s.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("rollback failed: %+v", s.PlanItems)
	}

	// Verify real PostgreSQL: row 3 deleted by /rollback_rb.sql, row 2 (db-no-rb) untouched!
	var row3After, row2After int
	_ = h.DB.QueryRowContext(ctx, `SELECT count(*) FROM "`+pgSchema+`".b12_items WHERE id=3`).Scan(&row3After)
	_ = h.DB.QueryRowContext(ctx, `SELECT count(*) FROM "`+pgSchema+`".b12_items WHERE id=2`).Scan(&row2After)
	if row3After != 0 || row2After != 1 {
		t.Fatalf("B12 DB check: expected row3=0 (rolled back) and row2=1 (untouched), got row3=%d row2=%d", row3After, row2After)
	}

	// Verify live inventory versions: svc-upg=1.0.0, db-with-rb=1.0.0, db-no-rb STILL 1.1.0, svc-stay=1.0.0!
	var inv struct {
		Items []site.LiveInventoryEntry `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory?product=b12-prod", nil, http.StatusOK, &inv)
	invVer := map[string]string{}
	for _, e := range inv.Items {
		invVer[e.ServiceName] = e.Version
	}
	if invVer["svc-upg"] != "1.0.0" || invVer["db-with-rb"] != "1.0.0" || invVer["db-no-rb"] != "1.1.0" || invVer["svc-stay"] != "1.0.0" {
		t.Fatalf("B12 live inventory mismatch: got %+v", invVer)
	}
}
