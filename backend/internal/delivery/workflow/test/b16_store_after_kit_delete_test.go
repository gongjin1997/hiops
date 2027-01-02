package workflow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/iam"
	"hiops/internal/openapi"
	"hiops/internal/testkit/sampleproduct"
)

// TestB16DeleteKitRootAfterImportDeployAndRollbackPostgres verifies B16 test #3:
// Once product versions are imported into the immutable version store, completely deleting h.KitRoot does NOT break deploy, upgrade, or DB rollback.
func TestB16DeleteKitRootAfterImportDeployAndRollbackPostgres(t *testing.T) {
	exerciseStoredSQL(t, false)
}

func TestB16MinIODeployAndRollbackPostgres(t *testing.T) {
	if os.Getenv("HIOPS_TEST_MINIO_ENDPOINT") == "" {
		t.Skip("requires HIOPS_TEST_MINIO_ENDPOINT")
	}
	exerciseStoredSQL(t, true)
}

func exerciseStoredSQL(t *testing.T, remote bool) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 1)
	nodeName := h.Agents[0].Name
	_, _, pgSchema := h.RegisterProductConnection(h.EnvID, "test")

	art100 := "b16-kit-free-1.0.0\n"
	art110 := "b16-kit-free-1.1.0\n"
	sc := "#!/bin/sh\nset -eu\ntest -f \"$HIOPS_ARTIFACT_DIR/app.conf\"\necho deployed-$HIOPS_VERSION\n"
	sql100 := "CREATE TABLE IF NOT EXISTS b16_kitfree (id int PRIMARY KEY, ver text NOT NULL);\nINSERT INTO b16_kitfree(id, ver) VALUES(1, '1.0.0') ON CONFLICT DO NOTHING;\n"
	sql110 := "INSERT INTO b16_kitfree(id, ver) VALUES(2, '1.1.0') ON CONFLICT DO NOTHING;\n"
	sql110RB := "DELETE FROM b16_kitfree WHERE id = 2;\n"

	var storeID string
	if remote {
		storeID = h.UseArtifactMinIO()
		sc += strings.Repeat("# "+strings.Repeat("x", 1020)+"\n", 8400)
		padding := "/*" + strings.Repeat("填", 3<<20) + "*/\n"
		sql100 = padding + sql100
		sql110RB = padding + sql110RB
	}

	rel100 := sampleproduct.WriteManifest(t, h.KitRoot, "b16kf/1.0.0", map[string]any{
		"formatVersion": 2,
		"connections":   sqlFixtureConnections(),
		"product":       "b16-kitfree",
		"name":          "删除齐套目录测试",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a-app", "type": "package", "name": "app.conf", "service_name": "app-svc", "version": "1.0.0", "path": "app.conf", "checksum_sha256": sampleproduct.Checksum(art100), "size": len(art100)},
		},
		"services": []map[string]any{
			{"name": "db-svc", "app": "b16-kitfree", "tier": "M1", "connection": "test", "sqlFile": "init.sql", "sqlVersion": "kf-1.0.0", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			{"name": "app-svc", "app": "b16-kitfree", "tier": "M2", "deployMode": "host", "artifactRefs": []string{"a-app"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120},
		},
		"scripts": []map[string]any{
			{"name": "kf-install", "service": "app-svc", "action": "install", "type": "shell", "path": "run.sh", "sha256": sampleproduct.Checksum(sc)},
		},
	}, map[string]string{"app.conf": art100, "init.sql": sql100, "run.sh": sc})

	rel110 := sampleproduct.WriteManifest(t, h.KitRoot, "b16kf/1.1.0", map[string]any{
		"formatVersion": 2,
		"connections":   sqlFixtureConnections(),
		"product":       "b16-kitfree",
		"name":          "删除齐套目录测试",
		"version":       "1.1.0",
		"artifactory": []map[string]any{
			{"id": "a-app", "type": "package", "name": "app.conf", "service_name": "app-svc", "version": "1.1.0", "path": "app.conf", "checksum_sha256": sampleproduct.Checksum(art110), "size": len(art110)},
		},
		"services": []map[string]any{
			{"name": "db-svc", "app": "b16-kitfree", "tier": "M1", "connection": "test", "sqlFile": "upg.sql", "sqlRollbackFile": "rb.sql", "sqlVersion": "kf-1.1.0", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			{"name": "app-svc", "app": "b16-kitfree", "tier": "M2", "deployMode": "host", "artifactRefs": []string{"a-app"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120},
		},
		"scripts": []map[string]any{
			{"name": "kf-install", "service": "app-svc", "action": "install", "type": "shell", "path": "run.sh", "sha256": sampleproduct.Checksum(sc)},
		},
	}, map[string]string{"app.conf": art110, "upg.sql": sql110, "rb.sql": sql110RB, "run.sh": sc})

	var v100, v110 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": rel100}, http.StatusCreated, &v100)
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": rel110}, http.StatusCreated, &v110)

	var bound bool
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*)=3 AND bool_and(f.target=$1 AND f.published_at IS NOT NULL)
      FROM delivery_version_files v JOIN artifact_files f ON v.file_id=f.id
      WHERE v.version_id IN ($2,$3)`, storeID, v100.ID, v110.ID).Scan(&bound); err != nil || !bound {
		t.Fatal("SQL files not published to selected storage", err)
	}

	// Delete the entire kit source directory AFTER import!
	if err := os.RemoveAll(h.KitRoot); err != nil {
		t.Fatalf("remove kit root: %v", err)
	}

	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b16-kitfree", "versionId": v100.ID,
		"bindings": []map[string]any{
			{"serviceName": "app-svc", "hosts": []string{nodeName}, "replicas": 1},
		},
	}, http.StatusOK, nil)

	// 1. Deploy 1.0.0 without KitRoot!
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": v100.ID}, http.StatusCreated, nil)
	var pDeploy workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b16-deploy-1.0.0", "product": "b16-kitfree", "scenario": workflow.ScenarioDeploy, "targetVersionId": v100.ID,
	}, http.StatusCreated, &pDeploy)
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pDeploy.ID+"/plan", map[string]any{}, http.StatusOK, nil)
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
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pUpg.ID+"/plan", map[string]any{}, http.StatusOK, nil)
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
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects/"+pRB.ID+"/plan", map[string]any{}, http.StatusOK, nil)
	runRollbackPrechecks(t, h, pRB.ID)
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
	h.RegisterProductConnection(h.EnvID, "test")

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

	mkVer := func(ver, sqlBody, k8sBody string, params ...string) string {
		return sampleproduct.WriteManifest(t, h.KitRoot, "b14/"+ver, map[string]any{
			"formatVersion": 2,
			"connections":   sqlFixtureConnections(),
			"product":       "b14-prod",
			"name":          "内容摘要差异测试",
			"version":       ver,
			"artifactory": []map[string]any{
				{"id": "a-stay", "type": "package", "name": "stay.conf", "service_name": "svc-stay", "version": "1.0.0", "path": "stay.conf", "checksum_sha256": sampleproduct.Checksum(art), "size": len(art)},
			},
			"services": []map[string]any{
				{"name": "db-svc", "app": "b14-prod", "tier": "M1", "connection": "test", "sqlFile": "db/init.sql", "sqlVersion": "same-v1", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
				{"name": "svc-stay", "app": "b14-prod", "tier": "M2", "deployMode": "host", "artifactRefs": []string{"a-stay"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120},
				{"name": "web-k8s", "app": "b14-prod", "tier": "M3", "deployMode": "container", "containerManifest": "k8s/web.yaml", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			},
			"scripts": []map[string]any{
				{"name": "b14-stay-inst", "params": params, "service": "svc-stay", "action": "install", "type": "shell", "path": "run.sh", "sha256": sampleproduct.Checksum(sc)},
			},
		}, map[string]string{
			"stay.conf":    art,
			"db/init.sql":  sqlBody,
			"k8s/web.yaml": k8sBody,
			"run.sh":       sc,
		})
	}

	// Register the older script rules before importing the two newer versions.
	var source version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": mkVer("0.9.9", sqlV1, k8sV1, "CI_FLAG")}, http.StatusCreated, &source)
	var v1, v2 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": mkVer("1.0.0", sqlV1, k8sV1)}, http.StatusCreated, &v1)
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": mkVer("1.0.1", sqlV2, k8sV2)}, http.StatusCreated, &v2)

	// 1. Verify DiffVersions detects SQL content & container manifest changes with exact old/new digests.
	var diff version.VersionDiff
	h.API(http.MethodGet, "/api/v1/system/product-versions/diff?from="+v1.ID+"&to="+v2.ID, nil, http.StatusOK, &diff)
	diffBySvc := map[string]version.ServiceDiffItem{}
	for _, sd := range diff.Services {
		diffBySvc[sd.ServiceName] = sd
	}
	if dbDiff := diffBySvc["db-svc"]; dbDiff.Action != "changed" || !slices.Equal(dbDiff.Categories, []string{"SQL 内容"}) {
		t.Fatalf("expected db-svc changed with category 'SQL 内容', got %+v", dbDiff)
	} else if len(dbDiff.Changes) != 1 || dbDiff.Changes[0].Category != "SQL 内容" || dbDiff.Changes[0].FromDigest != sampleproduct.Checksum(sqlV1) || dbDiff.Changes[0].ToDigest != sampleproduct.Checksum(sqlV2) {
		t.Fatalf("expected db-svc old/new SQL digests (%s -> %s), got %+v", sampleproduct.Checksum(sqlV1), sampleproduct.Checksum(sqlV2), dbDiff.Changes)
	}
	if k8sDiff := diffBySvc["web-k8s"]; k8sDiff.Action != "changed" || !slices.Equal(k8sDiff.Categories, []string{"容器清单"}) {
		t.Fatalf("expected web-k8s changed with category '容器清单', got %+v", k8sDiff)
	} else if len(k8sDiff.Changes) != 1 || k8sDiff.Changes[0].Category != "容器清单" || k8sDiff.Changes[0].FromDigest != sampleproduct.Checksum(k8sV1) || k8sDiff.Changes[0].ToDigest != sampleproduct.Checksum(k8sV2) {
		t.Fatalf("expected web-k8s old/new manifest digests, got %+v", k8sDiff.Changes)
	}
	if stayDiff := diffBySvc["svc-stay"]; stayDiff.Action != "unchanged" || len(stayDiff.Categories) != 0 || len(stayDiff.Changes) != 0 {
		t.Fatalf("expected svc-stay unchanged, got %+v", stayDiff)
	}

	// 2. Seed live inventory at v1.0.0 and generate patch upgrade plan to v1.0.1.
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product": "b14-prod", "versionId": v1.ID,
		"bindings": []map[string]any{
			{"serviceName": "svc-stay", "hosts": []string{nodeName}, "replicas": 1},
		},
	}, http.StatusOK, nil)
	v1Digests := version.ComputeServiceComponentDigests(v1)
	for _, row := range []struct {
		svc, key, kind string
	}{
		{"db-svc", "database:b14-prod/test", "database"},
		{"svc-stay", nodeName, "host"},
		{"web-k8s", "container:b14-prod/web-k8s", "container"},
	} {
		if _, err := h.DB.Exec(`INSERT INTO delivery_live_inventory(
 environment_id, service_name, target_key, target_kind, product, version_id, version, artifact_digest
) VALUES($1,$2,$3,$4,'b14-prod',$5,'1.0.0',$6)`,
			h.EnvID, row.svc, row.key, row.kind, v1.ID, v1Digests[row.svc].Combined); err != nil {
			t.Fatal(err)
		}
	}

	var pUpg workflow.Project
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/delivery/projects", map[string]any{
		"name": "b14-patch-upgrade", "product": "b14-prod", "scenario": workflow.ScenarioUpgrade, "targetVersionId": v2.ID,
	}, http.StatusCreated, &pUpg)
	planPath := base + "/delivery/projects/" + pUpg.ID + "/plan"
	// D-11: a service the planner cannot execute is marked on its own rows; the
	// rest of the plan is generated and start is refused until it is fixed or skipped.
	rejectPlan := func(issue string) {
		t.Helper()
		var marked workflow.DeliveryPlan
		h.API(http.MethodPost, planPath, map[string]any{}, http.StatusOK, &marked)
		var webIssue string
		others := 0
		for _, it := range marked.Items {
			if it.ServiceName == "web-k8s" {
				webIssue = it.PlanIssue
			} else if it.PlanIssue == "" {
				others++
			}
		}
		if !strings.Contains(webIssue, issue) || others == 0 {
			t.Fatalf("expected only web-k8s marked with %q, got issue=%q unmarked=%d", issue, webIssue, others)
		}
		resp := h.DoRaw(http.MethodPost, base+"/delivery/projects/"+pUpg.ID+"/actions/start", map[string]any{}, nil)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("start with a marked plan row: HTTP %d, want 422", resp.StatusCode)
		}
	}
	rejectPlan("尚未在当前环境建立已采用的容器清单修订")

	// 即使没有重新保存已有绑定，生成工程计划也为目标版本准备了提议。再次保存不会重复生成。
	var countPending int
	if err := h.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM delivery_k8s_manifest_revisions WHERE environment_id=$1 AND service_name='web-k8s' AND source_version_id=$2 AND status='pending'`, h.EnvID, v2.ID).Scan(&countPending); err != nil || countPending != 1 {
		t.Fatalf("pending after plan: got %d err=%v", countPending, err)
	}
	h.API(http.MethodPut, base+"/site/plan", map[string]any{
		"product": "b14-prod", "versionId": v2.ID,
		"bindings": []map[string]any{{"serviceName": "web-k8s", "replicas": 1}},
	}, http.StatusOK, nil)
	revisionsPath := base + "/k8s/manifests/b14-prod/web-k8s/revisions"
	var revisions struct{ Items []k8s.ManifestRevision }
	h.API(http.MethodGet, revisionsPath, nil, http.StatusOK, &revisions)
	if len(revisions.Items) != 1 {
		t.Fatalf("expected one proposal, got %d", len(revisions.Items))
	}
	proposal := revisions.Items[0]
	if proposal.ID == "" || proposal.Status != k8s.RevisionStatusPending || proposal.SourceVersionID != v2.ID ||
		proposal.EnvID != h.EnvID || proposal.ServiceName != "web-k8s" || proposal.ContentSHA256 != sampleproduct.Checksum(k8sV2) {
		t.Fatal("expected the pending web-k8s revision from the 1.0.1 version store")
	}
	// D-12: a pending proposal does not block by itself; with no adopted
	// revision yet the row names the missing revision and the proposal.
	rejectPlan("待确认提议")
	checkReplan := func(want bool) {
		t.Helper()
		var current workflow.Project
		h.API("GET", base+"/delivery/projects/"+pUpg.ID, nil, http.StatusOK, &current)
		if current.NeedsReplan != want {
			t.Fatalf("needsReplan=%v want %v", current.NeedsReplan, want)
		}
	}
	checkReplan(false)
	var adopted k8s.ManifestRevision
	h.API(http.MethodPost, revisionsPath+"/"+proposal.ID+"/adopt", map[string]any{}, http.StatusOK, &adopted)
	if adopted.Status != k8s.RevisionStatusActive || adopted.ID != proposal.ID || adopted.ContentSHA256 != sampleproduct.Checksum(k8sV2) {
		t.Fatal("the target version's manifest was not activated")
	}
	checkReplan(true)
	var pre site.PrecheckRun
	h.API(http.MethodPost, base+"/site/prechecks", map[string]any{"versionId": v2.ID}, http.StatusCreated, &pre)
	if !pre.GateSatisfied {
		t.Fatalf("expected passing precheck after adoption, got %d failed checks", pre.FailedCount)
	}
	// D-12: a newer pending proposal next to the adopted revision does not block the plan.
	sampleproduct.SeedManifestProposal(t, h, h.EnvID, "web-k8s", v2.ID, "1.0.1-next", k8sV2+"\n# next\n", "test")
	var plan workflow.DeliveryPlan
	h.API(http.MethodPost, planPath, map[string]any{}, http.StatusOK, &plan)
	checkReplan(false)
	webNoted := false
	for _, it := range plan.Items {
		if it.ServiceName == "web-k8s" {
			webNoted = it.ManifestRevisionID == adopted.ID && strings.Contains(it.Reason, "待确认的容器清单修订提议")
		}
	}
	if !webNoted {
		t.Fatal("D-12: web-k8s must plan on the adopted revision and note the pending proposal")
	}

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
	// Changing the script's declared inputs alone must invalidate the skip.
	planExec(t, h.DB, `UPDATE delivery_live_inventory SET version_id=$2,version=$3,artifact_digest=$4
 WHERE environment_id=$1 AND product='b14-prod' AND service_name='svc-stay'`, h.EnvID, source.ID, source.Version, version.ComputeServiceComponentDigests(source)["svc-stay"].Combined)
	var updated workflow.DeliveryPlan
	h.API(http.MethodPost, planPath, map[string]any{}, http.StatusOK, &updated)
	if !slices.ContainsFunc(updated.Items, func(it workflow.PlanItem) bool {
		return it.ServiceName == "svc-stay" && it.Action == workflow.ActionUpgrade && slices.Equal(it.DiffCategories, []string{"脚本"})
	}) {
		t.Fatal("parameter-only script change did not schedule an upgrade")
	}
}

