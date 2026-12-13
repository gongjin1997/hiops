package workflow_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/httpx"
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

// TestB14ContentDigestDiffSQLAndContainerPostgres verifies B14:
// Two versions modifying ONLY the content of the SQL file (same path & same sqlVersion)
// and ONLY the content of the container manifest (same path):
//  1. DiffVersions reports category "SQL 内容" and "容器清单" with old/new SHA-256 digests;
//  2. Patch upgrade plan marks the database service action="upgrade" with diffCategories=["SQL 内容"],
//     marks container service action="upgrade" with diffCategories=["容器清单"],
//     and skips an untouched service!
func TestB14ContentDigestDiffSQLAndContainerPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	h.AllowLocalOutbound()
	base := "/api/v1/environments/" + h.EnvID
	cluster := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/version" || r.Header.Get("Authorization") != "Bearer b14-fixture" {
			t.Errorf("unexpected Kubernetes request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(`{"major":"1","minor":"30"}`))
	}))
	defer cluster.Close()
	h.API(http.MethodPut, base+"/integrations/k8s_cluster", map[string]any{
		"enabled":     true,
		"config":      map[string]any{"apiServer": cluster.URL, "namespace": "b14"},
		"credentials": map[string]any{"bearerToken": "b14-fixture"},
	}, http.StatusOK, nil)
	h.API(http.MethodPost, base+"/integrations/k8s_cluster/test", map[string]any{}, http.StatusOK, nil)
	nodeName := h.Agents[0].Name
	jdbcURL, pgUser, pgPass, _ := h.PGTargetSchema()

	art := "b14-unchanged-art\n"
	sc := "#!/bin/sh\nset -eu\necho ok\n"
	sqlV1 := "CREATE TABLE IF NOT EXISTS b14_tbl (id int PRIMARY KEY);\n"
	sqlV2 := "CREATE TABLE IF NOT EXISTS b14_tbl (id int PRIMARY KEY, note text);\n" // same path & same sqlVersion!
	// The change must survive rendering, which sets replicas from the site plan.
	k8sV1 := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: web
spec:
  selector:
    matchLabels: {app: web}
  template:
    metadata:
      labels: {app: web}
      annotations: {banner: "old"}
    spec:
      containers:
        - name: web
          image: registry.invalid/web:1.0.0
