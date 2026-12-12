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
