package kitting_test

import (
	"bytes"
	"context"
	"encoding/json"
	"hiops/internal/store"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/kitting"
	"hiops/internal/delivery/wire"
	"hiops/internal/keyring"
)

func TestDurablePackageChecksAndBoundRepositoryCopy(t *testing.T) {
	ctx := context.Background()
	db := isolatedDB(t)
	if _, err := db.Exec(artifact.RulesSchema + artifact.RepositorySchema + artifact.UnifiedArtifactRulesSchema + artifact.PackageSchema + kitting.PackageWorkSchema + store.EnvTableRenamesDDL); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	payload := bytes.Repeat([]byte("actual-package-bytes"), 31000)
	if e := os.WriteFile(filepath.Join(root, "app.bin"), payload, 0600); e != nil {
		t.Fatal(e)
	}
	var mu sync.Mutex
	files := map[string][]byte{"/origin/app.bin": payload}
	writes := 0
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS package-test:") {
			http.Error(w, "unsigned", 401)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if r.Method == "PUT" {
			if r.ContentLength != int64(len(payload)) {
				http.Error(w, "size", 400)
				return
			}
			data, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, "read", 500)
				return
			}
			files[r.URL.Path] = data
			writes++
			w.WriteHeader(200)
			return
		}
		data, ok := files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.Method == "HEAD" {
			w.WriteHeader(200)
			return
		}
		http.ServeContent(w, r, "app.bin", time.Time{}, bytes.NewReader(data))
	}))
	defer provider.Close()
	opts := wire.Options{VersionSourceDir: root, CredentialKey: strings.Repeat("13", 32)}
	for _, r := range []string{"from", "to"} {
		a, e := keyring.SealCredential(opts.CredentialKey, r+"/accessKeyId", "package-test")
		if e != nil {
			t.Fatal(e)
		}
		b, e := keyring.SealCredential(opts.CredentialKey, r+"/secretAccesskey", "ephemeral-fixture")
		if e != nil {
			t.Fatal(e)
		}
		if _, e = db.Exec(`INSERT INTO delivery_object_stores(id,name,host,access_keyid,secret_accesskey,cache_path,created_by) VALUES($1,$1,$2,$3,$4,'','fixture')`, r, provider.URL, a, b); e != nil {
			t.Fatal(e)
		}
	}
	if _, err := db.Exec(`INSERT INTO delivery_project_categories(projectcode,name,source_bucket,target_bucket,source_store,target_store) VALUES('suite','Suite','origin','target','from','to')`); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	registerKittingMux(mux, db, nil, opts)
	call := func(method, url string, body any, ok bool) wire.Object {
		t.Helper()
		r := httptest.NewRequest(method, url, strings.NewReader(wire.Document(body)))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var out wire.Object
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || (out["code"] == "200") != ok {
			t.Fatalf("%s %s %s", method, url, w.Body.String())
		}
		return out
	}
	version := call("POST", wire.RuleFoundationPrefix+"importdbjson", wire.Object{"version": wire.Object{"version": "2", "projectcode": "suite"}, "data": []wire.Object{{"currpath": "app.bin", "name": "api"}, {"currpath": "missing.bin", "name": "web"}}}, true)["id"].(string)
	params := wire.Object{"projectId": version, "version": "2"}
	rows := call("POST", wire.RuleFoundationPrefix+"items-query", wire.Object{"projectid": version}, true)["data"].([]any)
	var id string
	for _, v := range rows {
		entry := v.(map[string]any)
		if entry["name"] == "api" {
			id = entry["id"].(string)
		}
	}
	input := []wire.Object{{"id": id, "projectid": version, "origpath": "untrusted.bin", "currpath": "different.bin"}}
	call("POST", wire.RuleFoundationPrefix+"check", wire.Object{"pathList": input}, true)
	stats := func(mode string) wire.Object {
		t.Helper()
		return call("GET", wire.RuleModelPrefix+"pacakge/"+mode+"?projectId="+version, nil, true)["data"].(map[string]any)
	}
	if stats("checkstatus")["exist"] != float64(1) || stats("statistatus")["unexist"] != float64(1) {
		t.Fatal("precheck did not use registered source and target")
	}
	call("POST", wire.RuleFoundationPrefix+"copy", wire.Object{"versionId": version, "data": input}, true)
	call("POST", wire.RuleFoundationPrefix+"copy", wire.Object{"versionId": version, "data": input}, true)
	if stats("statistatus")["waiting"] != float64(1) {
		t.Fatal("copy not queued")
	}
	call("POST", wire.RuleFoundationPrefix+"delete", wire.Object{"id": version}, false)
	// A crash after claim must leave a durable retry, with one completion.
	prior, err := kitting.ClaimPackageWork(ctx, db, opts)
	if err != nil || prior.Token() == "" {
		t.Fatal(err)
	}
	if ok, e := kitting.ProcessPackageWork(ctx, db, opts); e != nil || ok {
		t.Fatal("worker stole live lease", ok, e)
	}
	if _, err = db.Exec("UPDATE delivery_package_works SET expires=clock_timestamp()-interval '1 second' WHERE item=$1", id); err != nil {
		t.Fatal(err)
	}
	work := func() bool {
		t.Helper()
		ok, e := kitting.ProcessPackageWork(ctx, db, opts)
		if e != nil {
			t.Fatal(e)
		}
		return ok
	}
	if !work() || work() {
		t.Fatal("work count")
	}
	mu.Lock()
	copied := bytes.Equal(files["/target/app.bin"], payload) && writes == 1
	mu.Unlock()
	if !copied || stats("statistatus")["exist"] != float64(1) {
		t.Fatal("missing upload receipt")
	}
	call("POST", wire.RuleModelPrefix+"manage/check", params, true)
	if stats("checkstatus")["waiting"] != float64(2) {
		t.Fatal("source checks not queued")
	}
	call("POST", wire.RuleFoundationPrefix+"update", wire.Object{"id": version, "version": "3", "pathPrefix": "revised"}, false)
	firstRun := work()
	secondRun := work()
	if !firstRun || !secondRun || work() {
		t.Fatal("check count")
	}
	if res := stats("checkstatus"); res["exist"] != float64(1) || res["unexist"] != float64(1) {
		t.Fatal(res)
	}
	if e := os.WriteFile(filepath.Join(root, "missing.bin"), payload, 0600); e != nil {
		t.Fatal(e)
	}
	call("POST", wire.RuleModelPrefix+"manage/recheck", params, true)
	if res := stats("checkstatus"); res["waiting"] != float64(1) || res["exist"] != float64(1) {
		t.Fatal(res)
	}
	if !work() || stats("checkstatus")["exist"] != float64(2) {
		t.Fatal("recheck did not observe new file")
	}
	statusURL := wire.RuleModelPrefix + "manage/service/checkStatus?projectId="
	call("GET", statusURL, nil, false)
	status := call("GET", statusURL+version, nil, true)["data"].(map[string]any)
	if status["total"] != float64(2) || status["successCount"] != float64(1) || status["status"] != "pushing" {
		t.Fatal(status)
	}
	for _, v := range rows {
		entry := v.(map[string]any)
		if entry["name"] == "web" {
			call("POST", wire.RuleFoundationPrefix+"copy", wire.Object{"versionId": version, "data": []wire.Object{{"id": entry["id"], "projectid": version}}}, true)
		}
	}
	if !work() || !strings.Contains(wire.Document(call("GET", statusURL+version, nil, false)), "源仓库读取失败") {
		t.Fatal("missing failure receipt")
	}
	mu.Lock()
	files["/origin/missing.bin"] = payload
	mu.Unlock()
	call("POST", wire.RuleFoundationPrefix+"copy", wire.Object{"versionId": version, "data": rows}, true)
	firstRetry := work()
	secondRetry := work()
	if !firstRetry || !secondRetry || work() {
		t.Fatal("copy retry count")
	}
	status = call("GET", statusURL+version, nil, true)["data"].(map[string]any)
	if status["successCount"] != float64(2) || status["status"] != "complete" {
		t.Fatal(status)
	}
	call("POST", wire.RuleFoundationPrefix+"delete", wire.Object{"id": version}, true)
	status = call("GET", statusURL+version, nil, true)["data"].(map[string]any)
	if status["total"] != float64(0) || status["status"] != "complete" {
		t.Fatal(status)
	}
}