// P6-04. Per-item template version and digest snapshots in the persisted plan.
func snapshotVersion(t *testing.T, h *sampleproduct.ClusterHarness, productVersion string, versions map[string]string, container bool) version.ProductVersion {
	t.Helper()
	var services, artifacts, scripts []map[string]any
	files := map[string]string{}
	for _, name := range []string{"web", "api", "jobs"} {
		v, ok := versions[name]
		doc := fmt.Sprintf(`{"version":%q,"steps":[{"type":"startStep"}]}`, v)
		if !ok {
			continue
		}
		ref := "tpl-" + name
		path := ref + ".json"
		files[path] = doc
		artifacts = append(artifacts, map[string]any{
			"id": "art-" + ref, "type": "file", "name": ref + ".json", "service_name": name,
			"version": "8.8.8", "path": path, "size": len(doc), "checksum_sha256": sampleproduct.Checksum(doc),
		})
		services = append(services, map[string]any{
			"name": name, "app": "snap", "tier": "M2", "templateRef": ref,
			"artifactRefs": []string{"art-" + ref}, "defaultReplicas": 1, "deployTimeoutSeconds": 120,
		})
		body := "#!/bin/sh\n# synthetic " + name + "\nexit 0\n"
		files[name+".sh"] = body
		scripts = append(scripts, map[string]any{
			"name": "snap-" + name, "service": name, "action": "install", "type": "shell", "path": name + ".sh", "sha256": sampleproduct.Checksum(body),
		})
	}
	if container {
		services = append(services, map[string]any{"name": "worker", "app": "snap", "tier": "M3", "deployMode": "container", "containerManifest": "worker.yaml", "artifactRefs": []string{"img-worker"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120})
		files["worker.yaml"] = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: worker
spec:
  selector:
    matchLabels: {app: worker}
  template:
    metadata:
      labels: {app: worker}
    spec:
      containers:
        - name: worker
          image: registry.invalid/worker:1.0.0
`
		manifest := files["worker.yaml"]
		artifacts = append(artifacts, map[string]any{
			"id": "img-worker", "type": "image", "image_digest": "sha256:" + sampleproduct.Checksum("registry manifest"), "name": "worker", "service_name": "worker",
			"version": "1.0.0", "path": "worker.yaml", "checksum_sha256": sampleproduct.Checksum(manifest), "size": len(manifest),
		})
	}
	path := sampleproduct.WriteManifest(t, h.KitRoot, "snap/"+productVersion, map[string]any{
		"formatVersion": 2, "product": "snap", "version": productVersion, "name": "逐项快照",
		"services": services, "artifactory": artifacts, "scripts": scripts,
	}, files)
	var pv version.ProductVersion
	h.API("POST", "/api/v1/system/product-versions/import", map[string]any{"sourcePath": path}, 201, &pv)
	return pv
}

func snapshotPath(h *sampleproduct.ClusterHarness) string {
	return "/api/v1/environments/" + h.EnvID
}

func snapshotPlan(t *testing.T, h *sampleproduct.ClusterHarness, pv version.ProductVersion) (string, workflow.DeliveryPlan) {
	t.Helper()
	var bindings []map[string]any
	for _, sv := range pv.Services {
		b := map[string]any{"serviceName": sv.Name, "replicas": 1}
		if sv.DeployMode != "container" {
			b["hosts"] = []string{"synthetic-host"}
		}
		bindings = append(bindings, b)
	}
	base := snapshotPath(h)
	h.API("PUT", base+"/site/plan", map[string]any{"product": pv.Product, "versionId": pv.ID, "bindings": bindings}, 200, nil)
	for _, sv := range pv.Services {
		if sv.DeployMode != "container" {
			continue
		}
		path := base + "/k8s/manifests/" + pv.Product + "/" + sv.Name + "/revisions"
		var revisions struct{ Items []k8s.ManifestRevision }
		h.API("GET", path, nil, 200, &revisions)
		if len(revisions.Items) != 1 {
			t.Fatal("expected a single proposal")
		}
		h.API("POST", path+"/"+revisions.Items[0].ID+"/adopt", map[string]any{}, 200, nil)
	}
	var proj workflow.Project
	h.API("POST", base+"/delivery/projects", map[string]any{
		"name": "snapshot-" + pv.Version, "product": pv.Product, "scenario": workflow.ScenarioDeploy, "targetVersionId": pv.ID,
	}, 201, &proj)
	path := base + "/delivery/projects/" + proj.ID
	var plan workflow.DeliveryPlan
	h.API("POST", path+"/plan", map[string]any{}, 200, &plan)
	return path, plan
}

func snapshotReopen(t *testing.T, h *sampleproduct.ClusterHarness, path string, plan workflow.DeliveryPlan) {
	t.Helper()
	var stored workflow.DeliveryPlan
	var project workflow.Project
	h.API("GET", path+"/plan", nil, 200, &stored)
	h.API("GET", path, nil, 200, &project)
	if stored.PlanDigest != plan.PlanDigest || project.PlanDigest != plan.PlanDigest || len(stored.Items) != len(plan.Items) || len(project.PlanItems) != len(plan.Items) {
		t.Fatal("digest or plan item count changed")
	}
	for _, want := range plan.Items {
		for _, items := range [][]workflow.PlanItem{stored.Items, project.PlanItems} {
			got := findPlanItem(t, items, want.ServiceName, want.TargetKey)
			if got.ID != want.ID || got.TemplateRef != want.TemplateRef || got.TemplateVersion != want.TemplateVersion || got.ArtifactDigest != want.ArtifactDigest || got.RenderDigest != want.RenderDigest {
				t.Fatalf("reopened snapshot differs for %s", want.ServiceName)
			}
		}
	}
}

func TestPlanSnapshotGenerateReopenPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	pv := snapshotVersion(t, h, "7.9.0", map[string]string{
		"web": "1.2.0", "api": "2.1.0", "jobs": "",
	}, false)
	path, plan := snapshotPlan(t, h, pv)
	// Compute with the same JSONB representation as the planner. The
	// import HTTP response re-encodes raw documents.
	storedPV, err := h.Server.Versions.GetVersion(t.Context(), pv.ID)
	if err != nil {
		t.Fatal(err)
	}
	digests := version.ComputeServiceComponentDigests(storedPV)
	if len(plan.Items) != 3 {
		t.Fatal("incomplete plan")
	}
	for _, it := range plan.Items {
		want := map[string]string{"web": "1.2.0", "api": "2.1.0"}[it.ServiceName]
		if it.TemplateVersion != want || it.TemplateRef != "tpl-"+it.ServiceName || it.ArtifactDigest == "" || it.ArtifactDigest != digests[it.ServiceName].Combined || it.RenderDigest != "" {
			t.Fatalf("wrong source for %s, version match=%t digest match=%t", it.ServiceName, it.TemplateVersion == want, it.ArtifactDigest == digests[it.ServiceName].Combined)
		}
		var persisted string
		if err := h.DB.QueryRow(`SELECT template_version FROM delivery_v2_plan_items WHERE environment_id=$1 AND project_id=$2 AND id=$3`, h.EnvID, plan.ProjectID, it.ID).Scan(&persisted); err != nil || persisted != want {
			t.Fatal("snapshot not stored")
		}
	}
	snapshotReopen(t, h, path, plan)
	// The HTTP projection omits empty specs. Reopening the preview or
	// reading the database must give exactly the same execution digest.
	if workflow.ComputePlanDigest(plan.Product, plan.Scenario, plan.TargetVersionID, plan.Items) != plan.PlanDigest {
		t.Error("plan preview does not reproduce the persisted digest")
	}
	saved, err := h.Server.Workflows.GetPlan(t.Context(), h.EnvID, plan.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	if workflow.ComputePlanDigest(plan.Product, plan.Scenario, plan.TargetVersionID, saved.Items) != plan.PlanDigest {
		t.Fatal("persisted input digest differs")
	}
	copyItems := append([]workflow.PlanItem(nil), saved.Items...)
	copyItems[0].TemplateVersion = "other"
	if workflow.ComputePlanDigest(plan.Product, plan.Scenario, plan.TargetVersionID, copyItems) != plan.PlanDigest {
		t.Fatal("preview metadata changed execution digest")
	}
	planExec(t, h.DB, `UPDATE delivery_v2_projects SET plan_frozen=true WHERE id=$1`, plan.ProjectID)
	doWFRequest(t, h, "POST", path+"/plan", map[string]any{}, 409)
	// Simulate later source drift and a historic success. Read paths must
	// never refill the plan from the changed source document.
	planExec(t, h.DB, `UPDATE delivery_version_services SET template_doc='{"version":"v-new"}' WHERE version_id=$1 AND service_name IN ('web','api')`, pv.ID)
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET execution_status='succeeded' WHERE project_id=$1 AND service_name='web'`, plan.ProjectID)
	snapshotReopen(t, h, path, plan)
	var next workflow.DeliveryPlan
	h.API("POST", path+"/plan", reviewedPlan(t, h, plan.ProjectID), 200, &next)
	web := findPlanItem(t, next.Items, "web", "synthetic-host")
	api := findPlanItem(t, next.Items, "api", "synthetic-host")
	if web.ID != findPlanItem(t, plan.Items, "web", "synthetic-host").ID || web.TemplateVersion != "1.2.0" || api.TemplateVersion != "v-new" || next.Frozen {
		t.Fatal("replan changed successful history or lost fresh snapshot")
	}
	snapshotReopen(t, h, path, next)
	t.Log("evidence 3 host rows from immutable templates, both GET paths, frozen 409, replan retained success and refreshed pending")
}

func TestPlanSnapshotOldRowAndAccessPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	pv := snapshotVersion(t, h, "2.0.0", map[string]string{"web": "saved"}, false)
	path, plan := snapshotPlan(t, h, pv)
	if len(plan.Items) != 1 || plan.Items[0].TemplateVersion != "saved" {
		t.Fatal("expected explicit template version")
	}
	planExec(t, h.DB, `UPDATE delivery_v2_plan_items SET template_version='',artifact_digest='',render_digest='' WHERE project_id=$1`, plan.ProjectID)
	member, uid := loginWorkflowUser(t, h, "snapshot-read")
	role := "/api/v1/system/environments/" + h.EnvID + "/members/" + uid
	h.API("PUT", role, map[string]string{"level": "read"}, 200, nil)
	for _, suffix := range []string{"", "/plan"} {
		raw := doWFRequest(t, member, "GET", path+suffix, nil, 200)
		for _, key := range []string{"templateVersion", "artifactDigest", "renderDigest"} {
			if bytes.Contains(raw, []byte(`"`+key+`":`)) {
				t.Fatalf("historic record gained %s", key)
			}
		}
		doWFRequest(t, h, "GET", strings.Replace(path, snapshotPath(h), "/api/v1/environments/main", 1)+suffix, nil, 404)
	}
	doWFRequest(t, member, "POST", path+"/plan", map[string]any{}, 403)
	h.API("DELETE", role, nil, 200, nil)
	for _, suffix := range []string{"", "/plan"} {
		doWFRequest(t, member, "GET", path+suffix, nil, 404)
	}
	t.Log("evidence old rows empty, no lookup fallback, read-only 200, write 403, cross-env and revoked 404")
}

