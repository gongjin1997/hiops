package software_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/lib/pq"
	hiopsstore "hiops/internal/store"
)

func TestSoftwareVersionContract(t *testing.T) {
	db := softwareDB(t)
	var fileDeletes []string
	var lock sync.Mutex
	mux := http.NewServeMux()
	store := Register(mux, db, nil, Options{DeleteObject: func(ctx context.Context, app, key string) error {
		lock.Lock()
		defer lock.Unlock()
		fileDeletes = append(fileDeletes, app+":"+key)
		return nil
	}})
	for _, file := range []File{
		{ID: "file-a", URL: "tenant/archive/v1/pkg.zip", AppID: "tenant", CreatedDate: time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)},
		{ID: "file-b", URL: "tenant/archive/v2/pkg.zip", AppID: "tenant", CreatedDate: time.Date(2024, 1, 1, 12, 0, 0, 0, time.UTC)},
	} {
		if err := store.SaveFile(t.Context(), file); err != nil {
			t.Fatal(err)
		}
	}
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	goLog := softwareFlow(t, srv.URL, func(id, wantFileID string) {
		var linked string
		err := db.QueryRow("SELECT metadata->>'linkedArtifactId' FROM software_artifacts WHERE artifact_type='software_version' AND id=$1", id).Scan(&linked)
		if err != nil || linked != wantFileID {
			t.Fatalf("unexpected version relation %q, want %q: %v", linked, wantFileID, err)
		}
	})
	var versionCount, refCount int
	var kept sql.NullString
	err := db.QueryRow(`SELECT
 (SELECT count(*) FROM software_artifacts WHERE artifact_type='software_version'),
 (SELECT count(*) FROM software_artifacts WHERE artifact_type='software_version' AND coalesce(metadata->>'linkedArtifactId','')<>''),
 (SELECT string_agg(id,',' ORDER BY id) FROM software_artifacts WHERE artifact_type<>'software_version')`).Scan(&versionCount, &refCount, &kept)
	if err != nil || versionCount != 0 || refCount != 0 || kept.Valid {
		t.Fatalf("unexpected end state versions=%d references=%d files=%v: %v", versionCount, refCount, kept, err)
	}
	lock.Lock()
	deletes := append([]string{}, fileDeletes...)
	lock.Unlock()
	_ = goLog
	if !reflect.DeepEqual(deletes, []string{"tenant:tenant/archive/v2/pkg.zip", "tenant:tenant/archive/v1/pkg.zip"}) {
		t.Fatalf("repository was called with %v", deletes)
	}
}

func TestFailedStorageCleanupKeepsVersion(t *testing.T) {
	db := softwareDB(t)
	key := "tenant/archive/v1/pkg.zip"
	store := NewStore(db)
	if err := store.SaveFile(t.Context(), File{ID: "file-a", URL: key, AppID: "tenant"}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	Register(mux, db, nil, Options{DeleteObject: func(_ context.Context, app, url string) error {
		if app != "tenant" || url != key {
			t.Errorf("unexpected repository object %q %q", app, url)
		}
		return errors.New("repository unavailable")
	}})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	creation := softwareRequest(t, srv.URL, http.MethodPost, "", body("1.0", key))
	id := stringValue(valueMap(t, creation["data"])["id"])
	result := softwareRequest(t, srv.URL, http.MethodDelete, "?id="+id, nil)
	if result["code"] != "201" || result["msg"] != "repository unavailable" {
		t.Fatalf("unexpected deletion failure: %v", result)
	}
	var versions, files, refs int
	if err := db.QueryRow(`SELECT
 (SELECT count(*) FROM software_artifacts WHERE artifact_type='software_version'),
 (SELECT count(*) FROM software_artifacts WHERE artifact_type<>'software_version'),
 (SELECT count(*) FROM software_artifacts WHERE artifact_type='software_version' AND coalesce(metadata->>'linkedArtifactId','')<>'')`).Scan(&versions, &files, &refs); err != nil || versions != 1 || files != 1 || refs != 1 {
		t.Fatalf("repository failure did not retain the stored state: %d/%d/%d %v", versions, files, refs, err)
	}
}

type step struct {
	name     string
	response values
}
type flowResult struct {
	steps []step
	ids   map[string]string
}

func (flow flowResult) normalized(node any) any {
	switch v := node.(type) {
	case string:
		if alias, ok := flow.ids[v]; ok {
			return alias
		}
		return v
	case map[string]any:
		result := values{}
		for k, v := range v {
			if (k == "createdDate" || k == "lastUpdatedDate") && timestamp.MatchString(stringValue(v)) {
				result[k] = "<time>"
			} else {
				result[k] = flow.normalized(v)
			}
		}
		return map[string]any(result)
	case []any:
		list := make([]any, 0, len(v))
		for _, value := range v {
			list = append(list, flow.normalized(value))
		}
		return list
	default:
		return v
	}
}

var timestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$`)
var validUUID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$`)

