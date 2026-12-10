package kitting_test

import (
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

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/kitting"
	"hiops/internal/delivery/wire"
	"hiops/internal/objectstore"
	hiopsstore "hiops/internal/store"
)

func TestKittingSlimRecoveryAttachmentsMoveWithoutFalseImageReceipt(t *testing.T) {
	db := isolatedDB(t)
	if _, err := db.Exec(artifact.RulesSchema + artifact.RepositorySchema + artifact.UnifiedArtifactRulesSchema + artifact.PackageSchema + kitting.PackageWorkSchema + kitting.KittingWorkSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO legacy_deploy_project(id,name,version)
 VALUES('slim-project','精简工程','1.2.3.4'),('bad-slim-project','缺少恢复附件','1.2.3.4')`); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	file := func(name, content string) {
		t.Helper()
		filename := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(filename), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	meta := `{"name":"slim","download_mode":"slim","version":"1.2.3.4","build_config":{"id":"reduce","sources":[{"category":"runtime","location":"base.tar"}]},"artifactory":[{"type":"docker-image","path":"/main/1/api.tar","pathname":"default/app/api:1"}]}`
	file("1.2.3.4/slim/package.json", meta)
	file("1.2.3.4/bad/package.json", meta)
	file("1.2.3.4/slim/reduce/target/build.json", `{"build_config":{"sources":[{"location":{"uri":"/original/target/images/api.tar"}}],"ignoreds":[{"category":"runtime","root":{"uri":"runtime"},"location":{"uri":"base.tar"}}]}}`)
	file("1.2.3.4/slim/reduce/target/default-rootfs-list.json", `["base"]`)
	file("1.2.3.4/slim/reduce/target/runtime/base.tar", "base-fixture")
	file("1.2.3.4/slim/reduce/target/images/api.tar", "slim-fixture")
	var mu sync.Mutex
	objects := map[string]string{}
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			mu.Lock()
			body, found := objects[r.URL.Path]
			mu.Unlock()
			if !found {
				http.NotFound(w, r)
				return
			}
			_, _ = io.WriteString(w, body)
			return
		}
		if r.Method != "PUT" {
			http.Error(w, "unexpected request", 400)
			return
		}
		content, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "incomplete body", 400)
			return
		}
		mu.Lock()
		objects[r.URL.Path] = string(content)
		mu.Unlock()
		w.WriteHeader(200)
	}))
	defer store.Close()
	opts := wire.Options{VersionSourceDir: root, Storage: objectstore.ObjectStore{
		Endpoint: store.URL, DefaultBucket: "fixture", AccessKey: "fixture-id", SecretKey: "fixture-key",
	}}
	m := http.NewServeMux()
	registerKittingMux(m, db, nil, opts)
	call := func(endpoint string, input wire.Object, code string) wire.Object {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", wire.RuleModelPrefix+"manage/"+endpoint, strings.NewReader(wire.Document(input)))
		m.ServeHTTP(w, r)
		var response wire.Object
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &response) != nil || response["code"] != code {
			t.Fatalf("%s: HTTP %d %s", endpoint, w.Code, w.Body)
		}
		return response
	}
	call("resolve", wire.Object{"projectId": "bad-slim-project", "version": "1.2.3.4", "jsonPath": "1.2.3.4/bad/package.json"}, "201")
	request := wire.Object{"projectId": "slim-project", "version": "1.2.3.4", "jsonPath": "1.2.3.4/slim/package.json"}
	call("resolve", request, "200")
	var original, state string
	var attachments int
	if err := db.QueryRow(`SELECT count(*) FILTER(WHERE metadata ? 'restoreRole'),max(metadata->>'origpath') FILTER(WHERE metadata->>'requiresRestore'='1')
 FROM `+hiopsstore.LegacyTablePrefix+`package_items WHERE version_id='slim-project'`).Scan(&attachments, &original); err != nil || attachments != 3 ||
		original != "1.2.3.4/slim/reduce/target/images/api.tar" {
		t.Fatal(attachments, original, err)
	}
	out := call("push", request, "200")["data"].(map[string]any)
	if out["count"] != float64(4) || out["requiresRestore"] != float64(1) {
		t.Fatal(out)
	}
	for i := range 5 {
		worked, err := kitting.ProcessPackageWork(context.Background(), db, opts)
		if err != nil || worked != (i < 4) {
			t.Fatal(i, worked, err)
		}
	}
	if err := db.QueryRow(`SELECT metadata->>'iscurrpackexist' FROM ` + hiopsstore.LegacyTablePrefix + `package_items
 WHERE version_id='slim-project' AND metadata->>'requiresRestore'='1'`).Scan(&state); err != nil || state != "-1" {
		t.Fatal("unrestored image received a publication state", state, err)
	}
	var rootFSKey string
	if err := db.QueryRow(`SELECT metadata->>'currpath' FROM ` + hiopsstore.LegacyTablePrefix + `package_items
 WHERE version_id='slim-project' AND metadata->>'restoreRole'='rootfs'`).Scan(&rootFSKey); err != nil ||
		!strings.HasPrefix(rootFSKey, "1.2.3.4/") || !strings.HasSuffix(rootFSKey, "default-rootfs-list.json") {
		t.Fatal(rootFSKey, err)
	}
	mu.Lock()
	rootList, base := objects["/fixture/"+rootFSKey], objects["/fixture/1.2.3.4/backend/deployment/runtimes/base.tar"]
	mu.Unlock()
	if rootList != `["base"]` || base != "base-fixture" {
		t.Fatal("recovery data missing", rootList, base)
	}
}