func containerPlanHarness(t *testing.T) (*sampleproduct.ClusterHarness, string) {
	t.Helper()
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	cluster := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/version" {
			t.Error("unexpected cluster operation")
			w.WriteHeader(403)
			return
		}
		_, _ = w.Write([]byte(`{"major":"1","minor":"30"}`))
	}))
	t.Cleanup(cluster.Close)
	configureContainerCluster(t, h, cluster.URL, "snap")
	return h, cluster.URL
}

func configureContainerCluster(t *testing.T, h *sampleproduct.ClusterHarness, server, namespace string) {
	t.Helper()
	base := snapshotPath(h)
	h.API("PUT", base+"/integrations/k8s_cluster", map[string]any{"enabled": true, "config": map[string]any{"apiServer": server, "namespace": namespace}, "credentials": map[string]any{"bearerToken": "synthetic-fixture"}}, 200, nil)
	h.API("POST", base+"/integrations/k8s_cluster/test", map[string]any{}, 200, nil)
}

func TestPlanSnapshotContainerPostgres(t *testing.T) {
	h, _ := containerPlanHarness(t)
	pv := snapshotVersion(t, h, "2.0.0", map[string]string{"web": "v1"}, true)
	path, plan := snapshotPlan(t, h, pv)
	it := findPlanItem(t, plan.Items, "worker", "container:snap/worker")
	if it.RenderDigest == "" || it.ArtifactDigest != it.RenderDigest || it.TemplateVersion != "" || it.ManifestRevisionID == "" {
		t.Fatal("unexpected container render or template source")
	}
	snapshotReopen(t, h, path, plan)
	t.Log("evidence adopted local manifest, container artifactDigest == renderDigest, no template version or deployment")
}

