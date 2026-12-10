package app

import (
	"context"
	"encoding/json"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/web"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestReleasedPortalReadsAndWrites(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	db := freshIntegrationDB(t, dsn)
	s, e := New(context.Background(), db, Options{AdminPassword: "fixture-password-42", EnvironmentDSN: dsn})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { closeProjectionScopes(s) })
	envDB := mainEnvDB(t, s)
	server := httptest.NewServer(s.Handler(web.Handler()))
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	c := http.Client{Jar: jar}
	call := func(method, path, body string, status int) map[string]any {
		t.Helper()
		r, _ := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		attachTestCSRF(&c, r)
		response, e := c.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer response.Body.Close()
		raw, _ := io.ReadAll(response.Body)
		if response.StatusCode != status {
			t.Fatalf("%s %s HTTP %d %s", method, path, response.StatusCode, raw)
		}
		var v map[string]any
		if e = json.Unmarshal(raw, &v); e != nil {
			t.Fatalf("%s %s %.160s", method, path, raw)
		}
		return v
	}
	res, e := c.Get(server.URL + httpx.LegacyPrefix + "/deployDelivers/")
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !strings.Contains(string(raw), "/login-required.js") {
		t.Fatal("unauthenticated document")
	}
	const menuOptions = httpx.LegacyPrefix + "/system/api/menu/visibility-options"
	call("GET", menuOptions, "", 401)
	call("POST", httpx.LegacyPrefix+"/api/v1/login", `{"username":"admin","password":"fixture-password-42"}`, 200)
	role := call("GET", httpx.LegacyPrefix+"/system/api/login", "", 200)
	call("PUT", httpx.LegacyPrefix+"/system/api/login", `{"roleCode":"admin"}`, 403)
	if role["account"] != "admin" || role["currentRole"].(map[string]any)["roleCode"] != "admin" {
		t.Fatal(role)
	}
	call("POST", httpx.LegacyPrefix+"/system/api/menu", `{"menuItem":{"name":"验收栏目","url":"/fixture","permission":"existing.custom","enabled":1,"parentId":102,"showOrder":19}}`, 200)
	call("GET", menuOptions, "", 404)
	nav := call("GET", "/api/v1/me/navigation?environment=main", "", 200)
	if items, ok := nav["items"].([]any); !ok || len(items) != 12 {
		t.Fatalf("expected 12 navigation groups for admin, got %v", nav)
	}
	search := call("GET", httpx.LegacyPrefix+"/system/api/menu?itemName=%E9%AA%8C%E6%94%B6%E6%A0%8F%E7%9B%AE", "", 200)
	rows := search["listDto"].([]any)
	if len(rows) != 1 {
		t.Fatal(search)
	}
	item := rows[0].(map[string]any)
	id := item["key"]
	vraw, _ := json.Marshal(map[string]any{"menuItemId": id})
	view := call("POST", httpx.LegacyPrefix+"/system/api/menu/viewitem", string(vraw), 200)["menuItem"].(map[string]any)
	view["name"] = "验收修改"
	update, _ := json.Marshal(map[string]any{"menuItem": view})
	if call("PUT", httpx.LegacyPrefix+"/system/api/menu", string(update), 200)["result"] != float64(1) {
		t.Fatal("update")
	}
	root := call("POST", httpx.LegacyPrefix+"/system/api/menu/root", `{"id":102}`, 200)
	found := false
	for _, x := range root["listDto"].([]any) {
		if x.(map[string]any)["name"] == "验收修改" {
			found = true
		}
	}
	if !found {
		t.Fatal(root)
	}
	del, _ := json.Marshal(map[string]any{"id": id})
	call("DELETE", httpx.LegacyPrefix+"/system/api/menu", string(del), 200)
	if _, e = envDB.Exec(`INSERT INTO ops_jobs(job_oid,job_name,appid,status,timeout,apply_type,created_date) VALUES('j1','交付校验','main','success',15,1,now()),('j2','另一个应用','other','fail',15,1,now()); INSERT INTO ops_scripts(id,appid,authority) VALUES('s1','main',1),('s2','other',0),('s3','other',1);
 INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,filename,storage_location,source) VALUES('f1','main','main','repository','file','file','main/file','S3File');`); e != nil {
		t.Fatal(e)
	}
	in := call("GET", httpx.LegacyPrefix+"/foundation/api/basicom/job?pageNum=1&pageSize=8", "", 200)["data"].(map[string]any)
	if in["total"] != float64(1) || in["list"].([]any)[0].(map[string]any)["jobOid"] != "j1" {
		t.Fatal(in)
	}
	now := time.Now().Format("2006-01-02 15:04:05")
	for _, row := range []struct {
		family, id string
		obj        map[string]any
	}{
		{"dp_appmodel_job_t", "job", map[string]any{"jobId": "job", "appId": "main", "jobName": "发布", "createDate": now, "taskList": []any{map[string]any{"taskType": "script", "taskId": "t"}}}},
		{"dp_appmodel_job_t", "other", map[string]any{"jobId": "other", "appId": "foreign", "createDate": now}}, {"dp_appmodel_task_t", "t", map[string]any{"taskId": "t", "appId": "main", "execBody": `{"pwd":"example"}`}}} {
		data, _ := json.Marshal(row.obj)
		table, hasFamily := contract.TableForFamily(row.family)
		if hasFamily {
			_, e = envDB.Exec("INSERT INTO "+table+"(family,id,payload) VALUES($1,$2,$3)", row.family, row.id, data)
		} else {
			_, e = envDB.Exec("INSERT INTO "+table+"(id,payload) VALUES($1,$2)", row.id, data)
		}
		if e != nil {
			t.Fatal(e)
		}
	}
	logs := call("POST", httpx.LegacyPrefix+"/opsAppDeploy/api/deploy/queryLogs", `{"jobId":"job","pageNum":1,"pageSize":5}`, 200)
	if logs["total"] != float64(1) {
		t.Fatal(logs)
	}
	task := logs["data"].([]any)[0].(map[string]any)["taskList"].([]any)[0].(map[string]any)
	if task["execBody"] != `{"pwd":"*****"}` {
		t.Fatal("sensitive task input in response")
	}
	provisionEnvironmentMember(t, call, "main", "viewtest", "Viewer", "Fixture-Reader-01", "viewer")
	call("POST", httpx.LegacyPrefix+"/system/api/menu", `{"menuItem":{"name":"管理员菜单","url":"/admin/only","permission":"common.admin.operate","enabled":1,"parentId":0,"showOrder":1}}`, 200)
	call("POST", httpx.LegacyPrefix+"/api/v1/login", `{"username":"viewtest","password":"Fixture-Reader-01"}`, 200)
	call("GET", menuOptions, "", 404)
	menu := call("POST", httpx.LegacyPrefix+"/system/api/menu/root", `{"currentRole":"admin"}`, 200)
	for _, el := range menu["listDto"].([]any) {
		if el.(map[string]any)["permission"] == "common.admin.operate" {
			t.Fatal("forged menu role escalated")
		}
	}
	t.Log("scoped menu, role, job statistics, deployment tasks and write authorization verified")
}
