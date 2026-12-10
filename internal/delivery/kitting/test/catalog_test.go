package kitting_test

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/kitting"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
	"hiops/internal/objectstore"
	"hiops/internal/store"
)

func TestKittingStructureAndModelResolve(t *testing.T) {
	db := isolatedDB(t)
	if _, err := db.Exec(artifact.RulesSchema + artifact.RepositorySchema + artifact.UnifiedArtifactRulesSchema + artifact.PackageSchema + kitting.PackageWorkSchema + kitting.KittingWorkSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ops_project_category_t(projectcode,name) VALUES('retail','零售');
 INSERT INTO legacy_deploy_project(id,name,version) VALUES ('engineering','工程','1.2.3.4'),
 ('engineering-vendor-solution','旧三级方案清单','1.2.3.4'),
 ('engineering-vendor-product','旧三级产品清单','1.2.3.4'),
 ('engineering-vendor-service','旧三级服务清单','1.2.3.4'),
 ('engineering-missing-items','缺制品数组清单','1.2.3.4'),
 ('engineering-missing-version','缺版本号清单','1.2.3.4');`); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	file := func(name, data string) {
		t.Helper()
		absolute := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(absolute), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(absolute, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	standard := wire.Object{"id": "original", "name": "retail", "version": "1.2.3.4", "kitting_type": "standard",
		"artifactory": []wire.Object{
			{"id": "family", "type": "file", "tag_info": "build,s3", "directory": "/build/", "path": "/api/3.1/api.zip"},
			{"id": "engine", "type": "file", "tag_info": "build", "directory": "/build/", "path": "/service/3.1/service.dat"},
		},
	}
	file("1.2.3.4/retail/package.json", wire.Document(standard))
	file("1.2.3.4/vendor/solution.json", `{"KittingID":"product","Type":"Solution","Name":"LegacySuite","Product":[{"path":"/bundles/worker.zip"}]}`)
	file("1.2.3.4/vendor/product.json", `{"KittingID":"product","Type":"Product","Product":[{"path":"/nested/worker.zip"}]}`)
	file("1.2.3.4/vendor/service.json", `{"KittingID":"service","Type":"Service-Product","Artifacts":[{"path":"/api/2.0/leaf.tar"}]}`)
	file("1.2.3.4/invalid/missing-items.json", `{"version":"1.2.3.4","name":"empty"}`)
	file("1.2.3.4/invalid/missing-version.json", `{"name":"no-version","artifactory":[{"type":"file","path":"/api/1.0/a.txt"}]}`)

	mux := http.NewServeMux()
	registerKittingMux(mux, db, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Test-Role") == "viewer" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			r.Header.Set("userid", "isolated-reviewer")
			next.ServeHTTP(w, r)
		})
	}, wire.Options{VersionSourceDir: root, KittingRegistryURL: "https://example.test", KittingRegistryNamespace: "project"})
	call := func(endpoint string, in wire.Object, code string) wire.Object {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(wire.Document(in)))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		var out wire.Object
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out["code"] != code {
			t.Fatalf("%s: wanted %s got HTTP %d %s", endpoint, code, w.Code, w.Body)
		}
		return out
	}

	input := wire.Object{"projectcode": "retail", "name": "retail", "version": "1.2.3.4", "importType": "local",
		"jsonName": "package.json", "pathPrefix": "destination", "artifactory": standard["artifactory"]}
	foundation := wire.RuleFoundationPrefix + "structure"
	call(foundation, input, "200")
	call(foundation, input, "200")
	var first, second string
	query := `SELECT min(metadata->>'byname'),max(metadata->>'byname') FROM ` + store.LegacyTablePrefix + `package_versions WHERE metadata->>'projectcode'='retail'`
	if err := db.QueryRow(query).Scan(&first, &second); err != nil || first != "1.2.3.4(retail)" || second != "1.2.3.4(retail1)" {
		t.Fatalf("generated names %q %q (%v)", first, second, err)
	}

	model := wire.RuleModelPrefix + "manage/resolve"
	request := wire.Object{"projectId": "engineering", "version": "1.2.3.4", "jsonPath": "1.2.3.4/retail/package.json", "serviceFilters": []string{"api"}}
	viewer := httptest.NewRequest(http.MethodPost, model, strings.NewReader(wire.Document(request)))
	viewer.Header.Set("X-Test-Role", "viewer")
	denied := httptest.NewRecorder()
	mux.ServeHTTP(denied, viewer)
	if denied.Code != http.StatusForbidden {
		t.Fatal("viewer resolved an engineering project")
	}
	reply := call(model, request, "200")
	if reply["data"].(map[string]any)["type"] != "platform" {
		t.Fatalf("expected platform kitting type, got %v", reply)
	}
	call(model, request, "200")

	var count int
	var artifactPath string
	if err := db.QueryRow(`SELECT count(*),max(metadata->>'origpath') FILTER(WHERE metadata->>'type'<>'json')
 FROM `+store.LegacyTablePrefix+`package_items WHERE version_id='engineering'`).Scan(&count, &artifactPath); err != nil || count != 2 || artifactPath != "1.2.3.4/retail/build/api/3.1/api.zip" {
		t.Fatalf("platform projection: %d %q (%v)", count, artifactPath, err)
	}

	// Legacy 3-level vendor manifests and malformed manifests must all be rejected with "不支持的清单格式".
	rejected := []struct {
		id       string
		jsonPath string
	}{
		{"engineering-vendor-solution", "1.2.3.4/vendor/solution.json"},
		{"engineering-vendor-product", "1.2.3.4/vendor/product.json"},
		{"engineering-vendor-service", "1.2.3.4/vendor/service.json"},
		{"engineering-missing-items", "1.2.3.4/invalid/missing-items.json"},
		{"engineering-missing-version", "1.2.3.4/invalid/missing-version.json"},
	}
	for _, tc := range rejected {
		out := call(model, wire.Object{"projectId": tc.id, "version": "1.2.3.4", "jsonPath": tc.jsonPath}, "201")
		if wire.Str(out["message"]) != "不支持的清单格式" {
			t.Fatalf("%s: expected message '不支持的清单格式', got %+v", tc.jsonPath, out)
		}
		if err := db.QueryRow(`SELECT count(*) FROM `+store.LegacyTablePrefix+`package_versions WHERE id=$1`, tc.id).Scan(&count); err != nil || count != 0 {
			t.Fatalf("%s: rejected manifest wrote %d records (%v)", tc.jsonPath, count, err)
		}
	}
}

func extractDocJSONExample(t *testing.T, docPath, name string) string {
	t.Helper()
	raw, err := os.ReadFile(docPath)
	if err != nil {
		t.Fatalf("read %s: %v", docPath, err)
	}
	startMarker := "<!-- example:" + name + " -->"
	endMarker := "<!-- /example:" + name + " -->"
	text := string(raw)
	start := strings.Index(text, startMarker)
	if start < 0 {
		t.Fatalf("missing start marker %s in %s", startMarker, docPath)
	}
	section := text[start+len(startMarker):]
	end := strings.Index(section, endMarker)
	if end < 0 {
		t.Fatalf("missing end marker %s in %s", endMarker, docPath)
	}
	section = section[:end]
	fenceStart := strings.Index(section, "```json")
	if fenceStart < 0 {
		t.Fatalf("missing ```json fence in example %s", name)
	}
	section = section[fenceStart+len("```json"):]
	fenceEnd := strings.Index(section, "```")
	if fenceEnd < 0 {
		t.Fatalf("unterminated ```json fence in example %s", name)
	}
	payload := strings.TrimSpace(section[:fenceEnd])
	if !json.Valid([]byte(payload)) {
		t.Fatalf("example %s is not valid JSON:\n%s", name, payload)
	}
	return payload
}

func newTestOCIRegistry(t *testing.T) (*httptest.Server, *sync.Mutex, map[string][]byte) {
	t.Helper()
	var mu sync.Mutex
	blobs := map[string][]byte{}
	manifests := map[string][]byte{}
	uploads := map[string]struct{}{}
	seq := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodHead && strings.Contains(r.URL.Path, "/blobs/"):
			digest := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			data, ok := blobs[digest]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			w.Header().Set("Docker-Content-Digest", digest)
			w.Header().Set("Content-Length", strconv.Itoa(len(data)))
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/blobs/uploads/"):
			seq++
			id := "u-" + strconv.Itoa(seq)
			uploads[id] = struct{}{}
			w.Header().Set("Location", r.URL.Path+id)
			w.WriteHeader(http.StatusAccepted)
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/blobs/uploads/"):
			digest := r.URL.Query().Get("digest")
			data, err := io.ReadAll(r.Body)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sum := sha256.Sum256(data)
			actual := "sha256:" + hex.EncodeToString(sum[:])
			if digest != actual {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			blobs[digest] = data
			w.Header().Set("Docker-Content-Digest", digest)
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "/manifests/"):
			data, err := io.ReadAll(r.Body)
			if err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			sum := sha256.Sum256(data)
			actual := "sha256:" + hex.EncodeToString(sum[:])
			manifests[r.URL.Path] = data
			w.Header().Set("Docker-Content-Digest", actual)
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodHead && strings.Contains(r.URL.Path, "/manifests/"):
			data, ok := manifests[r.URL.Path]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			sum := sha256.Sum256(data)
			w.Header().Set("Docker-Content-Digest", "sha256:"+hex.EncodeToString(sum[:]))
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &mu, manifests
}

func TestKittingDocExamplesImportCheckAndTransfer(t *testing.T) {
	docPath := filepath.Join("..", "..", "..", "..", "docs", "交付清单格式.md")
	standardManifest := extractDocJSONExample(t, docPath, "standard-manifest")
	slimManifest := extractDocJSONExample(t, docPath, "slim-manifest")
	slimBuildJSON := extractDocJSONExample(t, docPath, "slim-build-json")
	slimRootFSList := extractDocJSONExample(t, docPath, "slim-rootfs-list")

	db := isolatedDB(t)
	if _, err := db.Exec(artifact.RulesSchema + artifact.RepositorySchema + artifact.UnifiedArtifactRulesSchema + artifact.PackageSchema + kitting.PackageWorkSchema + kitting.KittingWorkSchema + preparation.PreparationSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO legacy_deploy_project(id,name,version) VALUES
 ('doc-standard','文档标准示例工程','1.2.0'),
 ('doc-slim','文档精简示例工程','1.2.0')`); err != nil {
		t.Fatal(err)
	}

	var storeMu sync.Mutex
	objects := map[string]string{}
	objectStore := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			storeMu.Lock()
			body, ok := objects[r.URL.Path]
			storeMu.Unlock()
			if !ok {
				http.NotFound(w, r)
				return
			}
			_, _ = io.WriteString(w, body)
		case http.MethodPut:
			body, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			storeMu.Lock()
			objects[r.URL.Path] = string(body)
			storeMu.Unlock()
			w.WriteHeader(http.StatusOK)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer objectStore.Close()

	registry, regMu, manifests := newTestOCIRegistry(t)

	kitRoot := t.TempDir()
	writeBytes := func(rel string, data []byte) {
		t.Helper()
		full := filepath.Join(kitRoot, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, data, 0600); err != nil {
			t.Fatal(err)
		}
	}

	// Build a deterministic ZIP bundle matching the SHA-256 declared in docs/交付清单格式.md.
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	zf, err := zw.CreateHeader(&zip.FileHeader{Name: "bin/app.sh", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(zf, "#!/bin/sh\necho ok\n"); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	// Build a real Docker image archive and a stripped slim archive missing its base layer.
	fullImage := dockerImageFixture(t)
	imageParts := map[string][]byte{}
	tr := tar.NewReader(bytes.NewReader(fullImage))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		imageParts[hdr.Name] = body
	}
	var dockerManifest []struct {
		Config string
		Layers []string
	}
	if err := json.Unmarshal(imageParts["manifest.json"], &dockerManifest); err != nil {
		t.Fatal(err)
	}
	delete(imageParts, dockerManifest[0].Layers[0])
	var slimImageBuf bytes.Buffer
	tw := tar.NewWriter(&slimImageBuf)
	for name, body := range imageParts {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(body))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	// Stage standard example files directly from docs/交付清单格式.md.
	writeBytes("1.2.0/retail/package.json", []byte(standardManifest))
	writeBytes("1.2.0/retail/orders/1.2.0/orders-deploy.json", []byte(`{"steps":[]}`))
	writeBytes("1.2.0/retail/orders/1.2.0/orders-bundle.zip", zipBuf.Bytes())
	writeBytes("1.2.0/retail/orders/1.2.0/env-params.json", []byte(`{"env":"prod"}`))
	writeBytes("1.2.0/retail/orders/1.2.0/orders-api.tar", fullImage)

	// Stage slim example files directly from docs/交付清单格式.md.
	writeBytes("1.2.0/retail-slim/package.json", []byte(slimManifest))
	writeBytes("1.2.0/retail-slim/reduce/target/build.json", []byte(slimBuildJSON))
	writeBytes("1.2.0/retail-slim/reduce/target/default-rootfs-list.json", []byte(slimRootFSList))
	writeBytes("1.2.0/retail-slim/reduce/target/runtime/runtime-base.tar", fullImage)
	writeBytes("1.2.0/retail-slim/reduce/target/images/orders-api.tar", slimImageBuf.Bytes())

	opts := wire.Options{
		VersionSourceDir:         kitRoot,
		KittingRegistryURL:       registry.URL,
		KittingRegistryNamespace: "fixture",
		Storage: objectstore.ObjectStore{
			Endpoint:      objectStore.URL,
			DefaultBucket: "target",
			AccessKey:     "fixture-ak",
			SecretKey:     "fixture-sk",
		},
	}
	mux := http.NewServeMux()
	registerKittingMux(mux, db, nil, opts)
	base := wire.RuleModelPrefix + "manage/"
	call := func(method, endpoint string, body wire.Object, wantCode string) wire.Object {
		t.Helper()
		var reader io.Reader
		if body != nil {
			reader = strings.NewReader(wire.Document(body))
		}
		req := httptest.NewRequest(method, base+endpoint, reader)
		req.Header.Set("userid", "doc-tester")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		var out wire.Object
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil || wire.Str(out["code"]) != wantCode {
			t.Fatalf("%s %s: want code %s got HTTP %d %s", method, endpoint, wantCode, w.Code, w.Body)
		}
		return out
	}
	drain := func(expected int) {
		t.Helper()
		for i := 0; i <= expected; i++ {
			worked, err := kitting.ProcessPackageWork(context.Background(), db, opts)
			if err != nil || worked != (i < expected) {
				t.Fatalf("drain step %d/%d: worked=%v err=%v", i, expected, worked, err)
			}
		}
	}

	// 1. Standard example: import (resolve) -> check -> transfer (push).
	stdReq := wire.Object{"projectId": "doc-standard", "version": "1.2.0", "jsonPath": "1.2.0/retail/package.json"}
	resolved := call(http.MethodPost, "resolve", stdReq, "200")["data"].(map[string]any)
	if resolved["type"] != "platform" || resolved["count"] != float64(5) {
		t.Fatalf("standard resolve unexpected result: %+v", resolved)
	}
	call(http.MethodPost, "check", stdReq, "200")
	drain(5)
	var checked int
	if err := db.QueryRow(`SELECT count(*) FROM ` + store.LegacyTablePrefix + `package_items
 WHERE version_id='doc-standard' AND metadata->>'isorigpackexist'='1'`).Scan(&checked); err != nil || checked != 5 {
		t.Fatalf("standard source check: expected 5 verified items, got %d (%v)", checked, err)
	}
	pushed := call(http.MethodPost, "push", stdReq, "200")["data"].(map[string]any)
	if pushed["count"] != float64(5) {
		t.Fatalf("standard push unexpected count: %+v", pushed)
	}
	drain(5)
	status := call(http.MethodGet, "service/checkStatus?projectId=doc-standard", nil, "200")["data"].(map[string]any)
	if status["status"] != "complete" {
		t.Fatalf("standard checkStatus not complete: %+v", status)
	}
	storeMu.Lock()
	gotTemplate := objects["/target/1.2.0/templates/orders/orders-deploy.json"]
	gotUnpacked := objects["/target/1.2.0/packages/orders/bin/app.sh"]
	gotParams := objects["/target/1.2.0/params/orders/env-params.json"]
	storeMu.Unlock()
	if gotTemplate != `{"steps":[]}` || !strings.Contains(gotUnpacked, "echo ok") || gotParams != `{"env":"prod"}` {
		t.Fatalf("standard transferred objects mismatch: tpl=%q pkg=%q params=%q", gotTemplate, gotUnpacked, gotParams)
	}
	regMu.Lock()
	_, imagePushed := manifests["/v2/fixture/orders-api/manifests/1.2.0"]
	delete(manifests, "/v2/fixture/orders-api/manifests/1.2.0")
	regMu.Unlock()
	if !imagePushed {
		t.Fatal("standard container image was not pushed to OCI registry")
	}

	// 2. Slim recovery example: import (resolve) -> check -> restore & transfer (push).
	slimReq := wire.Object{"projectId": "doc-slim", "version": "1.2.0", "jsonPath": "1.2.0/retail-slim/package.json"}
	slimResolved := call(http.MethodPost, "resolve", slimReq, "200")["data"].(map[string]any)
	if slimResolved["type"] != "platform" || slimResolved["count"] != float64(5) {
		t.Fatalf("slim resolve unexpected result: %+v", slimResolved)
	}
	call(http.MethodPost, "check", slimReq, "200")
	drain(5)
	if err := db.QueryRow(`SELECT count(*) FROM ` + store.LegacyTablePrefix + `package_items
 WHERE version_id='doc-slim' AND metadata->>'isorigpackexist'='1'`).Scan(&checked); err != nil || checked != 5 {
		t.Fatalf("slim source check: expected 5 verified items, got %d (%v)", checked, err)
	}
	slimPushed := call(http.MethodPost, "push", slimReq, "200")["data"].(map[string]any)
	if slimPushed["count"] != float64(5) || slimPushed["requiresRestore"] != float64(1) {
		t.Fatalf("slim push unexpected result: %+v", slimPushed)
	}
	drain(5)
	slimStatus := call(http.MethodGet, "service/checkStatus?projectId=doc-slim", nil, "200")["data"].(map[string]any)
	if slimStatus["status"] != "complete" {
		t.Fatalf("slim checkStatus not complete: %+v", slimStatus)
	}
	storeMu.Lock()
	_, baseArchived := objects["/target/1.2.0/backend/deployment/runtimes/runtime-base.tar"]
	storeMu.Unlock()
	if !baseArchived {
		t.Fatal("slim base-image archive was not copied to object storage")
	}
	regMu.Lock()
	_, slimImagePushed := manifests["/v2/fixture/orders-api/manifests/1.2.0"]
	regMu.Unlock()
	if !slimImagePushed {
		t.Fatal("slim restored container image was not pushed to OCI registry")
	}

	// 3. Tampering with a file after import must fail source check with "摘要不一致",
	// block push, and reject fresh resolve (audit 2026-12-09 problem 15).
	if _, err := db.Exec(`INSERT INTO legacy_deploy_project(id, name, version, status) VALUES('doc-tampered', '篡改校验工程', '1.2.0', 'suspend')`); err != nil {
		t.Fatal(err)
	}
	tamperReq := wire.Object{"projectId": "doc-tampered", "version": "1.2.0", "jsonPath": "1.2.0/retail/package.json"}
	// Import while kit files match manifest digests.
	call(http.MethodPost, "resolve", tamperReq, "200")
	// Now tamper with orders-deploy.json in the kit directory!
	writeBytes("1.2.0/retail/orders/1.2.0/orders-deploy.json", []byte(`{"steps":["tampered"]}`))

	// Source check must mark orders-deploy.json as failed with "摘要不一致" and path.
	call(http.MethodPost, "check", tamperReq, "200")
	drain(5)
	var tamperState, tamperLog string
	if err := db.QueryRow(`SELECT metadata->>'isorigpackexist', coalesce(metadata->>'log','') FROM `+store.LegacyTablePrefix+`package_items
 WHERE version_id='doc-tampered' AND metadata->>'name'='orders-deploy.json'`).Scan(&tamperState, &tamperLog); err != nil {
		t.Fatal(err)
	}
	if tamperState != "0" || !strings.Contains(tamperLog, "摘要不一致") || !strings.Contains(tamperLog, "orders-deploy.json") {
		t.Fatalf("expected tampered file check to fail with 摘要不一致 naming orders-deploy.json, got state=%q log=%s", tamperState, tamperLog)
	}

	// Push must be rejected and must not enqueue any work for tampered project.
	pushBlocked := call(http.MethodPost, "push", tamperReq, "201")
	if !strings.Contains(wire.Str(pushBlocked["message"]), "摘要不一致") && !strings.Contains(wire.Str(pushBlocked["message"]), "无法推送") {
		t.Fatalf("expected push of tampered kit to be rejected, got %+v", pushBlocked)
	}
	var queuedWork int
	if err := db.QueryRow(`SELECT count(*) FROM ` + store.LegacyTablePrefix + `package_work w JOIN ` + store.LegacyTablePrefix + `package_items i ON i.id=w.item WHERE i.version_id='doc-tampered'`).Scan(&queuedWork); err != nil || queuedWork != 0 {
		t.Fatalf("expected 0 queued push work after tamper rejection, got %d (%v)", queuedWork, err)
	}

	// Fresh resolve against the tampered kit directory must also reject immediately with "摘要不一致".
	resolveBlocked := call(http.MethodPost, "resolve", tamperReq, "201")
	if !strings.Contains(wire.Str(resolveBlocked["message"]), "摘要不一致") || !strings.Contains(wire.Str(resolveBlocked["message"]), "orders-deploy.json") {
		t.Fatalf("expected fresh resolve on tampered kit to fail with 摘要不一致 naming orders-deploy.json, got %+v", resolveBlocked)
	}
}
