package platform

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestPublishedConfigEntryAndTrustedContext(t *testing.T) {
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set LIVEOPS_TEST_DATABASE_URL")
	}
	db := freshIntegrationDB(t, dsn)
	s, err := New(context.Background(), db, Options{AdminPassword: "test-legacy-password", LegacyAppID: "trusted-app"})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler(nil))
	defer srv.Close()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	request := func(method, path, raw string, status int) map[string]any {
		t.Helper()
		r, _ := http.NewRequest(method, srv.URL+path, strings.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("userid", "untrusted")
		r.Header.Set("appid", "untrusted")
		r.Header.Set("ops-appid", "untrusted")
		res, e := c.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		if res.StatusCode != status {
			t.Fatalf("%s %s got %d", method, path, res.StatusCode)
		}
		var obj map[string]any
		if e = json.Unmarshal(b, &obj); e != nil {
			t.Fatal(e)
		}
		return obj
	}
	health := request("GET", "/healthy", "", 200)
	data, ok := health["data"].(map[string]any)
	if !ok || health["code"] != "200" || health["message"] != "SUCCESS" || data["pid"] != strconv.Itoa(os.Getpid()) {
		t.Fatalf("invalid healthy envelope: %v", health)
	}
	const cfg = "/liveops/model/api/cfg"
	const mon = "/liveops/runtime/limitconfig/queryMonitor"
	request("GET", cfg, "", 401)
	request("POST", mon, `{"apiId":"fixture"}`, 401)
	request("POST", "/liveops/api/v1/login", `{"username":"admin","password":"test-legacy-password"}`, 200)
	created := request("POST", cfg, `{"name":"fixture","code":"fixture","type":"JSON","config":"[]","all":false}`, 200)
	if created["code"] != "200" {
		t.Fatalf("create %v", created)
	}
	var app, owner, version string
	e := db.QueryRow("SELECT appid,created_by,version FROM config_cfg WHERE code='fixture'").Scan(&app, &owner, &version)
	if e != nil || app != "trusted-app" || owner != "initial-admin" || version != "0.0.0.0" {
		t.Fatalf("unexpected config metadata %q %q %q %v", app, owner, version, e)
	}
	const meta = "/liveops/config/api/metasource/"
	var parentID, rootID string
	for i, f := range []struct{ code, kind string }{{"native-corp", "enterprise"}, {"native-account", "account"}, {"native-region", "region"}, {"native-zone", "security_domain"}} {
		if parentID == "" {
			parentID = "default"
		}
		raw, _ := json.Marshal(map[string]any{"sourceName": f.code, "sourceType": f.kind, "sourceObj": map[string]any{"data": f.code}, "parentId": parentID, "parentCode": "current", "isUsed": "yes"})
		obj := request("POST", meta+"save", string(raw), 200)
		if obj["code"] != "200" {
			t.Fatal(obj)
		}
		parentID = obj["data"].(string)
		if i == 0 {
			rootID = parentID
		}
	}
	for range 2 {
		push := request("POST", meta+"pushCmdb", `{"sourceId":"`+rootID+`"}`, 200)
		if push["code"] != "200" {
			t.Fatal(push)
		}
		if applied, e := s.deliverNativeCMDB(context.Background()); e != nil || !applied {
			t.Fatal(applied, e)
		}
	}
	for _, k := range []string{"m_tenant", "m_region", "m_security_area"} {
		out := request("GET", "/liveops/cmdb/api/modelinstance/list?model_id="+k, "", 200)
		if out["total"] != float64(1) {
			t.Fatalf("%s: %v", k, out)
		}
	}
	var pushed int
	if e := db.QueryRow("SELECT count(*) FROM legacy_cmdb_push WHERE state='delivered' AND destination='native'").Scan(&pushed); e != nil || pushed != 2 {
		t.Fatal(pushed, e)
	}
	provisionEnvironmentMember(t, request, "main", "old-viewer", "只读", "legacy-viewer-password", "viewer")
	request("POST", "/liveops/api/v1/login", `{"username":"old-viewer","password":"legacy-viewer-password"}`, 200)
	request("GET", cfg, "", 200)
	request("POST", cfg, `{}`, 403)
	request("POST", mon, `{"apiId":"fixture"}`, 200)
	request("GET", "/liveops/model/api/deploy/project?pageNum=1&pageSize=5", "", 200)
	request("POST", "/liveops/model/api/deploy/project", `{}`, 403)
	request("GET", "/liveops/cmdb/api/model/list", "", 200)
	request("POST", "/liveops/cmdb/api/model", `{}`, 403)
	request("POST", "/liveops/runtime/routerManage/list", `{}`, 200)
	request("POST", "/liveops/runtime/routerManage/save", `{}`, 403)
	request("POST", "/liveops/runtime/limitconfig", `{}`, 403)
	request("PUT", "/liveops/runtime/limitconfig/batchauth", `{}`, 403)
	request("PUT", "/liveops/cmdb/api/authority/role/updatePerm", `{}`, 403)
	request("GET", "/liveops/foundation/api/software-version", "", 200)
	request("POST", "/liveops/foundation/api/software-version", `{}`, 403)
	request("POST", "/liveops/config/api/config/queryGroup", `{}`, 200)
	request("POST", "/liveops/config/api/config/addNewGroup", `{}`, 403)
	request("POST", "/liveops/config/api/monitorData/manMonitorView", `{"optType":"query"}`, 200)
	request("POST", "/liveops/config/api/monitorData/manMonitorView", `{"optType":"add"}`, 403)
	request("POST", "/liveops/runtime/limitconfig/delData", `{"id":"fixture"}`, 403)
}