func softwareFlow(t *testing.T, root string, verifyRelation func(id, wantFileID string)) flowResult {
	t.Helper()
	run := flowResult{ids: map[string]string{}}
	call := func(name, method, path string, request any, code string) values {
		t.Helper()
		res := softwareRequest(t, root, method, path, request)
		if res["code"] != code {
			t.Fatalf("%s in %s wanted %s got %s", name, root, code, jsonBytes(res))
		}
		run.steps = append(run.steps, step{name, res})
		return res
	}
	save := func(testName string, row values) string {
		t.Helper()
		reply := call(testName, http.MethodPost, "", row, "200")
		record := valueMap(t, reply["data"])
		id := stringValue(record["id"])
		if !validUUID.MatchString(id) {
			t.Fatalf("expected Java UUID, got %v", id)
		}
		if record["appid"] != "tenant" || record["createdBy"] != "owner" || record["lastUpdatedBy"] != "owner" {
			t.Fatalf("trusted identity missing from created response: %v", record)
		}
		run.ids[id] = "<" + testName + ">"
		return id
	}
	call("empty-list", "GET", "", nil, "200")
	noTag := body("0.0", "tenant/archive/v1/pkg.zip")
	delete(noTag, "tag")
	call("missing-tag", "POST", "", noTag, "201")
	noSource := body("0.0", "tenant/archive/v1/pkg.zip")
	delete(noSource, "source")
	call("missing-source", "POST", "", noSource, "201")
	externalSource := body("0.0", "tenant/archive/v1/pkg.zip")
	externalSource["source"] = hiopsstore.LegacyExternalArtifactSource
	call("external-artifact-source-rejected", "POST", "", externalSource, "201")
	extQuery := foundationRequest(t, root, "GET", RepositoryPrefix+"/packages?source="+url.QueryEscape(hiopsstore.LegacyExternalArtifactSource), nil)
	if extQuery["code"] != "201" {
		t.Fatalf("expected external artifact repo query to fail, got %+v", extQuery)
	}
	okQuery := foundationRequest(t, root, "GET", RepositoryPrefix+"/packages?source=ManualUpload", nil)
	if okQuery["code"] != "200" {
		t.Fatalf("expected ManualUpload package query to succeed, got %+v", okQuery)
	}
	if search, _ := okQuery["search"].(map[string]any); search == nil || len(search["allowedSources"].([]any)) != 3 {
		t.Fatalf("expected allowedSources in software repository search metadata, got %+v", okQuery)
	}
	badFile := body("0.0", "tenant/archive/v1/pkg.zip")
	badFile["fileName"] = "invalid name.zip"
	call("invalid-filename", "POST", "", badFile, "201")
	a := body("1.0", "tenant/archive/v1/pkg.zip")
	a["releaseTime"] = "2024-01-03 10:30:00"
	aID := save("publish-one", a)
	if verifyRelation != nil {
		verifyRelation(aID, "file-a")
	}
	call("detail-with-release-time", "GET", "/detail?id="+aID, nil, "200")
	time.Sleep(1100 * time.Millisecond)
	bID := save("publish-second-reference", body("2.0", "tenant/archive/v1/pkg.zip"))
	time.Sleep(1100 * time.Millisecond)
	cID := save("publish-unregistered-file", body("3.0", "tenant/archive/missing/pkg.zip"))
	result := call("default-page", "GET", "?pageNum=0&pageSize=-1", nil, "200")
	if got := valueMap(t, result["pageInfo"]); got["pageSize"] != float64(15) || got["total"] != float64(3) {
		t.Fatalf("unexpected list defaults %v", got)
	}
	call("middle-page", "GET", "?pageNum=2&pageSize=1", nil, "200")
	call("last-page-clamp", "GET", "?pageNum=99&pageSize=1", nil, "200")
	call("app-filter", "GET", "?appid=missing", nil, "200")
	call("exact-variant-filter", "GET", "?microService=program&versionNo=2.0", nil, "200")
	call("ignored-project-name-filter", "GET", "?projectName=unrelated", nil, "200")
	call("bad-page-size", "GET", "?pageSize=bad", nil, "201")
	changed := body("1.1", "tenant/archive/v2/pkg.zip")
	changed["id"] = aID
	call("modify-with-other-file", "PUT", "", changed, "200")
	if verifyRelation != nil {
		verifyRelation(aID, "file-b")
	}
	call("detail-after-update", "GET", "/detail?id="+aID, nil, "200")
	call("edit-needs-id", "PUT", "", body("1.0", "tenant/archive/v1/pkg.zip"), "201")
	changed["id"] = "does-not-exist"
	call("update-absent", "PUT", "", changed, "200")
	call("no-insert-when-updating", "GET", "/detail?id=does-not-exist", nil, "200")
	call("schema-durable-query", "GET", "?projectId=p1&versionType=beta&tag="+url.QueryEscape("标签")+"&fourType=minor", nil, "200")
	call("delete-unknown", "DELETE", "?id=does-not-exist", nil, "201")
	call("delete-missing-id", "DELETE", "", nil, "201")
	call("delete-unregistered", "DELETE", "?id="+cID, nil, "200")
	call("delete-shared-reference", "DELETE", "?id="+aID, nil, "200")
	call("delete-last-reference", "DELETE", "?id="+bID, nil, "200")
	call("all-versions-removed", "GET", "", nil, "200")
	return run
}

