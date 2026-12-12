package workflow_test

import (
	"context"
	"net/http"
	"os"
	"testing"
	"time"

	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

// TestB16DeleteKitRootAfterImportDeployAndRollbackPostgres verifies B16 test #3:
// Once product versions are imported into the immutable version store (delivery_version_files +
// software.package_root), completely deleting h.KitRoot does NOT break deploy, upgrade, or DB rollback.
func TestB16DeleteKitRootAfterImportDeployAndRollbackPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name
	jdbcURL, pgUser, pgPass, pgSchema := h.PGTargetSchema()

	art100 := "b16-kit-free-1.0.0\n"
	art110 := "b16-kit-free-1.1.0\n"
	sc := "#!/bin/sh\nset -eu\ntest -f \"$HIOPS_ARTIFACT_DIR/app.conf\"\necho deployed-$HIOPS_VERSION\n"
	sql100 := "CREATE TABLE IF NOT EXISTS b16_kitfree (id int PRIMARY KEY, ver text NOT NULL);\nINSERT INTO b16_kitfree(id, ver) VALUES(1, '1.0.0') ON CONFLICT DO NOTHING;\n"
	sql110 := "INSERT INTO b16_kitfree(id, ver) VALUES(2, '1.1.0') ON CONFLICT DO NOTHING;\n"
	sql110RB := "DELETE FROM b16_kitfree WHERE id = 2;\n"

	rel100 := writeManifestFixture(t, h.KitRoot, "b16kf/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b16-kitfree",
		"name":          "删除齐套目录测试",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a-app", "type": "package", "name": "app.conf", "service_name": "app-svc", "version": "1.0.0", "path": "/app.conf", "checksum_sha256": sha256Hex(art100), "size": len(art100)},
		},
		"services": []map[string]any{
			{"name": "db-svc", "app": "b16-kitfree", "tier": "M1", "deployMode": "template", "sqlFile": "/init.sql", "sqlVersion": "kf-1.0.0", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			{"name": "app-svc", "app": "b16-kitfree", "tier": "M2", "deployMode": "release", "artifactRefs": []string{"a-app"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120},
		},
		"scripts": []map[string]any{
			{"name": "kf-install", "service": "app-svc", "action": "install", "type": "shell", "path": "/run.sh", "sha256": sha256Hex(sc)},
		},
	}, map[string]string{"/app.conf": art100, "/init.sql": sql100, "/run.sh": sc})

	rel110 := writeManifestFixture(t, h.KitRoot, "b16kf/1.1.0", map[string]any{
		"formatVersion": 2,
		"product":       "b16-kitfree",
		"name":          "删除齐套目录测试",
		"version":       "1.1.0",
		"artifactory": []map[string]any{
			{"id": "a-app", "type": "package", "name": "app.conf", "service_name": "app-svc", "version": "1.1.0", "path": "/app.conf", "checksum_sha256": sha256Hex(art110), "size": len(art110)},
		},
		"services": []map[string]any{
			{"name": "db-svc", "app": "b16-kitfree", "tier": "M1", "deployMode": "template", "sqlFile": "/upg.sql", "sqlRollbackFile": "/rb.sql", "sqlVersion": "kf-1.1.0", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			{"name": "app-svc", "app": "b16-kitfree", "tier": "M2", "deployMode": "release", "artifactRefs": []string{"a-app"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120},
		},
		"scripts": []map[string]any{
			{"name": "kf-install", "service": "app-svc", "action": "install", "type": "shell", "path": "/run.sh", "sha256": sha256Hex(sc)},
		},
	}, map[string]string{"/app.conf": art110, "/upg.sql": sql110, "/rb.sql": sql110RB, "/run.sh": sc})

	var v100, v110 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel100}, http.StatusCreated, &v100)
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel110}, http.StatusCreated, &v110)

	// Delete the entire kit source directory AFTER import!
	if err := os.RemoveAll(h.KitRoot); err != nil {
		t.Fatalf("remove kit root: %v", err)
	}

	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b16-kitfree", "versionId": v100.ID,
		"bindings": []map[string]any{
			{"serviceName": "app-svc", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1},
		},
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": jdbcURL},
			{"key": "DB_USERNAME", "scope": "environment", "value": pgUser},
			{"key": "DB_PASSWORD", "scope": "environment", "value": pgPass, "sensitive": true},
		},
	}, http.StatusOK, nil)

	// 1. Deploy 1.0.0 without KitRoot!
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v100.ID}, http.StatusCreated, nil)
	var pDeploy workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b16-deploy-1.0.0", "product": "b16-kitfree", "scenario": workflow.ScenarioDeploy, "targetVersionId": v100.ID,
	}, http.StatusCreated, &pDeploy)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pDeploy.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pDeploy.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	if s := waitProjectSettled(t, h, pDeploy.ID, 30*time.Second); s.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("deploy 1.0.0 after KitRoot deletion failed: %+v", s.PlanItems)
	}

	// 2. Upgrade to 1.1.0 without KitRoot!
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v110.ID}, http.StatusCreated, nil)
	var pUpg workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b16-upgrade-1.1.0", "product": "b16-kitfree", "scenario": workflow.ScenarioUpgrade, "targetVersionId": v110.ID,
	}, http.StatusCreated, &pUpg)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pUpg.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pUpg.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	if s := waitProjectSettled(t, h, pUpg.ID, 30*time.Second); s.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("upgrade 1.1.0 after KitRoot deletion failed: %+v", s.PlanItems)
	}
	var cnt int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM "`+pgSchema+`".b16_kitfree`).Scan(&cnt); err != nil || cnt != 2 {
		t.Fatalf("expected 2 rows in b16_kitfree after upgrade, got %d err=%v", cnt, err)
	}

	// 3. Rollback to 1.0.0 without KitRoot (runs sqlRollbackFile from delivery_version_files)!
	var pRB workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b16-rollback", "product": "b16-kitfree", "scenario": workflow.ScenarioRollback,
	}, http.StatusCreated, &pRB)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pRB.ID+"/actions/plan", map[string]any{}, http.StatusOK, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pRB.ID+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	if s := waitProjectSettled(t, h, pRB.ID, 30*time.Second); s.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("rollback after KitRoot deletion failed: %+v", s.PlanItems)
	}
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM "`+pgSchema+`".b16_kitfree`).Scan(&cnt); err != nil || cnt != 1 {
		t.Fatalf("expected 1 row in b16_kitfree after DB rollback, got %d err=%v", cnt, err)
	}
}
