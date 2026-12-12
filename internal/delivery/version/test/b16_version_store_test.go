package version_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/conf"
	"hiops/internal/delivery/version"
	"hiops/internal/testkit/sampleproduct"
)

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func writeB16Fixture(t *testing.T, kitRoot, subDir string, manifest map[string]any, files map[string]string) string {
	t.Helper()
	dir := filepath.Join(kitRoot, filepath.FromSlash(subDir))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for rel, content := range files {
		full := filepath.Join(dir, filepath.FromSlash(strings.TrimPrefix(rel, "/")))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "manifest-v2.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	return filepath.ToSlash(filepath.Join(subDir, "manifest-v2.json"))
}

// TestB16TwoPhaseAtomicImportNoOverwriteAndVersionFilesPostgres verifies B16:
//  1. Duplicate import of an existing version fails BEFORE copying anything and never alters the first version's artifact SHA-256;
//  2. Fault injection when copying the 2nd artifact cleans up both the 'importing' DB row and the .staging directory;
//  3. Pre-existing target directory on disk refuses import without overwriting;
//  4. Missing SQL path, missing template artifact, and empty ArtifactStoreRoot all fail closed;
//  5. conf.Config.Warnings warns when software.package_root is empty;
//  6. Imported SQL / rollback SQL / container manifest files are persisted into delivery_version_files with verified SHA-256 digests.
func TestB16TwoPhaseAtomicImportNoOverwriteAndVersionFilesPostgres(t *testing.T) {
	ctx := context.Background()
	h := sampleproduct.NewClusterHarness(t, 0)

	// Config check warning when software.package_root is empty.
	cfg := conf.Default()
	cfg.Software.PackageRoot = ""
	warns := cfg.Warnings(conf.Secrets{})
	foundPkgWarn := false
	for _, w := range warns {
		if strings.Contains(w, "software.package_root") {
			foundPkgWarn = true
			break
		}
	}
	if !foundPkgWarn {
		t.Fatalf("expected conf.Config.Warnings to include software.package_root warning, got %v", warns)
	}

	art1 := "original-artifact-v1\n"
	art2 := "second-artifact-v1\n"
	sql1 := "CREATE TABLE IF NOT EXISTS b16_t (id int PRIMARY KEY);\n"
	rb1 := "DROP TABLE IF EXISTS b16_t;\n"
	k8s1 := "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: web\n"
	sc1 := "#!/bin/sh\necho ok\n"

	relV1 := writeB16Fixture(t, h.KitRoot, "b16/1.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b16-prod",
		"name":          "原子引入测试产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a1", "type": "package", "name": "app1.conf", "service_name": "app-svc", "version": "1.0.0", "path": "/app1.conf", "checksum_sha256": sha256Hex(art1), "size": len(art1)},
			{"id": "a2", "type": "package", "name": "app2.conf", "service_name": "app-svc", "version": "1.0.0", "path": "/app2.conf", "checksum_sha256": sha256Hex(art2), "size": len(art2)},
		},
		"services": []map[string]any{
			{"name": "db-svc", "app": "b16-prod", "tier": "M1", "deployMode": "template", "sqlFile": "/db/init.sql", "sqlRollbackFile": "/db/rollback.sql", "sqlVersion": "b16-1.0.0", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			{"name": "app-svc", "app": "b16-prod", "tier": "M2", "deployMode": "release", "artifactRefs": []string{"a1", "a2"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120},
			{"name": "web-k8s", "app": "b16-prod", "tier": "M3", "deployMode": "container", "containerManifest": "/k8s/web.yaml", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
		},
		"scripts": []map[string]any{
			{"name": "app-install", "service": "app-svc", "action": "install", "type": "shell", "path": "/install.sh", "sha256": sha256Hex(sc1)},
		},
	}, map[string]string{
		"/app1.conf":       art1,
		"/app2.conf":       art2,
		"/db/init.sql":     sql1,
		"/db/rollback.sql": rb1,
		"/k8s/web.yaml":    k8s1,
		"/install.sh":      sc1,
	})

	// 1. First import succeeds and stores SQL, rollback SQL, and container manifest in delivery_version_files.
	var v1 version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": relV1}, http.StatusCreated, &v1)
	if len(v1.Files) != 3 {
		t.Fatalf("expected 3 version files (sql, sql_rollback, container_manifest), got %+v", v1.Files)
	}
	fileDigests := map[string]string{}
	for _, f := range v1.Files {
		fileDigests[f.ServiceName+":"+f.Kind] = f.SHA256
	}
	if fileDigests["db-svc:sql"] != sha256Hex(sql1) ||
		fileDigests["db-svc:sql_rollback"] != sha256Hex(rb1) ||
		fileDigests["web-k8s:container_manifest"] != sha256Hex(k8s1) {
		t.Fatalf("unexpected version file digests: %+v", fileDigests)
	}

	// Find first artifact's stored location on disk and record its SHA-256.
	var storedPath string
	if err := h.DB.QueryRowContext(ctx, `SELECT storage_location FROM delivery_version_artifacts WHERE version_id=$1 AND artifact_id='a1'`, v1.ID).Scan(&storedPath); err != nil {
		t.Fatal(err)
	}
	origDiskBytes, err := os.ReadFile(storedPath)
	if err != nil {
		t.Fatalf("read stored artifact %s: %v", storedPath, err)
	}
	if sha256Hex(string(origDiskBytes)) != sha256Hex(art1) {
		t.Fatalf("stored artifact digest mismatch: got %s want %s", sha256Hex(string(origDiskBytes)), sha256Hex(art1))
	}

	// Rewrite the kit source with modified bytes for the SAME product+version and try to re-import:
	// MUST fail BEFORE touching disk, leaving storedPath's SHA-256 completely intact!
	art1Modified := "TAMPERED-OVERWRITE-ATTEMPT-V1\n"
	relV1Dup := writeB16Fixture(t, h.KitRoot, "b16/1.0.0-dup", map[string]any{
		"formatVersion": 2,
		"product":       "b16-prod",
		"name":          "原子引入测试产品",
		"version":       "1.0.0",
		"artifactory": []map[string]any{
			{"id": "a1", "type": "package", "name": "app1.conf", "service_name": "app-svc", "version": "1.0.0", "path": "/app1.conf", "checksum_sha256": sha256Hex(art1Modified), "size": len(art1Modified)},
			{"id": "a2", "type": "package", "name": "app2.conf", "service_name": "app-svc", "version": "1.0.0", "path": "/app2.conf", "checksum_sha256": sha256Hex(art2), "size": len(art2)},
		},
		"services": []map[string]any{
			{"name": "app-svc", "app": "b16-prod", "tier": "M2", "deployMode": "release", "artifactRefs": []string{"a1", "a2"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120},
		},
		"scripts": []map[string]any{
			{"name": "app-install", "service": "app-svc", "action": "install", "type": "shell", "path": "/install.sh", "sha256": sha256Hex(sc1)},
		},
	}, map[string]string{
		"/app1.conf":  art1Modified,
		"/app2.conf":  art2,
		"/install.sh": sc1,
	})
	dupResp := h.DoRaw(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": relV1Dup}, nil)
	_ = dupResp.Body.Close()
	if dupResp.StatusCode == http.StatusCreated {
		t.Fatal("expected duplicate import of b16-prod@1.0.0 to be rejected")
	}
	afterDiskBytes, err := os.ReadFile(storedPath)
	if err != nil {
		t.Fatal(err)
	}
	if sha256Hex(string(afterDiskBytes)) != sha256Hex(art1) {
		t.Fatalf("duplicate import overwrote existing artifact on disk! got %s want %s", sha256Hex(string(afterDiskBytes)), sha256Hex(art1))
	}

	// 2. Direct service tests: empty ArtifactStoreRoot, fault injection on 2nd artifact, and leftover target dir.
	emptyStoreSvc := version.NewService(version.Options{DB: h.DB, KitRoot: h.KitRoot, ArtifactStoreRoot: ""})
	if _, err := emptyStoreSvc.ImportManifestV2(ctx, version.ImportRequest{ManifestRelPath: relV1}, "u1", "admin", "user"); err == nil || !strings.Contains(err.Error(), "software.package_root") {
		t.Fatalf("expected empty ArtifactStoreRoot error mentioning software.package_root, got %v", err)
	}

	storeRoot := t.TempDir()
	relV2 := writeB16Fixture(t, h.KitRoot, "b16/2.0.0", map[string]any{
		"formatVersion": 2,
		"product":       "b16-prod",
		"name":          "原子引入测试产品",
		"version":       "2.0.0",
		"artifactory": []map[string]any{
			{"id": "a1", "type": "package", "name": "app1.conf", "service_name": "app-svc", "version": "2.0.0", "path": "/app1.conf", "checksum_sha256": sha256Hex(art1), "size": len(art1)},
			{"id": "a2", "type": "package", "name": "app2.conf", "service_name": "app-svc", "version": "2.0.0", "path": "/app2.conf", "checksum_sha256": sha256Hex(art2), "size": len(art2)},
		},
		"services": []map[string]any{
			{"name": "app-svc", "app": "b16-prod", "tier": "M2", "deployMode": "release", "artifactRefs": []string{"a1", "a2"}, "defaultReplicas": 1, "deployTimeoutSeconds": 120},
		},
		"scripts": []map[string]any{
			{"name": "app-install", "service": "app-svc", "action": "install", "type": "shell", "path": "/install.sh", "sha256": sha256Hex(sc1)},
		},
	}, map[string]string{
		"/app1.conf":  art1,
		"/app2.conf":  art2,
		"/install.sh": sc1,
	})
	faultSvc := version.NewService(version.Options{
		DB:                h.DB,
		KitRoot:           h.KitRoot,
		ArtifactStoreRoot: storeRoot,
		OnBeforeCopyArtifact: func(index int, a version.ArtifactEntry) error {
			if index == 1 {
				return errors.New("模拟拷贝第二个制品失败")
			}
			return nil
		},
	})
	if _, err := faultSvc.ImportManifestV2(ctx, version.ImportRequest{ManifestRelPath: relV2}, "u1", "admin", "user"); err == nil || !strings.Contains(err.Error(), "模拟拷贝第二个制品失败") {
		t.Fatalf("expected injected fault error, got %v", err)
	}
	// Verify DB row for b16-prod@2.0.0 was cleaned up!
	var leftoverRows int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_product_versions WHERE product='b16-prod' AND version='2.0.0'`).Scan(&leftoverRows); err != nil || leftoverRows != 0 {
		t.Fatalf("expected 0 leftover DB rows after fault injection, got %d err=%v", leftoverRows, err)
	}
	// Verify .staging directory has no leftover staging dirs!
	if entries, err := os.ReadDir(filepath.Join(storeRoot, "versions", ".staging")); err == nil && len(entries) > 0 {
		t.Fatalf("expected empty .staging dir after fault cleanup, found %d entries", len(entries))
	}
	// Verify final dir was NOT created!
	finalV2Dir := filepath.Join(storeRoot, "versions", "b16-prod", "2.0.0")
	if _, err := os.Stat(finalV2Dir); !os.IsNotExist(err) {
		t.Fatalf("expected final dir %s not to exist after fault, stat err=%v", finalV2Dir, err)
	}

	// 3. Pre-existing leftover finalDir refuses import without overwriting!
	if err := os.MkdirAll(finalV2Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	sentinel := filepath.Join(finalV2Dir, "sentinel.txt")
	if err := os.WriteFile(sentinel, []byte("keep-me"), 0o644); err != nil {
		t.Fatal(err)
	}
	cleanSvc := version.NewService(version.Options{DB: h.DB, KitRoot: h.KitRoot, ArtifactStoreRoot: storeRoot})
	if _, err := cleanSvc.ImportManifestV2(ctx, version.ImportRequest{ManifestRelPath: relV2}, "u1", "admin", "user"); err == nil || !strings.Contains(err.Error(), "目标目录已存在") {
		t.Fatalf("expected pre-existing finalDir rejection, got %v", err)
	}
	if b, err := os.ReadFile(sentinel); err != nil || string(b) != "keep-me" {
		t.Fatalf("sentinel file in pre-existing target dir was modified/deleted: %q err=%v", string(b), err)
	}

	// 4. Missing SQL file path fails import!
	relBadSQL := writeB16Fixture(t, h.KitRoot, "b16/bad-sql", map[string]any{
		"formatVersion": 2,
		"product":       "b16-badsql",
		"name":          "缺失SQL测试",
		"version":       "1.0.0",
		"services": []map[string]any{
			{"name": "db-svc", "app": "b16-badsql", "tier": "M1", "deployMode": "template", "sqlFile": "/does-not-exist.sql", "sqlVersion": "1.0.0", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
		},
	}, map[string]string{})
	badSQLResp := h.DoRaw(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": relBadSQL}, nil)
	_ = badSQLResp.Body.Close()
	if badSQLResp.StatusCode == http.StatusCreated {
		t.Fatal("expected missing SQL file path to fail import")
	}

	// 5. Missing template artifact for deployMode='template' with templateRef fails import!
	relBadTpl := writeB16Fixture(t, h.KitRoot, "b16/bad-tpl", map[string]any{
		"formatVersion": 2,
		"product":       "b16-badtpl",
		"name":          "缺失模板制品测试",
		"version":       "1.0.0",
		"services": []map[string]any{
			{"name": "tpl-svc", "app": "b16-badtpl", "tier": "M2", "deployMode": "template", "templateRef": "missing-tpl", "defaultReplicas": 1, "deployTimeoutSeconds": 120},
		},
	}, map[string]string{})
	badTplResp := h.DoRaw(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": relBadTpl}, nil)
	_ = badTplResp.Body.Close()
	if badTplResp.StatusCode == http.StatusCreated {
		t.Fatal("expected missing template artifact to fail import")
	}
}
