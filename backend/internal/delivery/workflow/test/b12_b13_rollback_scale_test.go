package workflow_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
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
	rel100 := sampleproduct.WriteManifest(t, h.KitRoot, "b12/1.0.0", map[string]any{
		"formatVersion": 2,
		"connections":   sqlFixtureConnections(),
		"product":       "b12-prod",
		"name":          "回滚专项测试产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a-stay", "type": "package", "name": "stay.conf", "service_name": "svc-stay", "version": "1.0.0", "path": "stay.conf", "checksum_sha256": sampleproduct.Checksum(art100), "size": len(art100)},
			{"id": "a-upg", "type": "package", "name": "upg.conf", "service_name": "svc-upg", "version": "1.0.0", "path": "upg.conf", "checksum_sha256": sampleproduct.Checksum(art100), "size": len(art100)},
			{"id": "a-sql", "type": "sql", "name": "init.sql", "service_name": "db-with-rb", "version": "1.0.0", "path": "init.sql", "checksum_sha256": sampleproduct.Checksum(sql100), "size": len(sql100)},
		},
		"services": []map[string]any{
			{"name": "db-no-rb", "app": "b12-prod", "tier": "M1", "artifactRefs": []string{"a-sql"}, "connection": "test", "sqlFile": "init.sql", "sqlVersion": "no-rb-1.0.0", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			{"name": "db-with-rb", "app": "b12-prod", "tier": "M1", "artifactRefs": []string{"a-sql"}, "connection": "test", "sqlFile": "init.sql", "sqlVersion": "with-rb-1.0.0", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			{"name": "svc-stay", "app": "b12-prod", "tier": "M2", "deployMode": "host", "artifactRefs": []string{"a-stay"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			{"name": "svc-upg", "app": "b12-prod", "tier": "M3", "deployMode": "host", "artifactRefs": []string{"a-upg"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120},
		},
		"scripts": []map[string]any{
			{"name": "b12-stay-inst", "service": "svc-stay", "action": "install", "type": "shell", "path": "run.sh", "sha256": sampleproduct.Checksum(sc100)},
			{"name": "b12-upg-inst", "service": "svc-upg", "action": "install", "type": "shell", "path": "run.sh", "sha256": sampleproduct.Checksum(sc100)},
		},
	}, map[string]string{"stay.conf": art100, "upg.conf": art100, "init.sql": sql100, "run.sh": sc100})

	// 1.1.0 upgrades svc-upg, db-no-rb (no sqlRollbackFile), and db-with-rb (WITH sqlRollbackFile); svc-stay is unchanged!
	art110 := "b12-1.1.0\n"
	sc110 := "#!/bin/sh\nset -eu\necho ok-1.1.0\n"
	sql110NoRB := "INSERT INTO b12_items(id, tag) VALUES(2, 'v110-norb') ON CONFLICT DO NOTHING;\n"
	sql110WithRB := "INSERT INTO b12_items(id, tag) VALUES(3, 'v110-withrb') ON CONFLICT DO NOTHING;\n"
	sql110Rollback := "DELETE FROM b12_items WHERE id = 3;\n"
	rel110 := sampleproduct.WriteManifest(t, h.KitRoot, "b12/1.1.0", map[string]any{
		"formatVersion": 2,
		"connections":   sqlFixtureConnections(),
		"product":       "b12-prod",
		"name":          "回滚专项测试产品",
		"version":       "1.1.0",
		"artifactory": []map[string]any{
			{"id": "a-stay", "type": "package", "name": "stay.conf", "service_name": "svc-stay", "version": "1.0.0", "path": "stay.conf", "checksum_sha256": sampleproduct.Checksum(art100), "size": len(art100)},
			{"id": "a-upg", "type": "package", "name": "upg.conf", "service_name": "svc-upg", "version": "1.1.0", "path": "upg.conf", "checksum_sha256": sampleproduct.Checksum(art110), "size": len(art110)},
			{"id": "a-sql-norb", "type": "sql", "name": "upg_norb.sql", "service_name": "db-no-rb", "version": "1.1.0", "path": "upg_norb.sql", "checksum_sha256": sampleproduct.Checksum(sql110NoRB), "size": len(sql110NoRB)},
			{"id": "a-sql-rb", "type": "sql", "name": "upg_rb.sql", "service_name": "db-with-rb", "version": "1.1.0", "path": "upg_rb.sql", "checksum_sha256": sampleproduct.Checksum(sql110WithRB), "size": len(sql110WithRB)},
		},
		"services": []map[string]any{
			{"name": "db-no-rb", "app": "b12-prod", "tier": "M1", "artifactRefs": []string{"a-sql-norb"}, "connection": "test", "sqlFile": "upg_norb.sql", "sqlVersion": "no-rb-1.1.0", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			{"name": "db-with-rb", "app": "b12-prod", "tier": "M1", "artifactRefs": []string{"a-sql-rb"}, "connection": "test", "sqlFile": "upg_rb.sql", "sqlRollbackFile": "rollback_rb.sql", "sqlVersion": "with-rb-1.1.0", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			{"name": "svc-stay", "app": "b12-prod", "tier": "M2", "deployMode": "host", "artifactRefs": []string{"a-stay"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			{"name": "svc-upg", "app": "b12-prod", "tier": "M3", "deployMode": "host", "artifactRefs": []string{"a-upg"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120},
		},
		"scripts": []map[string]any{
			{"name": "b12-stay-inst", "service": "svc-stay", "action": "install", "type": "shell", "path": "run100.sh", "sha256": sampleproduct.Checksum(sc100)},
			{"name": "b12-upg-inst-110", "service": "svc-upg", "action": "install", "type": "shell", "path": "run110.sh", "sha256": sampleproduct.Checksum(sc110)},
		},
	}, map[string]string{
		"stay.conf": art100, "upg.conf": art110, "upg_norb.sql": sql110NoRB,
		"upg_rb.sql": sql110WithRB, "rollback_rb.sql": sql110Rollback,
		"run100.sh": sc100, "run110.sh": sc110,
	})

	var v100, v110 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel100}, http.StatusCreated, &v100)
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel110}, http.StatusCreated, &v110)

	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b12-prod", "versionId": v100.ID,
		"bindings": []map[string]any{
			{"serviceName": "svc-stay", "hosts": []string{nodeName}, "replicas": 1},
			{"serviceName": "svc-upg", "hosts": []string{nodeName}, "replicas": 1},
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
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pDeploy.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pDeploy.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	if s := waitProjectSettled(t, h, pDeploy.ID, 30*time.Second); s.Status != workflow.StatusPendingVerification {
		t.Fatalf("deploy 1.0.0 failed: %+v", s.PlanItems)
	}

	// Step 2: Patch upgrade to 1.1.0 (upgrades db-no-rb, db-with-rb, svc-upg; skips svc-stay!).
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v110.ID}, http.StatusCreated, nil)
	var pUpg workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b12-upgrade-1.1.0", "product": "b12-prod", "scenario": workflow.ScenarioUpgrade, "targetVersionId": v110.ID,
	}, http.StatusCreated, &pUpg)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pUpg.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pUpg.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	if s := waitProjectSettled(t, h, pUpg.ID, 30*time.Second); s.Status != workflow.StatusPendingVerification {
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
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pRB.ID+"/plan", map[string]any{}, http.StatusOK, &planRB)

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
	if bySvc["db-with-rb"].Action != workflow.ActionRollback || bySvc["db-with-rb"].ScriptName != "rollback_rb.sql" {
		t.Fatalf("B12 Case 3: expected db-with-rb rollback with /rollback_rb.sql, got %+v", bySvc["db-with-rb"])
	}

	// Execute rollback!
	runRollbackPrechecks(t, h, pRB.ID)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pRB.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	if s := waitProjectSettled(t, h, pRB.ID, 30*time.Second); s.Status != workflow.StatusPendingVerification {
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
//     confirm-removed (reason optional) archives a delivery_remove event, deletes from delivery_live_inventory
//     (count 3 -> 2), and advances the project to pending_verification;
//
// 3) The target version's uninstall must never run on a host still on 1.0.0.
func TestB13FullDeployReinstallAndScaleInRemovePostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 3)
	hosts := h.AgentNames()

	artBody := "b13-payload\n"
	scInst := "#!/bin/sh\nset -eu\necho b13-install\n"
	scUninst := "#!/bin/sh\nset -eu\necho b13-uninstall\n"

	// Version 1.0.0 WITHOUT uninstall script.
	rel100 := sampleproduct.WriteManifest(t, h.KitRoot, "b13/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b13-prod",
		"name":          "重装与缩容测试产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{{
			"id": "a1", "type": "package", "name": "app.conf", "service_name": "web-svc", "version": "1.0.0",
			"path": "app.conf", "checksum_sha256": sampleproduct.Checksum(artBody), "size": len(artBody),
		}},
		"services": []map[string]any{{
			"name": "web-svc", "app": "b13-prod", "tier": "M3", "deployMode": "host",
			"artifactRefs": []string{"a1"}, "defaultReplicas": 3, "deployTimeoutSeconds": 120,
		}},
		"scripts": []map[string]any{{
			"name": "b13-inst-100", "service": "web-svc", "action": "install", "type": "shell",
			"path": "inst.sh", "sha256": sampleproduct.Checksum(scInst),
		}},
	}, map[string]string{"app.conf": artBody, "inst.sh": scInst})

	// Version 1.1.0 WITH uninstall script.
	rel110 := sampleproduct.WriteManifest(t, h.KitRoot, "b13/1.1.0", map[string]any{
		"formatVersion": 2,
		"product":       "b13-prod",
		"name":          "重装与缩容测试产品",
		"version":       "1.1.0",
		"artifactory": []map[string]any{{
			"id": "a1", "type": "package", "name": "app.conf", "service_name": "web-svc", "version": "1.1.0",
			"path": "app.conf", "checksum_sha256": sampleproduct.Checksum(artBody), "size": len(artBody),
		}},
		"services": []map[string]any{{
			"name": "web-svc", "app": "b13-prod", "tier": "M3", "deployMode": "host",
			"artifactRefs": []string{"a1"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120,
		}},
		"scripts": []map[string]any{
			{"name": "b13-inst-110", "service": "web-svc", "action": "install", "type": "shell", "path": "inst.sh", "sha256": sampleproduct.Checksum(scInst)},
			{"name": "b13-uninst-110", "service": "web-svc", "action": "uninstall", "type": "shell", "path": "uninst.sh", "sha256": sampleproduct.Checksum(scUninst)},
		},
	}, map[string]string{"app.conf": artBody, "inst.sh": scInst, "uninst.sh": scUninst})

	var v100, v110 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel100}, http.StatusCreated, &v100)
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel110}, http.StatusCreated, &v110)

	// Initial deploy on all 3 hosts.
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b13-prod", "versionId": v100.ID,
		"bindings": []map[string]any{{"serviceName": "web-svc", "hosts": hosts, "replicas": 3}},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v100.ID}, http.StatusCreated, nil)

	var pInit workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b13-init-3", "product": "b13-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": v100.ID,
	}, http.StatusCreated, &pInit)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pInit.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pInit.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	if s := waitProjectSettled(t, h, pInit.ID, 30*time.Second); s.Status != workflow.StatusPendingVerification {
		t.Fatalf("init deploy failed: %+v", s.PlanItems)
	}

	// Case 1: Full deploy again on the same 3 hosts -> all 3 marked reinstall=true!
	var pReinst workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b13-reinstall-check", "product": "b13-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": v100.ID,
	}, http.StatusCreated, &pReinst)
	var planReinst workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pReinst.ID+"/plan", map[string]any{}, http.StatusOK, &planReinst)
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
		"bindings": []map[string]any{{"serviceName": "web-svc", "hosts": hosts[:2], "replicas": 2}},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v100.ID}, http.StatusCreated, nil)

	var pScaleOutWarn workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b13-scaleout-warn", "product": "b13-prod", "scenario": workflow.ScenarioScaleOut,
	}, http.StatusCreated, &pScaleOutWarn)
	var planSOWarn workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pScaleOutWarn.ID+"/plan", map[string]any{}, http.StatusOK, &planSOWarn)
	if len(planSOWarn.Warnings) != 1 || !strings.Contains(planSOWarn.Warnings[0], "规划中已移除的实例") {
		t.Fatalf("B13 Case 2: expected scaleOut warning about removed host, got %+v", planSOWarn.Warnings)
	}

	// Full deploy with hosts[:2] -> 2 reinstall + 1 remove (hosts[2]) without uninstall script!
	var pRemoveManual workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b13-remove-manual", "product": "b13-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": v100.ID,
	}, http.StatusCreated, &pRemoveManual)
	var planRM workflow.DeliveryPlan
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pRemoveManual.ID+"/plan", map[string]any{}, http.StatusOK, &planRM)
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
		_, _ = h.Server.Execution.AdvanceWithBurst(ctx, h.EnvID)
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

	checkRemovalState(t, h, "web-svc", hosts[2], v100.ID, 0)

	// Inject a failure after the inventory event and delete, at the final
	// project event, to prove that all the changes share the same transaction.
	if _, err := h.DB.Exec(`ALTER TABLE delivery_v2_events ADD CONSTRAINT b13_confirm_failure
 CHECK (event_type <> 'item.removed_confirmed')`); err != nil {
		t.Fatal(err)
	}
	s := h.Server.Workflows
	_, err := s.ConfirmItemRemoved(ctx, h.EnvID, pRemoveManual.ID, workflow.ActionRequest{PlanItemID: remItemID, Reason: "归档失败演练"}, "test", "test", "user")
	if err == nil || !strings.Contains(err.Error(), "b13_confirm_failure") {
		t.Fatalf("expected injected confirmation failure, got %v", err)
	}
	if _, err := h.DB.Exec(`ALTER TABLE delivery_v2_events DROP CONSTRAINT b13_confirm_failure`); err != nil {
		t.Fatal(err)
	}
	checkRemovalState(t, h, "web-svc", hosts[2], v100.ID, 0)
	stillPending, err := s.GetProject(ctx, h.EnvID, pRemoveManual.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stillPending.Status != workflow.StatusRunning || findPlanItem(t, stillPending.PlanItems, "web-svc", hosts[2]).ExecutionStatus != workflow.ExecStatusPendingManualConfirm {
		t.Error("confirmation failure left a partial result")
	}

	// Confirm removed without a reason (the reason is optional) -> inventory drops 3 -> 2,
	// delivery_remove event archived, project -> pending_verification!
	var afterConfirm workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pRemoveManual.ID+"/actions/confirm-removed", map[string]any{
		"planItemId": remItemID, "reason": "",
	}, http.StatusOK, &afterConfirm)
	if afterConfirm.Status != workflow.StatusPendingVerification {
		t.Fatalf("B13 Case 2: expected pending_verification after confirming removal, got %s", afterConfirm.Status)
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pRemoveManual.ID+"/actions/confirm-removed", map[string]any{
		"planItemId": remItemID, "reason": "重复确认",
	}, http.StatusOK, nil)
	var reread workflow.Project
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pRemoveManual.ID, nil, http.StatusOK, &reread)
	if item := findPlanItem(t, reread.PlanItems, "web-svc", hosts[2]); strings.Contains(item.Reason, "请") || strings.Contains(item.Reason, "需人工") || item.ExecutionStatus != execution.StatusSucceeded || len(reread.Warnings) > 0 {
		t.Errorf("already confirmed node-3 should not request another action: %s %v", item.Reason, reread.Warnings)
	}
	var invAfter2 struct {
		Items []site.LiveInventoryEntry `json:"items"`
	}
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/inventory?product=b13-prod", nil, http.StatusOK, &invAfter2)
	if len(invAfter2.Items) != 2 {
		t.Fatalf("B13 Case 2: expected 2 live inventory entries after manual removal, got %d (%+v)", len(invAfter2.Items), invAfter2.Items)
	}
	var rmEvtCnt int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_live_inventory_events WHERE environment_id=$1 AND target_key=$2 AND source_kind='delivery_remove'`,
		h.EnvID, hosts[2]).Scan(&rmEvtCnt); err != nil || rmEvtCnt != 1 {
		t.Fatalf("B13 Case 2: expected 1 delivery_remove history event for %s, got %d err=%v", hosts[2], rmEvtCnt, err)
	}

	// Case 3: The upgrade target has uninstall but node-2 still runs 1.0.0 without it.
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b13-prod", "versionId": v110.ID,
		"bindings": []map[string]any{{"serviceName": "web-svc", "hosts": hosts[:1], "replicas": 1}},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v110.ID}, http.StatusCreated, nil)
	var pAutoRM workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b13-remove-auto", "product": "b13-prod", "scenario": workflow.ScenarioDeploy, "targetVersionId": v110.ID,
	}, http.StatusCreated, &pAutoRM)
	base := "/api/v1/environments/" + h.EnvID + "/delivery/projects/" + pAutoRM.ID
	var plan workflow.DeliveryPlan
	h.API(http.MethodPost, base+"/plan", map[string]any{}, http.StatusOK, &plan)
	checkStoredNotices(t, h, plan)
	rem := findPlanItem(t, plan.Items, "web-svc", hosts[1])
	if rem.Action != workflow.ActionRemove || rem.ScriptName != "" || rem.ToVersionID != v100.ID || !strings.Contains(rem.Reason, "人工") {
		t.Errorf("node-2 should require manual confirmation, got version=%s script=%q reason=%q", rem.ToVersion, rem.ScriptName, rem.Reason)
	}
	var started workflow.Project
	h.API(http.MethodPost, base+"/actions/start", map[string]any{}, http.StatusAccepted, &started)
	deadline = time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		_, _ = h.Server.Execution.AdvanceWithBurst(ctx, h.EnvID)
		run, err := h.Server.Execution.GetRun(ctx, h.EnvID, started.ExecutionRunID)
		if err != nil {
			t.Fatal(err)
		}
		if execution.IsTerminalStatus(run.Status) {
			if run.Status != execution.StatusSucceeded {
				t.Fatalf("node-1 deploy: %s", run.Status)
			}
			for _, st := range run.Steps {
				for _, target := range st.Targets {
					if target.TargetKey == hosts[1] {
						t.Errorf("unexpected %s dispatched to %s: %s", st.ExecutorType, hosts[1], st.Status)
					}
				}
			}
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	var pending workflow.Project
	h.API(http.MethodGet, base, nil, http.StatusOK, &pending)
	checkRemovalState(t, h, "web-svc", hosts[1], v100.ID, 0)
	before := findPlanItem(t, pending.PlanItems, "web-svc", hosts[1])
	if pending.Status != workflow.StatusRunning || before.ExecutionStatus != workflow.ExecStatusPendingManualConfirm ||
		before.ExecutionStepID != "" || !strings.Contains(before.Reason, "确认已下线") || pending.Summary.SucceededItems != 1 {
		t.Fatalf("node-2 before confirmation: status=%s item=%s reason=%q", pending.Status, before.ExecutionStatus, before.Reason)
	}
	confirm := map[string]any{"planItemId": rem.ID, "reason": "已核实实例下线"}
	// An old confirmation must not delete a replacement instance.
	setLiveVersion(t, h, "web-svc", hosts[1], v110)
	h.API(http.MethodPost, base+"/actions/confirm-removed", confirm, http.StatusConflict, nil)
	checkRemovalState(t, h, "web-svc", hosts[1], v110.ID, 0)
	setLiveVersion(t, h, "web-svc", hosts[1], v100)
	confirmations := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := s.ConfirmItemRemoved(ctx, h.EnvID, pAutoRM.ID, workflow.ActionRequest{PlanItemID: rem.ID, Reason: "已核实实例下线"}, "test", "test", "user")
			confirmations <- err
		}()
	}
	var succeeded, conflicts int
	for range 2 {
		err := <-confirmations
		if err == nil {
			succeeded++
		} else if gate, ok := err.(*workflow.GateError); ok && gate.Status == http.StatusConflict {
			conflicts++
		} else {
			t.Errorf("confirm: %v", err)
		}
	}
	// A repeated confirmation is a no-op that returns the project; the instance is archived once.
	if succeeded != 2 || conflicts != 0 {
		t.Fatalf("concurrent confirmations: succeeded=%d conflicts=%d", succeeded, conflicts)
	}
	h.API(http.MethodPost, base+"/actions/confirm-removed", confirm, http.StatusOK, nil)
	var done workflow.Project
	h.API(http.MethodGet, base, nil, http.StatusOK, &done)
	removed := findPlanItem(t, done.PlanItems, "web-svc", hosts[1])
	if done.Status != workflow.StatusPendingVerification || removed.ExecutionStatus != execution.StatusSucceeded ||
		strings.Contains(removed.Reason, "请") || strings.Contains(removed.Reason, "需人工") || len(done.Warnings) != 0 {
		t.Errorf("confirmation still actionable: status=%s item=%s reason=%s warnings=%v", done.Status, removed.ExecutionStatus, removed.Reason, done.Warnings)
	}
	checkRemovalState(t, h, "web-svc", hosts[1], "", 1)
	checkRemovalState(t, h, "web-svc", hosts[0], v110.ID, 0)
	var count int
	if err := h.DB.QueryRow(`SELECT count(*) FROM delivery_v2_events WHERE project_id=$1 AND event_type='item.removed_confirmed'`, pAutoRM.ID).Scan(&count); err != nil || count != 1 {
		t.Errorf("confirmation events=%d, err=%v", count, err)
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
		rel := sampleproduct.WriteManifest(t, h.KitRoot, product+"/"+verStr, map[string]any{
			"formatVersion": 2,
			"connections":   sqlFixtureConnections(),
			"product":       product,
			"name":          "B23 SQL 专项测试 " + product,
			"version":       verStr,
			"artifactory": []map[string]any{{
				"id": "sql1", "type": "sql", "name": "mig.sql", "service_name": svcName,
				"version": verStr, "path": "mig.sql", "checksum_sha256": sampleproduct.Checksum(sqlBody), "size": len(sqlBody),
			}},
			"services": []map[string]any{{
				"name": svcName, "app": product, "tier": "M1", "artifactRefs": []string{"sql1"}, "connection": "test", "sqlFile": "mig.sql", "sqlVersion": sqlVer,
				"defaultReplicas": 1, "deployTimeoutSeconds": timeoutSec,
			}},
			"parameters": []map[string]any{
				{"key": "DB_JDBC_URL", "scope": "environment", "type": "jdbc", "required": true},
				{"key": "DB_USERNAME", "scope": "environment", "type": "string", "required": true},
				{"key": "DB_PASSWORD", "scope": "environment", "type": "secret", "required": true},
			},
		}, map[string]string{"mig.sql": sqlBody})
		var pv version.ProductVersion
		h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &pv)
		return pv
	}

	// ---- Case 1 & 4: Initial SQL succeeds and records duration + rowsAffected; same sqlVersion + modified content FAILS CLOSED ----
	sqlV1 := "CREATE TABLE IF NOT EXISTS b23_items (id int PRIMARY KEY, tag text NOT NULL);\nINSERT INTO b23_items(id, tag) VALUES (1, 'orig'), (2, 'orig2');\n"
	v1 := importDBVer("b23-digest", "1.0.0", "db-main", "V1_INIT", sqlV1, 60)

	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b23-digest", "versionId": v1.ID,
		"bindings": []map[string]any{{"serviceName": "db-main", "replicas": 1}},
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
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p1.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+p1.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	s1 := waitProjectSettled(t, h, p1.ID, 20*time.Second)
	if s1.Status != workflow.StatusPendingVerification {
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
		"forceReinstallServices": []string{"db-main"},
	}, http.StatusCreated, &pConflict)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pConflict.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pConflict.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	sConflict := waitProjectSettled(t, h, pConflict.ID, 20*time.Second)
	if sConflict.Status != workflow.StatusFailed {
		t.Fatalf("B23 Case 2: expected digest conflict to FAIL project, got status=%q items=%+v", sConflict.Status, sConflict.PlanItems)
	}
	if !strings.Contains(sConflict.PlanItems[0].LastError, "SQL 版本 V1_INIT 已执行过且内容不同") ||
		!strings.Contains(sConflict.PlanItems[0].LastError, sampleproduct.Checksum(strings.TrimSpace(sqlV1))) ||
		!strings.Contains(sConflict.PlanItems[0].LastError, sampleproduct.Checksum(strings.TrimSpace(sqlTampered))) {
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
		"bindings":   []map[string]any{{"serviceName": "db-slow", "replicas": 1}},
		"parameters": dbParams,
	}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": vSlow.ID}, http.StatusCreated, nil)
	var pSlow workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b23-timeout", "product": "b23-timeout", "scenario": workflow.ScenarioDeploy, "targetVersionId": vSlow.ID,
	}, http.StatusCreated, &pSlow)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pSlow.ID+"/plan", map[string]any{}, http.StatusOK, nil)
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
		"bindings":   []map[string]any{{"serviceName": "db-conc-a", "replicas": 1}},
		"parameters": dbParams,
	}, http.StatusOK, nil)
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b23-conc-b", "versionId": vConcB.ID,
		"bindings":   []map[string]any{{"serviceName": "db-conc-b", "replicas": 1}},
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
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pConcA.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pConcB.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pConcA.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pConcB.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)

	// Drive kernel concurrently in 2 goroutines so both SQL runs dispatch simultaneously!
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for range 30 {
			_, _ = h.Server.Execution.AdvanceWithBurst(ctx, h.EnvID)
			time.Sleep(100 * time.Millisecond)
		}
	}()
	go func() {
		defer wg.Done()
		for range 30 {
			_, _ = h.Server.Execution.AdvanceWithBurst(ctx, h.EnvID)
			time.Sleep(100 * time.Millisecond)
		}
	}()
	sConcA := waitProjectSettled(t, h, pConcA.ID, 20*time.Second)
	sConcB := waitProjectSettled(t, h, pConcB.ID, 20*time.Second)
	wg.Wait()
	if sConcA.Status != workflow.StatusPendingVerification || sConcB.Status != workflow.StatusPendingVerification {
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

// Use the public workflow methods to compare the direct preview with the persisted project.
func checkStoredNotices(t *testing.T, h *sampleproduct.ClusterHarness, p workflow.DeliveryPlan) {
	t.Helper()
	got, err := h.Server.Workflows.GetProject(t.Context(), h.EnvID, p.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.SkippedRollbackDatabases, p.SkippedRollbackDatabases) || !slices.Equal(got.Warnings, p.Warnings) {
		t.Errorf("GeneratePlan / GetProject notices differ: skipped %v / %v, warnings %v / %v", p.SkippedRollbackDatabases, got.SkippedRollbackDatabases, p.Warnings, got.Warnings)
	}
}

func makeRegressionPlan(t *testing.T, h *sampleproduct.ClusterHarness, pv version.ProductVersion, name, scenario string, selected ...string) workflow.DeliveryPlan {
	t.Helper()
	s := h.Server.Workflows
	target := pv.ID
	if scenario == workflow.ScenarioDialingTest {
		target = ""
	}
	p, err := s.CreateProject(t.Context(), h.EnvID, workflow.CreateProjectRequest{
		Name: name, Product: pv.Product, Scenario: scenario, TargetVersionID: target, SelectedServices: selected,
	}, "test", "test", "user")
	if err != nil {
		t.Fatal(err)
	}
	plan, err := s.GeneratePlan(t.Context(), h.EnvID, p.ID, workflow.ProjectPlanRequest{}, planOperator("initial-admin"))
	if err != nil {
		t.Fatal(err)
	}
	checkStoredNotices(t, h, plan)
	return plan
}

func findPlanItem(t *testing.T, items []workflow.PlanItem, svc, key string) workflow.PlanItem {
	t.Helper()
	for _, it := range items {
		if it.ServiceName == svc && it.TargetKey == key {
			return it
		}
	}
	t.Fatalf("missing %s@%s", svc, key)
	return workflow.PlanItem{}
}

func setLiveVersion(t *testing.T, h *sampleproduct.ClusterHarness, svc, key string, pv version.ProductVersion) {
	t.Helper()
	res, err := h.DB.Exec(`UPDATE delivery_live_inventory SET version=$4,version_id=$5 WHERE environment_id=$1 AND service_name=$2 AND target_key=$3`, h.EnvID, svc, key, pv.Version, pv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Fatalf("unexpected version changes: %d", n)
	}
}

func checkRemovalState(t *testing.T, h *sampleproduct.ClusterHarness, svc, key, wantID string, wantEvents int) {
	t.Helper()
	var gotID string
	var events int
	if err := h.DB.QueryRow(`SELECT coalesce((SELECT version_id FROM delivery_live_inventory WHERE environment_id=$1 AND target_key=$2 AND service_name=$3),''),
 (SELECT count(*) FROM delivery_live_inventory_events WHERE environment_id=$1 AND target_key=$2 AND source_kind='delivery_remove'
 AND strpos(summary, '服务 '||$3||'，')>0)`, h.EnvID, key, svc).Scan(&gotID, &events); err != nil {
		t.Fatal(err)
	}
	if gotID != wantID || events != wantEvents {
		t.Errorf("%s@%s inventory ID %q, events %d; want %q, %d", svc, key, gotID, events, wantID, wantEvents)
	}
}

func runRegressionAction(t *testing.T, h *sampleproduct.ClusterHarness, projectID, action string, args map[string]any) workflow.Project {
	t.Helper()
	var p workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projectID+"/actions/"+action, args, http.StatusAccepted, &p)
	return p
}

func rejectStaleAction(t *testing.T, h *sampleproduct.ClusterHarness, projectID, action string, args map[string]any) {
	t.Helper()
	var count int
	if err := h.DB.QueryRow(`SELECT count(*) FROM exec_runs WHERE source_ref=$1`, projectID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	resp := h.DoRaw(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+projectID+"/actions/"+action, args, nil)
	resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("stale %s returned HTTP %d, want 409", action, resp.StatusCode)
	}
	var after int
	if err := h.DB.QueryRow(`SELECT count(*) FROM exec_runs WHERE source_ref=$1`, projectID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if count != after {
		t.Errorf("stale %s created %d new run(s)", action, after-count)
	}
}

// Record a real deployment and two upgrades. The unused version and import order
// deliberately disagree with the successful history of the instance.
func setupRollbackChain(t *testing.T) (*sampleproduct.ClusterHarness, string, []version.ProductVersion) {
	t.Helper()
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	jdbc, user, pass, schema := h.PGTargetSchema()
	services := []string{"db-current", "db-middle", "db-ok", "db-stay"}
	versions := []string{"1.0.0", "1.1.0", "1.2.0", "1.1.5"}
	pv := make([]version.ProductVersion, len(versions))
	for _, idx := range []int{1, 0, 3, 2} {
		v := versions[idx]
		files := map[string]string{}
		var specs, arts []map[string]any
		for _, svc := range services {
			up := svc + "-" + v + ".sql"
			down := "undo-" + svc + "-" + v + ".sql"
			ref := "art-" + svc + "-" + v
			files[up] = fmt.Sprintf("CREATE TABLE IF NOT EXISTS changes(svc text,v text); INSERT INTO changes VALUES ('%s','%s');", svc, v)
			arts = append(arts, map[string]any{"id": ref, "type": "sql", "name": up[1:], "service_name": svc, "version": v, "path": up, "checksum_sha256": sampleproduct.Checksum(files[up]), "size": len(files[up])})
			spec := map[string]any{"name": svc, "app": "b12-chain", "tier": "M1", "artifactRefs": []string{ref}, "connection": "test", "sqlFile": up, "sqlVersion": svc + "-sql-" + v, "deployTimeoutSeconds": 1500 + idx}
			if idx == 0 && svc == "db-ok" {
				spec["failurePolicy"] = map[string]any{"failureTolerancePercent": 25}
			}
			if !(svc == "db-current" && idx == 2 || svc == "db-middle" && idx == 1) {
				spec["sqlRollbackFile"] = down
				files[down] = fmt.Sprintf("INSERT INTO undo_log(v) VALUES ('%s-%s'); DELETE FROM changes WHERE svc='%s' AND v='%s';", svc, v, svc, v)
				if svc == "db-ok" && idx == 1 {
					files[down] += " SELECT 1/(1-count(*)) FROM block_undo;"
				}
			}
			specs = append(specs, spec)
		}
		rel := sampleproduct.WriteManifest(t, h.KitRoot, "b12-chain/"+v, map[string]any{
			"formatVersion": 2, "product": "b12-chain", "version": v, "name": "跨版本回退",
			"connections": sqlFixtureConnections(),
			"services":    specs, "artifactory": arts,
		}, files)
		h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &pv[idx])
	}
	base := "/api/v1/environments/" + h.EnvID + "/site/"
	h.API(http.MethodPut, base+"plan", map[string]any{"product": "b12-chain", "versionId": pv[0].ID,
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": jdbc},
			{"key": "DB_USERNAME", "scope": "environment", "value": user},
			{"key": "DB_PASSWORD", "scope": "environment", "value": pass, "sensitive": true},
		},
	}, http.StatusOK, nil)
	if _, err := h.DB.Exec(`CREATE TABLE ` + schema + `.undo_log(id serial,v text); CREATE TABLE ` + schema + `.block_undo(id int)`); err != nil {
		t.Fatal(err)
	}
	for idx, v := range pv[:3] {
		h.API(http.MethodPost, base+"prechecks", map[string]any{"versionId": v.ID}, http.StatusCreated, nil)
		action, sel := workflow.ScenarioUpgrade, services[:3]
		if idx == 0 {
			action, sel = workflow.ScenarioDeploy, services
		}
		plan := makeRegressionPlan(t, h, v, "apply-"+v.Version, action, sel...)
		runRegressionAction(t, h, plan.ProjectID, "start", map[string]any{})
		if p := waitProjectSettled(t, h, plan.ProjectID, 20*time.Second); p.Status != workflow.StatusPendingVerification {
			t.Fatalf("deploy %s: %s, %v", v.Version, p.Status, p.PlanItems)
		}
	}
	return h, schema, pv
}

func checkRollbackState(t *testing.T, h *sampleproduct.ClusterHarness, schema string, pv []version.ProductVersion, success bool) {
	t.Helper()
	var log string
	var changes, markers int
	if err := h.DB.QueryRow(`SELECT coalesce(string_agg(v,',' ORDER BY id),''),(SELECT count(*) FROM `+schema+`.changes),(SELECT count(*) FROM `+schema+`.hiops_sql_versions) FROM `+schema+`.undo_log`).Scan(&log, &changes, &markers); err != nil {
		t.Fatal(err)
	}
	want, rows, idx := "", 10, 2
	if success {
		want, rows, idx = "db-ok-1.2.0,db-ok-1.1.0", 8, 0
	}
	if log != want || changes != rows || markers != rows {
		t.Errorf("undo order %q, data/SQL versions %d/%d; want %q, %d/%d", log, changes, markers, want, rows, rows)
	}
	var markerNames string
	if err := h.DB.QueryRow(`SELECT string_agg(sql_version,',' ORDER BY sql_version) FROM ` + schema + `.hiops_sql_versions WHERE sql_version LIKE 'db-ok-%'`).Scan(&markerNames); err != nil {
		t.Fatal(err)
	}
	wantMarkers := "db-ok-sql-1.0.0"
	if !success {
		wantMarkers += ",db-ok-sql-1.1.0,db-ok-sql-1.2.0"
	}
	if markerNames != wantMarkers {
		t.Errorf("SQL versions %s, want %s", markerNames, wantMarkers)
	}
	for svc, i := range map[string]int{"db-ok": idx, "db-middle": 2, "db-current": 2, "db-stay": 0} {
		checkRemovalState(t, h, svc, "database:"+svc, pv[i].ID, 0)
	}
}

func checkRollbackInputs(t *testing.T, h *sampleproduct.ClusterHarness, runID string, pv []version.ProductVersion) {
	t.Helper()
	run, err := h.Server.Execution.GetRun(t.Context(), h.EnvID, runID)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Steps) != 1 {
		t.Errorf("expected one atomic SQL step, got %d", len(run.Steps))
	}
	if run.Policy.OverallTimeoutSeconds != 4505 {
		t.Errorf("rollback run budget=%d want=4505", run.Policy.OverallTimeoutSeconds)
	}
	for _, step := range run.Steps {
		if step.Policy.TimeoutSeconds != 3003 || step.Policy.FailureTolerancePercent != 0 {
			t.Errorf("unexpected rollback policy %+v", step.Policy)
		}
		var in struct {
			ServiceName   string
			IsRollback    bool
			RollbackChain []struct {
				VersionID, SQLFile, RollbackFromSQLVersion, SQLVersion, ArtifactRef, ArtifactDigest string
				TimeoutSeconds                                                                      int
			}
		}
		if err := json.Unmarshal(step.Input, &in); err != nil {
			t.Fatal(err)
		}
		if step.ExecutorType != "sqlTool" || in.ServiceName != "db-ok" || !in.IsRollback {
			t.Errorf("unexpected dispatch of skipped service %s (%s)", in.ServiceName, step.ExecutorType)
			continue
		}
		if len(in.RollbackChain) != 2 {
			t.Errorf("rollback input has %d hops, want 2", len(in.RollbackChain))
			continue
		}
		for j, hop := range in.RollbackChain {
			idx := 2 - j
			v := pv[idx]
			if hop.VersionID != v.ID || hop.SQLFile != "undo-db-ok-"+v.Version+".sql" || hop.RollbackFromSQLVersion != "db-ok-sql-"+v.Version || hop.SQLVersion != "db-ok-sql-"+pv[idx-1].Version || hop.ArtifactRef != "art-db-ok-"+v.Version || hop.ArtifactDigest != version.ComputeServiceComponentDigests(v)["db-ok"].Combined || hop.TimeoutSeconds != 1500+idx {
				t.Errorf("wrong SQL source/order at %d: %+v", j, hop)
			}
		}
	}
}

func TestPlanNoticesIgnoreDisplayText(t *testing.T) {
	row := workflow.PlanItem{PlanInput: workflow.PlanInput{
		ServiceName: "orders", TargetKind: "database", TargetKey: "database:orders", Action: workflow.ActionSkip,
	}, Reason: "警告：数据库不自动回退：自定义说明"}
	if db, warnings, _ := workflow.SummarizePlanNotices(workflow.ScenarioRollback, []workflow.PlanItem{row}); len(db)+len(warnings) != 0 {
		t.Fatalf("display text changed plan notices: %v %v", db, warnings)
	}
}

func TestB12RollbackChainSourcesAndNoticesPostgres(t *testing.T) {
	h, schema, pv := setupRollbackChain(t)
	plan := makeRegressionPlan(t, h, pv[0], "rollback-all", workflow.ScenarioRollback)
	runRollbackPrechecks(t, h, plan.ProjectID)
	// The actual rollback uses 1.2 then 1.1, not 1.0's deployment timeout
	// and tolerance. The policy must survive the read back from the plan.
	checkBudget := func(where string, timeout int, policies []workflow.ServiceRolloutSummary) {
		t.Helper()
		if timeout != 4505 || len(policies) != 1 || policies[0].ServiceName != "db-ok" || policies[0].FailureTolerancePercent != 0 {
			t.Errorf("%s rollback timeout=%d want=4505 policies=%+v", where, timeout, policies)
		}
	}
	checkBudget("plan", plan.SuggestedTimeoutSeconds, plan.RolloutPolicies)
	view, err := h.Server.Workflows.GetProject(t.Context(), h.EnvID, plan.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	checkBudget("detail", view.SuggestedTimeoutSeconds, view.RolloutPolicies)
	if !slices.Equal(plan.SkippedRollbackDatabases, []string{"db-current", "db-middle"}) || len(plan.Warnings) != 0 || plan.ExecutableCount != 1 {
		t.Errorf("unexpected rollback summary: skipped %v warnings %v executable %d", plan.SkippedRollbackDatabases, plan.Warnings, plan.ExecutableCount)
	}
	for _, svc := range []string{"db-current", "db-middle"} {
		it := findPlanItem(t, plan.Items, svc, "database:"+svc)
		if !it.ManualRollback || !findPlanItem(t, view.PlanItems, svc, "database:"+svc).ManualRollback || it.Action != workflow.ActionSkip || it.ScriptName != "" || !strings.HasPrefix(it.Reason, "数据库不自动回退：版本未提供回退脚本") || (svc == "db-middle" && !strings.Contains(it.Reason, "1.1.0")) {
			t.Errorf("%s should skip entire rollback, got action=%s script=%q reason=%s", svc, it.Action, it.ScriptName, it.Reason)
		}
	}
	if it := findPlanItem(t, plan.Items, "db-stay", "database:db-stay"); it.Action != workflow.ActionSkip || !strings.Contains(it.Reason, "当前已是目标版本") {
		t.Errorf("ordinary skip: %s", it.Reason)
	}
	if it := findPlanItem(t, plan.Items, "db-ok", "database:db-ok"); it.ToVersionID != pv[0].ID || !strings.Contains(it.Reason, "1.1.0") || it.ArtifactRef != "art-db-ok-1.2.0" {
		t.Errorf("incomplete rollback preview %s, artifact=%s", it.Reason, it.ArtifactRef)
	}
	dup := append(slices.Clone(plan.Items), plan.Items...)
	if db, w, _ := workflow.SummarizePlanNotices(workflow.ScenarioRollback, dup); !slices.Equal(db, plan.SkippedRollbackDatabases) || !slices.Equal(w, plan.Warnings) {
		t.Errorf("duplicate notices %v %v", db, w)
	}
	started := runRegressionAction(t, h, plan.ProjectID, "start", map[string]any{})
	checkBudget("start", started.SuggestedTimeoutSeconds, started.RolloutPolicies)
	checkRollbackInputs(t, h, started.ExecutionRunID, pv)
	if p := waitProjectSettled(t, h, plan.ProjectID, 20*time.Second); p.Status != workflow.StatusPendingVerification {
		t.Fatalf("rollback: %s %v", p.Status, p.PlanItems)
	}
	checkRollbackState(t, h, schema, pv, true)
	verifyAndWaitSettled(t, h, plan.ProjectID, 20*time.Second)
	accept := "/api/v1/environments/" + h.EnvID + "/delivery/projects/" + plan.ProjectID + "/actions/accept"
	var stepID string
	var original []byte
	if err := h.DB.QueryRow(`SELECT id,input_json FROM exec_steps WHERE run_id=$1 AND executor_type='sqlTool'
 AND input_json->>'serviceName'='db-ok'`, started.ExecutionRunID).Scan(&stepID, &original); err != nil {
		t.Fatal(err)
	}
	// The top-level SQL version belongs to the source. Only the last
	// link of the rollback chain identifies the version actually installed.
	planExec(t, h.DB, `UPDATE exec_steps SET input_json=jsonb_set(input_json,'{rollbackChain,-1,toVersionId}',to_jsonb('other'::text)) WHERE id=$1`, stepID)
	h.API(http.MethodPost, accept, map[string]any{}, http.StatusUnprocessableEntity, nil)
	planExec(t, h.DB, "UPDATE exec_steps SET input_json=$2 WHERE id=$1", stepID, original)
	var report workflow.AcceptanceReport
	h.API(http.MethodPost, accept, map[string]any{}, http.StatusOK, &report)
	if report.VersionID != pv[0].ID || len(report.Snapshot.Artifacts) != 1 || report.Snapshot.Artifacts[0].ServiceName != "db-ok" {
		t.Fatal("database rollback must report only the delivered target service")
	}
}

func TestB12RollbackFailureAndRetryPostgres(t *testing.T) {
	h, schema, pv := setupRollbackChain(t)
	plan := makeRegressionPlan(t, h, pv[0], "rollback-retry", workflow.ScenarioRollback, "db-ok")
	runRollbackPrechecks(t, h, plan.ProjectID)
	if _, err := h.DB.Exec("INSERT INTO " + schema + ".block_undo VALUES (1)"); err != nil {
		t.Fatal(err)
	}
	first := runRegressionAction(t, h, plan.ProjectID, "start", map[string]any{})
	p := waitProjectSettled(t, h, plan.ProjectID, 20*time.Second)
	checkRollbackState(t, h, schema, pv, false)
	if p.Status != workflow.StatusFailed || p.PlanItems[0].ExecutionStatus != execution.StatusFailed {
		t.Fatalf("second script failure should stop rollback, got %s", p.Status)
	}
	setLiveVersion(t, h, "db-ok", "database:db-ok", pv[3])
	for _, latest := range []bool{false, true} {
		rejectStaleAction(t, h, plan.ProjectID, "retry", map[string]any{"useLatestParams": latest})
	}
	setLiveVersion(t, h, "db-ok", "database:db-ok", pv[2])
	// Neither an ordinary retry nor a retry with a fresh snapshot may lose earlier hops.
	reused := runRegressionAction(t, h, plan.ProjectID, "retry", map[string]any{})
	if reused.ExecutionRunID != first.ExecutionRunID {
		t.Errorf("ordinary retry did not reuse the original SQL run")
	}
	checkRollbackInputs(t, h, reused.ExecutionRunID, pv)
	if p = waitProjectSettled(t, h, plan.ProjectID, 20*time.Second); p.Status != workflow.StatusFailed {
		t.Fatalf("retry: %s", p.Status)
	}
	checkRollbackState(t, h, schema, pv, false)
	if _, err := h.DB.Exec("DELETE FROM " + schema + ".block_undo"); err != nil {
		t.Fatal(err)
	}
	retry := runRegressionAction(t, h, plan.ProjectID, "retry", map[string]any{"useLatestParams": true})
	if retry.ExecutionRunID == first.ExecutionRunID {
		t.Errorf("fresh snapshot did not rebuild SQL inputs")
	}
	checkRollbackInputs(t, h, retry.ExecutionRunID, pv)
	if p = waitProjectSettled(t, h, plan.ProjectID, 20*time.Second); p.Status != workflow.StatusPendingVerification {
		t.Fatalf("retry: %s %v", p.Status, p.PlanItems)
	}
	checkRollbackState(t, h, schema, pv, true)
}

func TestB12RollbackHistoryAndDriftPostgres(t *testing.T) {
	h, schema, pv := setupRollbackChain(t)
	plan := makeRegressionPlan(t, h, pv[0], "rollback-before-drift", workflow.ScenarioRollback, "db-ok")
	runRollbackPrechecks(t, h, plan.ProjectID)
	if plan.ExecutableCount != 1 {
		t.Fatalf("expected valid original chain, got %v", plan.Items)
	}
	t.Run("live_version", func(t *testing.T) {
		setLiveVersion(t, h, "db-ok", "database:db-ok", pv[3])
		rejectStaleAction(t, h, plan.ProjectID, "start", map[string]any{})
		setLiveVersion(t, h, "db-ok", "database:db-ok", pv[2])
	})
	t.Run("previous_version_drift", func(t *testing.T) {
		stale := makeRegressionPlan(t, h, pv[0], "changed-previous", workflow.ScenarioRollback, "db-ok")
		runRollbackPrechecks(t, h, stale.ProjectID)
		if _, err := h.DB.Exec(`UPDATE delivery_live_inventory SET previous_version_id=$1, previous_version=$2 WHERE service_name='db-ok'`, pv[0].ID, pv[0].Version); err != nil {
			t.Fatal(err)
		}
		rejectStaleAction(t, h, stale.ProjectID, "start", map[string]any{})
		if _, err := h.DB.Exec(`UPDATE delivery_live_inventory SET previous_version_id=$1, previous_version=$2 WHERE service_name='db-ok'`, pv[1].ID, pv[1].Version); err != nil {
			t.Fatal(err)
		}
	})
	checkSkip := func(t *testing.T, name string) {
		t.Helper()
		skipped := makeRegressionPlan(t, h, pv[0], name, workflow.ScenarioRollback, "db-ok")
		if skipped.ExecutableCount != 0 || !slices.Equal(skipped.SkippedRollbackDatabases, []string{"db-ok"}) || !strings.Contains(skipped.Items[0].Reason, "数据库不自动回退") {
			t.Errorf("untrusted rollback should skip: %s %v", skipped.Items[0].Reason, skipped.SkippedRollbackDatabases)
		}
	}
	t.Run("only_health_check_waived", func(t *testing.T) {
		planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET waived=true,check_status='waived' WHERE service_name='db-ok' AND to_version_id=$1 AND action='upgrade'", pv[1].ID)
		checked := makeRegressionPlan(t, h, pv[0], "waived-check", workflow.ScenarioRollback, "db-ok")
		if checked.ExecutableCount != 1 {
			t.Error("a check waiver dropped a successful SQL migration from the rollback chain")
		}
		planExec(t, h.DB, "UPDATE delivery_v2_plan_items SET waived=false,check_status='pending' WHERE service_name='db-ok' AND to_version_id=$1 AND action='upgrade'", pv[1].ID)
	})
	t.Run("missing_successful_edge", func(t *testing.T) {
		if _, err := h.DB.Exec(`UPDATE delivery_v2_plan_items SET execution_status='failed' WHERE service_name='db-ok' AND to_version_id=$1 AND action='upgrade'`, pv[1].ID); err != nil {
			t.Fatal(err)
		}
		checkSkip(t, "missing-edge")
		if _, err := h.DB.Exec(`UPDATE delivery_v2_plan_items SET execution_status='succeeded' WHERE service_name='db-ok' AND to_version_id=$1 AND action='upgrade'`, pv[1].ID); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("conflicting_successful_edges", func(t *testing.T) {
		if _, err := h.DB.Exec(`INSERT INTO delivery_v2_projects (id,environment_id,name,product,scenario,status) VALUES ('ambiguous',$1,'conflict','b12-chain','upgrade','pending_acceptance')`, h.EnvID); err != nil {
			t.Fatal(err)
		}
		if _, err := h.DB.Exec(`INSERT INTO delivery_v2_plan_items (id,project_id,environment_id,service_name,target_key,target_kind,action,from_version,to_version,to_version_id,execution_status,finished_at)
 VALUES ('extra','ambiguous',$1,'db-ok','database:db-ok','database','upgrade','1.1.5','1.1.0',$2,'succeeded',now())`, h.EnvID, pv[1].ID); err != nil {
			t.Fatal(err)
		}
		checkSkip(t, "ambiguous-history")
		if _, err := h.DB.Exec("DELETE FROM delivery_v2_projects WHERE id='ambiguous'"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("missing_intermediate_file", func(t *testing.T) {
		stale := makeRegressionPlan(t, h, pv[0], "before-file-loss", workflow.ScenarioRollback, "db-ok")
		runRollbackPrechecks(t, h, stale.ProjectID)
		if _, err := h.DB.Exec(`DELETE FROM delivery_version_files WHERE version_id=$1 AND kind='sql_rollback' AND service_name='db-ok'`, pv[1].ID); err != nil {
			t.Fatal(err)
		}
		checkSkip(t, "missing-file")
		rejectStaleAction(t, h, stale.ProjectID, "start", map[string]any{})
	})
	checkRollbackState(t, h, schema, pv, false)
}

func TestB12RollbackRevalidatesBeforeSQLPostgres(t *testing.T) {
	h, schema, pv := setupRollbackChain(t)
	plan := makeRegressionPlan(t, h, pv[0], "rollback-queued", workflow.ScenarioRollback, "db-ok")
	runRollbackPrechecks(t, h, plan.ProjectID)
	runRegressionAction(t, h, plan.ProjectID, "start", map[string]any{})
	// Dispatch happens asynchronously after admission. Losing one SQL version must
	// block the entire chain, even though the source ledger still matches.
	if _, err := h.DB.Exec(`UPDATE ` + schema + `.hiops_sql_versions SET shasum='changed' WHERE sql_version='db-ok-sql-1.1.0'`); err != nil {
		t.Fatal(err)
	}
	p := waitProjectSettled(t, h, plan.ProjectID, 20*time.Second)
	if p.Status != workflow.StatusFailed {
		t.Errorf("SQL history drift was accepted: %s", p.Status)
	}
	checkRollbackState(t, h, schema, pv, false)
}

func setupRemoval(t *testing.T, mixed bool) (*sampleproduct.ClusterHarness, []version.ProductVersion, string) {
	t.Helper()
	h := sampleproduct.NewClusterHarness(t, 3)
	hosts := h.AgentNames()
	allow := filepath.Join(t.TempDir(), "retry-ready")
	var versions []version.ProductVersion
	for i, v := range []string{"1.0.0", "1.1.0", "1.2.0"} {
		artifact := "pkg-" + v
		svc := map[string]any{"name": "web", "app": "b13-up", "tier": "M3", "deployMode": "host", "artifactRefs": []string{artifact}, "deployTimeoutSeconds": 120 + i}
		files := map[string]string{"app.txt": v + "\n", "install.sh": "#!/bin/sh\nexit 0\n"}
		scripts := []map[string]any{{"name": "install-" + v, "service": "web", "action": "install", "type": "shell", "path": "install.sh", "sha256": sampleproduct.Checksum(files["install.sh"])}}
		if mixed || i > 0 {
			body := fmt.Sprintf("#!/bin/sh\nset -eu\ntest \"$HIOPS_ACTION\" = uninstall\ntest \"$HIOPS_VERSION\" = '%s'\ntest \"$(cat \"$HIOPS_ARTIFACT_DIR/app.txt\")\" = '%s'\n", v, v)
			if i == 1 {
				body += fmt.Sprintf("test -e %q\n", allow)
			}
			files["uninstall.sh"] = body
			scripts = append(scripts, map[string]any{"name": "remove-" + v, "service": "web", "action": "uninstall", "type": "shell", "path": "uninstall.sh", "sha256": sampleproduct.Checksum(body)})
		}
		svcs := []map[string]any{svc}
		if i == 0 {
			for _, gone := range []string{"gone-b", "gone-a"} {
				svcs = append(svcs, map[string]any{"name": gone, "app": "b13-up", "tier": "M3", "deployMode": "host", "artifactRefs": []string{artifact}})
				scripts = append(scripts, map[string]any{"name": "install-" + gone, "service": gone, "action": "install", "type": "shell", "path": "install.sh", "sha256": sampleproduct.Checksum(files["install.sh"])})
			}
		}
		rel := sampleproduct.WriteManifest(t, h.KitRoot, "b13-up/"+v, map[string]any{"formatVersion": 2, "product": "b13-up", "name": "混版缩容", "version": v, "services": svcs, "scripts": scripts,
			"artifactory": []map[string]any{{"id": artifact, "name": "app.txt", "type": "package", "path": "app.txt", "service_name": "web", "version": v, "size": len(files["app.txt"]), "checksum_sha256": sampleproduct.Checksum(files["app.txt"])}},
		}, files)
		var pv version.ProductVersion
		h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &pv)
		versions = append(versions, pv)
	}
	put := func(svc, host string, pv version.ProductVersion) {
		t.Helper()
		h.SeedInventory(t, site.LiveInventoryEntry{EnvID: h.EnvID, Product: pv.Product, ServiceName: svc, TargetKey: host, VersionID: pv.ID, Version: pv.Version, ArtifactDigest: version.ComputeServiceComponentDigests(pv)[svc].Combined})
	}
	put("web", hosts[0], versions[2])
	put("web", hosts[1], versions[0])
	if mixed {
		put("web", hosts[2], versions[1])
	}
	for _, svc := range []string{"gone-b", "gone-a"} {
		for _, host := range hosts[:2] {
			put(svc, host, versions[0])
		}
	}
	base := "/api/v1/environments/" + h.EnvID + "/site/"
	h.API(http.MethodPut, base+"plan", map[string]any{"product": "b13-up", "versionId": versions[2].ID, "bindings": []map[string]any{{"serviceName": "web", "hosts": hosts[:1], "replicas": 1}}}, http.StatusOK, nil)
	h.API(http.MethodPost, base+"prechecks", map[string]any{"versionId": versions[2].ID}, http.StatusCreated, nil)
	return h, versions, allow
}

func removalScript(t *testing.T, v version.ProductVersion) version.ScriptEntry {
	t.Helper()
	for _, sc := range v.Scripts {
		if sc.Name == "remove-"+v.Version && sc.Service == "web" && sc.Action == "uninstall" {
			return sc
		}
	}
	t.Fatalf("%s 缺少 web 的卸载脚本", v.Version)
	return version.ScriptEntry{}
}

func checkRemovalInputs(t *testing.T, h *sampleproduct.ClusterHarness, id string, expected map[string]version.ProductVersion) {
	t.Helper()
	r, err := h.Server.Execution.GetRun(t.Context(), h.EnvID, id)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, step := range r.Steps {
		var in struct {
			ServiceName, Action, ScriptName, ScriptDigest, VersionID, Version, FromVersion, ArtifactID, ArtifactDir string
			Hosts                                                                                                   []string
		}
		if err := json.Unmarshal(step.Input, &in); err != nil {
			t.Fatal(err)
		}
		if in.ServiceName != "web" {
			t.Errorf("unexpected dispatch for service %s on %v", in.ServiceName, in.Hosts)
		}
		if len(in.Hosts) != 1 {
			t.Errorf("mixed hosts in %s: %v", step.ExecutorType, in.Hosts)
			continue
		}
		host := in.Hosts[0]
		v := expected[host]
		if v.ID == "" {
			t.Errorf("unexpected host %s", host)
			continue
		}
		switch step.ExecutorType {
		case "sendArtifact":
			if in.VersionID != v.ID || in.Version != v.Version || in.ArtifactID != "pkg-"+v.Version {
				t.Errorf("%s wrong artifact %s/%s", host, in.Version, in.ArtifactID)
			}
		case "script":
			sc := removalScript(t, v)
			if in.ScriptName != sc.Name || in.ScriptDigest != sc.SHA256 || in.Action != "uninstall" || in.Version != v.Version || in.FromVersion != v.Version || !strings.HasSuffix(in.ArtifactDir, "/b13-up/"+v.Version+"/web") {
				t.Errorf("%s wrong uninstall %s version %s", host, in.ScriptName, in.Version)
			}
		default:
			t.Errorf("unexpected step %s", step.ExecutorType)
		}
		seen[host+step.ExecutorType]++
	}
	for host := range expected {
		if seen[host+"script"] != 1 || seen[host+"sendArtifact"] != 1 {
			t.Errorf("%s expected own artifact and script, got %v", host, seen)
		}
	}
}

func TestB13MixedVersionRemovalAndMissingServicesPostgres(t *testing.T) {
	h, pv, allow := setupRemoval(t, true)
	hosts := h.AgentNames()
	clearRegistration := func(v version.ProductVersion) {
		t.Helper()
		if _, err := h.DB.Exec(`DELETE FROM delivery_version_script_links WHERE environment_id=$1 AND version_id=$2`, h.EnvID, v.ID); err != nil {
			t.Fatal(err)
		}
	}
	checkRegistration := func(v version.ProductVersion) {
		t.Helper()
		var n int
		sc := removalScript(t, v)
		if err := h.DB.QueryRow(`SELECT count(*) FROM delivery_version_script_links WHERE environment_id=$1 AND version_id=$2 AND script_name=$3 AND sha256=$4`, h.EnvID, v.ID, sc.Name, sc.SHA256).Scan(&n); err != nil || n != 1 {
			t.Errorf("unregistered uninstall for %s: %d %v", v.Version, n, err)
		}
	}
	plan := makeRegressionPlan(t, h, pv[2], "mixed", workflow.ScenarioUpgrade)
	want := []string{"新版本已不包含：gone-a，需人工下线", "新版本已不包含：gone-b，需人工下线"}
	if !slices.Equal(plan.Warnings, want) || plan.ExecutableCount != 2 {
		t.Errorf("no selection: warnings %v, want %v, executable %d", plan.Warnings, want, plan.ExecutableCount)
	}
	// SceneConfirmStep saves all visible target services explicitly. Deleted
	// services are never selectable, but their notices must still be shown.
	base := "/api/v1/environments/" + h.EnvID + "/delivery/projects/" + plan.ProjectID
	h.API(http.MethodPatch, base, map[string]any{"selectedServices": []string{"web"}}, http.StatusOK, nil)
	clearRegistration(pv[0])
	clearRegistration(pv[1])
	s := h.Server.Workflows
	plan, err := s.GeneratePlan(t.Context(), h.EnvID, plan.ProjectID, workflow.ProjectPlanRequest{}, planOperator("initial-admin"))
	if err != nil {
		t.Fatal(err)
	}
	project, err := s.GetProject(t.Context(), h.EnvID, plan.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(project.SelectedServices, []string{"web"}) || !slices.Equal(plan.Warnings, want) || !slices.Equal(project.Warnings, want) {
		t.Errorf("selection=%v GeneratePlan=%v GetProject=%v want=%v", project.SelectedServices, plan.Warnings, project.Warnings, want)
	}
	checkStoredNotices(t, h, plan)
	// The missing-service notices have no resource spec. Reopening the
	// plan must not change its digest before confirmation and execution.
	if got := workflow.ComputePlanDigest(project.Product, project.Scenario, project.TargetVersionID, project.PlanItems); got != plan.PlanDigest {
		t.Error("persisted missing-service notices changed the plan digest")
	}
	if _, warnings, _ := workflow.SummarizePlanNotices(workflow.ScenarioUpgrade, append(slices.Clone(plan.Items), plan.Items...)); !slices.Equal(warnings, want) {
		t.Errorf("duplicate warnings %v", warnings)
	}
	for _, it := range plan.Items {
		if strings.HasPrefix(it.ServiceName, "gone-") && (!it.Warning || it.Action != workflow.ActionSkip) {
			t.Errorf("deleted service scheduled: %s %s", it.ServiceName, it.Action)
		}
	}
	expected := map[string]version.ProductVersion{hosts[1]: pv[0], hosts[2]: pv[1]}
	// Only the project target has a precheck. Neither removal source may be required.
	checkStartGate(t, h, plan.ProjectID, true)
	for host, v := range expected {
		it := findPlanItem(t, plan.Items, "web", host)
		if it.Action != workflow.ActionRemove || it.ToVersionID != v.ID || it.ScriptName != "remove-"+v.Version || it.ArtifactRef != "pkg-"+v.Version || it.ArtifactDigest != version.ComputeServiceComponentDigests(v)["web"].Combined {
			t.Errorf("wrong removal preview %s: %s %s %s", host, it.ToVersion, it.ScriptName, it.ArtifactRef)
		}
		checkRegistration(v)
		clearRegistration(v)
	}
	started := runRegressionAction(t, h, plan.ProjectID, "start", map[string]any{})
	for _, v := range expected {
		checkRegistration(v)
	}
	checkRemovalInputs(t, h, started.ExecutionRunID, expected)
	p := waitProjectSettled(t, h, plan.ProjectID, 30*time.Second)
	checkRemovalState(t, h, "web", hosts[1], "", 1)
	checkRemovalState(t, h, "web", hosts[2], pv[1].ID, 0)
	if p.Status != workflow.StatusFailed {
		t.Fatalf("1.1.0 uninstall must fail until retry, got %s", p.Status)
	}
	if !slices.Contains(p.AllowedActions, "retry") || projectStep(t, p.StepTree, "deploy_run").Status != workflow.StepStatusFailed {
		t.Error("a real uninstall failure must still allow retry and mark deployment failed")
	}
	setLiveVersion(t, h, "web", hosts[2], pv[0])
	for _, latest := range []bool{false, true} {
		rejectStaleAction(t, h, plan.ProjectID, "retry", map[string]any{"useLatestParams": latest})
	}
	setLiveVersion(t, h, "web", hosts[2], pv[1])
	clearRegistration(pv[1])
	if err := os.WriteFile(allow, []byte("ready"), 0600); err != nil {
		t.Fatal(err)
	}
	retry := runRegressionAction(t, h, plan.ProjectID, "retry", map[string]any{"useLatestParams": true})
	checkRegistration(pv[1])
	checkRemovalInputs(t, h, retry.ExecutionRunID, map[string]version.ProductVersion{hosts[2]: pv[1]})
	if p = waitProjectSettled(t, h, plan.ProjectID, 30*time.Second); p.Status != workflow.StatusPendingVerification {
		t.Fatalf("retry status=%s warnings=%v items=%v", p.Status, p.Warnings, p.PlanItems)
	}
	if !slices.Equal(p.Warnings, want) {
		t.Errorf("retry lost missing service warnings %v", p.Warnings)
	}
	checkRemovalState(t, h, "web", hosts[2], "", 1)
	checkRemovalState(t, h, "web", hosts[1], "", 1)
	checkRemovalState(t, h, "web", hosts[0], pv[2].ID, 0)
	for _, svc := range []string{"gone-a", "gone-b"} {
		for _, host := range hosts[:2] {
			checkRemovalState(t, h, svc, host, pv[0].ID, 0)
		}
	}
}

func TestB13StaleRemovalPostgres(t *testing.T) {
	h, pv, _ := setupRemoval(t, true)
	host := h.Agents[1].Name
	plan := makeRegressionPlan(t, h, pv[2], "stale", workflow.ScenarioUpgrade, "web")
	setLiveVersion(t, h, "web", host, pv[1])
	rejectStaleAction(t, h, plan.ProjectID, "start", map[string]any{})
	checkRemovalState(t, h, "web", host, pv[1].ID, 0)
}

func TestB13QueuedRemovalPostgres(t *testing.T) {
	h, pv, _ := setupRemoval(t, true)
	host := h.Agents[1].Name
	plan := makeRegressionPlan(t, h, pv[2], "queued", workflow.ScenarioUpgrade, "web")
	started := runRegressionAction(t, h, plan.ProjectID, "start", map[string]any{})
	setLiveVersion(t, h, "web", host, pv[2])
	p := waitProjectSettled(t, h, plan.ProjectID, 30*time.Second)
	if p.Status != workflow.StatusFailed {
		t.Errorf("expected queued stale removal to fail, got %s", p.Status)
	}
	run, err := h.Server.Execution.GetRun(t.Context(), h.EnvID, started.ExecutionRunID)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range run.Steps {
		for _, target := range step.Targets {
			if target.TargetKey == host && (target.ExternalRef != "" || target.Status == execution.StatusSucceeded) {
				t.Errorf("stale %s dispatched on %s: status=%s", step.ExecutorType, host, target.Status)
			}
		}
	}
	checkRemovalState(t, h, "web", host, pv[2].ID, 0)
}

func TestB13StaleConfirmationPostgres(t *testing.T) {
	h, pv, _ := setupRemoval(t, false)
	host := h.Agents[1].Name
	h.SeedInventory(t, site.LiveInventoryEntry{
		EnvID: h.EnvID, Product: pv[0].Product, ServiceName: "web", TargetKey: h.Agents[0].Name,
		VersionID: pv[0].ID, Version: pv[0].Version, ArtifactDigest: version.ComputeServiceComponentDigests(pv[0])["web"].Combined,
	})
	plan := makeRegressionPlan(t, h, pv[0], "manual-only", workflow.ScenarioUpgrade, "web")
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"projectId": plan.ProjectID, "versionId": pv[0].ID}, http.StatusCreated, nil)
	if plan.ExecutableCount != 1 || plan.SkippedCount != 1 {
		t.Fatal("expected just the manual removal and one unchanged host")
	}
	p := runRegressionAction(t, h, plan.ProjectID, "start", map[string]any{})
	item := findPlanItem(t, p.PlanItems, "web", host)
	if item.ExecutionStatus != workflow.ExecStatusPendingManualConfirm {
		t.Fatalf("manual item: %s", item.ExecutionStatus)
	}
	base := "/api/v1/environments/" + h.EnvID + "/delivery/projects/" + p.ID
	checkManual := func(detail workflow.Project) {
		t.Helper()
		if actions := findPlanItem(t, detail.PlanItems, "web", host).AllowedActions; !slices.Equal(actions, []string{"confirm-removed"}) {
			t.Errorf("missing manual confirmation in project: %v", actions)
		}
		if detail.Status != workflow.StatusRunning || detail.Summary == nil || detail.Summary.CanAccept ||
			detail.Summary.FailedItems != 0 || detail.Summary.UnconfirmedItems != 0 || !strings.Contains(detail.Summary.AcceptBlocker, "待人工确认") {
			t.Errorf("expected manual confirmation to block acceptance without a failure: %+v", detail.Summary)
		}
		for _, key := range []string{"execute", "deploy_run"} {
			step := projectStep(t, detail.StepTree, key)
			if step.Status != workflow.StepStatusActive || step.GateSatisfied || !strings.Contains(step.GateReason, "待人工确认") || strings.Contains(step.GateReason, "失败") {
				t.Errorf("%s should wait for manual confirmation: %s %s", key, step.Status, step.GateReason)
			}
		}
		for _, cmd := range []string{"retry", "skip", "waive", "start", "accept"} {
			if slices.Contains(detail.AllowedActions, cmd) {
				t.Errorf("manual-only project unexpectedly offers %s", cmd)
			}
		}
	}
	checkManual(p)
	var detail workflow.Project
	h.API(http.MethodGet, base, nil, http.StatusOK, &detail)
	checkManual(detail)
	for _, cmd := range []string{"accept", "retry"} {
		h.API(http.MethodPost, base+"/actions/"+cmd, map[string]any{}, http.StatusConflict, nil)
	}
	for _, cmd := range []string{"skip", "waive"} {
		h.API(http.MethodPost, base+"/actions/"+cmd, map[string]any{"planItemId": item.ID, "reason": "核对门控"}, http.StatusConflict, nil)
	}
	checkRemovalState(t, h, "web", host, pv[0].ID, 0)
	confirm := map[string]any{"planItemId": item.ID, "reason": "已完成手工下线"}
	setLiveVersion(t, h, "web", host, pv[1])
	rejectStaleAction(t, h, p.ID, "confirm-removed", confirm)
	checkRemovalState(t, h, "web", host, pv[1].ID, 0)
	got, err := h.Server.Workflows.GetProject(t.Context(), h.EnvID, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if item := findPlanItem(t, got.PlanItems, "web", host); item.ExecutionStatus != workflow.ExecStatusPendingManualConfirm || len(item.AllowedActions) != 0 {
		t.Errorf("wrong version still allows confirmation")
	}
	setLiveVersion(t, h, "web", host, pv[0])
	h.API(http.MethodPost, base+"/actions/confirm-removed", confirm, http.StatusOK, nil)
	var done workflow.Project
	h.API(http.MethodGet, base, nil, http.StatusOK, &done)
	if done.Status != workflow.StatusPendingAcceptance || !done.Summary.CanAccept || !slices.Contains(done.AllowedActions, "accept") ||
		slices.Contains(done.AllowedActions, "start") || !projectStep(t, done.StepTree, "deploy_run").GateSatisfied || !projectStep(t, done.StepTree, "execute").GateSatisfied {
		t.Errorf("unexpected project state after confirmation: %s %v %+v", done.Status, done.AllowedActions, done.Summary)
	}
	h.API(http.MethodPost, base+"/actions/accept", map[string]any{}, http.StatusOK, nil)
	checkRemovalState(t, h, "web", host, "", 1)
}

func projectStep(t *testing.T, steps []workflow.StepNode, key string) workflow.StepNode {
	t.Helper()
	for _, step := range steps {
		if step.Key == key {
			return step
		}
		for _, child := range step.Children {
			if child.Key == key {
				return child
			}
		}
	}
	t.Fatalf("missing step %s", key)
	return workflow.StepNode{}
}

func checkStartGate(t *testing.T, h *sampleproduct.ClusterHarness, id string, want bool) workflow.StepNode {
	t.Helper()
	var detail workflow.Project
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+id, nil, http.StatusOK, &detail)
	prepare := projectStep(t, detail.StepTree, "precheck")
	if prepare.GateSatisfied != want || slices.Contains(detail.AllowedActions, "start") != want {
		t.Errorf("expected prepare and start=%t, got gate=%t reason=%q actions=%v", want, prepare.GateSatisfied, prepare.GateReason, detail.AllowedActions)
	}
	return prepare
}

func checkNoStart(t *testing.T, h *sampleproduct.ClusterHarness, id string) {
	t.Helper()
	var clean bool
	err := h.DB.QueryRow(`SELECT status='planned' AND NOT plan_frozen AND execution_run_id='' AND param_snapshot_id=''
 AND NOT EXISTS (SELECT 1 FROM exec_runs WHERE source_ref=$1)
 AND NOT EXISTS (SELECT 1 FROM delivery_v2_param_snapshots WHERE project_id=$1)
 AND NOT EXISTS (SELECT 1 FROM delivery_v2_plan_items WHERE project_id=$1 AND (execution_id<>'' OR attempt_count<>0))
 FROM delivery_v2_projects WHERE id=$1`, id).Scan(&clean)
	if err != nil || !clean {
		t.Fatalf("rejected start changed project or created snapshot, run or attempt: %v", err)
	}
}

func TestB12RollbackPrecheckTargetsPostgres(t *testing.T) {
	h, pv, _ := setupRemoval(t, true)
	hosts := h.AgentNames()
	base := "/api/v1/environments/" + h.EnvID
	auto := version.ProductVersion{Product: pv[0].Product}
	update := func(query string, args ...any) {
		t.Helper()
		if _, err := h.DB.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	expire := func(id string) {
		update(`UPDATE delivery_precheck_runs SET created_at=now()-interval '25 hours' WHERE environment_id=$1 AND version_id=$2`, h.EnvID, id)
	}
	expire(pv[2].ID)
	// There is no previous version yet. Neither the expired current version nor a
	// lookup for the environment's latest precheck may block an all-skip plan.
	allSkip := makeRegressionPlan(t, h, auto, "nothing-to-roll-back", workflow.ScenarioRollback, "web")
	if allSkip.ExecutableCount != 0 || allSkip.SkippedCount != 3 {
		t.Fatalf("invalid all-skip fixture: %+v", allSkip.Items)
	}
	checkStartGate(t, h, allSkip.ProjectID, true)
	if p := runRegressionAction(t, h, allSkip.ProjectID, "start", map[string]any{}); p.Status != workflow.StatusPendingAcceptance || p.ExecutionRunID != "" {
		t.Fatal("all-skip rollback must finish without a kernel run")
	}
	var skipped workflow.AcceptanceReport
	h.API(http.MethodPost, base+"/delivery/projects/"+allSkip.ProjectID+"/actions/accept", map[string]any{}, http.StatusOK, &skipped)
	if skipped.VersionID != "" || skipped.Version != "" || skipped.ManifestDigest != "" || len(skipped.Snapshot.RollbackVersions) != 0 {
		t.Fatal("all-skip rollback must not claim a delivery version")
	}
	// The three instances now have prior versions 1.0, 1.0 and 1.1 in plan order.
	record := func(host string, v version.ProductVersion) {
		t.Helper()
		h.SeedInventory(t, site.LiveInventoryEntry{
			EnvID: h.EnvID, Product: v.Product, ServiceName: "web", TargetKey: host, VersionID: v.ID, Version: v.Version,
			ArtifactDigest: version.ComputeServiceComponentDigests(v)["web"].Combined,
		})
	}
	// One kernel step for two 1.0 targets and one for the 1.1 target.
	// The slower version must set the budget, independent of map order.
	update(`UPDATE delivery_version_services SET deploy_timeout_seconds=1800,
 failure_policy='{"batchSize":2,"maxConcurrency":2,"failureTolerancePercent":10}'
 WHERE version_id=$1 AND service_name='web'`, pv[0].ID)
	update(`UPDATE delivery_version_services SET deploy_timeout_seconds=3900,
 failure_policy='{"batchSize":1,"maxConcurrency":1,"failureTolerancePercent":20}'
 WHERE version_id=$1 AND service_name='web'`, pv[1].ID)
	record(hosts[0], pv[0])
	for _, host := range hosts {
		record(host, pv[2])
	}
	plan := makeRegressionPlan(t, h, auto, "mixed-rollback", workflow.ScenarioRollback, "web")
	precheck := func(v version.ProductVersion) {
		t.Helper()
		var run site.PrecheckRun
		h.API(http.MethodPost, base+"/site/prechecks", map[string]any{"projectId": plan.ProjectID, "versionId": v.ID}, http.StatusCreated, &run)
		var want, got []string
		for _, item := range plan.Items {
			if item.ToVersionID == v.ID && item.Action == workflow.ActionRollback {
				want = append(want, item.TargetKey)
			}
		}
		for _, it := range run.Items {
			if it.Category == "node_online" {
				got = append(got, it.TargetHost)
			}
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("precheck for %s reached %v, want rollback targets %v", v.Version, got, want)
		}
		if !run.GateSatisfied || run.VersionID != v.ID || !slices.Equal(run.Services, []string{"web"}) {
			t.Fatalf("precheck %s failed", v.Version)
		}
	}
	if len(plan.Items) != 3 || plan.ExecutableCount != 3 || plan.TargetVersionID != "" {
		t.Fatalf("expected three per-instance rollbacks, got %d", plan.ExecutableCount)
	}
	for i, v := range []version.ProductVersion{pv[0], pv[0], pv[1]} {
		if it := plan.Items[i]; it.Action != workflow.ActionRollback || it.ToVersionID != v.ID {
			t.Fatalf("unexpected rollback item %d: %+v", i, it)
		}
	}
	checkPolicies := func(source string, timeout int, policies []workflow.ServiceRolloutSummary) {
		t.Helper()
		if timeout != 5850 || len(policies) != 2 {
			t.Errorf("%s: timeout=%d separate version policies required: %+v", source, timeout, policies)
			return
		}
		for i, p := range policies {
			if p.ServiceName != "web" || p.Action != workflow.ActionRollback || p.ToVersionID != pv[i].ID || p.InstanceCount != 2-i || p.BatchSize != 2-i || p.MaxConcurrency != 2-i || p.FailureTolerancePercent != 10*(i+1) {
				t.Errorf("%s: wrong policy for version %d: %+v", source, i, p)
			}
		}
	}
	checkPolicies("plan", plan.SuggestedTimeoutSeconds, plan.RolloutPolicies)
	var detail workflow.Project
	h.API(http.MethodGet, base+"/delivery/projects/"+plan.ProjectID, nil, http.StatusOK, &detail)
	checkPolicies("detail", detail.SuggestedTimeoutSeconds, detail.RolloutPolicies)
	path := base + "/delivery/projects/" + plan.ProjectID + "/actions/start"
	reject := func(code string, versions ...version.ProductVersion) {
		t.Helper()
		step := checkStartGate(t, h, plan.ProjectID, false)
		var status struct {
			PrecheckPassed map[string]bool `json:"precheckPassed"`
		}
		h.API(http.MethodGet, base+"/delivery/projects/"+plan.ProjectID, nil, http.StatusOK, &status)
		want := map[string]bool{pv[0].ID: true, pv[1].ID: true}
		for _, v := range versions {
			want[v.ID] = false
		}
		if !maps.Equal(status.PrecheckPassed, want) {
			t.Errorf("%s project prechecks=%v want=%v", code, status.PrecheckPassed, want)
		}
		var result workflowGateResponse
		h.API(http.MethodPost, path, map[string]any{}, http.StatusUnprocessableEntity, &result)
		checkNoStart(t, h, plan.ProjectID)
		viols := result.Error.Details.Violations
		if len(viols) != len(versions) {
			t.Errorf("want %d distinct version failures, got %d", len(versions), len(viols))
			return
		}
		for i, v := range versions {
			if viols[i].Code != code || viols[i].Target != v.ID || !strings.Contains(viols[i].Message, v.Version) ||
				!strings.Contains(step.GateReason, viols[i].Message) || strings.Contains(step.GateReason, "b12-private-value") {
				t.Errorf("expected %s for %s at %d, got %s target=%q", code, v.Version, i, viols[i].Code, viols[i].Target)
			}
		}
		if (code == "precheck_expired" || code == "precheck_stale" || code == "params_unavailable") && result.Error.Code != code {
			t.Errorf("lost precheck error code %s", code)
		}
	}
	reject("PRECHECK_REQUIRED", pv[0], pv[1])
	// 现场只规划了首台主机。两个目标版本各有另一台待回滚主机暂时不可用。
	update(`UPDATE node_agents SET disabled_at=now() WHERE id IN ($1,$2)`, h.Agents[1].NodeID, h.Agents[2].NodeID)
	for _, v := range pv[:2] {
		var failed site.PrecheckRun
		h.API(http.MethodPost, base+"/site/prechecks", map[string]any{"projectId": plan.ProjectID, "versionId": v.ID}, http.StatusCreated, &failed)
		if failed.GateSatisfied {
			t.Fatal("offline node passed the precheck")
		}
	}
	reject("NODE_ONLINE", pv[0], pv[1])
	update(`UPDATE node_agents SET disabled_at=NULL,last_seen=now() WHERE id IN ($1,$2)`, h.Agents[1].NodeID, h.Agents[2].NodeID)
	update(`UPDATE delivery_precheck_runs SET environment_id='other' WHERE environment_id=$1 AND version_id=$2`, h.EnvID, pv[1].ID)
	h.API(http.MethodPut, base+"/site/plan", map[string]any{
		"product": auto.Product, "versionId": pv[1].ID,
		"bindings": []map[string]any{{"serviceName": "web", "hosts": []string{"future-node"}}},
	}, http.StatusOK, nil)
	precheck(pv[0])
	reject("PRECHECK_REQUIRED", pv[1])
	explicit := makeRegressionPlan(t, h, pv[0], "single-target", workflow.ScenarioRollback, "web")
	// 指定版本会多回滚一台实例，前一次只核对了两台。
	checkStartGate(t, h, explicit.ProjectID, false)
	// Waived, completed and non-executing items must not require the second version.
	lastID := plan.Items[2].ID
	for _, change := range []string{"waived=true", "execution_status='succeeded'", "execution_status='succeeded_with_warnings'", "execution_status='skipped'", "action='skip'", "action='check'"} {
		update("UPDATE delivery_v2_plan_items SET "+change+" WHERE id=$1", lastID)
		checkStartGate(t, h, plan.ProjectID, true)
		update(`UPDATE delivery_v2_plan_items SET waived=false, execution_status='pending', action='rollback' WHERE id=$1`, lastID)
	}
	precheck(pv[1])
	update(`UPDATE delivery_precheck_runs SET environment_id='other' WHERE environment_id=$1 AND version_id=$2`, h.EnvID, pv[1].ID)
	reject("PRECHECK_REQUIRED", pv[1])
	precheck(pv[1])
	expire(pv[0].ID)
	reject("precheck_expired", pv[0])
	h.API(http.MethodPut, base+"/site/plan", map[string]any{
		"product": pv[0].Product, "versionId": pv[0].ID,
		"parameters": []map[string]any{{"key": "B12_VALUE", "value": "b12-private-value", "sensitive": true}},
	}, http.StatusOK, nil)
	precheck(pv[0])
	reject("precheck_stale", pv[1])
	precheck(pv[1])
	checkStartGate(t, h, plan.ProjectID, true)

	// 两台主机回滚到同一版本。第二台记录的版本号也必须与目标编号匹配。
	update(`UPDATE delivery_v2_plan_items SET to_version='wrong-label' WHERE id=$1`, plan.Items[1].ID)
	checkStartGate(t, h, plan.ProjectID, false)
	h.API(http.MethodGet, base+"/delivery/projects/"+plan.ProjectID, nil, http.StatusOK, &detail)
	if !maps.Equal(detail.PrecheckPassed, map[string]bool{pv[0].ID: false, pv[1].ID: true}) {
		t.Errorf("inconsistent rollback target marked ready: %v", detail.PrecheckPassed)
	}
	update(`UPDATE delivery_v2_plan_items SET to_version=$2 WHERE id=$1`, plan.Items[1].ID, pv[0].Version)
	checkStartGate(t, h, plan.ProjectID, true)

	key := h.Server.Sites.CredentialKey
	h.Server.Sites.CredentialKey = strings.Repeat("ff", 32)
	reject("params_unavailable", pv[0], pv[1])
	h.Server.Sites.CredentialKey = key
	// 这次回滚只含主机服务。容器清单不参与门禁，证书状态属于本次预检输入。
	update(`ALTER TABLE delivery_k8s_manifest_revisions RENAME TO b12_missing_revisions`)
	checkStartGate(t, h, plan.ProjectID, true)
	update(`ALTER TABLE b12_missing_revisions RENAME TO delivery_k8s_manifest_revisions`)
	update(`ALTER TABLE config_certificates RENAME TO b12_missing_certificates`)
	reject("PRECHECK_DIGEST_ERROR", pv[0], pv[1])
	update(`ALTER TABLE b12_missing_certificates RENAME TO config_certificates`)
	update(`ALTER VIEW delivery_precheck_scopes RENAME TO b12_broken_prechecks`)
	reject("PRECHECK_ERROR", pv[0], pv[1])
	update(`ALTER VIEW b12_broken_prechecks RENAME TO delivery_precheck_scopes`)
	// Only the failed version needs the item table. A SQL error on the
	// first read must not turn the other valid version into a second error.
	update(`UPDATE delivery_precheck_runs SET gate_satisfied=false,status='failed',failed_count=1 WHERE environment_id=$1 AND version_id=$2`, h.EnvID, pv[0].ID)
	update(`ALTER TABLE delivery_precheck_items RENAME TO b12_broken_items`)
	reject("PRECHECK_ERROR", pv[0])
	update(`ALTER TABLE b12_broken_items RENAME TO delivery_precheck_items`)
	precheck(pv[0])
	checkStartGate(t, h, plan.ProjectID, true)
	update(`UPDATE delivery_v2_plan_items SET to_version_id='' WHERE id=$1`, lastID)
	if step := checkStartGate(t, h, plan.ProjectID, false); !strings.Contains(step.GateReason, "重新规划") {
		t.Error("missing target ID must require replanning")
	}
	var missing workflowGateResponse
	h.API(http.MethodPost, path, map[string]any{}, http.StatusUnprocessableEntity, &missing)
	if v := missing.Error.Details.Violations; len(v) != 1 || v[0].Gate != "precheck" || !strings.Contains(v[0].Message, "重新规划") {
		t.Fatal("missing target ID must fail closed, even when the version label matches")
	}
	checkNoStart(t, h, plan.ProjectID)
	update(`UPDATE delivery_v2_plan_items SET to_version_id=$1 WHERE id=$2`, pv[1].ID, lastID)

	// Replace the plan between the real precheck and the project row lock.
	// The logical digest is identical but the admitted plan item IDs changed.
	svc := h.Server.Workflows
	guard := svc.VerifyHosts
	svc.VerifyHosts = func(ctx context.Context, env string, hosts []string) error {
		if err := guard(ctx, env, hosts); err != nil {
			return err
		}
		_, err := svc.GeneratePlan(ctx, env, plan.ProjectID, workflow.ProjectPlanRequest{}, planOperator("initial-admin"))
		return err
	}
	h.API(http.MethodPost, path, map[string]any{}, http.StatusConflict, nil)
	svc.VerifyHosts = guard
	checkNoStart(t, h, plan.ProjectID)
	checkStartGate(t, h, plan.ProjectID, true)
	started := runRegressionAction(t, h, plan.ProjectID, "start", map[string]any{})
	if started.ExecutionRunID == "" || started.ParamSnapshotID == "" {
		t.Fatal("all targets passed but no execution or parameter snapshot was created")
	}
	checkPolicies("start", started.SuggestedTimeoutSeconds, started.RolloutPolicies)
	run, err := h.Server.Execution.GetRun(t.Context(), h.EnvID, started.ExecutionRunID)
	if err != nil {
		t.Fatal(err)
	}
	if run.Policy.OverallTimeoutSeconds != 5850 {
		t.Errorf("kernel timeout=%d want=5850", run.Policy.OverallTimeoutSeconds)
	}
	for i, v := range pv[:2] {
		idx := slices.IndexFunc(run.Steps, func(st execution.Step) bool { return st.StepKey == "svc:web:rollback:"+v.ID })
		if idx < 0 {
			t.Errorf("no script step for version %s", v.Version)
			continue
		}
		policy := run.Steps[idx].Policy
		if policy.BatchSize != 2-i || policy.MaxConcurrency != 2-i || policy.FailureTolerancePercent != 10*(i+1) {
			t.Errorf("kernel step for version %s used wrong policy: %+v", v.Version, policy)
		}
	}
	if p := waitProjectSettled(t, h, plan.ProjectID, 30*time.Second); p.Status != workflow.StatusPendingVerification {
		t.Fatalf("multi-version rollback failed: %s", p.Status)
	}
	for i, v := range []version.ProductVersion{pv[0], pv[0], pv[1]} {
		checkRemovalState(t, h, "web", hosts[i], v.ID, 0)
	}
	verifyAndWaitSettled(t, h, plan.ProjectID, 30*time.Second)
	projectPath := base + "/delivery/projects/" + plan.ProjectID
	// Only the health check failed on the sole instance of the second version.
	// Its successful rollback still needs the receipt, artifacts and export.
	reviewed := ""
	if err := h.DB.QueryRow("SELECT id FROM delivery_v2_plan_items WHERE project_id=$1 AND target_key=$2", plan.ProjectID, hosts[2]).Scan(&reviewed); err != nil {
		t.Fatal(err)
	}
	update("UPDATE delivery_v2_plan_items SET check_status='failed' WHERE id=$1", reviewed)
	var decision workflow.Project
	h.API(http.MethodPost, projectPath+"/actions/waive", map[string]any{"planItemId": reviewed, "reason": "仅豁免健康检查"}, http.StatusOK, &decision)
	if decision.Summary == nil || decision.Summary.SucceededItems != 3 || decision.Summary.WaivedItems != 0 || !decision.Summary.CanAccept || len(decision.Waivers) != 1 {
		t.Errorf("check waiver changed the execution summary: %+v", decision.Summary)
	}
	rejectAcceptance := func() {
		t.Helper()
		h.API(http.MethodPost, projectPath+"/actions/accept", map[string]any{}, http.StatusUnprocessableEntity, nil)
		var clean bool
		if err := h.DB.QueryRow(`SELECT status='pending_acceptance' AND NOT EXISTS
 (SELECT 1 FROM delivery_acceptance_reports WHERE project_id=$1) FROM delivery_v2_projects WHERE id=$1`, plan.ProjectID).Scan(&clean); err != nil || !clean {
			t.Fatalf("invalid rollback accepted: %v", err)
		}
	}
	update(`UPDATE delivery_product_versions SET product='other' WHERE id=$1`, pv[1].ID)
	rejectAcceptance()
	update(`UPDATE delivery_product_versions SET product=$2 WHERE id=$1`, pv[1].ID, auto.Product)
	update(`UPDATE delivery_product_versions SET manifest_sha256='' WHERE id=$1`, pv[1].ID)
	rejectAcceptance()
	update(`UPDATE delivery_product_versions SET manifest_sha256=$2 WHERE id=$1`, pv[1].ID, pv[1].ManifestSHA256)
	update(`UPDATE delivery_version_artifacts SET artifact_id='wrong' WHERE version_id=$1`, pv[1].ID)
	rejectAcceptance()
	update(`UPDATE delivery_version_artifacts SET artifact_id=$2 WHERE version_id=$1`, pv[1].ID, pv[1].Artifacts[0].ID)
	update(`UPDATE delivery_v2_plan_items SET to_version_id=$2 WHERE project_id=$1 AND target_key=$3`, plan.ProjectID, pv[2].ID, hosts[2])
	rejectAcceptance()
	update(`UPDATE delivery_v2_plan_items SET to_version_id=$2 WHERE project_id=$1 AND target_key=$3`, plan.ProjectID, pv[1].ID, hosts[2])
	update(`UPDATE exec_runs SET source_ref='other' WHERE id=$1`, started.ExecutionRunID)
	rejectAcceptance()
	update(`UPDATE exec_runs SET source_ref=$2 WHERE id=$1`, started.ExecutionRunID, plan.ProjectID)
	// One missing or mismatched receipt invalidates the entire batch.
	stepID := findPlanItem(t, decision.PlanItems, "web", hosts[2]).ExecutionStepID
	t.Run("receipt being updated", func(t *testing.T) {
		writer, err := h.DB.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer writer.Rollback()
		if _, err := writer.ExecContext(t.Context(), "SELECT id FROM exec_steps WHERE id=$1 FOR UPDATE", stepID); err != nil {
			t.Fatal(err)
		}
		h.API(http.MethodPost, projectPath+"/actions/accept", map[string]any{}, http.StatusConflict, nil)
	})
	update(`UPDATE exec_targets SET status='failed' WHERE step_id=$1 AND target_key=$2`, stepID, hosts[2])
	rejectAcceptance()
	update(`UPDATE exec_targets SET status='succeeded',target_kind='container' WHERE step_id=$1 AND target_key=$2`, stepID, hosts[2])
	rejectAcceptance()
	update(`UPDATE exec_targets SET target_kind='host' WHERE step_id=$1 AND target_key=$2`, stepID, hosts[2])
	update(`UPDATE exec_steps SET input_json=jsonb_set(input_json,'{versionId}',to_jsonb($2::text)) WHERE id=$1`, stepID, pv[0].ID)
	rejectAcceptance()
	update(`UPDATE exec_steps SET input_json=jsonb_set(input_json,'{versionId}',to_jsonb($2::text)) WHERE id=$1`, stepID, pv[1].ID)
	var report workflow.AcceptanceReport
	h.API(http.MethodPost, projectPath+"/actions/accept", map[string]any{}, http.StatusOK, &report)
	if report.Version != "1.0.0, 1.1.0" || report.VersionID != "" || report.ManifestDigest != "" || len(report.Snapshot.Artifacts) != 2 {
		t.Errorf("invalid mixed rollback summary: version=%q, id=%q, manifest=%q, artifacts=%d", report.Version, report.VersionID, report.ManifestDigest, len(report.Snapshot.Artifacts))
	}
	expire(pv[0].ID)
	update(`UPDATE delivery_product_versions SET version='changed', manifest_sha256='' WHERE id=$1`, pv[1].ID)
	update(`UPDATE delivery_site_param_values SET value_text='sealed:invalid' WHERE environment_id=$1`, h.EnvID)
	var again workflow.AcceptanceReport
	h.API(http.MethodPost, projectPath+"/actions/accept", map[string]any{}, http.StatusOK, &again)
	if again.ID != report.ID || again.ReportDigest != report.ReportDigest || again.Version != report.Version {
		t.Fatal("repeated acceptance changed historical evidence")
	}
	var history workflow.Project
	h.API(http.MethodGet, projectPath, nil, http.StatusOK, &history)
	for _, key := range []string{"scene_confirm", "precheck", "execute", "deploy_run", "verify", "accept"} {
		step := projectStep(t, history.StepTree, key)
		if step.Status != workflow.StepStatusDone || !step.GateSatisfied || step.GateReason != "" {
			t.Errorf("accepted history regressed at %s", key)
		}
	}
	checkRollbackReport(t, h, report, "b12-private-value", pv[0], pv[1])
}

// Match a failed non-host step to its frozen plan before even querying
// whether it can be retried. A new snapshot cannot repair a lost binding.
func TestDeliveryRetryDispatchInputsPostgres(t *testing.T) {
	for _, kind := range []string{"container", "database"} {
		t.Run(kind, func(t *testing.T) {
			var h *sampleproduct.ClusterHarness
			var projectID string
			var changes []string
			if kind == "container" {
				var p workflow.Project
				h, _, _, p = admittedContainerPlan(t)
				projectID = p.ID
				changes = []string{"manifestRevisionId", "expectedRenderDigest", "namespace", "versionId", "paramSnapshotId"}
			} else {
				env, _, pv := setupRollbackChain(t)
				h = env
				plan := makeRegressionPlan(t, h, pv[0], "retry-binding", workflow.ScenarioRollback, "db-ok")
				runRollbackPrechecks(t, h, plan.ProjectID)
				projectID = plan.ProjectID
				changes = []string{"versionId", "sqlFile", "rollbackChain", "connection", "paramSnapshotId"}
			}
			first := runRegressionAction(t, h, projectID, "start", map[string]any{})
			if len(first.PlanItems) != 1 || first.PlanItems[0].TargetKind != kind {
				t.Fatal("expected a single matching step")
			}
			failRollingAttempt(t, h, first)
			stepID := first.PlanItems[0].ExecutionStepID
			var original string
			if err := h.DB.QueryRowContext(t.Context(), "SELECT input_json FROM exec_steps WHERE id=$1", stepID).Scan(&original); err != nil {
				t.Fatal(err)
			}
			for _, field := range changes {
				if field == "rollbackChain" {
					// The same two valid hops in the wrong order are not the same action.
					planExec(t, h.DB, `UPDATE exec_steps SET input_json=jsonb_set($1::jsonb,'{rollbackChain}',
 jsonb_build_array($1::jsonb->'rollbackChain'->1,$1::jsonb->'rollbackChain'->0)) WHERE id=$2`, original, stepID)
				} else {
					planExec(t, h.DB, `UPDATE exec_steps SET input_json=jsonb_set($1::jsonb,ARRAY[$2::text],'"different"'::jsonb) WHERE id=$3`, original, field, stepID)
				}
				before := planState(t, h)
				for _, latest := range []bool{false, true} {
					response := h.DoRaw("POST", snapshotPath(h)+"/delivery/projects/"+projectID+"/actions/retry", map[string]any{"useLatestParams": latest}, nil)
					var result workflowGateResponse
					err := json.NewDecoder(response.Body).Decode(&result)
					response.Body.Close()
					if response.StatusCode != 409 || err != nil || len(result.Error.Details.Violations) != 1 ||
						result.Error.Details.Violations[0].Code != "retry_requires_reconciliation" || before != planState(t, h) {
						t.Fatalf("different %s, latest=%t: status=%d changed=%t", field, latest, response.StatusCode, before != planState(t, h))
					}
				}
			}
			planExec(t, h.DB, "UPDATE exec_steps SET input_json=$1::jsonb WHERE id=$2", original, stepID)
			next := runRegressionAction(t, h, projectID, "retry", map[string]any{})
			if next.ExecutionRunID != first.ExecutionRunID || len(next.PlanItems) != 1 || next.PlanItems[0].AttemptCount != 2 {
				t.Fatal("unchanged step was not retried in place")
			}
		})
	}
}

func sqlFixtureConnections() []version.ConnectionSpec {
	return []version.ConnectionSpec{{Name: "test", URLParam: "DB_JDBC_URL", UserParam: "DB_USERNAME", PasswordParam: "DB_PASSWORD"}}
}

func TestProjectBoundRollbackPrecheckPostgres(t *testing.T) {
	f := newPlanRegistry(t, false)
	h := f.h
	f.plan(t)
	f.stageAdmission(t)
	base := "/api/v1/environments/" + h.EnvID + "/delivery/projects"
	versionID := f.versions[0].ID
	latest := func(id string) (site.PrecheckRun, error) {
		return h.Server.Sites.GetLatestProjectPrecheck(t.Context(), h.EnvID, versionID, id)
	}
	check, err := latest(f.project.ID)
	if err != nil || !check.GateSatisfied {
		t.Fatal("rollback did not receive its own check", err)
	}
	var other workflow.Project
	h.API("POST", base, map[string]any{"name": "other", "product": f.project.Product, "scenario": "rollback", "targetVersionId": versionID}, 201, &other)
	if _, err := latest(other.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Errorf("second rollback reused the first project's check: %v", err)
	}
	if _, issues := h.Server.Sites.CheckServicesPrecheckGate(t.Context(), h.EnvID, versionID, []string{"lab"}); len(issues) != 1 || issues[0].Code != "PRECHECK_REQUIRED" {
		t.Errorf("rollback affected ordinary deployment: %v", issues)
	}
	planExec(t, h.DB, `INSERT INTO delivery_precheck_runs(id,environment_id,product,version_id,created_at)
 VALUES('ordinary-failure',$1,$2,$3,now()+interval '1 minute')`, h.EnvID, f.project.Product, versionID)
	if got, err := latest(f.project.ID); err != nil || got.ID != check.ID {
		t.Errorf("ordinary check replaced rollback: %q %v", got.ID, err)
	}
	var page workflow.DeliveryProjectPage
	h.API("GET", base+"?precheckId="+check.ID, nil, 200, &page)
	if len(page.Items) != 1 || page.Items[0].ID != f.project.ID {
		t.Errorf("expected only the original rollback in precheck selector, got %d", len(page.Items))
	}
	h.API("POST", f.path+"/actions/start", map[string]any{}, 202, nil)
}
