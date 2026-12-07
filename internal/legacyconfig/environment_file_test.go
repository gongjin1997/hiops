package legacyconfig

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"liveops/internal/legacydelivery"
	"liveops/internal/legacyobject"
)

func TestEnvironmentFilePostgres(t *testing.T) {
	fixtureCredentialKey := strings.Repeat("a5", 32)
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("LIVEOPS_TEST_DATABASE_URL is unset")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := fmt.Sprintf("environment_file_it_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec("DROP SCHEMA " + schema + " CASCADE")
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	values := u.Query()
	values.Set("search_path", schema)
	u.RawQuery = values.Encode()
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(Schema); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ id, app, content string }{
		{"one", "app", `[{"key":"location","value":"东京","description":"region","encrypt":false}]`},
		{"two", "All", `[{"key":"location","value":"shared"}]`},
		{"three", "app", `[{"key":"location","value":"duplicate"}]`},
		{"foreign", "other", `[{"key":"foreign","value":"ignored"}]`},
	} {
		if _, err := db.Exec("INSERT INTO config_cfg(id,appid,config,name,code,type,version) VALUES($1,$2,$3,$1,$1,'csb','1')", row.id, row.app, row.content); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Exec(`INSERT INTO config_env(id,name,code,appid,config_list,version,is_pushed) VALUES
 ('clean','clean','staging','app','one,two,foreign',1,0),('conflict','conflict','testing','app','one,three',1,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(legacydelivery.Schema + legacydelivery.PreparationSchema); err != nil {
		t.Fatal(err)
	}

	var objectReads atomic.Int32
	obs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/fixture/env.json" || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS fixture-key:") {
			http.Error(w, "invalid test request", http.StatusForbidden)
			return
		}
		objectReads.Add(1)
		_, _ = w.Write([]byte(`[{"appid":"app","key":"obs","value":"storage-value"}]`))
	}))
	defer obs.Close()
	mux := http.NewServeMux()
	Register(mux, db, nil, legacydelivery.Options{
		CredentialKey: fixtureCredentialKey,
		Storage:       legacyobject.ObjectStore{Endpoint: obs.URL, DefaultBucket: "fixture", AccessKey: "fixture-key", SecretKey: "fixture-secret"},
	})
	request := func(method, path, app string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, Prefix+"/env"+path, nil)
		req.Header.Set("ops-appid", app)
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, req)
		return out
	}
	preview := func(id, app, wantCode string) environmentFile {
		t.Helper()
		out := request("GET", "/viewcheck/"+id, app)
		var payload struct {
			Code string
			Data json.RawMessage
		}
		if err := json.Unmarshal(out.Body.Bytes(), &payload); err != nil || payload.Code != wantCode {
			t.Fatalf("environment preview %s %s (%v)", id, out.Body.String(), err)
		}
		if wantCode != "200" {
			return environmentFile{}
		}
		var file environmentFile
		if err := json.Unmarshal(payload.Data, &file); err != nil {
			t.Fatal(err)
		}
		return file
	}
	file := preview("clean", "app", "200")
	if len(file.Parameters) != 2 || value(file.Parameters[0].Value) != "东京" || len(file.Conflicts) != 0 {
		t.Fatalf("environment preview: %+v", file)
	}
	file = preview("conflict", "app", "200")
	if found := file.Conflicts["location"]; len(found) != 2 || found[0].ConfigID != "one" || found[1].ConfigID != "three" {
		t.Fatalf("duplicate config keys: %+v", found)
	}
	preview("clean", "other", "5000")
	out := request("GET", "/export/clean", "app")
	var downloaded []environmentParameter
	if err := json.Unmarshal(out.Body.Bytes(), &downloaded); err != nil || len(downloaded) != 2 ||
		!strings.Contains(out.Header().Get("Content-Disposition"), "staging_") {
		t.Fatalf("environment attachment: %d %s (%v)", out.Code, out.Body.String(), err)
	}
	out = request("GET", "/export/conflict", "app")
	if !strings.Contains(out.Body.String(), "配置中Key存在冲突") || out.Header().Get("Content-Disposition") != "" {
		t.Fatalf("conflicting download %+v %s", out.Header(), out.Body.String())
	}
	invoke := func(method, path, contentType string, payload []byte, want string) {
		t.Helper()
		req := httptest.NewRequest(method, Prefix+"/env"+path, bytes.NewReader(payload))
		req.Header.Set("ops-appid", "app")
		req.Header.Set("userid", "tester")
		req.Header.Set("Content-Type", contentType)
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, req)
		var reply struct{ Code string }
		if err := json.Unmarshal(out.Body.Bytes(), &reply); err != nil || reply.Code != want || out.Code != 200 {
			t.Fatalf("%s %s returned %d %s (%v)", method, path, out.Code, out.Body.String(), err)
		}
	}
	expectParameter := func(owner, key, want string) {
		t.Helper()
		var actual string
		err := db.QueryRow("SELECT key_value FROM legacy_deploy_parameter_version WHERE appid=$1 AND key_name=$2 AND version_tag='last'", owner, key).Scan(&actual)
		if err != nil || actual != want {
			t.Fatalf("%s/%s = %q (%v), want %q", owner, key, actual, err, want)
		}
	}
	invoke("POST", "/import/body", "application/json", []byte(`[{"appid":"app","key":"fromBody","value":"東京"}]`), "200")
	expectParameter("app", "fromBody", "東京")
	invoke("POST", "/import/body", "application/json", []byte(`[{"appid":"app","key":"rollback","value":"temporary"},{"appid":"other","key":"forbidden","value":"no"}]`), "5000")
	var count int
	if err := db.QueryRow("SELECT count(*) FROM legacy_deploy_parameter_version WHERE key_name IN ('rollback','forbidden')").Scan(&count); err != nil || count != 0 {
		t.Fatalf("foreign batch left %d values (%v)", count, err)
	}

	var formBody bytes.Buffer
	form := multipart.NewWriter(&formBody)
	filePart, err := form.CreateFormFile("file", "environment.json")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := filePart.Write([]byte(`[{"appid":"All","key":"fromFile","value":"upload"}]`)); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	invoke("POST", "/import/file", form.FormDataContentType(), formBody.Bytes(), "200")
	expectParameter("ALL", "fromFile", "upload")
	invoke("POST", "/import/obs", "application/json", []byte(`{"bucketName":"fixture","filePath":"env.json"}`), "200")
	invoke("POST", "/import/obs", "application/json", []byte(`{"bucketName":"another","filePath":"env.json"}`), "5000")
	if objectReads.Load() != 1 {
		t.Fatalf("OBS received %d requests", objectReads.Load())
	}
	expectParameter("app", "obs", "storage-value")
	invoke("PUT", "/put/clean", "", nil, "200")
	expectParameter("app", "location", "东京")
	expectParameter("ALL", "location", "shared")
	invoke("PUT", "/put/conflict", "", nil, "201")
	expectParameter("app", "location", "东京")

	invoke("POST", "/import/body", "application/json", []byte(`[{"appid":"app","key":"serviceSecret","value":"密文往返","encrypt":true}]`), "200")
	var protected, tag string
	if err := db.QueryRow(`SELECT key_value,encrypt_tag FROM legacy_deploy_parameter_version
 WHERE appid='app' AND key_name='serviceSecret' AND version_tag='last'`).Scan(&protected, &tag); err != nil ||
		tag != "1" || !strings.HasPrefix(protected, "liveops:v1:") || strings.Contains(protected, "密文往返") {
		t.Fatalf("unexpected protected value format or storage result: %v (tag %q)", err, tag)
	}
	encryptedConfig, err := json.Marshal([]environmentParameter{{
		AppID: "app", Key: new("serviceSecret"), Value: &protected, Encrypt: new(true),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO config_cfg(id,appid,config,name,code,type,version)
 VALUES('secret-config','app',$1,'secret-config','secret-config','csb','1')`, string(encryptedConfig)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO config_env(id,name,code,appid,config_list)
 VALUES('secret-export','secret-export','secret-export','app','secret-config')`); err != nil {
		t.Fatal(err)
	}
	exportedSecret := request("GET", "/export/secret-export", "app")
	var clear []environmentParameter
	if err := json.Unmarshal(exportedSecret.Body.Bytes(), &clear); err != nil || len(clear) != 1 ||
		value(clear[0].Value) != "密文往返" || value(clear[0].Encrypt) != true {
		t.Fatalf("protected parameter export failed: %v", err)
	}
	if foreign := request("GET", "/export/secret-export", "other"); strings.Contains(foreign.Body.String(), "密文往返") ||
		foreign.Header().Get("Content-Disposition") != "" {
		t.Fatal("cross-application export included protected parameter data")
	}
	invoke("PUT", "/put/secret-export", "", nil, "200")
	if err := db.QueryRow(`SELECT key_value FROM legacy_deploy_parameter_version
 WHERE appid='app' AND key_name='serviceSecret' AND version_tag='last'`).Scan(&protected); err != nil ||
		legacydelivery.RevealExportValue(protected, "app", "serviceSecret", fixtureCredentialKey) != "密文往返" {
		t.Fatalf("protected parameter push failed: %v", err)
	}

}