func body(number, url string) values {
	return values{"projectId": "p1", "projectName": "项目", "microService": "program", "fourType": "minor", "fourNumber": "7",
		"tag": "标签", "changeContent": "new package", "fileName": "pkg.zip", "fileUrl": url,
		"versionType": "beta", "versionNo": number, "source": "repo", "planImplementer": "owner"}
}

func valueMap(t *testing.T, in any) values {
	t.Helper()
	out, ok := in.(map[string]any)
	if !ok {
		t.Fatalf("expected object, got %v", in)
	}
	return values(out)
}

func softwareRequest(t *testing.T, root, method, path string, body any) values {
	t.Helper()
	return foundationRequest(t, root, method, Prefix+path, body)
}

func foundationRequest(t *testing.T, root, method, path string, body any) values {
	t.Helper()
	var payload io.Reader
	if body != nil {
		payload = bytes.NewReader(jsonBytes(body))
	}
	req, err := http.NewRequest(method, root+path, payload)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("userid", "owner")
	req.Header.Set("appid", "ignored")
	req.Header.Set("X-USER-APPID", "ignored-too")
	req.Header.Set("ops-appid", "tenant")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: 10 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	wire, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("%s %s HTTP %d %s: %s", method, path, res.StatusCode, res.Header.Get("Content-Type"), wire)
	}
	var result values
	if err := json.Unmarshal(wire, &result); err != nil {
		t.Fatalf("decode %s: %v", wire, err)
	}
	return result
}

func softwareDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL for PostgreSQL integration")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	schema := "legacy_sw_it_" + strings.ToLower(rand.Text())
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	if u, err := url.Parse(dsn); err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		params := u.Query()
		params.Set("search_path", schema)
		u.RawQuery = params.Encode()
		dsn = u.String()
	} else {
		dsn += " search_path=" + schema
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(Schema + UnifiedArtifactSchema); err != nil {
		t.Fatal(err)
	}
	return db
}