func TestPlanSnapshotContracts(t *testing.T) {
	doc := app.CollectOpenAPIDocument()
	found := 0
	for name, schema := range doc.Components.Schemas {
		if name != "PlanItem" && name != "WorkflowPlanItem" {
			continue
		}
		found++
		obj := schema.(map[string]any)
		fields := obj["properties"].(map[string]any)
		required, _ := json.Marshal(obj["required"])
		for _, key := range []string{"templateVersion", "artifactDigest", "renderDigest"} {
			if fields[key] == nil || fields[key].(map[string]any)["type"] != "string" || bytes.Contains(required, []byte(key)) {
				t.Fatalf("%s.%s should be an optional string", name, key)
			}
		}
	}
	if found == 0 || !strings.Contains(openapi.GenerateTypeScript(doc), "templateVersion?: string;") {
		t.Fatal("missing plan schema")
	}
	if typ, ok := reflect.TypeOf(workflow.PlanItem{}).FieldByName("TemplateVersion"); !ok || typ.Tag.Get("json") != "templateVersion,omitempty" {
		t.Fatal("missing optional preview field")
	}
}

func TestPlanSnapshotPerItemVersionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	prev := snapshotVersion(t, h, "1.0.0", map[string]string{"web": "old-template"}, false)
	target := snapshotVersion(t, h, "2.0.0", map[string]string{"web": "new-template"}, false)
	planExec(t, h.DB, `INSERT INTO delivery_live_inventory(environment_id,service_name,target_key,product,version,version_id,template_version)
 VALUES($1,'web','retired-host',$2,$3,$4,'unrelated-live-value')`, h.EnvID, prev.Product, prev.Version, prev.ID)
	path, plan := snapshotPlan(t, h, target)
	install := findPlanItem(t, plan.Items, "web", "synthetic-host")
	remove := findPlanItem(t, plan.Items, "web", "retired-host")
	if install.TemplateVersion != "new-template" || remove.Action != workflow.ActionRemove || remove.ToVersionID != prev.ID || remove.TemplateVersion != "old-template" {
		t.Fatal("plan mixed product, inventory and per-instance template versions")
	}
	snapshotReopen(t, h, path, plan)
	t.Log("evidence same service and reference, two source versions, removal kept its own source")
}

