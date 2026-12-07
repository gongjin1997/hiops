package platform

import (
	"context"
	"encoding/json"
	"io"
	"liveops/internal/webui"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestReleasedPortalReadsAndWrites(t *testing.T) {
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set LIVEOPS_TEST_DATABASE_URL")
	}
	db := freshIntegrationDB(t, dsn)
	s, e := New(context.Background(), db, Options{AdminPassword: "fixture-password-42"})
	if e != nil {
		t.Fatal(e)
	}
	server := httptest.NewServer(s.Handler(webui.Handler()))
	defer server.Close()
	jar, _ := cookiejar.New(nil)
	c := http.Client{Jar: jar}
	call := func(method, path, body string, status int) map[string]any {
		t.Helper()
		r, _ := http.NewRequest(method, server.URL+path, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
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
	res, e := c.Get(server.URL + "/liveops/deployDelivers/")
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if !strings.Contains(string(raw), "/login-required.js") {
		t.Fatal("unauthenticated document")
	}
	const menuOptions = "/liveops/system/api/menu/visibility-options"
	call("GET", menuOptions, "", 401)
	call("POST", "/liveops/api/v1/login", `{"username":"admin","password":"fixture-password-42"}`, 200)
	role := call("GET", "/liveops/system/api/login", "", 200)
	call("PUT", "/liveops/system/api/login", `{"roleCode":"admin"}`, 403)
	if role["account"] != "admin" || role["currentRole"].(map[string]any)["roleCode"] != "admin" {
		t.Fatal(role)
	}
	call("POST", "/liveops/system/api/menu", `{"menuItem":{"name":"验收栏目","url":"/fixture","permission":"existing.custom","enabled":1,"parentId":102,"showOrder":19}}`, 200)
	options := call("GET", menuOptions, "", 200)
	codes := map[string]bool{}
	for _, item := range options["list"].([]any) {
		option := item.(map[string]any)
		codes[option["permCode"].(string)] = option["permName"] != ""
	}
	if options["status"] != "0000" || !codes["common.admin.operate"] || !codes["common.default.search"] || !codes["existing.custom"] {
		t.Fatal("missing menu visibility options", options)
	}
	search := call("GET", "/liveops/system/api/menu?itemName=%E9%AA%8C%E6%94%B6%E6%A0%8F%E7%9B%AE", "", 200)
	rows := search["listDto"].([]any)
	if len(rows) != 1 {
		t.Fatal(search)
	}
	item := rows[0].(map[string]any)
	id := item["key"]
	vraw, _ := json.Marshal(map[string]any{"menuItemId": id})
	view := call("POST", "/liveops/system/api/menu/viewitem", string(vraw), 200)["menuItem"].(map[string]any)
	view["name"] = "验收修改"
	update, _ := json.Marshal(map[string]any{"menuItem": view})
	if call("PUT", "/liveops/system/api/menu", string(update), 200)["result"] != float64(1) {
		t.Fatal("update")
	}
	root := call("POST", "/liveops/system/api/menu/root", `{"id":102}`, 200)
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
	call("DELETE", "/liveops/system/api/menu", string(del), 200)
	if _, e = db.Exec(`INSERT INTO ops_job_t(job_oid,job_name,appid,status,timeout,apply_type,created_date) VALUES('j1','交付校验','main','success',15,1,now()),('j2','另一个应用','other','fail',15,1,now()); INSERT INTO ops_script_t(id,appid,authority) VALUES('s1','main',1),('s2','other',0),('s3','other',1);
 INSERT INTO ops_file_t(id,file_url,appid) VALUES('f1','main/file','main');`); e != nil {
		t.Fatal(e)
	}
	in := call("GET", "/liveops/foundation/api/basicom/statis/summary", "", 200)["data"].(map[string]any)
	if in["scriptcount"] != float64(2) || in["filecount"] != float64(1) {
		t.Fatal(in)
	}
	in = call("GET", "/liveops/foundation/api/basicom/job?pageNum=1&pageSize=8", "", 200)["data"].(map[string]any)
	if in["total"] != float64(1) || in["list"].([]any)[0].(map[string]any)["jobOid"] != "j1" {
		t.Fatal(in)
	}
	monthly := call("GET", "/liveops/foundation/api/basicom/statis/log?month=2", "", 200)["data"].([]any)
	if len(monthly) != 2 || monthly[1].(map[string]any)["count"] != float64(1) {
		t.Fatal(monthly)
	}
	now := time.Now().Format("2006-01-02 15:04:05")
	for _, row := range []struct {
		family, id string
		obj        map[string]any
	}{
		{"dp_appmodel_job_t", "job", map[string]any{"jobId": "job", "appId": "main", "jobName": "发布", "createDate": now, "taskList": []any{map[string]any{"taskType": "script", "taskId": "t"}}}},
		{"dp_appmodel_job_t", "other", map[string]any{"jobId": "other", "appId": "foreign", "createDate": now}}, {"dp_appmodel_task_t", "t", map[string]any{"taskId": "t", "appId": "main", "execBody": `{"pwd":"example"}`}}} {
		data, _ := json.Marshal(row.obj)
		if _, e = db.Exec("INSERT INTO liveops_deployment_doc(family,id,payload) VALUES($1,$2,$3)", row.family, row.id, data); e != nil {
			t.Fatal(e)
		}
	}
	monthly = call("POST", "/liveops/opsAppDeploy/api/deploy/queryStaticLogs", `{"month":2}`, 200)["data"].([]any)
	if monthly[1].(map[string]any)["count"] != float64(1) {
		t.Fatal(monthly)
	}
	logs := call("POST", "/liveops/opsAppDeploy/api/deploy/queryLogs", `{"jobId":"job","pageNum":1,"pageSize":5}`, 200)
	if logs["total"] != float64(1) {
		t.Fatal(logs)
	}
	task := logs["data"].([]any)[0].(map[string]any)["taskList"].([]any)[0].(map[string]any)
	if task["execBody"] != `{"pwd":"*****"}` {
		t.Fatal("sensitive task input in response")
	}
	if _, e = db.Exec(`INSERT INTO ap_master_t(id,app_id,host_name,host_ip,router_id) VALUES(7,'main','control','192.0.2.1',1)`); e != nil {
		t.Fatal(e)
	}
	const browser = "/liveops/agent-platform/api/agent"
	node := call("POST", browser+"/save", `{"masterId":"7","tcpPort":4505,"hostName":"qa-node","hostIp":"192.0.2.9","name":"node"}`, 200)
	if node["code"] != "200" {
		t.Fatal(node)
	}
	nodeID := node["data"].(map[string]any)["agentId"]
	info, _ := json.Marshal(map[string]any{"agentId": nodeID, "description": "已编辑"})
	call("POST", browser+"/update", string(info), 200)
	for _, url := range []string{browser, "/liveops/foundation/api/agent"} {
		page := call("POST", url+"/query", `{"keyword":"qa","masterId":"7","appId":"untrusted"}`, 200)
		agent := page["data"].([]any)[0].(map[string]any)
		if agent["masterHostIp"] != "192.0.2.1" || agent["description"] != "已编辑" || page["pageInfo"].(map[string]any)["total"] != float64(1) {
			t.Fatal(page)
		}
	}
	detail := call("POST", browser+"/detail", string(info), 200)
	if detail["data"].(map[string]any)["master"].(map[string]any)["hostName"] != "control" {
		t.Fatal(detail)
	}
	provisionEnvironmentMember(t, call, "main", "viewtest", "Viewer", "fixture-reader-test", "viewer")
	call("POST", "/liveops/api/v1/login", `{"username":"viewtest","password":"fixture-reader-test"}`, 200)
	call("GET", menuOptions, "", 403)
	menu := call("POST", "/liveops/system/api/menu/root", `{"currentRole":"admin"}`, 200)
	for _, el := range menu["listDto"].([]any) {
		if el.(map[string]any)["permission"] == "common.admin.operate" {
			t.Fatal("forged menu role escalated")
		}
	}
	call("POST", browser+"/query", `{}`, 200)
	call("POST", browser+"/queryByAdmin", `{}`, 403)
	call("POST", browser+"/save", `{}`, 403)
	t.Log("scoped menu, role, job statistics, deployment tasks, source/canonical node paths and write authorization verified")
}