`
	k8sV2 := strings.Replace(k8sV1, `banner: "old"`, `banner: "new"`, 1)

	mkVer := func(ver, sqlBody, k8sBody string) string {
		return writeManifestFixture(t, h.KitRoot, "b14/"+ver, map[string]any{
			"formatVersion": 2,
			"product":       "b14-prod",
			"name":          "内容摘要差异测试",
			"version":       ver,
			"artifactory": []map[string]any{
				{"id": "a-stay", "type": "package", "name": "stay.conf", "service_name": "svc-stay", "version": "1.0.0", "path": "/stay.conf", "checksum_sha256": sha256Hex(art), "size": len(art)},
			},
			"services": []map[string]any{
				{"name": "db-svc", "app": "b14-prod", "tier": "M1", "deployMode": "template", "sqlFile": "/db/init.sql", "sqlVersion": "same-v1", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
				{"name": "svc-stay", "app": "b14-prod", "tier": "M2", "deployMode": "release", "artifactRefs": []string{"a-stay"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120},
				{"name": "web-k8s", "app": "b14-prod", "tier": "M3", "deployMode": "container", "containerManifest": "/k8s/web.yaml", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			},
			"scripts": []map[string]any{
				{"name": "b14-stay-inst", "service": "svc-stay", "action": "install", "type": "shell", "path": "/run.sh", "sha256": sha256Hex(sc)},
			},
		}, map[string]string{
			"/stay.conf":    art,
			"/db/init.sql":  sqlBody,
			"/k8s/web.yaml": k8sBody,
			"/run.sh":       sc,
		})
	}

	var v1, v2 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": mkVer("1.0.0", sqlV1, k8sV1)}, http.StatusCreated, &v1)
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": mkVer("1.0.1", sqlV2, k8sV2)}, http.StatusCreated, &v2)

	// 1. Verify DiffVersions detects SQL content & container manifest changes with exact old/new digests.
	var diff version.VersionDiff
	h.API(http.MethodGet, "/api/v1/system/product-versions/diff?from="+v1.ID+"&to="+v2.ID, nil, http.StatusOK, &diff)
	diffBySvc := map[string]version.ServiceDiffItem{}
	for _, sd := range diff.Services {
		diffBySvc[sd.ServiceName] = sd
	}
	if dbDiff := diffBySvc["db-svc"]; dbDiff.Action != "changed" || !slices.Equal(dbDiff.Categories, []string{"SQL 内容"}) {
		t.Fatalf("expected db-svc changed with category 'SQL 内容', got %+v", dbDiff)
	} else if len(dbDiff.Changes) != 1 || dbDiff.Changes[0].Category != "SQL 内容" || dbDiff.Changes[0].FromDigest != sha256Hex(sqlV1) || dbDiff.Changes[0].ToDigest != sha256Hex(sqlV2) {
		t.Fatalf("expected db-svc old/new SQL digests (%s -> %s), got %+v", sha256Hex(sqlV1), sha256Hex(sqlV2), dbDiff.Changes)
	}
	if k8sDiff := diffBySvc["web-k8s"]; k8sDiff.Action != "changed" || !slices.Equal(k8sDiff.Categories, []string{"容器清单"}) {
		t.Fatalf("expected web-k8s changed with category '容器清单', got %+v", k8sDiff)
	} else if len(k8sDiff.Changes) != 1 || k8sDiff.Changes[0].Category != "容器清单" || k8sDiff.Changes[0].FromDigest != sha256Hex(k8sV1) || k8sDiff.Changes[0].ToDigest != sha256Hex(k8sV2) {
		t.Fatalf("expected web-k8s old/new manifest digests, got %+v", k8sDiff.Changes)
	}
	if stayDiff := diffBySvc["svc-stay"]; stayDiff.Action != "unchanged" || len(stayDiff.Categories) != 0 || len(stayDiff.Changes) != 0 {
		t.Fatalf("expected svc-stay unchanged, got %+v", stayDiff)
	}

	// 2. Seed live inventory at v1.0.0 and generate patch upgrade plan to v1.0.1.
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b14-prod", "versionId": v1.ID,
		"bindings": []map[string]any{
			{"serviceName": "svc-stay", "targetEnvironment": "staging", "hosts": []string{nodeName}, "replicas": 1},
		},
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": jdbcURL},
			{"key": "DB_USERNAME", "scope": "environment", "value": pgUser},
			{"key": "DB_PASSWORD", "scope": "environment", "value": pgPass, "sensitive": true},
		},
	}, http.StatusOK, nil)
	v1Digests := version.ComputeServiceComponentDigests(v1)
	for _, row := range []struct {
		svc, key, kind string
	}{
		{"db-svc", "database:db-svc", "host"},
		{"svc-stay", nodeName, "host"},
		{"web-k8s", "container:web-k8s", "container"},
	} {
		if _, err := h.DB.Exec(`INSERT INTO delivery_live_inventory(
 env_id, service_name, target_key, target_kind, product, version_id, version, artifact_digest, source_status
) VALUES($1,$2,$3,$4,'b14-prod',$5,'1.0.0',$6,'verified')`,
			h.EnvID, row.svc, row.key, row.kind, v1.ID, v1Digests[row.svc].Combined); err != nil {
			t.Fatal(err)
		}
	}

	var pUpg workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b14-patch-upgrade", "product": "b14-prod", "scenario": workflow.ScenarioUpgrade, "targetVersionId": v2.ID,
	}, http.StatusCreated, &pUpg)
	planPath := base + "/delivery/projects/" + pUpg.ID + "/actions/plan"
	rejectPlan := func(code string) {
		t.Helper()
		var result workflowGateResponse
		h.API(http.MethodPost, planPath, map[string]any{}, http.StatusUnprocessableEntity, &result)
		v := result.Error.Details.Violations
		if result.Error.Code != httpx.ErrCodeGateUnsatisfied || len(v) != 1 || v[0].Gate != "k8s_manifest" || v[0].Code != code || v[0].Target != "web-k8s" {
			t.Fatalf("expected web-k8s manifest rejection %s, got %+v", code, result)
		}
		var unchanged bool
		if err := h.DB.QueryRow(`SELECT status='draft' AND plan_digest='' AND NOT plan_frozen
 AND NOT EXISTS (SELECT 1 FROM delivery_v2_plan_items WHERE project_id=$1)
 FROM delivery_v2_projects WHERE id=$1`, pUpg.ID).Scan(&unchanged); err != nil || !unchanged {
			t.Fatalf("plan persisted after rejection %s, err=%v", code, err)
		}
	}
	rejectPlan("K8S_MANIFEST_REVISION_MISSING")

	// Binding the service proposes the target version's stored manifest. Only adoption activates it.
	h.API(http.MethodPut, base+"/site/plan", map[string]any{
		"product": "b14-prod", "versionId": v2.ID,
		"bindings": []map[string]any{{"serviceName": "web-k8s", "replicas": 1}},
	}, http.StatusOK, nil)
	revisionsPath := base + "/k8s/manifests/web-k8s/revisions"
	var revisions struct{ Items []k8s.ManifestRevision }
	h.API(http.MethodGet, revisionsPath, nil, http.StatusOK, &revisions)
	if len(revisions.Items) != 1 {
		t.Fatalf("expected one proposal, got %d", len(revisions.Items))
	}
	proposal := revisions.Items[0]
	if proposal.ID == "" || proposal.Status != k8s.RevisionStatusPending || proposal.SourceVersionID != v2.ID ||
		proposal.EnvID != h.EnvID || proposal.ServiceName != "web-k8s" || proposal.ContentSHA256 != sha256Hex(k8sV2) {
		t.Fatal("expected the pending web-k8s revision from the 1.0.1 version store")
	}
	rejectPlan("K8S_MANIFEST_PROPOSAL_PENDING")
	var adopted k8s.ManifestRevision
	h.API(http.MethodPost, revisionsPath+"/"+proposal.ID+"/adopt", map[string]any{}, http.StatusOK, &adopted)
	if adopted.Status != k8s.RevisionStatusActive || adopted.ID != proposal.ID || adopted.Content != k8sV2 {
		t.Fatal("the target version's manifest was not activated")
	}
	var pre site.PrecheckRun
	h.API(http.MethodPost, base+"/site/prechecks", map[string]any{"versionId": v2.ID}, http.StatusCreated, &pre)
	if !pre.GateSatisfied {
		t.Fatalf("expected passing precheck after adoption, got %d failed checks", pre.FailedCount)
	}
	var plan workflow.DeliveryPlan
	h.API(http.MethodPost, planPath, map[string]any{}, http.StatusOK, &plan)

	if len(plan.Items) != 3 || plan.ExecutableCount != 2 || plan.SkippedCount != 1 {
		t.Fatalf("expected 2 upgrades and 1 skip, got %d executable and %d skipped", plan.ExecutableCount, plan.SkippedCount)
	}
	itemBySvc := map[string]workflow.PlanItem{}
	for _, it := range plan.Items {
		itemBySvc[it.ServiceName] = it
	}
	if dbIt := itemBySvc["db-svc"]; dbIt.Action != workflow.ActionUpgrade || !slices.Equal(dbIt.DiffCategories, []string{"SQL 内容"}) {
		t.Fatalf("B14: expected db-svc action=upgrade with diffCategories=[SQL 内容], got action=%s cats=%v reason=%q", dbIt.Action, dbIt.DiffCategories, dbIt.Reason)
	}
	if k8sIt := itemBySvc["web-k8s"]; k8sIt.Action != workflow.ActionUpgrade || !slices.Equal(k8sIt.DiffCategories, []string{"容器清单"}) {
		t.Fatalf("B14: expected web-k8s action=upgrade with diffCategories=[容器清单], got action=%s cats=%v reason=%q", k8sIt.Action, k8sIt.DiffCategories, k8sIt.Reason)
	} else if k8sIt.ManifestRevisionID != adopted.ID || k8sIt.RenderDigest == "" || k8sIt.ArtifactDigest != k8sIt.RenderDigest {
		t.Fatal("expected web-k8s plan to bind the adopted revision and rendered content digest")
	}
	if stayIt := itemBySvc["svc-stay"]; stayIt.Action != workflow.ActionSkip || len(stayIt.DiffCategories) != 0 {
		t.Fatalf("B14: expected svc-stay action=skip, got %s", stayIt.Action)
	}
}
