package workflow_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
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

// TestB13FullDeployReinstallAndScaleInRemovePostgres verifies all B13 requirements:
// 1) Re-running full deploy on 3 deployed hosts marks all 3 items reinstall=true & populates reinstallItems;
// 2) Removing 1 host from site plan:
//   - scaleOut emits a warning without removing it;
//   - full deploy generates 1 ActionRemove item; without uninstall script it enters pending_manual_confirm,
//     confirm-removed with mandatory reason archives a delivery_remove event, deletes from delivery_live_inventory
//     (count 3 -> 2), and advances the project to pending_acceptance;
//
// 3) Removing another host with an uninstall script runs uninstall automatically and deletes from live inventory (2 -> 1).
func TestB13FullDeployReinstallAndScaleInRemovePostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 3)
	hosts := h.AgentNames()

	artBody := "b13-payload\n"
	scInst := "#!/bin/sh\nset -eu\necho b13-install\n"
	scUninst := "#!/bin/sh\nset -eu\necho b13-uninstall\n"

	// Version 1.0.0 WITHOUT uninstall script.
	rel100 := writeManifestFixture(t, h.KitRoot, "b13/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b13-prod",
		"name":          "重装与缩容测试产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{{
			"id": "a1", "type": "package", "name": "app.conf", "service_name": "web-svc", "version": "1.0.0",
			"path": "/app.conf", "checksum_sha256": sha256Hex(artBody), "size": len(artBody),
		}},
		"services": []map[string]any{{
			"name": "web-svc", "app": "b13-prod", "tier": "M3", "deployMode": "release",
			"artifactRefs": []string{"a1"}, "defaultReplicas": 3, "deployTimeoutSeconds": 120,
		}},
		"scripts": []map[string]any{{
			"name": "b13-inst-100", "service": "web-svc", "action": "install", "type": "shell",
			"path": "/inst.sh", "sha256": sha256Hex(scInst),
		}},
	}, map[string]string{"/app.conf": artBody, "/inst.sh": scInst})

	// Version 1.1.0 WITH uninstall script.
	rel110 := writeManifestFixture(t, h.KitRoot, "b13/1.1.0", map[string]any{
		"formatVersion": 2,
		"product":       "b13-prod",
		"name":          "重装与缩容测试产品",
		"version":       "1.1.0",
		"artifactory": []map[string]any{{
			"id": "a1", "type": "package", "name": "app.conf", "service_name": "web-svc", "version": "1.1.0",
			"path": "/app.conf", "checksum_sha256": sha256Hex(artBody), "size": len(artBody),
		}},
		"services": []map[string]any{{
			"name": "web-svc", "app": "b13-prod", "tier": "M3", "deployMode": "release",
			"artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120,
		}},
		"scripts": []map[string]any{
			{"name": "b13-inst-110", "service": "web-svc", "action": "install", "type": "shell", "path": "/inst.sh", "sha256": sha256Hex(scInst)},
			{"name": "b13-uninst-110", "service": "web-svc", "action": "uninstall", "type": "shell", "path": "/uninst.sh", "sha256": sha256Hex(scUninst)},
		},
	}, map[string]string{"/app.conf": artBody, "/inst.sh": scInst, "/uninst.sh": scUninst})

	var v100, v110 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel100}, http.StatusCreated, &v100)
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel110}, http.StatusCreated, &v110)

	// Initial deploy on all 3 hosts.
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b13-prod", "versionId": v100.ID,
		"bindings": []map[string]any{{"serviceName": "web-svc", "targetEnvironment": "staging", "hosts": hosts, "replicas": 3}},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v100.ID}, http.StatusCreated, nil)

	var pInit workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b13-init-3", "product": "b13-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": v100.ID,
	}, http.StatusCreated, &pInit)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pInit.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pInit.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	if s := waitProjectSettled(t, h, pInit.ID, 30*time.Second); s.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("init deploy failed: %+v", s.PlanItems)
	}

	// Case 1: Full deploy again on the same 3 hosts -> all 3 marked reinstall=true!
	var pReinst workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b13-reinstall-check", "product": "b13-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": v100.ID,
	}, http.StatusCreated, &pReinst)
	var planReinst workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pReinst.ID+"/actions/plan", map[string]any{}, http.StatusOK, &planReinst)
	if len(planReinst.ReinstallItems) != 3 {
		t.Fatalf("B13 Case 1: expected 3 reinstallItems, got %+v", planReinst.ReinstallItems)
	}
	for _, it := range planReinst.Items {
		if !it.Reinstall {
			t.Fatalf("B13 Case 1: expected item %s marked reinstall=true, got %+v", it.TargetKey, it)
		}
	}

	// Case 2: Remove hosts[2] from site plan -> scaleOut warns, full deploy generates manual-confirm remove!
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b13-prod", "versionId": v100.ID,
		"bindings": []map[string]any{{"serviceName": "web-svc", "targetEnvironment": "staging", "hosts": hosts[:2], "replicas": 2}},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v100.ID}, http.StatusCreated, nil)

	var pScaleOutWarn workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b13-scaleout-warn", "product": "b13-prod", "scenario": workflow.ScenarioScaleOut, "targetVersionId": v100.ID,
	}, http.StatusCreated, &pScaleOutWarn)
	var planSOWarn workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pScaleOutWarn.ID+"/actions/plan", map[string]any{}, http.StatusOK, &planSOWarn)
	if len(planSOWarn.Warnings) != 1 || !strings.Contains(planSOWarn.Warnings[0], "规划中已移除的实例") {
		t.Fatalf("B13 Case 2: expected scaleOut warning about removed host, got %+v", planSOWarn.Warnings)
	}

	// Full deploy with hosts[:2] -> 2 reinstall + 1 remove (hosts[2]) without uninstall script!
	var pRemoveManual workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b13-remove-manual", "product": "b13-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": v100.ID,
	}, http.StatusCreated, &pRemoveManual)
	var planRM workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pRemoveManual.ID+"/actions/plan", map[string]any{}, http.StatusOK, &planRM)
	var remItemID string
	for _, it := range planRM.Items {
		if it.Action == workflow.ActionRemove && it.TargetKey == hosts[2] {
			remItemID = it.ID
		}
	}
	if remItemID == "" {
		t.Fatalf("B13 Case 2: expected ActionRemove item for %s, got %+v", hosts[2], planRM.Items)
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pRemoveManual.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	// Advance kernel until the 2 installs finish -> project stays running waiting on manual confirm of hosts[2]!
	deadline := time.Now().Add(30 * time.Second)
	var midRM workflow.Project
	for time.Now().Before(deadline) {
		_, _ = h.Server.ExecutionService().AdvanceWithBurst(ctx, h.EnvID)
		h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pRemoveManual.ID, nil, http.StatusOK, &midRM)
		if midRM.Summary != nil && midRM.Summary.SucceededItems == 2 {
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if midRM.Status != workflow.StatusRunning {
		t.Fatalf("B13 Case 2: expected project to stay running while manual remove unconfirmed, got %s", midRM.Status)
	}
	var manualStatus string
	for _, it := range midRM.PlanItems {
		if it.ID == remItemID {
			manualStatus = it.ExecutionStatus
		}
	}
	if manualStatus != workflow.ExecStatusPendingManualConfirm {
		t.Fatalf("B13 Case 2: expected remove item status=pending_manual_confirm, got %q", manualStatus)
	}

	// Empty reason MUST fail 422!
	badConfirm := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pRemoveManual.ID+"/actions/confirm-removed", map[string]any{
		"planItemId": remItemID, "reason": "",
	}, nil)
	_ = badConfirm.Body.Close()
	if badConfirm.StatusCode != http.StatusUnprocessableEntity {
		t.Fatalf("B13 Case 2: expected 422 for empty confirm-removed reason, got %d", badConfirm.StatusCode)
	}

	// Confirm removed with reason -> inventory drops 3 -> 2, delivery_remove event archived, project -> pending_acceptance!
	var afterConfirm workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pRemoveManual.ID+"/actions/confirm-removed", map[string]any{
		"planItemId": remItemID, "reason": "已在节点停止进程并清理目录",
	}, http.StatusOK, &afterConfirm)
	if afterConfirm.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("B13 Case 2: expected pending_acceptance after confirming removal, got %s", afterConfirm.Status)
	}
	var invAfter2 struct {
		Items []site.LiveInventoryEntry `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory?product=b13-prod", nil, http.StatusOK, &invAfter2)
	if len(invAfter2.Items) != 2 {
		t.Fatalf("B13 Case 2: expected 2 live inventory entries after manual removal, got %d (%+v)", len(invAfter2.Items), invAfter2.Items)
	}
	var rmEvtCnt int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_live_inventory_events WHERE env_id=$1 AND target_key=$2 AND source_kind='delivery_remove'`,
		h.EnvID, hosts[2]).Scan(&rmEvtCnt); err != nil || rmEvtCnt != 1 {
		t.Fatalf("B13 Case 2: expected 1 delivery_remove history event for %s, got %d err=%v", hosts[2], rmEvtCnt, err)
	}

	// Case 3: Remove hosts[1] using version 1.1.0 WITH uninstall script -> automated removal drops inventory 2 -> 1!
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b13-prod", "versionId": v110.ID,
		"bindings": []map[string]any{{"serviceName": "web-svc", "targetEnvironment": "staging", "hosts": hosts[:1], "replicas": 1}},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v110.ID}, http.StatusCreated, nil)
	var pAutoRM workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b13-remove-auto", "product": "b13-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": v110.ID,
	}, http.StatusCreated, &pAutoRM)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pAutoRM.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pAutoRM.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	if s := waitProjectSettled(t, h, pAutoRM.ID, 30*time.Second); s.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("B13 Case 3: auto uninstall remove failed: %+v", s.PlanItems)
	}
	var invAfter1 struct {
		Items []site.LiveInventoryEntry `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory?product=b13-prod", nil, http.StatusOK, &invAfter1)
	if len(invAfter1.Items) != 1 || invAfter1.Items[0].TargetKey != hosts[0] {
		t.Fatalf("B13 Case 3: expected only %s left in live inventory, got %+v", hosts[0], invAfter1.Items)
	}
}

// TestB23SQLTimeoutDigestConflictAdvisoryLockAndOutputPostgres verifies all 4 B23 requirements:
//  1. SQL execution timeout honors the service's deployTimeoutSeconds (not hardcoded 60s);
//  2. Re-executing the same sqlVersion with modified SQL fails closed ("SQL 版本 X 已执行过且内容不同：已执行摘要 A，本次摘要 B")
//     and leaves the target database untouched;
//  3. Concurrent SQL projects targeting the same database serialize via pg_advisory_xact_lock without error;
//  4. Execution duration and rowsAffected are recorded in plan item detail / attempts.
func TestB23SQLTimeoutDigestConflictAdvisoryLockAndOutputPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	h.AllowLocalOutbound()
	jdbcURL, pgUser, pgPass, pgSchema := h.PGTargetSchema()

	// Helper to import a single-DB-service version.
	importDBVer := func(product, verStr, svcName, sqlVer, sqlBody string, timeoutSec int) version.ProductVersion {
		t.Helper()
		rel := writeManifestFixture(t, h.KitRoot, product+"/"+verStr, map[string]any{
			"formatVersion": 2,
			"product":       product,
			"name":          "B23 SQL 专项测试 " + product,
			"version":       verStr,
			"artifactory": []map[string]any{{
				"id": "sql1", "type": "sql", "name": "mig.sql", "service_name": svcName,
				"version": verStr, "path": "/mig.sql", "checksum_sha256": sha256Hex(sqlBody), "size": len(sqlBody),
			}},
			"services": []map[string]any{{
				"name": svcName, "app": product, "tier": "M1", "deployMode": "template",
				"artifactRefs": []string{"sql1"}, "sqlFile": "/mig.sql", "sqlVersion": sqlVer,
				"defaultReplicas": 1, "deployTimeoutSeconds": timeoutSec,
			}},
			"parameters": []map[string]any{
				{"key": "DB_JDBC_URL", "scope": "environment", "type": "jdbc", "required": true},
				{"key": "DB_USERNAME", "scope": "environment", "type": "string", "required": true},
				{"key": "DB_PASSWORD", "scope": "environment", "type": "secret", "required": true},
			},
		}, map[string]string{"/mig.sql": sqlBody})
		var pv version.ProductVersion
		h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &pv)
		return pv
	}

	// ---- Case 1 & 4: Initial SQL succeeds and records duration + rowsAffected; same sqlVersion + modified content FAILS CLOSED ----
	sqlV1 := "CREATE TABLE IF NOT EXISTS b23_items (id int PRIMARY KEY, tag text NOT NULL);\nINSERT INTO b23_items(id, tag) VALUES (1, 'orig'), (2, 'orig2');\n"
	v1 := importDBVer("b23-digest", "1.0.0", "db-main", "V1_INIT", sqlV1, 60)

	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b23-digest", "versionId": v1.ID,
		"bindings": []map[string]any{{"serviceName": "db-main", "targetEnvironment": "staging", "replicas": 1}},
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": jdbcURL},
			{"key": "DB_USERNAME", "scope": "environment", "value": pgUser},
			{"key": "DB_PASSWORD", "scope": "environment", "value": pgPass, "sensitive": true},
		},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v1.ID}, http.StatusCreated, nil)

	var p1 workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b23-v1", "product": "b23-digest", "scenario": workflow.ScenarioDeploy, "targetVersionId": v1.ID,
	}, http.StatusCreated, &p1)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p1.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p1.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	s1 := waitProjectSettled(t, h, p1.ID, 20*time.Second)
	if s1.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("B23 Case 1: initial SQL deploy failed: %+v", s1.PlanItems)
	}
	if len(s1.PlanItems) != 1 || !strings.Contains(s1.PlanItems[0].Reason, "影响 2 行") || !strings.Contains(s1.PlanItems[0].Reason, "耗时") {
		t.Fatalf("B23 Case 4: expected duration & rowsAffected ('影响 2 行') in PlanItem.Reason, got %q (attempts=%+v)", s1.PlanItems[0].Reason, s1.PlanItems[0].Attempts)
	}

	// Now import v1.0.1 with SAME sqlVersion="V1_INIT" but DIFFERENT SQL body!
	sqlTampered := "INSERT INTO b23_items(id, tag) VALUES (99, 'tampered');\n"
	v1Tampered := importDBVer("b23-digest", "1.0.1", "db-main", "V1_INIT", sqlTampered, 60)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v1Tampered.ID}, http.StatusCreated, nil)

	var pConflict workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b23-conflict", "product": "b23-digest", "scenario": workflow.ScenarioDeploy, "targetVersionId": v1Tampered.ID,
	}, http.StatusCreated, &pConflict)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pConflict.ID+"/actions/plan", map[string]any{"forceReinstallServices": []string{"db-main"}}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pConflict.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	sConflict := waitProjectSettled(t, h, pConflict.ID, 20*time.Second)
	if sConflict.Status != workflow.StatusFailed {
		t.Fatalf("B23 Case 2: expected digest conflict to FAIL project, got status=%q items=%+v", sConflict.Status, sConflict.PlanItems)
	}
	if !strings.Contains(sConflict.PlanItems[0].LastError, "SQL 版本 V1_INIT 已执行过且内容不同") ||
		!strings.Contains(sConflict.PlanItems[0].LastError, sha256Hex(strings.TrimSpace(sqlV1))) ||
		!strings.Contains(sConflict.PlanItems[0].LastError, sha256Hex(strings.TrimSpace(sqlTampered))) {
		t.Fatalf("B23 Case 2: expected digest mismatch error mentioning old & new digests, got %q", sConflict.PlanItems[0].LastError)
	}
	var cnt int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM "`+pgSchema+`".b23_items`).Scan(&cnt); err != nil || cnt != 2 {
		t.Fatalf("B23 Case 2: expected target DB untouched (2 rows), got cnt=%d err=%v", cnt, err)
	}

	dbParams := []map[string]any{
		{"key": "DB_JDBC_URL", "scope": "environment", "value": jdbcURL},
		{"key": "DB_USERNAME", "scope": "environment", "value": pgUser},
		{"key": "DB_PASSWORD", "scope": "environment", "value": pgPass, "sensitive": true},
	}

	// ---- Case 1: Service deployTimeoutSeconds=2 actually aborts a 5-second SQL statement ----
	sqlSlow := "SELECT pg_sleep(5);\n"
	vSlow := importDBVer("b23-timeout", "1.0.0", "db-slow", "V_SLOW_1", sqlSlow, 2)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b23-timeout", "versionId": vSlow.ID,
		"bindings":   []map[string]any{{"serviceName": "db-slow", "targetEnvironment": "staging", "replicas": 1}},
		"parameters": dbParams,
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": vSlow.ID}, http.StatusCreated, nil)
	var pSlow workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b23-timeout", "product": "b23-timeout", "scenario": workflow.ScenarioDeploy, "targetVersionId": vSlow.ID,
	}, http.StatusCreated, &pSlow)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pSlow.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	t0 := time.Now()
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pSlow.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	sSlow := waitProjectSettled(t, h, pSlow.ID, 15*time.Second)
	elapsed := time.Since(t0)
	if sSlow.Status != workflow.StatusFailed {
		t.Fatalf("B23 Case 1: expected 5s SQL with 2s deployTimeoutSeconds to fail, got %q", sSlow.Status)
	}
	if elapsed > 10*time.Second {
		t.Fatalf("B23 Case 1: expected timeout around 2s (not 60s), took %s", elapsed)
	}

	// ---- Case 3: Two concurrent projects on the SAME database serialize cleanly via pg_advisory_xact_lock ----
	if _, err := h.DB.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS "`+pgSchema+`".b23_conc_log (seq serial PRIMARY KEY, who text NOT NULL, phase text NOT NULL, at timestamptz NOT NULL DEFAULT clock_timestamp())`); err != nil {
		t.Fatal(err)
	}
	sqlConcA := "INSERT INTO b23_conc_log(who, phase) VALUES('A', 'start'); SELECT pg_sleep(1.0); INSERT INTO b23_conc_log(who, phase) VALUES('A', 'end');\n"
	sqlConcB := "INSERT INTO b23_conc_log(who, phase) VALUES('B', 'start'); SELECT pg_sleep(0.5); INSERT INTO b23_conc_log(who, phase) VALUES('B', 'end');\n"
	vConcA := importDBVer("b23-conc-a", "1.0.0", "db-conc-a", "V_CONC_A", sqlConcA, 30)
	vConcB := importDBVer("b23-conc-b", "1.0.0", "db-conc-b", "V_CONC_B", sqlConcB, 30)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b23-conc-a", "versionId": vConcA.ID,
		"bindings":   []map[string]any{{"serviceName": "db-conc-a", "targetEnvironment": "staging", "replicas": 1}},
		"parameters": dbParams,
	}, http.StatusOK, nil)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b23-conc-b", "versionId": vConcB.ID,
		"bindings":   []map[string]any{{"serviceName": "db-conc-b", "targetEnvironment": "staging", "replicas": 1}},
		"parameters": dbParams,
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": vConcA.ID}, http.StatusCreated, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": vConcB.ID}, http.StatusCreated, nil)

	var pConcA, pConcB workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b23-conc-a", "product": "b23-conc-a", "scenario": workflow.ScenarioDeploy, "targetVersionId": vConcA.ID,
	}, http.StatusCreated, &pConcA)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b23-conc-b", "product": "b23-conc-b", "scenario": workflow.ScenarioDeploy, "targetVersionId": vConcB.ID,
	}, http.StatusCreated, &pConcB)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pConcA.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pConcB.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pConcA.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pConcB.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)

	// Drive kernel concurrently in 2 goroutines so both SQL runs dispatch simultaneously!
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 30 {
			_, _ = h.Server.ExecutionService().AdvanceWithBurst(ctx, h.EnvID)
			time.Sleep(100 * time.Millisecond)
		}
	}()
	go func() {
		defer wg.Done()
		for range 30 {
			_, _ = h.Server.ExecutionService().AdvanceWithBurst(ctx, h.EnvID)
			time.Sleep(100 * time.Millisecond)
		}
	}()
	sConcA := waitProjectSettled(t, h, pConcA.ID, 20*time.Second)
	sConcB := waitProjectSettled(t, h, pConcB.ID, 20*time.Second)
	wg.Wait()
	if sConcA.Status != workflow.StatusPendingAcceptance || sConcB.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("B23 Case 3: expected both concurrent SQL projects to succeed, got A=%q(%s) B=%q(%s)",
			sConcA.Status, sConcA.PlanItems[0].LastError, sConcB.Status, sConcB.PlanItems[0].LastError)
	}
	// Verify strict serialization: events must be (X start, X end, Y start, Y end) — NEVER interleaved!
	rows, err := h.DB.QueryContext(ctx, `SELECT who, phase FROM "`+pgSchema+`".b23_conc_log ORDER BY at ASC, seq ASC`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var order []string
	for rows.Next() {
		var who, phase string
		if err := rows.Scan(&who, &phase); err != nil {
			t.Fatal(err)
		}
		order = append(order, who+":"+phase)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	seqStr := strings.Join(order, ",")
	if seqStr != "A:start,A:end,B:start,B:end" && seqStr != "B:start,B:end,A:start,A:end" {
		t.Fatalf("B23 Case 3: concurrent SQL executions interleaved instead of serializing via advisory lock: %s", seqStr)
	}
}
