package app

import (
	"context"
	"encoding/json"
	"hiops/internal/httpx"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestPublishedConfigEntryAndTrustedContext(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	db := freshIntegrationDB(t, dsn)
	s, err := New(context.Background(), db, Options{AdminPassword: "test-legacy-password", EnvironmentDSN: dsn, LegacyAppID: "trusted-app"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(s) })
	envDB := mainEnvDB(t, s)
	srv := httptest.NewServer(historicalHandler(t, s))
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
		attachTestCSRF(c, r)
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
	retired, err := c.Get(srv.URL + "/healthy")
	if err != nil {
		t.Fatal(err)
	}
	defer retired.Body.Close()
	if retired.StatusCode != http.StatusNotFound || retired.Header.Get("Location") != "" {
		t.Fatalf("retired health endpoint returned %d", retired.StatusCode)
	}
	if health := request("GET", "/readyz", "", 200); health["ok"] != true || health["pid"] != nil {
		t.Fatalf("invalid readiness response %v", health)
	}
	const proj = httpx.LegacyPrefix + "/model/api/deploy/project"
	const mon = httpx.LegacyPrefix + "/runtime/limitconfig/queryMonitor"
	request("GET", proj+"?pageNum=1&pageSize=5", "", 401)
	request("POST", mon, `{"apiId":"fixture"}`, 401)
	request("POST", httpx.APIV1Prefix+"/login", `{"username":"admin","password":"test-legacy-password"}`, 200)
	created := request("POST", proj, `{"name":"fixture","version":"1.0","type":"deploy"}`, 200)
	if created["code"] != "200" {
		t.Fatalf("create %v", created)
	}
	var owner, version string
	e := envDB.QueryRow("SELECT created_by,version FROM delivery_projects WHERE name='fixture'").Scan(&owner, &version)
	if e != nil || owner != "initial-admin" || version != "1.0" {
		t.Fatalf("unexpected project metadata %q %q %v", owner, version, e)
	}
	const meta = httpx.LegacyPrefix + "/config/api/metasource/"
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
	// Master data is read directly by CMDB without any pushCmdb replication queue (方案 6.13, P4-04).
	pushReq, _ := http.NewRequest("POST", srv.URL+meta+"pushCmdb", strings.NewReader(`{"sourceId":"`+rootID+`"}`))
	pushReq.Header.Set("Content-Type", "application/json")
	attachTestCSRF(c, pushReq)
	pushRes, err := c.Do(pushReq)
	if err != nil {
		t.Fatal(err)
	}
	pushRes.Body.Close()
	if pushRes.StatusCode != 404 {
		t.Fatalf("expected pushCmdb to return 404, got %d", pushRes.StatusCode)
	}
	// 新环境自带内置的“空闲分组”企业（K01，appid 为 cmdb_system），只数本用例写入的主数据。
	for _, k := range []string{"m_tenant", "m_region", "m_security_area"} {
		out := request("GET", httpx.LegacyPrefix+"/cmdb/api/modelinstance/list?model_id="+k, "", 200)
		rows, _ := out["data"].([]any)
		own := 0
		for _, row := range rows {
			if m, ok := row.(map[string]any); ok && m["appid"] != "cmdb_system" {
				own++
			}
		}
		if own != 1 {
			t.Fatalf("%s: %v", k, out)
		}
	}
	var pushTableExists bool
	if e := envDB.QueryRow("SELECT to_regclass('legacy_cmdb_push') IS NOT NULL").Scan(&pushTableExists); e != nil || pushTableExists {
		t.Fatalf("expected legacy_cmdb_push to be dropped in P4-04, exists=%v err=%v", pushTableExists, e)
	}
	firstLogin := func(username, temporary, password string) {
		setFirstPassword(t, historicalHandler(t, s), username, temporary, password)
	}
	provisionEnvironmentMember(t, request, firstLogin, "main", "old-viewer", "只读", "Legacy-Viewer-01", "viewer")
	request("POST", httpx.APIV1Prefix+"/login", `{"username":"old-viewer","password":"Legacy-Viewer-01"}`, 200)
	request("POST", mon, `{"apiId":"fixture"}`, 200)
	request("GET", httpx.LegacyPrefix+"/model/api/deploy/project?pageNum=1&pageSize=5", "", 200)
	request("POST", httpx.LegacyPrefix+"/model/api/deploy/project", `{}`, 403)
	request("GET", httpx.LegacyPrefix+"/cmdb/api/model/list", "", 200)
	request("POST", httpx.LegacyPrefix+"/cmdb/api/model", `{}`, 403)
	request("POST", httpx.LegacyPrefix+"/runtime/routerManage/list", `{}`, 200)
	request("POST", httpx.LegacyPrefix+"/runtime/routerManage/save", `{}`, 403)
	request("POST", httpx.LegacyPrefix+"/runtime/limitconfig", `{}`, 403)
	request("PUT", httpx.LegacyPrefix+"/runtime/limitconfig/batchauth", `{}`, 403)
	request("PUT", httpx.LegacyPrefix+"/cmdb/api/authority/role/updatePerm", `{}`, 404)
	request("GET", httpx.LegacyPrefix+"/foundation/api/software-version", "", 200)
	request("POST", httpx.LegacyPrefix+"/foundation/api/software-version", `{}`, 403)
	request("POST", httpx.LegacyPrefix+"/config/api/config/queryGroup", `{}`, 200)
	request("POST", httpx.LegacyPrefix+"/config/api/config/addNewGroup", `{}`, 403)
	request("POST", httpx.LegacyPrefix+"/config/api/monitorData/manMonitorView", `{"optType":"query"}`, 200)
	request("POST", httpx.LegacyPrefix+"/config/api/monitorData/manMonitorView", `{"optType":"add"}`, 403)
	request("POST", httpx.LegacyPrefix+"/runtime/limitconfig/delData", `{"id":"fixture"}`, 403)
}
