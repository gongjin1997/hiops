package version_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"hiops/internal/artifact"
	"hiops/internal/delivery/version"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func storedContent(t *testing.T, h *sampleproduct.ClusterHarness, v, id string) string {
	t.Helper()
	var fileID string
	if err := h.DB.QueryRowContext(t.Context(), `SELECT file_id FROM delivery_version_artifacts WHERE version_id=$1 AND artifact_id=$2`, v, id).Scan(&fileID); err != nil {
		t.Fatal(err)
	}
	file, err := artifact.Open(t.Context(), h.DB, "", "", fileID)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(file)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestB16AtomicImportNoOverwriteAndVersionFilesPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)

	art1 := "original-artifact-v1\n"
	art2 := "second-artifact-v1\n"
	sql1 := "CREATE TABLE IF NOT EXISTS b16_t (id int PRIMARY KEY);\n"
	rb1 := "DROP TABLE IF EXISTS b16_t;\n"
	k8s1 := "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n"
	sc1 := "#!/bin/sh\necho ok\n"

	relV1 := sampleproduct.WriteManifest(t, h.KitRoot, "b16/1.0.0", map[string]any{
		"formatVersion": 2,
		"connections":   []version.ConnectionSpec{{Name: "store"}},
		"product":       "b16-prod",
		"name":          "原子引入测试产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a1", "type": "package", "name": "app1.conf", "service_name": "app-svc", "version": "1.0.0", "path": "app1.conf", "checksum_sha256": sampleproduct.Checksum(art1), "size": len(art1)},
			{"id": "a2", "type": "package", "name": "app2.conf", "service_name": "app-svc", "version": "1.0.0", "path": "app2.conf", "checksum_sha256": sampleproduct.Checksum(art2), "size": len(art2)},
		},
		"services": []map[string]any{
			{"name": "db-svc", "app": "b16-prod", "tier": "M1", "connection": "store", "sqlFile": "db/init.sql", "sqlRollbackFile": "db/rollback.sql", "sqlVersion": "b16-1.0.0", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			{"name": "app-svc", "app": "b16-prod", "tier": "M2", "deployMode": "host", "artifactRefs": []string{"a1", "a2"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			{"name": "web-k8s", "app": "b16-prod", "tier": "M3", "deployMode": "container", "containerManifest": "k8s/web.yaml", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
		},
		"scripts": []map[string]any{
			{"name": "app-install", "service": "app-svc", "action": "install", "type": "shell", "path": "install.sh", "sha256": sampleproduct.Checksum(sc1)},
		},
	}, map[string]string{
		"app1.conf":       art1,
		"app2.conf":       art2,
		"db/init.sql":     sql1,
		"db/rollback.sql": rb1,
		"k8s/web.yaml":    k8s1,
		"install.sh":      sc1,
	})

	// 1. First import succeeds and stores SQL, rollback SQL, and container manifest in delivery_version_files.
	var v1 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": relV1}, http.StatusCreated, &v1)
	var audits int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE action='product_version.import'
 AND resource_id=$1 AND resource_type='product_version' AND outcome='success' AND detail->>'product'='b16-prod'`, v1.ID).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("import audits=%d err=%v", audits, err)
	}
	if len(v1.Files) != 3 {
		t.Fatalf("expected 3 version files (sql, sql_rollback, container_manifest), got %+v", v1.Files)
	}
	fileDigests := map[string]string{}
	for _, f := range v1.Files {
		fileDigests[f.ServiceName+":"+f.Kind] = f.SHA256
	}
	if fileDigests["db-svc:sql"] != sampleproduct.Checksum(sql1) ||
		fileDigests["db-svc:sql_rollback"] != sampleproduct.Checksum(rb1) ||
		fileDigests["web-k8s:container_manifest"] != sampleproduct.Checksum(k8s1) {
		t.Fatalf("unexpected version file digests: %+v", fileDigests)
	}

	if storedContent(t, h, v1.ID, "a1") != art1 {
		t.Fatal("stored content differs")
	}
	art1Modified := "TAMPERED-OVERWRITE-ATTEMPT-V1\n"
	relV1Dup := sampleproduct.WriteManifest(t, h.KitRoot, "b16/1.0.0-dup", map[string]any{
		"formatVersion": 2,
		"product":       "b16-prod",
		"name":          "原子引入测试产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a1", "type": "package", "name": "app1.conf", "service_name": "app-svc", "version": "1.0.0", "path": "app1.conf", "checksum_sha256": sampleproduct.Checksum(art1Modified), "size": len(art1Modified)},
			{"id": "a2", "type": "package", "name": "app2.conf", "service_name": "app-svc", "version": "1.0.0", "path": "app2.conf", "checksum_sha256": sampleproduct.Checksum(art2), "size": len(art2)},
		},
		"services": []map[string]any{
			{"name": "app-svc", "app": "b16-prod", "tier": "M2", "deployMode": "host", "artifactRefs": []string{"a1", "a2"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120},
		},
		"scripts": []map[string]any{
			{"name": "app-install", "service": "app-svc", "action": "install", "type": "shell", "path": "install.sh", "sha256": sampleproduct.Checksum(sc1)},
		},
	}, map[string]string{
		"app1.conf":  art1Modified,
		"app2.conf":  art2,
		"install.sh": sc1,
	})
	dupResp := h.DoRaw(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": relV1Dup}, nil)
	_ = dupResp.Body.Close()
	if dupResp.StatusCode == http.StatusCreated {
		t.Fatal("expected duplicate import of b16-prod@1.0.0 to be rejected")
	}
	if storedContent(t, h, v1.ID, "a1") != art1 {
		t.Fatal("duplicate import overwrote published content")
	}
	relV2 := sampleproduct.WriteManifest(t, h.KitRoot, "b16/2.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b16-prod",
		"name":          "原子引入测试产品",
		"version":       "2.0.0",
		"artifactory": []map[string]any{
			{"id": "a1", "type": "package", "name": "app1.conf", "service_name": "app-svc", "version": "2.0.0", "path": "app1.conf", "checksum_sha256": sampleproduct.Checksum(art1), "size": len(art1)},
			{"id": "a2", "type": "package", "name": "app2.conf", "service_name": "app-svc", "version": "2.0.0", "path": "app2.conf", "checksum_sha256": sampleproduct.Checksum(art2), "size": len(art2)},
		},
		"services": []map[string]any{
			{"name": "app-svc", "app": "b16-prod", "tier": "M2", "deployMode": "host", "artifactRefs": []string{"a1", "a2"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120},
		},
		"scripts": []map[string]any{
			{"name": "app-install", "service": "app-svc", "action": "install", "type": "shell", "path": "install.sh", "sha256": sampleproduct.Checksum(sc1)},
		},
	}, map[string]string{
		"app1.conf":  art1,
		"app2.conf":  art2,
		"install.sh": sc1,
	})
	faultSvc := version.NewService(version.Options{
		DB:      h.DB,
		KitRoot: h.KitRoot,
		OnBeforeCopyArtifact: func(index int, a version.ArtifactEntry) error {
			if index == 1 {
				return errors.New("模拟拷贝第二个制品失败")
			}
			return nil
		},
	})
	if _, err := faultSvc.ImportManifestV2(ctx, version.ImportRequest{SourcePath: relV2}, "initial-admin", "admin", "user"); err == nil || !strings.Contains(err.Error(), "模拟拷贝第二个制品失败") {
		t.Fatalf("expected injected fault error, got %v", err)
	}
	// Verify DB row for b16-prod@2.0.0 was cleaned up!
	var leftoverRows int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_product_versions WHERE product='b16-prod' AND version='2.0.0'`).Scan(&leftoverRows); err != nil || leftoverRows != 0 {
		t.Fatalf("expected 0 leftover DB rows after fault injection, got %d err=%v", leftoverRows, err)
	}
	noStagedFiles := func() {
		t.Helper()
		var extra int
		if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM artifact_files f WHERE purpose='product-version' AND
 (published_at IS NULL OR (NOT EXISTS (SELECT 1 FROM delivery_version_artifacts a WHERE a.file_id=f.id) AND NOT EXISTS (SELECT 1 FROM delivery_version_files v WHERE v.file_id=f.id) AND NOT EXISTS(SELECT 1 FROM delivery_version_scripts s WHERE s.file_id=f.id)))`).Scan(&extra); err != nil || extra != 0 {
			t.Fatalf("leaked staged/abandoned files %d, err=%v", extra, err)
		}
	}
	noStagedFiles()
	cleanSvc := version.NewService(version.Options{DB: h.DB, KitRoot: h.KitRoot})
	if _, err := h.DB.ExecContext(ctx, `ALTER TABLE audit_platform_logs ADD CONSTRAINT reject_import CHECK (action <> 'product_version.import') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	if _, err := cleanSvc.ImportManifestV2(ctx, version.ImportRequest{SourcePath: relV2}, "initial-admin", "admin", "user"); err == nil {
		t.Fatal("import committed without its audit")
	}
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_product_versions WHERE product='b16-prod' AND version='2.0.0'`).Scan(&leftoverRows); err != nil || leftoverRows != 0 {
		t.Fatalf("audit failure left %d versions: %v", leftoverRows, err)
	}
	noStagedFiles()
	if _, err := h.DB.ExecContext(ctx, `ALTER TABLE audit_platform_logs DROP CONSTRAINT reject_import`); err != nil {
		t.Fatal(err)
	}

	// While the first import has staged just one file, a competing request
	// can finish on the same connection. Only the winner may publish.
	h.DB.SetMaxOpenConns(1)
	faultSvc.OnBeforeCopyArtifact = func(i int, _ version.ArtifactEntry) error {
		if i == 0 {
			return nil
		}
		var count int
		if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_product_versions WHERE product='b16-prod' AND version='2.0.0'`).Scan(&count); err != nil || count != 0 {
			t.Fatalf("partially published version count=%d error=%v", count, err)
		}
		_, err := cleanSvc.ImportManifestV2(ctx, version.ImportRequest{SourcePath: relV2}, "initial-admin", "admin", "user")
		return err
	}
	if _, err := faultSvc.ImportManifestV2(ctx, version.ImportRequest{SourcePath: relV2}, "initial-admin", "admin", "user"); err == nil || !strings.Contains(err.Error(), "已存在") {
		t.Fatalf("concurrent import result: %v", err)
	}
	noStagedFiles()
	// Two packages shared between versions, plus one shared script, SQL, rollback SQL and YAML.
	var versions, blocks int
	if err := h.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM delivery_product_versions WHERE product='b16-prod'),(SELECT count(*) FROM artifact_blocks)`).Scan(&versions, &blocks); err != nil || versions != 2 || blocks != 2+len(v1.Files)+len(v1.Scripts) {
		t.Fatalf("published versions=%d, distinct blocks=%d, err=%v", versions, blocks, err)
	}

	// 4. Missing SQL file path fails import!
	relBadSQL := sampleproduct.WriteManifest(t, h.KitRoot, "b16/bad-sql", map[string]any{
		"formatVersion": 2,
		"connections":   []version.ConnectionSpec{{Name: "store"}},
		"product":       "b16-badsql",
		"name":          "缺失SQL测试",
		"version":       "1.0.0",
		"services": []map[string]any{
			{"name": "db-svc", "app": "b16-badsql", "tier": "M1", "connection": "store", "sqlFile": "does-not-exist.sql", "sqlVersion": "1.0.0", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
		},
	}, map[string]string{})
	badSQLResp := h.DoRaw(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": relBadSQL}, nil)
	_ = badSQLResp.Body.Close()
	if badSQLResp.StatusCode == http.StatusCreated {
		t.Fatal("expected missing SQL file path to fail import")
	}

	// Invalid bytes hidden in a comment must not turn a malformed import
	// into an inconsistent or unreadable published version.
	badSQL := sampleproduct.WriteManifest(t, h.KitRoot, "b16/encoding", map[string]any{
		"formatVersion": 2, "connections": []version.ConnectionSpec{{Name: "store"}},
		"product": "b16-badsql", "name": "编码错误", "version": "1.0.0",
		"services": []map[string]any{
			{"name": "db-svc", "app": "b16-badsql", "tier": "M1", "connection": "store", "sqlFile": "bad.sql", "sqlVersion": "1.0.0", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
		},
	}, map[string]string{"bad.sql": "/* \xff */ SELECT 1;\n"})
	if _, err := cleanSvc.ImportManifestV2(ctx, version.ImportRequest{SourcePath: badSQL}, "initial-admin", "admin", "user"); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatalf("binary SQL comment accepted or reported incorrectly: %v", err)
	}
	noStagedFiles()

	// 5. Missing template artifact for a service with templateRef fails import!
	relBadTpl := sampleproduct.WriteManifest(t, h.KitRoot, "b16/bad-tpl", map[string]any{
		"formatVersion": 2,
		"product":       "b16-badtpl",
		"name":          "缺失模板制品测试",
		"version":       "1.0.0",
		"services": []map[string]any{
			{"name": "tpl-svc", "app": "b16-badtpl", "tier": "M2", "templateRef": "missing-tpl", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
		},
	}, map[string]string{})
	badTplResp := h.DoRaw(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": relBadTpl}, nil)
	_ = badTplResp.Body.Close()
	if badTplResp.StatusCode == http.StatusCreated {
		t.Fatal("expected missing template artifact to fail import")
	}
}

// 取得两把锁并核实目录后，重试和启动都能回收中断的引入。
func TestBundledTemplateImportPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	const script = "echo $ZONE $PRIVATE"
	importDoc := func(doc string, status int) {
		t.Helper()
		path := sampleproduct.WriteManifest(t, h.KitRoot, "bundle", map[string]any{
			"formatVersion": 2, "product": "orders", "name": "订单", "version": "1.0",
			"services":    []map[string]any{{"name": "api", "app": "orders", "tier": "M2", "templateRef": "install", "artifactRefs": []string{"art-install"}}},
			"artifactory": []map[string]any{{"id": "art-install", "name": "install.json", "type": "file", "service_name": "api", "version": "1", "path": "install.json", "size": len(doc), "checksum_sha256": sampleproduct.Checksum(doc)}},
			"parameters": []map[string]any{
				{"key": "ZONE", "scope": "environment", "type": "string", "defaultValue": "region"},
				{"key": "ZONE", "scope": "service", "service": "api", "type": "string", "defaultValue": "service-region"},
				{"key": "PRIVATE", "scope": "service", "service": "api", "type": "secret", "defaultValue": "hidden-value"},
			},
			"scripts": []map[string]any{{"name": "install", "service": "api", "action": "install", "type": "shell", "path": "install.sh", "sha256": sampleproduct.Checksum(script)}},
		}, map[string]string{"install.json": doc, "install.sh": script})
		var raw json.RawMessage
		h.API(http.MethodPost, n06System+"/import", version.ImportRequest{SourcePath: path}, status, &raw)
		if status != http.StatusCreated {
			return
		}
		var id string
		for _, endpoint := range []string{"import", "detail"} {
			if endpoint == "detail" {
				h.API(http.MethodGet, n06Detail(id), nil, http.StatusOK, &raw)
			}
			var pv version.ProductVersion
			if err := json.Unmarshal(raw, &pv); err != nil || pv.ID == "" ||
				len(pv.Services) != 1 || pv.Services[0].TemplateRef != "install" ||
				len(pv.Scripts) != 1 || pv.Scripts[0].SHA256 != sampleproduct.Checksum(script) ||
				len(pv.Artifacts) != 1 || pv.Artifacts[0].Size == 0 {
				t.Fatalf("%s lost version metadata: %v", endpoint, err)
			}
			id = pv.ID
			for _, marker := range []string{`"content":`, `"templateDoc":`, `"storageLocation":`, `"sourceDir":`, script, h.KitRoot} {
				if strings.Contains(string(raw), marker) {
					t.Errorf("%s includes %q", endpoint, marker)
				}
			}
		}
		internal, err := h.Server.Versions.GetVersion(t.Context(), id)
		if err != nil || len(internal.Scripts) != 1 || internal.Scripts[0].SHA256 != sampleproduct.Checksum(script) || internal.Scripts[0].FileID == "" ||
			len(internal.Services) != 1 || len(internal.Services[0].TemplateDoc) == 0 {
			t.Fatalf("missing internal script or template: %v", err)
		}
	}
	for _, doc := range []string{
		`{"steps":"bad"}`,
		`{"steps":[{"type":"script","config":{"scriptContent":"echo wrong"}}]}`,
		`{"steps":[{"type":"script","config":{"scriptContent":"echo $ZONE $PRIVATE","hosts":["dev-host"]}}]}`,
		`{"steps":[{"type":"script","config":{"scriptContent":"echo $ZONE $PRIVATE","params":{"ZONE":"${PRIVATE}"}}}]}`,
		`{"steps":[{"type":"script","config":{"scriptContent":"echo $ZONE $PRIVATE","params":{"PRIVATE":"literal"}}}]}`,
		`{"steps":[{"type":"script","config":{"scriptContent":"echo $ZONE $PRIVATE"}},{"type":"script","config":{"scriptContent":"echo $ZONE $PRIVATE"}}]}`,
		`{"steps":[{"type":"script","config":{"scriptContent":"echo $ZONE $PRIVATE"}},{"type":"startStep"}]}`,
		`{"steps":[{"type":"startStep","disable":true}]}`,
		`{"steps":[{"type":"startStep","key":"a"},{"type":"sleepStep","key":"b"},{"type":"script","config":{"scriptContent":"echo $ZONE $PRIVATE"},"dependsOn":["a"]}]}`,
		`{"steps":[{"type":"startStep"}],"parameters":[{"key":"ZONE","type":"bool"}]}`,
		`{"steps":[{"type":"startStep","policy":{"onFailure":"continue"}}]}`,
		`{"steps":[]}`,
		`{"steps":[{"stepType":"script","script":"echo hidden"}]}`,
		`{"steps":[{"type":"serviceCheck"}]}`,
		`{"steps":[{"type":"sqlTool","config":{"sqlFile":"init.sql","password":"hidden"}}]}`,
		`{"steps":[{"type":"script","config":{"scriptContent":"echo ready","params":{"count":1}}}]}`,
		`{"steps":[{"type":"sleepStep","config":{"seconds":-1}}]}`,
		`{"steps":[{"type":"startStep","policy":{"retryIntervalSeconds":-1}}]}`,
		`{"steps":[{"type":"startStep","policy":{"batchSize":-1}}]}`,
		`{"steps":[{"type":"script","config":{"scriptContent":"echo ready","params":{"count":null}}}]}`,
		`{"steps":[{"type":"script","config":{"scriptContent":"echo ${MISSING}"}}]}`,
		`{"steps":[{"key":"a","type":"startStep","dependsOn":["a"]}]}`,
		`{"steps":[{"type":"script","config":{"scriptContent":"exit 0"}}],"parameters":[{"key":"TARGET_HOSTS","type":"bool"}]}`,
		`{"steps":[{"type":"script","config":{"scriptContent":"exit 0","hosts":"${TARGET_HOSTS}"}}]}`,
		`{"steps":[{"type":"script","config":{"scriptContent":"exit 0"}}],"parameters":[{"key":"TARGET_HOSTS","type":"host"}]}`,
		`{"steps":[{"type":"startStep"}],"parameters":[{"key":"p","type":"host"},{"key":"p","type":"string"}]}`,
		`{"version":123,"steps":[{"type":"startStep"}]}`,
		`{"version":"release/1","steps":[{"type":"startStep"}]}`,
		`{"version":"..","steps":[{"type":"startStep"}]}`,
		`{"version":"beta?copy","steps":[{"type":"startStep"}]}`,
		`{"version":" preview ","steps":[{"type":"startStep"}]}`,
		`{"version":"v\t1","steps":[{"type":"startStep"}]}`,
	} {
		importDoc(doc, http.StatusUnprocessableEntity)
	}
	importDoc(strings.Repeat(" ", 8<<20)+`{"name":"安装","version":"1.2","steps":[{"type":"script","config":{"scriptContent":"echo $ZONE $PRIVATE"}}]}`, http.StatusCreated)
	var good bool
	err := h.DB.QueryRow(`SELECT NOT (template_doc ? 'parameters') AND NOT (template_doc#>'{steps,0,config}' ? 'hosts')
	AND template_doc->>'version'='1.2' AND NOT (template_doc#>'{steps,0,config}' ? 'scriptContent')
	AND template_doc#>>'{steps,0,config,params,ZONE}'='${ZONE}'
	AND NOT (template_doc#>'{steps,0,config,params}' ? 'PRIVATE')
	AND template_doc::text NOT LIKE '%hidden-value%'
	FROM delivery_version_services WHERE template_ref='install'`).Scan(&good)
	if err != nil || !good {
		t.Fatalf("invalid prepared parameters, err=%v", err)
	}
}

func TestArtifactNamesDistinctPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	// One pair shares a joined name. A second pair collides with the temporary suffix.
	cases := []struct{ id, file, content string }{
		{"app", "linux-run", "first"},
		{"app-linux", "run", "second"},
		{"kit", "item-file.part", "third"},
		{"kit-item", "file", "fourth"},
	}
	var artifacts []map[string]string
	files := map[string]string{}
	for _, c := range cases {
		artifacts = append(artifacts, map[string]string{"id": c.id, "type": "package", "path": c.file, "checksum_sha256": sampleproduct.Checksum(c.content)})
		files[c.file] = c.content
	}
	rel := sampleproduct.WriteManifest(t, h.KitRoot, "distinct", map[string]any{
		"formatVersion": 2, "product": "example", "version": "1.0.0", "name": "独立存储", "artifactory": artifacts,
		"services": []map[string]any{{"name": "catalog", "deployMode": "none"}},
	}, files)
	var v version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", version.ImportRequest{SourcePath: rel}, http.StatusCreated, &v)
	for _, c := range cases {
		if got := storedContent(t, h, v.ID, c.id); got != c.content {
			t.Errorf("%s: got %q, want %q", c.id, got, c.content)
		}
	}
}

func TestVersionComponentIdentity(t *testing.T) {
	v := version.ProductVersion{Services: []version.ServiceSpec{{Name: "api", SQLVersion: "1", SQLFile: "db.sql", SQLRollbackFile: "undo.sql", ContainerManifest: "api.yaml"}}}
	service := &v.Services[0]
	digest := func() version.ServiceComponentDigests { return version.ComputeServiceComponentDigests(v)["api"] }
	if d := digest(); d.SQLDigest != "" || d.SQLRollbackDigest != "" || d.ContainerManifestDigest != "" {
		t.Error("a file name is not a content digest")
	}
	v.Files = []version.VersionFile{{ServiceName: "api", Kind: "sql", RelPath: "db.sql", SHA256: sampleproduct.Checksum("SELECT 1")}}
	before := digest()
	service.SQLVersion = "2"
	if next := digest(); next.SQLDigest != before.SQLDigest || next.Combined == before.Combined || len(next.ChangesFrom(before)) != 1 {
		t.Error("changing only SQL version must be visible in both plan identity and diff")
	}
	service.DefaultSpec = map[string]string{"cpu": "2\nmemory=4"}
	before = digest()
	service.DefaultSpec = map[string]string{"cpu": "2", "memory": "4"}
	if digest().Combined == before.Combined {
		t.Error("distinct service specifications were treated as one")
	}
}

func TestVersionComponentTargetChecks(t *testing.T) {
	digest := func(mode string, checks ...version.CheckSpec) version.ServiceComponentDigests {
		pv := version.ProductVersion{Services: []version.ServiceSpec{{Name: "api", DeployMode: mode, Checks: checks}}}
		return version.ComputeServiceComponentDigests(pv)["api"]
	}
	host := version.CheckSpec{Kind: "process", Name: "进程"}
	before := digest("host", host)
	host.TargetKind = "host"
	container := version.CheckSpec{Kind: "workload", Name: "应用", TargetKind: "container"}
	dual := digest("dual", host, container)
	if len(dual.UpgradeChanges(before, "host")) != 0 || len(dual.ChangesFrom(before)) == 0 {
		t.Error("adding container support changed host delivery or hid the product diff")
	}
	host.Name = "进程检查"
	changed := digest("dual", host, container)
	if list := changed.UpgradeChanges(dual, "host"); len(list) != 1 || list[0].Category != "检查项" || len(changed.UpgradeChanges(dual, "container")) != 0 {
		t.Error("a host check should affect only host delivery")
	}
	both := digest("dual", host, container, version.CheckSpec{Kind: "http", Name: "健康检查"})
	for _, target := range []string{"host", "container"} {
		if len(both.UpgradeChanges(changed, target)) != 1 {
			t.Errorf("%s did not include a common check", target)
		}
	}
}

func TestVersionFileDeclarationsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	run := func(q string, args ...any) { t.Helper(); execVersionFixture(t, h.DB, q, args...) }
	run(`INSERT INTO delivery_product_versions(id,product,version,manifest_sha256) VALUES('v','erp','1','sample');
 INSERT INTO delivery_version_services(id,version_id,service_name,sql_file,sql_rollback_file,container_manifest) VALUES
 ('db','v','db','init.sql','undo.sql',''),('web','v','web','','','web.yaml')`)
	files := []struct{ kind, name, path string }{{"sql", "db", "init.sql"}, {"sql_rollback", "db", "undo.sql"}, {"container_manifest", "web", "web.yaml"}}
	for _, f := range files {
		testkit.SaveVersionFile(t, h.DB, "v", f.name, f.kind, f.path, "test")
	}
	load := func() error { _, err := h.Server.Versions.GetVersion(t.Context(), "v"); return err }
	if err := load(); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		run(`UPDATE delivery_version_files SET rel_path='wrong' WHERE kind=$1`, f.kind)
		if load() == nil {
			t.Errorf("mismatched %s path accepted", f.kind)
		}
		run(`UPDATE delivery_version_files SET rel_path=$2 WHERE kind=$1`, f.kind, f.path)
	}
	testkit.RequireForeignKeyViolation(t, h.DB, `UPDATE delivery_version_files SET file_id='absent'`)
	run(`DELETE FROM delivery_version_files WHERE kind='sql_rollback'`)
	if load() == nil {
		t.Error("missing rollback file accepted")
	}
	h.API("GET", n06Diff("v", "v"), nil, 500, nil)
}

func TestInvalidContainerManifestBeforeImportPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	body := map[string]any{"formatVersion": 2, "product": "early", "version": "1.0.0",
		"services": []map[string]any{{"name": "orders", "app": "early", "tier": "M3", "deployMode": "container", "containerManifest": "svc.yaml"}}}
	for _, content := range []string{"", "kind: ConfigMap", "kind: Namespace\nmetadata: {name: cluster}", "kind: Secret\nstringData: {password: fixture-private}\n---\nmetadata: ["} {
		rel := sampleproduct.WriteManifest(t, h.KitRoot, "early/1", body, map[string]string{"svc.yaml": content})
		resp := h.DoRaw("POST", "/api/v1/system/product-versions/import", map[string]any{"sourcePath": rel}, nil)
		raw, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != 422 || !strings.Contains(string(raw), "orders") || !strings.Contains(string(raw), "svc.yaml") || strings.Contains(string(raw), "fixture-private") {
			t.Fatalf("invalid baseline error: status=%d err=%v", resp.StatusCode, err)
		}
	}
	const good = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: example}\ndata: {url: '${URL}'}\n---\nkind: Service\nmetadata: {name: orders}\n"
	rel := sampleproduct.WriteManifest(t, h.KitRoot, "early/1", body, map[string]string{"svc.yaml": good})
	h.API("POST", n06System+"/import", version.ImportRequest{SourcePath: rel}, 422, nil)
	body["parameters"] = []map[string]any{{"key": "URL", "scope": "environment", "type": "string"}}
	rel = sampleproduct.WriteManifest(t, h.KitRoot, "early/1", body, map[string]string{"svc.yaml": good})
	h.API("POST", "/api/v1/system/product-versions/import", map[string]any{"sourcePath": rel}, 201, nil)
}
