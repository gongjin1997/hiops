package version_test

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"hiops/internal/delivery/version"
	"hiops/internal/testkit/sampleproduct"
)

const directoryPath = "orders/1.0.0"
const directoryYAML = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: api}\n"
const directoryScript = "#!/bin/sh\nset -eu\ntest -s \"$HIOPS_ARTIFACT_DIR/order.jar\"\n"

func TestVersionSourceSuggestionsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	const route = n06System + "/sources"
	seedVisibleVersions(t, h)
	for _, d := range []string{"sample/v1", "sample/v10", "sample/v11", "ignored/.hidden", ".staging/x", "other/bad name"} {
		sampleproduct.WriteKitFiles(t, h.KitRoot, d, map[string]string{"api/api.jar": "test"})
	}
	// 已有 sample/v2。若有清单，目录名不一定等于清单中的产品和版本，引入前不能排除。
	sampleproduct.WriteKitFiles(t, h.KitRoot, "sample/v2", map[string]string{"manifest-v2.json": "not read"})
	sampleproduct.WriteKitFiles(t, h.KitRoot, "notes/x", map[string]string{"notes.md": "x"})
	if err := os.Symlink(filepath.Join(h.KitRoot, "sample"), filepath.Join(h.KitRoot, "linked")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(h.KitRoot, "sample", "v10"), filepath.Join(h.KitRoot, "sample", "alias")); err != nil {
		t.Fatal(err)
	}
	var result struct {
		Items []string `json:"items"`
	}
	h.API(http.MethodGet, route, nil, http.StatusOK, &result)
	if !slices.Equal(result.Items, []string{"sample/v10", "sample/v11", "sample/v2"}) {
		t.Fatalf("suggested %q", result.Items)
	}
	reader, _ := n06Account(t, h, "source-viewer", h.EnvID, "read")
	reader.get(t, route, http.StatusForbidden, nil)
	for i := range 55 {
		sampleproduct.WriteKitFiles(t, h.KitRoot, fmt.Sprintf("app/r%02d", i), map[string]string{"api/install.sh": directoryScript})
	}
	h.API(http.MethodGet, route, nil, http.StatusOK, &result)
	if len(result.Items) != 50 || !slices.IsSorted(result.Items) {
		t.Fatalf("expected a bounded sorted result: %d", len(result.Items))
	}
}

func TestVersionSourceUnavailablePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	const route = n06System + "/sources"
	var result version.VersionSources
	h.API(http.MethodGet, route, nil, http.StatusOK, &result)
	if result.Items == nil || len(result.Items) > 0 {
		t.Fatalf("empty directory: %v", result)
	}
	if err := os.Remove(h.KitRoot); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, route, nil},
		{http.MethodPost, n06System + "/import", version.ImportRequest{SourcePath: directoryPath}},
	} {
		resp := h.DoRaw(tc.method, tc.path, tc.body, nil)
		raw, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(raw), "无法打开交付源目录") || strings.Contains(string(raw), h.KitRoot) {
			t.Errorf("%s status %d: %s, err=%v", tc.path, resp.StatusCode, raw, err)
		}
	}
}

func TestDirectoryVersionSourcePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	const jar = "order-jar-content"
	root := sampleproduct.WriteKitFiles(t, h.KitRoot, directoryPath, map[string]string{
		"api/order.jar": jar, "api/install.sh": directoryScript, "api/deployment.yaml": directoryYAML,
		// A declaration can cross the former shared 8 MiB budget. All four checks must survive.
		"api/checks.json": strings.Repeat(" ", 8<<20) + `[
            {"name":"主机服务","kind":"process","target":"java"},
            {"name":"主机端口","kind":"http","target":"http://localhost:${HIOPS_PORT}"},
            {"name":"容器","kind":"workload"},
            {"name":"网关","kind":"http","target":"https://example.org/ready","retries":1}
        ]`,
		"orders-db/init.sql": "SELECT 1;\n", "orders-db/rollback.sql": "SELECT 2;\n",
		"agent/agent.jar": "agent", "agent/template.json": `{"name":"安装代理","steps":[{"type":"script","key":"setup","name":"安装","config":{"scriptContent":"test -s \"$HIOPS_ARTIFACT_DIR/agent.jar\"\n"}}]}`,
		"worker/deployment.yaml": strings.Replace(directoryYAML, "api}", "worker}", 1),
	})
	req := version.ImportRequest{SourcePath: " " + directoryPath + " "}
	var pv version.ProductVersion
	h.API("POST", n06System+"/import", req, http.StatusCreated, &pv)
	if pv.ID == "" || pv.Product != "orders" || pv.Version != "1.0.0" || pv.SignedVerified || pv.ManifestSHA256 == "" ||
		len(pv.Connections) != 1 || pv.Connections[0].Name != "orders-db" || len(pv.Services) != 4 ||
		len(pv.Scripts) != 2 || len(pv.Files) != 4 || len(pv.Artifacts) != 3 || pv.Templates["agent"].Name != "安装代理" {
		t.Fatalf("unexpected version: %+v", pv)
	}
	for _, s := range pv.Services {
		if s.Name == "api" && (len(s.Checks) != 4 || s.Checks[0].Execution != "node" || s.Checks[0].TargetKind != "host" ||
			s.Checks[1].TargetKind != "host" || s.Checks[2].TargetKind != "container" || s.Checks[3].TargetKind != "" ||
			s.Checks[3].Execution != "platform" || s.Checks[3].TimeoutSeconds != 10 || s.Checks[3].IntervalSeconds != 1 || s.Checks[1].ExpectedCode != 200 || s.Checks[0].TimeoutSeconds != 15) {
			t.Fatalf("deployment checks: %+v", s.Checks)
		}
		if s.DeployMode != map[string]string{"api": "dual", "agent": "host", "worker": "container", "orders-db": "database"}[s.Name] ||
			(s.Name == "orders-db" && (s.Tier != "M1" || s.Connection != "orders-db" || s.SQLVersion != pv.Version)) {
			t.Fatalf("unexpected service: %+v", s)
		}
	}
	var raw []byte
	if err := h.DB.QueryRow("SELECT manifest_json FROM delivery_product_versions WHERE id=$1", pv.ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var m version.ManifestV2
	if err := json.Unmarshal(raw, &m); err != nil || m.FormatVersion != 2 || len(m.Artifactory) != 3 || len(m.Services) != 4 || m.Services[0].Name != "agent" || m.Services[1].Name != "api" {
		t.Fatalf("unexpected generated manifest: %v %s", err, raw)
	}
	a := m.Artifactory[2]
	if a.Path != "api/order.jar" || a.ChecksumSHA256 != sampleproduct.Checksum(jar) || a.Size != int64(len(jar)) {
		t.Fatalf("jar: %+v", a)
	}
	if _, err := os.Stat(filepath.Join(root, "manifest-v2.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("source changed: %v", err)
	}
	// A repeated standard-directory import must detect the immutable version before re-reading a changed package.
	if err := os.Truncate(filepath.Join(root, "api/order.jar"), 0); err != nil {
		t.Fatal(err)
	}
	resp := h.DoRaw("POST", n06System+"/import", req, nil)
	defer resp.Body.Close()
	body, readErr := io.ReadAll(resp.Body)
	if readErr != nil || resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(body), "产品版本已存在") {
		t.Fatalf("duplicate status=%d body=%s err=%v", resp.StatusCode, body, readErr)
	}

	pub, priv, err := sampleproduct.GenerateSigningKeyPair()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.1.0", sampleproduct.BuildOptions{LargeArtifactBytes: 64 << 10, SigningKey: priv}); err != nil {
		t.Fatal(err)
	}
	// 清单优先。即使目录中有额外的声明，也不能被拼入签名版本。
	if err := os.WriteFile(filepath.Join(h.KitRoot, "1.1.0", sampleproduct.ProductCode, "parameters.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	var signed version.ProductVersion
	h.API("POST", n06System+"/import", version.ImportRequest{
		SourcePath: "1.1.0/" + sampleproduct.ProductCode, RequireSignature: true, PublicKeyBase64: base64.StdEncoding.EncodeToString(pub),
	}, http.StatusCreated, &signed)
	if !signed.SignedVerified || signed.Product != sampleproduct.ProductCode || signed.Version != "1.1.0" {
		t.Fatalf("did not use signed manifest: %+v", signed)
	}
}

func TestDirectoryRejectsAmbiguityPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	reject := func(t *testing.T, req any, want string) {
		t.Helper()
		resp := h.DoRaw("POST", n06System+"/import", req, nil)
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(raw), want) {
			t.Fatalf("expected 422 with %q, got %d %s, err=%v", want, resp.StatusCode, raw, err)
		}
	}
	for i, tc := range []struct {
		want  string
		files map[string]string
	}{
		{"版本目录为空", nil},
		{"参数数组", map[string]string{"parameters.json": "null", "api/deployment.yaml": directoryYAML}},
		{"参数数组", map[string]string{"parameters.json": `[{"other":true}]`, "api/deployment.yaml": directoryYAML}},
		{"重复定义", map[string]string{"parameters.json": `[{"key":"DB_HOST","scope":"environment","type":"string"},{"key":"DB_HOST","scope":"environment","type":"string"}]`, "api/deployment.yaml": directoryYAML}},
		{"保留键", map[string]string{"parameters.json": `[{"key":"HIOPS_PORT","scope":"environment","type":"string"}]`, "api/deployment.yaml": directoryYAML}},
		{"声明参数", map[string]string{"parameters.json": `[{"key":"DB_HOST","scope":"service","service":"api","targetKind":"host","type":"string"}]`, "api/install.sh": directoryScript, "api/order.jar": "x", "api/deployment.yaml": directoryYAML + "data: {host: '${DB_HOST}'}\n"}},
		{"只放服务子目录", map[string]string{"order.jar": "jar"}},
		{"多个 JAR", map[string]string{"api/a.jar": "x", "api/b.jar": "x", "api/install.sh": directoryScript}},
		{"数据库和应用", map[string]string{"db/init.sql": "SELECT 1;", "db/deployment.yaml": directoryYAML}},
		{"SQL 脚本内容为空", map[string]string{"db/init.sql": "-- just a comment"}},
		{"事务控制", map[string]string{"db/init.sql": "SELECT 1; COMMIT;"}},
		{"事务控制", map[string]string{"db/init.sql": "SELECT 1;", "db/rollback.sql": "/* old */ BEGIN; SELECT 2; END;"}},
		{"init.sql 缺失", map[string]string{"db/rollback.sql": "SELECT 1;"}},
		{"无法识别", map[string]string{"api/deployment.yaml": directoryYAML, "api/other": "x"}},
		{"install.sh", map[string]string{"api/app.jar": "x"}},
		{"没有对应", map[string]string{"template.json": "{}", "api/deployment.yaml": directoryYAML}},
		{"没有对应", map[string]string{"install.sh": directoryScript, "worker/deployment.yaml": directoryYAML, "db/init.sql": "SELECT 1;", "api/api.jar": "x", "api/install.sh": directoryScript}},
		{"二选一", map[string]string{"install.sh": directoryScript, "template.json": "{}", "api/app.jar": "x"}},
		{"模板制品", map[string]string{"template.json": "{}", "api/app.jar": "x"}},
		{"检查项数组", map[string]string{"api/deployment.yaml": directoryYAML, "api/checks.json": `[{"typo":""}]`}},
		{"检查项数组", map[string]string{"api/deployment.yaml": directoryYAML, "api/checks.json": "null"}},
		{"检查目标", map[string]string{"api/deployment.yaml": directoryYAML, "api/checks.json": `[{"name":"服务","kind":"tcp"}]`}},
		{"host", map[string]string{"api/deployment.yaml": directoryYAML, "api/checks.json": `[{"name":"服务","kind":"tcp","execution":"node","target":"localhost:8070"}]`}},
		{"database", map[string]string{"api/deployment.yaml": directoryYAML, "api/checks.json": `[{"name":"服务","kind":"connection"}]`}},
		{"HTTP", map[string]string{"db/init.sql": "SELECT 1;", "db/checks.json": `[{"name":"连接","kind":"connection","expectedCode":200}]`}},
		{"检查", map[string]string{"api/deployment.yaml": directoryYAML, "api/checks.json": `[{"name":"服务","kind":"workload","retries":-3}]`}},
		{"SERVICE_URL", map[string]string{"api/deployment.yaml": directoryYAML, "api/checks.json": `[{"name":"服务","kind":"http","target":"${SERVICE_URL}"}]`}},
		{"container", map[string]string{"api/deployment.yaml": directoryYAML, "api/app.jar": "x", "api/install.sh": directoryScript, "api/checks.json": `[{"name":"服务","kind":"workload","targetKind":"host"}]`}},
		{"普通文件", map[string]string{"api/nested/install.sh": directoryScript}},
		{"", map[string]string{"manifest-v2.json": "{", "api/deployment.yaml": directoryYAML}},
		{"空文件", map[string]string{"api/app.jar": "", "api/install.sh": directoryScript}},
		{"SQL 脚本内容为空", map[string]string{"db/init.sql": "\n "}},
		{"内容不能为空", map[string]string{"api/app.jar": "x", "api/install.sh": ""}},
		{"声明参数", map[string]string{"api/deployment.yaml": directoryYAML + "data: {host: '${DB_HOST}'}\n"}},
	} {
		t.Run(fmt.Sprintf("layout-%d", i), func(t *testing.T) {
			dir := fmt.Sprintf("orders/1.0.%d", i)
			sampleproduct.WriteKitFiles(t, h.KitRoot, dir, tc.files)
			reject(t, version.ImportRequest{SourcePath: dir}, tc.want)
		})
	}
	for _, key := range []string{"env", "limit", "hosts", "targetHosts"} {
		dir := "orders/bad-" + key
		sampleproduct.WriteKitFiles(t, h.KitRoot, dir, map[string]string{"api/app.jar": "x", "template.json": fmt.Sprintf(`{"steps":[{"type":"script","config":{"scriptContent":"echo ${%s}"}}]}`, key)})
		reject(t, version.ImportRequest{SourcePath: dir}, "未定义的参数 "+key)
	}
	const dir = "orders/2.0.0"
	root := sampleproduct.WriteKitFiles(t, h.KitRoot, dir, map[string]string{"api/deployment.yaml": directoryYAML})
	reject(t, version.ImportRequest{SourcePath: dir, RequireSignature: true}, "签名")
	reject(t, version.ImportRequest{SourcePath: dir, PublicKeyBase64: base64.StdEncoding.EncodeToString(make([]byte, 32))}, "签名")
	h.API("POST", n06System+"/import", map[string]any{"manifestRelPath": dir}, http.StatusBadRequest, nil)
	if err := os.Symlink(filepath.Join(t.TempDir(), "missing"), filepath.Join(root, "manifest-v2.json")); err != nil {
		t.Fatal(err)
	}
	reject(t, version.ImportRequest{SourcePath: dir}, "")
	var count int
	if err := h.DB.QueryRow("SELECT count(*) FROM delivery_product_versions").Scan(&count); err != nil || count != 0 {
		t.Fatalf("versions=%d err=%v", count, err)
	}
}

func TestDirectoryDetectsChangedArtifactPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	root := sampleproduct.WriteKitFiles(t, h.KitRoot, directoryPath, map[string]string{"api/order.jar": "before", "api/install.sh": directoryScript})
	svc := version.NewService(version.Options{DB: h.DB, KitRoot: h.KitRoot,
		OnBeforeCopyArtifact: func(_ int, a version.ArtifactEntry) error {
			return os.WriteFile(filepath.Join(root, a.Path), []byte("change"), 0600)
		},
	})
	if _, err := svc.ImportManifestV2(t.Context(), version.ImportRequest{SourcePath: directoryPath}, "initial-admin", "admin", "user"); err == nil || !strings.Contains(err.Error(), "摘要") {
		t.Fatalf("changed artifact: %v", err)
	}
	var count int
	if err := h.DB.QueryRow("SELECT count(*) FROM delivery_product_versions").Scan(&count); err != nil || count != 0 {
		t.Fatalf("versions=%d err=%v", count, err)
	}
}

func TestDirectoryTemplateSelectionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	const shared = `{"name":"通用安装","steps":[{"type":"script","config":{"scriptContent":"echo shared"}}]}`
	const local = `{"name":"单独安装","steps":[{"type":"script","config":{"scriptContent":"echo local"}}]}`
	sampleproduct.WriteKitFiles(t, h.KitRoot, directoryPath, map[string]string{
		"template.json": shared,
		"api/app.jar":   "api", "api/deployment.yaml": directoryYAML,
		"agent/app.jar": "agent", "agent/template.json": local,
		"web/order.jar": "web", "web/install.sh": directoryScript,
		"db/init.sql":            "SELECT 1;",
		"worker/deployment.yaml": strings.Replace(directoryYAML, "api}", "worker}", 1),
	})
	var pv version.ProductVersion
	h.API("POST", n06System+"/import", version.ImportRequest{SourcePath: directoryPath}, 201, &pv)
	if len(pv.Templates) != 2 || pv.Templates["api"].Name != "通用安装" || pv.Templates["agent"].Name != "单独安装" || len(pv.Scripts) != 3 {
		t.Fatalf("template selection: %v, scripts=%d", pv.Templates, len(pv.Scripts))
	}
	for _, s := range pv.Services {
		want := map[string]string{"api": "template.json", "agent": "agent"}[s.Name]
		if s.TemplateRef != want || s.Name == "api" && s.DeployMode != "dual" {
			t.Fatalf("service %s: %q %s", s.Name, s.TemplateRef, s.DeployMode)
		}
	}
	// An explicit manifest has the same service isolation but controls its references.
	rel := sampleproduct.WriteManifest(t, h.KitRoot, "explicit", map[string]any{
		"formatVersion": 2, "product": "orders", "name": "订单", "version": "2.0.0",
		"services":    []map[string]any{{"name": "api", "app": "orders", "templateRef": "java"}, {"name": "worker", "app": "orders", "templateRef": "java"}},
		"artifactory": []map[string]any{{"id": "art-java", "name": "common.json", "type": "template", "path": "common.json", "size": len(shared), "checksum_sha256": sampleproduct.Checksum(shared)}},
	}, map[string]string{"common.json": shared})
	var v version.ProductVersion
	h.API("POST", n06System+"/import", version.ImportRequest{SourcePath: rel}, 201, &v)
	if len(v.Artifacts) != 1 || len(v.Scripts) != 2 || v.Templates["api"].Name != "通用安装" || v.Templates["worker"].Name != "通用安装" || v.Scripts[0].Name == v.Scripts[1].Name {
		t.Fatalf("shared template: %v, scripts=%d", v.Templates, len(v.Scripts))
	}
}

func TestSharedInstallationSourcePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	const custom = "#!/bin/sh\necho custom\n"
	sampleproduct.WriteKitFiles(t, h.KitRoot, directoryPath, map[string]string{
		"install.sh": directoryScript, "api/order.jar": "api",
		"local/order.jar": "local", "local/install.sh": custom,
		"templated/order.jar": "x", "templated/template.json": `{"name":"专用","steps":[{"type":"script","config":{"scriptContent":"echo dedicated"}}]}`,
		"worker/deployment.yaml": directoryYAML, "db/init.sql": "SELECT 1;",
	})
	var pv version.ProductVersion
	h.API("POST", n06System+"/import", version.ImportRequest{SourcePath: directoryPath}, 201, &pv)
	if len(pv.Scripts) != 3 || len(pv.Templates) != 1 || pv.Templates["templated"].Name != "专用" {
		t.Fatalf("shared script applied to wrong services: scripts=%d templates=%v", len(pv.Scripts), pv.Templates)
	}
	got := map[string]string{}
	for _, sc := range pv.Scripts {
		got[sc.Service] = sc.SHA256
	}
	if got["api"] != sampleproduct.Checksum(directoryScript) || got["local"] != sampleproduct.Checksum(custom) {
		t.Fatal("local installation must take precedence")
	}

	// 一个源文件对应两项声明。复用文件读取结果不能跳过后一个声明的摘要校验。
	for _, valid := range []bool{false, true} {
		var scripts, services []map[string]any
		for _, name := range []string{"a", "b"} {
			sum := sampleproduct.Checksum(custom)
			if name == "b" && !valid {
				sum = sampleproduct.Checksum("different")
			}
			services = append(services, map[string]any{"name": name, "app": "shared", "deployMode": "host"})
			scripts = append(scripts, map[string]any{"name": name + "-install", "service": name, "action": "install", "type": "shell", "path": "install.sh", "sha256": sum})
		}
		rel := sampleproduct.WriteManifest(t, h.KitRoot, "shared-explicit", map[string]any{"formatVersion": 2, "product": "shared", "name": "共用脚本", "version": "1.0", "services": services, "scripts": scripts, "artifactory": []any{}}, map[string]string{"install.sh": custom})
		status := http.StatusUnprocessableEntity
		if valid {
			status = http.StatusCreated
		}
		h.API(http.MethodPost, n06System+"/import", version.ImportRequest{SourcePath: rel}, status, nil)
	}
}

func TestOpenHandExampleDirectoryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	const source = "choerodon-register/0.9.0"
	root := filepath.Join(h.KitRoot, source)
	if err := os.CopyFS(root, os.DirFS(filepath.Join("../../../../../docs/examples", source))); err != nil {
		t.Fatal(err)
	}
	const jar = "fixture for directory parsing"
	if err := os.WriteFile(filepath.Join(root, "register/app.jar"), []byte(jar), 0600); err != nil {
		t.Fatal(err)
	}
	var v version.ProductVersion
	h.API(http.MethodPost, n06System+"/import", version.ImportRequest{SourcePath: source}, http.StatusCreated, &v)
	if len(v.Services) != 1 || len(v.Scripts) != 1 || len(v.Artifacts) != 1 ||
		v.Artifacts[0].Path != "register/app.jar" || v.Artifacts[0].ChecksumSHA256 != sampleproduct.Checksum(jar) {
		t.Fatalf("unexpected product: %+v", v)
	}
	s := v.Services[0]
	if s.Name != "register" || s.DeployMode != "dual" || v.Scripts[0].Service != s.Name || v.Scripts[0].Path != "register/install.sh" ||
		s.ContainerManifest != "register/deployment.yaml" || len(s.Checks) != 2 {
		t.Fatalf("expected one service with two deployment targets: %+v", s)
	}
	wantParams := map[string]string{"JAVA_HOME": "host", "IMAGE_REF": "container"}
	for _, p := range v.Parameters {
		if p.Service != s.Name || p.Scope != "service" || p.TargetKind == "" || wantParams[p.Key] != p.TargetKind {
			t.Fatalf("unexpected parameter: %+v", p)
		}
		delete(wantParams, p.Key)
	}
	wantChecks := map[string]string{"host": "http", "container": "workload"}
	for _, c := range s.Checks {
		if c.Kind == "" || c.Kind != wantChecks[c.TargetKind] || (c.TargetKind == "host" && c.Execution != "node") {
			t.Fatalf("unexpected check: %+v", c)
		}
		delete(wantChecks, c.TargetKind)
	}
	if len(wantParams)+len(wantChecks) != 0 {
		t.Fatalf("missing definitions: %v %v", wantParams, wantChecks)
	}
}