func TestLegacyLedgerEntriesReachPlatformAuthorization(t *testing.T) {
	f, err := os.Open(filepath.Join("..", "..", "docs", "原版接口迁移清单.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	reader := csv.NewReader(f)
	reader.Comma = '\t'
	rows, err := reader.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 710 {
		t.Fatalf("expected 709 release declarations, got %d", len(rows)-1)
	}
	mux := http.NewServeMux()
	s := &Server{}
	s.registerLegacyRisk(mux)
	s.registerLegacyLiveOps(mux)
	s.registerOriginalPortal(mux)
	seen := map[string]bool{}
	file, err := os.Open(filepath.Join("..", "..", "docs", "原控制器继承入口.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	ir := csv.NewReader(file)
	ir.Comma = '\t'
	actual, err := ir.ReadAll()
	if err != nil || len(actual) != 10 {
		t.Fatal("effective inherited mappings", err, len(actual))
	}
	targets := make([][]string, 0, len(rows)+9)
	for _, row := range rows[1:] {
		if row[7] != "" && row[3] != "/liveops/system/" {
			targets = append(targets, row)
		}
	}
	for _, row := range actual[1:] {
		if row[5] != "" {
			targets = append(targets, []string{"", "", row[1], row[2]})
		}
	}
	for _, row := range targets {
		key := row[2] + " " + row[3]
		if seen[key] {
			continue
		}
		seen[key] = true
		req := httptest.NewRequest(row[2], row[3], nil)
		if _, pattern := mux.Handler(req); pattern == "" {
			t.Errorf("missing route %s", key)
			continue
		}
		// The IAM handshake, logout and roleless bootstrap have their own public, tested envelopes.
		if strings.HasPrefix(row[3], "/roma-web/") {
			continue
		}
		rw := httptest.NewRecorder()
		mux.ServeHTTP(rw, req)
		want := http.StatusUnauthorized
		if row[3] == "/healthy" {
			want = http.StatusOK
		}
		if rw.Code != want {
			t.Errorf("%s got %d, want %d", key, rw.Code, want)
		}
	}
	t.Logf("%d effective methods and paths attached to normal platform routes", len(seen))
}