// Exercise admission only. No scheduler is running and the local stand-in
// for Kubernetes accepts only a read of /version.
func admittedContainerPlan(t *testing.T) (*sampleproduct.ClusterHarness, string, string, workflow.Project) {
	t.Helper()
	h, server := containerPlanHarness(t)
	pv := snapshotVersion(t, h, "2.1.0", nil, true)
	path, plan := snapshotPlan(t, h, pv)
	recheckContainer(t, h, pv.ID, plan.ProjectID)
	var project workflow.Project
	h.API("GET", path, nil, 200, &project)
	if project.CreatedBy == "" || len(project.PlanItems) != 1 || project.PlanItems[0].ManifestRevisionID == "" {
		t.Fatal("expected one planned container with an adopted manifest")
	}
	return h, server, path, project
}

func recheckContainer(t *testing.T, h *sampleproduct.ClusterHarness, version, project string) {
	t.Helper()
	var run site.PrecheckRun
	h.API("POST", snapshotPath(h)+"/site/prechecks", map[string]any{"versionId": version, "projectId": project}, 201, &run)
	if !run.GateSatisfied {
		for _, it := range run.Items {
			if it.Status == site.PrecheckFailed {
				t.Errorf("container prerequisite missing: %s", it.Category)
			}
		}
		t.Fatal("failed precheck")
	}
}

