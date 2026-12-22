package version_test

import (
	"cmp"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/testkit/sampleproduct"
)

// Whoever builds a package reads the refusal to fix it, so an import that fails
// names the service, script, file or line at fault. Paths on the server and
// system error texts stay out of the answer.
func TestImportFailureNamesTheProblemPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	const script, pkg = "#!/bin/sh\necho ok\n", "es package\n"
	files := map[string]string{"/install.sh": script, "/es.tar.gz": pkg}
	manifest := func() map[string]any {
		return map[string]any{
			"formatVersion": 2, "product": "es", "version": "1.0.0",
			"artifactory": []map[string]any{{"id": "pkg", "type": "package", "name": "es.tar.gz", "service_name": "es",
				"version": "1.0.0", "path": "/es.tar.gz", "checksum_sha256": sha256Hex(pkg), "size": len(pkg)}},
			"services": []map[string]any{{"name": "es", "app": "es", "tier": "M1", "deployMode": "release", "artifactRefs": []string{"pkg"}}},
			"scripts": []map[string]any{{"name": "es-install", "service": "es", "action": "install", "type": "shell",
				"path": "/install.sh", "sha256": sha256Hex(script)}},
		}
	}
	entry := func(m map[string]any, list string) map[string]any { return m[list].([]map[string]any)[0] }
	refused := func(rel, want string) {
		t.Helper()
		resp := h.DoRaw(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, nil)
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Error struct{ Message string }
		}
		if resp.StatusCode != http.StatusUnprocessableEntity || json.Unmarshal(raw, &body) != nil || body.Error.Message != want {
			t.Fatalf("HTTP %d %s\nwant %q", resp.StatusCode, raw, want)
		}
		for _, private := range []string{h.KitRoot, "no such file", "a directory", "openat"} {
			if strings.Contains(string(raw), private) {
				t.Fatalf("the answer shows %q: %s", private, raw)
			}
		}
	}

	wrongSum := strings.Repeat("0", 64)
	for name, tc := range map[string]struct {
		change func(m map[string]any, files map[string]string)
		want   string
	}{
		"script missing": {func(_ map[string]any, f map[string]string) { delete(f, "/install.sh") },
			"脚本 es-install 的文件 install.sh 不存在"},
		"script is a directory": {func(m map[string]any, f map[string]string) {
			entry(m, "scripts")["path"] = "/scripts"
			f["/scripts/install.sh"] = script
		}, "脚本 es-install 的文件 scripts 读取失败，请检查它的类型和平台进程的读取权限"},
		"script changed": {func(m map[string]any, _ map[string]string) { entry(m, "scripts")["sha256"] = wrongSum },
			"脚本 es-install SHA-256 校验失败（期望 " + wrongSum + "，实际 " + sha256Hex(script) + "）"},
		"artifact missing": {func(_ map[string]any, f map[string]string) { delete(f, "/es.tar.gz") },
			"制品 es.tar.gz 不存在"},
		"artifact changed": {func(_ map[string]any, f map[string]string) { f["/es.tar.gz"] = "other\n" },
			"制品 es.tar.gz SHA-256 校验失败（期望 " + sha256Hex(pkg) + "，实际 " + sha256Hex("other\n") + "）"},
		"unknown artifact": {func(m map[string]any, _ map[string]string) { entry(m, "services")["artifactRefs"] = []string{"none"} },
			"服务 es 引用了不存在的制品 none"},
		"no way to deploy": {func(m map[string]any, _ map[string]string) { delete(m, "scripts") },
			"服务 es 没有可执行的部署方式：版本里没有该服务的部署脚本、SQL 或容器清单"},
		"tier": {func(m map[string]any, _ map[string]string) { entry(m, "services")["tier"] = "M9" },
			`服务 es 的层级 "M9" 无效（仅支持 M1/M2/M3）`},
		"SQL missing": {func(m map[string]any, _ map[string]string) { entry(m, "services")["sqlFile"] = "/init.sql" },
			"服务 es 的 SQL 文件 /init.sql 不存在"},
		"container manifest missing": {func(m map[string]any, _ map[string]string) { entry(m, "services")["containerManifest"] = "/es.yaml" },
			"服务 es 的容器清单 /es.yaml 不存在"},
		"template parameter": {func(m map[string]any, f map[string]string) {
			const tpl = `{"heap":"${ES_HEAP}"}`
			f["/es.json"] = tpl
			m["artifactory"] = append(m["artifactory"].([]map[string]any), map[string]any{"id": "art-es", "type": "template", "name": "es.json",
				"version": "1.0.0", "path": "/es.json", "checksum_sha256": sha256Hex(tpl), "size": len(tpl)})
			maps.Copy(entry(m, "services"), map[string]any{"deployMode": "template", "templateRef": "es"})
		}, "服务 es 的模板引用了清单中未定义的参数：ES_HEAP"},
	} {
		t.Run(name, func(t *testing.T) {
			m, f := manifest(), maps.Clone(files)
			tc.change(m, f)
			refused(writeB16Fixture(t, h.KitRoot, "refused/"+strings.ReplaceAll(name, " ", "-"), m, f), tc.want)
		})
	}

	raw := func(name, text string) string {
		t.Helper()
		path := filepath.Join(h.KitRoot, name)
		if err := cmp.Or(os.MkdirAll(filepath.Dir(path), 0o755), os.WriteFile(path, []byte(text), 0o644)); err != nil {
			t.Fatal(err)
		}
		return name
	}
	refused(raw("comma.json", "{\n \"formatVersion\": 2,\n}"), "清单第 3 行附近不是有效的 JSON")
	refused(raw("list.json", "[]"), "清单的最外层必须是 JSON 对象")
	refused(raw("type.json", "{\n \"formatVersion\": 2,\n \"services\": [{\"deployTimeoutSeconds\": \"600\"}]\n}"),
		"清单第 3 行 services.deployTimeoutSeconds 的类型不对")
	refused("none/manifest.json", "交付齐套源目录（delivery.kit_root）里没有这个文件")

	// The artifact store cannot be created below a regular file.
	versions := h.Server.ProductVersionService()
	versions.ArtifactStoreRoot = filepath.Join(h.KitRoot, "comma.json", "store")
	good := writeB16Fixture(t, h.KitRoot, "good", manifest(), files)
	refused(good, "版本制品库目录（software.package_root）写入失败，请确认平台进程有权限写入")
	versions.ArtifactStoreRoot = filepath.Join(h.KitRoot, "blocked")
	blocker := raw("blocked/versions/.staging", "")
	refused(good, "版本制品库里的 .staging 不是普通目录，请管理员检查")
	if err := os.Remove(filepath.Join(h.KitRoot, blocker)); err != nil {
		t.Fatal(err)
	}
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": good}, http.StatusCreated, nil)
}
