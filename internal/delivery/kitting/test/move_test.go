package kitting_test

import (
	"hiops/internal/store"
	"archive/zip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/kitting"
	"hiops/internal/delivery/kitting/catalog"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
	"hiops/internal/objectstore"
)

func TestKittingPushRetryWritesRealObjects(t *testing.T) {
	db := isolatedDB(t)
	if _, err := db.Exec(artifact.RulesSchema + artifact.RepositorySchema + artifact.UnifiedArtifactRulesSchema + artifact.PackageSchema + kitting.PackageWorkSchema + kitting.KittingWorkSchema + preparation.PreparationSchema + configcenter.UnifiedDictionarySchema + store.EnvTableRenamesDDL); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO delivery_projects(id,name,version) VALUES('move-project','施工','1.2.3.4')`); err != nil {
		t.Fatal(err)
	}
	var writes = map[string]string{}
	var writesMu sync.Mutex
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/test-target/") {
			http.Error(w, "unexpected storage request", http.StatusBadRequest)
			return
		}
		if r.Method == http.MethodGet {
			writesMu.Lock()
			body, found := writes[r.URL.Path]
			writesMu.Unlock()
			if !found {
				http.NotFound(w, r)
				return
			}
			_, _ = io.WriteString(w, body)
			return
		}
		if r.Method != http.MethodPut {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
		writesMu.Lock()
		writes[r.URL.Path] = string(body)
		writesMu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer storage.Close()
	root := t.TempDir()
	source := filepath.Join(root, "1.2.3.4", "product")
	if err := os.MkdirAll(source, 0700); err != nil {
		t.Fatal(err)
	}
	manifest := `{"name":"product","version":"1.2.3.4","artifactory":[{"type":"file","path":"/config.txt"},{"type":"file","path":"/bundle.zip"}]}`
	if err := os.WriteFile(filepath.Join(source, "package.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "config.txt"), []byte("configuration"), 0600); err != nil {
		t.Fatal(err)
	}
	opts := wire.Options{VersionSourceDir: root, Storage: objectstore.ObjectStore{
		Endpoint: storage.URL, DefaultBucket: "test-target", AccessKey: "isolated-s3-account", SecretKey: "isolated-s3-key",
	}}
	mux := http.NewServeMux()
	registerKittingMux(mux, db, nil, opts)
	path := wire.RuleModelPrefix + "manage/"
	params := wire.Object{"projectId": "move-project", "version": "1.2.3.4", "jsonPath": "1.2.3.4/product/package.json"}
	call := func(method, endpoint, code string) wire.Object {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path+endpoint, strings.NewReader(wire.Document(params)))
		req.Header.Set("userid", "local-worker")
		mux.ServeHTTP(w, req)
		var out wire.Object
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out["code"] != code {
			t.Fatalf("%s: %d %s", endpoint, w.Code, w.Body)
		}
		return out
	}
	call("POST", "resolve", "200")
	payload := call("POST", "push", "200")["data"].(map[string]any)
	if payload["count"] != float64(3) {
		t.Fatal(payload)
	}
	payload = call("POST", "push", "200")["data"].(map[string]any)
	if payload["count"] != float64(0) {
		t.Fatal(payload)
	}
	drain := func(want int) {
		t.Helper()
		for i := 0; i <= want; i++ {
			more, err := kitting.ProcessPackageWork(context.Background(), db, opts)
			if err != nil || more != (i < want) {
				t.Fatalf("worker step %d: %v, %v", i, more, err)
			}
		}
	}
	drain(3)
	call("GET", "service/checkStatus?projectId=move-project", "201")
	zipfile, err := os.Create(filepath.Join(source, "bundle.zip"))
	if err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(zipfile)
	entry, err := writer.Create("nested/配置.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = io.WriteString(entry, "archive-content"); err != nil {
		t.Fatal(err)
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err = zipfile.Close(); err != nil {
		t.Fatal(err)
	}
	payload = call("POST", "retry", "200")["data"].(map[string]any)
	if payload["count"] != float64(1) {
		t.Fatal(payload)
	}
	drain(1)
	payload = call("GET", "service/checkStatus?projectId=move-project", "200")["data"].(map[string]any)
	writesMu.Lock()
	copied, unpacked := writes["/test-target/1.2.3.4/product/config.txt"], writes["/test-target/1.2.3.4/product/bundle/nested/配置.txt"]
	writesMu.Unlock()
	if payload["status"] != "complete" || copied != "configuration" || unpacked != "archive-content" {
		t.Fatal(payload, copied, unpacked)
	}
	params = wire.Object{"name": "new-product", "version": "1.2.3.4", "serviceConfigs": []string{"missing.json"}}
	call("POST", "service/push", "201")
	var count int
	if err := db.QueryRow("SELECT count(*) FROM delivery_projects WHERE name LIKE 'new-product%'").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	dir := filepath.Join(root, "1.2.3.4", "service_config")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	parameter := `[{"mapping":"Sample","name":"url","value":"fixture-value","description":"private fixture"}]`
	if err := os.WriteFile(filepath.Join(dir, "supported.json"), []byte(parameter), 0600); err != nil {
		t.Fatal(err)
	}
	params["serviceConfigs"] = []string{"service_config/supported.json"}
	out := call("POST", "service/push", "200")["data"].(map[string]any)
	project, ok := out["projectId"].(string)
	if !ok || !catalog.KittingID.MatchString(project) {
		t.Fatal(out)
	}
	var progress string
	if err := db.QueryRow(`SELECT deploy_preparation::jsonb#>>'{2,envConfig,jsonPath}' FROM delivery_project_progresses WHERE id=$1`, project).Scan(&progress); err != nil ||
		progress != "1.2.3.4/product/package.json" {
		t.Fatal(progress, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM delivery_parameter_versions WHERE parameter_type='service' AND key_name='url' AND mapping='Sample'`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("service parameter was not committed: %d (%v)", count, err)
	}
	drain(3)
	if data := call("GET", "service/checkStatus?projectId="+project, "200")["data"].(map[string]any); data["status"] != "complete" {
		t.Fatal(data)
	}
}