func TestDeliveryContainerSingleConnectionPostgres(t *testing.T) {
	for _, mode := range []string{"reuse", "latest"} {
		t.Run(mode, func(t *testing.T) {
			latest := mode == "latest"
			h, _, _, p := admittedContainerPlan(t)
			before := h.DB.Stats().MaxOpenConnections
			h.DB.SetMaxOpenConns(1)
			defer h.DB.SetMaxOpenConns(before)
			ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
			defer cancel()
			svc := h.Server.Workflows
			got, err := svc.StartExecution(ctx, h.EnvID, p.ID, planOperator(iam.FirstAdminID), workflow.ExecutionOverrides{})
			if err != nil || got.Status != workflow.StatusRunning || got.ExecutionRunID == "" || len(got.PlanItems) != 1 {
				t.Fatalf("start with one connection: status=%q err=%v context=%v", got.Status, err, ctx.Err())
			}
			failRollingAttempt(t, h, got)
			retry, err := svc.RetryFailed(ctx, h.EnvID, p.ID, planOperator(iam.FirstAdminID), workflow.ExecutionOverrides{UseLatestParams: latest})
			if err != nil || retry.ExecutionRunID == "" || (retry.ExecutionRunID != got.ExecutionRunID) != latest ||
				(retry.ParamSnapshotID != got.ParamSnapshotID) != latest || retry.Status != workflow.StatusRunning || len(retry.PlanItems) != 1 ||
				retry.PlanItems[0].AttemptCount != 2 || retry.PlanItems[0].ManifestRevisionID != p.PlanItems[0].ManifestRevisionID {
				t.Fatalf("retry with one connection: status=%q err=%v context=%v", retry.Status, err, ctx.Err())
			}
		})
	}
}

func TestDeliveryContainerRetryBindingPostgres(t *testing.T) {
	h, server, path, p := admittedContainerPlan(t)
	var first workflow.Project
	h.API("POST", path+"/actions/start", map[string]any{}, 202, &first)
	failRollingAttempt(t, h, first)
	reject := func(status int, code string) {
		t.Helper()
		before := planState(t, h)
		for _, latest := range []bool{false, true} {
			var result workflowGateResponse
			h.API("POST", path+"/actions/retry", map[string]any{"useLatestParams": latest}, status, &result)
			if len(result.Error.Details.Violations) != 1 || result.Error.Details.Violations[0].Code != code || before != planState(t, h) {
				t.Fatalf("latest=%t: expected %s with unchanged plan, run and audit", latest, code)
			}
		}
	}
	// A valid newer precheck doesn't rebind the original plan.
	configureContainerCluster(t, h, server, "different")
	reject(422, "precheck_stale")
	recheckContainer(t, h, p.TargetVersionID, p.ID)
	reject(409, "K8S_RENDER_DIGEST_MISMATCH")
	configureContainerCluster(t, h, server, "snap")
	tx, err := h.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	revisions, err := (site.RevisionSelection{Product: p.Product, Services: []string{"worker"}}).Read(t.Context(), tx, h.EnvID, sampleproduct.CredentialKey)
	tx.Rollback()
	old := revisions["worker"]
	if err != nil || old.ID == "" {
		t.Fatal("missing adopted manifest", err)
	}
	changed := strings.Replace(old.Content, "worker:1.0.0", "worker:1.0.1", 1)
	if changed == old.Content {
		t.Fatal("worker image not found")
	}

	h.API("POST", "/api/v1/environments/"+h.EnvID+"/k8s/manifests/"+p.Product+"/worker/revisions", k8s.SaveManifestRevisionRequest{BaseRevisionID: old.ID, UploadID: h.UploadManifest(changed)}, 201, nil)
	reject(422, "precheck_stale")
	recheckContainer(t, h, p.TargetVersionID, p.ID)
	reject(409, "K8S_MANIFEST_REVISION_CHANGED")
}

func TestPlanHostInputProjectionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	pv := snapshotVersion(t, h, "3.2.1", map[string]string{"web": "current"}, false)
	path, _ := snapshotPlan(t, h, pv)
	var p workflow.Project
	h.API("GET", path, nil, 200, &p)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	type result struct {
		plan workflow.DeliveryPlan
		err  error
	}
	makePlan := func(ctx context.Context) result {
		plan, err := h.Server.Workflows.GeneratePlan(ctx, h.EnvID, p.ID, workflow.ProjectPlanRequest{}, planOperator(iam.FirstAdminID))
		return result{plan, err}
	}
	initial := planState(t, h)
	// Block the second read. The transaction reading the bindings must
	// still own the inventory snapshot while the binding is being edited.
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "LOCK TABLE delivery_site_service_bindings IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	done := make(chan result, 1)
	go func() { done <- makePlan(ctx) }()
	waitForLockWaiterOnTable(t, h.DB, "delivery_site_service_bindings", 10*time.Second)
	var same bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT FROM pg_locks b JOIN pg_locks i ON i.pid=b.pid
 WHERE b.relation='delivery_site_service_bindings'::regclass AND NOT b.granted
 AND i.relation='delivery_live_inventory'::regclass AND i.granted)`).Scan(&same); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE delivery_site_service_bindings SET hosts=ARRAY['next-host']
 WHERE environment_id=$1 AND product=$2 AND service_name='web'`, h.EnvID, p.Product); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	first := <-done
	// 同一快照读取目标。提交前还要核对最新绑定，发现并发修改时不能落下旧计划。
	var gate *workflow.GateError
	if !same || !errors.As(first.err, &gate) || gate.Status != http.StatusConflict || len(first.plan.Items) != 0 || initial != planState(t, h) {
		t.Errorf("stale plan or writes after changed targets: same transaction=%t, err=%v", same, first.err)
	}

	// No container is being rendered. A certificate edit or an unavailable
	// parameter view should not block this host-only planning operation.
	short, stop := context.WithTimeout(ctx, 6*time.Second)
	defer stop()
	lock, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err := lock.ExecContext(ctx, "LOCK TABLE config_certificates,delivery_site_param_values IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	next := makePlan(short)
	if next.err != nil || len(next.plan.Items) != 1 || next.plan.Items[0].TargetKey != "next-host" {
		t.Fatalf("host plan did not use updated binding independently of the editor: %v", next.err)
	}
}
