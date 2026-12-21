package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"hiops/internal/cmdb"
	hienvironment "hiops/internal/environment"
	"hiops/internal/httpx"
)

func TestCMDBOperationLogPostgres(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(t.Context(), db, Options{
		AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"),
		LegacyAppID: "legacy-source-app",
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(s) })
	h := historicalHandler(t, s, nil)
	admin := loginProjectionUser(t, h, "admin")
	var remoteEnv hienvironment.SystemEnvironmentView
	identityRequest(t, h, "POST", testSystemEnvironments, httpx.PortalInput{"name": "独立日志验收", "class": "custom"}, admin, 201, &remoteEnv)
	selectScope := func(cookie *http.Cookie, environment string) {
		identityRequest(t, h, "POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": environment}, cookie, 200, nil)
	}
	original := cmdbLogFixture{t: t, h: h}
	selectScope(admin, "main")
	firstLogin := func(username, temporary, password string) { setFirstPassword(t, h, username, temporary, password) }
	readerID := provisionEnvironmentMember(t, original.bind(admin), firstLogin, "main", "audit-fixture-reader", "日志只读验收", testEnvironmentPassword, "viewer")
	reader := loginProjectionUser(t, h, "audit-fixture-reader")
	selectScope(reader, "main")

	// Match the released audit page as well as historical Elasticsearch fields and old Go rows.
	writeFixture := func(id string, fields map[string]any) {
		t.Helper()
		fields["id"] = id
		payload, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`INSERT INTO audit_env_events(project_id,occurred_at,actor_type,actor_id,actor_name,action,resource_type,resource_id,outcome,detail,legacy_ref)
 VALUES('main',now(),'user','legacy','legacy','cmdb.fixture','cmdb','/fixture','success',$1::jsonb,'cmdb_log:'||$2)`, string(payload), id); err != nil {
			t.Fatal(err)
		}
	}
	writeFixture("imported-ok", map[string]any{
		"operation": "修改", "status": "success", "message": "precise legacy message",
		"ops_appid": "legacy-source-app", "X_USER_APPID": "legacy-auth-app", "w3_account": "handoff_legacy",
		"business_desc": "迁入业务", "created_date": "2024-01-02 10:11:12", "created_by": "handoff_legacy",
		"data": "private-imported-response", "ip_address": "192.0.2.109",
	})
	writeFixture("older-go", map[string]any{
		"operation": cmdb.Prefix + "/process", "operationType": "PUT", "status": 400, "message": "operation rejected",
		"opsAppid": "legacy-source-app", "userAppid": "legacy-source-app", "w3Account": "previous-operator",
		"timestamp": "2023-01-02 10:11:12",
	})
	writeFixture("other-app", map[string]any{
		"ops_appid": "foreign-app", "operation": "修改", "status": "success", "message": "foreign application",
	})
	writeFixture("missing-owner", map[string]any{
		"operation": "修改", "status": "success", "userAppid": "legacy-source-app",
	})

	created := original.call(admin, "POST", "/process", `{"name":"audit fixture","processRule":"private-new-process","command":"private-command"}`, 200)
	if created.Status != 200 {
		t.Fatalf("process create failed %d", created.Status)
	}
	var id struct{ ID string }
	if err := json.Unmarshal(created.Data, &id); err != nil || id.ID == "" {
		t.Fatal("missing process ID")
	}
	update := `{"id":"` + id.ID + `","name":"audit fixture updated"}`
	if r := original.call(admin, "PUT", "/process", update, 200); r.Status != 200 {
		t.Fatalf("process update failed %d", r.Status)
	}
	// Duplicate process returns a dynamic message containing the process rule.
	if r := original.call(admin, "POST", "/process", `{"name":"audit fixture updated","processRule":"private-new-process"}`, 200); r.Status != 400 || !strings.Contains(r.Message, "private-new-process") {
		t.Fatalf("missing business failure reply %d", r.Status)
	}
	if r := original.call(admin, "POST", "/process", `{"name":"missing rule"}`, 200); r.Status != 400 {
		t.Fatalf("expected validation failure %d", r.Status)
	}
	original.call(admin, "DELETE", "/process?id="+url.QueryEscape(id.ID), "", 200)
	original.call(reader, "POST", "/process/find", `{"process_id":"private-search"}`, 200)
	original.call(reader, "POST", "/host/list", `{"pageNumber":1,"pageSize":10}`, 200)
	original.call(reader, "POST", "/host/fine-header-rows", "{}", 200)
	original.call(reader, "GET", "/process", "", 200)
	original.call(admin, "POST", "/process", "{", 400)
	original.call(reader, "DELETE", "/log?id=imported-ok", "", 403)

	list := func(cookie *http.Cookie, params url.Values, total int, ids ...string) cmdbLogHTTPResult {
		t.Helper()
		r := original.call(cookie, "GET", "/log?"+params.Encode(), "", 200)
		var rows []map[string]any
		if err := json.Unmarshal(r.Data, &rows); err != nil {
			t.Fatal(err)
		}
		if r.Status != 200 || r.Total != total || r.PageInfo.TotalSize != total {
			t.Fatalf("log query %v returned total %d/%d, status %d, want total %d", params, r.Total, r.PageInfo.TotalSize, r.Status, total)
		}
		for _, token := range []string{"private-imported-response", "192.0.2.109", "private-new-process", "private-command",
			"private-search", "private-spoof", "foreign application"} {
			if bytes.Contains(r.Data, []byte(token)) {
				t.Fatal("log exposed a private fixture value")
			}
		}
		for _, row := range rows {
			if row["data"] != "****" || row["ipAddress"] != "****" {
				t.Fatal("original masked fields are missing")
			}
		}
		if len(ids) > 0 {
			got := make([]string, 0, len(rows))
			for _, row := range rows {
				id, _ := row["id"].(string)
				got = append(got, id)
			}
			if !slices.Equal(got, ids) {
				t.Fatalf("query %v got IDs %v, want %v", params, got, ids)
			}
		}
		r.Rows = rows
		return r
	}
	all := list(admin, nil, 9)
	if all.PageInfo.PageSize != 30 || all.PageInfo.PageNumber != 1 || len(all.Rows) != 9 {
		t.Fatal("original paging defaults missing")
	}
	for field, value := range map[string]string{"message": "precise legacy message", "w3Account": "off_leg", "userAppid": "auth-app", "opsAppid": "source-app"} {
		p := url.Values{field: {value}, "id": {"imported-ok"}}
		list(admin, p, 1, "imported-ok")
	}
	list(admin, url.Values{"w3Account": {"hand?ff_*"}}, 1, "imported-ok")
	list(admin, url.Values{"w3Account": {"handoff%"}}, 0)
	list(admin, url.Values{"operation": {"修"}}, 0)
	list(admin, url.Values{"status": {"succ"}}, 0)
	list(admin, url.Values{"message": {"precise"}}, 0)
	list(admin, url.Values{"opsAppid": {"foreign-app"}}, 0)
	list(admin, url.Values{"id": {"missing-owner"}}, 0)
	list(admin, url.Values{"operation": {"查询"}}, 0)
	legacyRow := list(admin, url.Values{"operation": {"修改"}, "message": {"precise legacy message"}}, 1, "imported-ok").Rows[0]
	if legacyRow["businessDesc"] != "迁入业务" || legacyRow["createdDate"] != "2024-01-02 10:11:12" || legacyRow["createdBy"] != "handoff_legacy" {
		t.Fatal("migrated audit page fields missing")
	}
	compat := list(admin, url.Values{"operation": {cmdb.Prefix + "/process"}, "status": {"400"}}, 3)
	if compat.Rows[2]["id"] != "older-go" || compat.Rows[2]["operation"] != "修改" || compat.Rows[2]["status"] != "fail" ||
		compat.Rows[2]["createdBy"] != "previous-operator" || compat.Rows[2]["createdDate"] != "2023-01-02 10:11:12" {
		t.Fatal("pre-existing Go audit translation missing")
	}
	list(admin, url.Values{"status": {"200"}, "operation": {"修改"}}, 2)
	list(admin, url.Values{"operation": {"创建"}, "status": {"fail"}, "message": {"required param process_rule is blank"}}, 1)
	postQuery := list(reader, url.Values{"operation": {"创建"}, "status": {"success"}, "businessDesc": {"查询进程"}}, 1).Rows[0]
	if postQuery["className"] != httpx.LegacyAuditControllerPrefix+"ProcessController" || postQuery["methodName"] != "find" ||
		postQuery["createdBy"] != readerID || postQuery["w3Account"] != readerID || postQuery["userAppid"] != "legacy-source-app" {
		t.Fatal("query action was not attributed to the actual local account and application")
	}
	if len(list(admin, url.Values{"pageNumber": {"2"}, "pageSize": {"2"}}, 9).Rows) != 2 ||
		len(list(admin, url.Values{"pageNumber": {"10"}, "pageSize": {"2"}}, 9).Rows) != 0 {
		t.Fatal("wrong offset or full total")
	}
	if invalid := original.call(admin, "GET", "/log?pageNumber=0", "", 200); invalid.Status != -1 || invalid.Message != "pageSize/pageNumber is not valid" {
		t.Fatal("invalid page returned wrong business response")
	}
	original.call(admin, "GET", "/log?pageNumber=bad", "", 400)
	original.call(admin, "HEAD", "/log", "", 200)
	list(admin, nil, 9)

	var rawRows string
	if err := db.QueryRow(`SELECT coalesce(string_agg(detail::text, ' '),'') FROM audit_env_events WHERE legacy_ref LIKE 'cmdb_log:%' AND detail ? 'resultStatus'`).Scan(&rawRows); err != nil {
		t.Fatal(err)
	}
	for _, token := range []string{"private-new-process", "private-command", "private-search", "private-spoof", `"data"`, `"ipAddress"`} {
		if strings.Contains(rawRows, token) {
			t.Fatal("new audit persisted a private fixture value")
		}
	}

	selectScope(admin, remoteEnv.ID)
	list(admin, nil, 0)
	if r := original.call(admin, "DELETE", "/log?id=imported-ok", "", 200); r.Status != -1 || r.Message != "删除失败" {
		t.Fatal("foreign deletion had wrong failure")
	}
	remote := list(admin, url.Values{"operation": {"删除"}, "status": {"fail"}}, 1).Rows[0]
	if remote["opsAppid"] != remoteEnv.ID {
		t.Fatal("child environment audit scope is incorrect")
	}
	if r := original.call(admin, "POST", "/process", `{"name":"independent","processRule":"private-new-process"}`, 200); r.Status != 200 {
		t.Fatal("second environment could not record same process rule")
	}
	list(admin, nil, 2)
	selectScope(admin, "main")
	list(admin, url.Values{"id": {"imported-ok"}}, 1, "imported-ok")
	list(admin, nil, 9)
	if r := original.call(admin, "DELETE", "/log?id=other-app", "", 200); r.Status != -1 || r.Message != "删除失败" {
		t.Fatal("could delete outside authorized application")
	}
	if r := original.call(admin, "DELETE", "/log?id=imported-ok", "", 200); r.Status != -1 || r.Message != "删除失败" {
		t.Fatal("unified audit log deletion must be rejected to preserve immutability")
	}
	list(admin, url.Values{"id": {"imported-ok"}}, 1, "imported-ok")
	list(admin, url.Values{"operation": {"删除"}, "status": {"fail"}, "methodName": {"delete"}, "resourcePath": {cmdb.Prefix + "/log"}}, 2)
	if r := original.call(admin, "DELETE", "/log?id=", "", 200); r.Status != -1 || r.Message != "required params id is blank" {
		t.Fatal("blank log deletion must return the original message")
	}
}

type cmdbLogHTTPResult struct {
	Status   int
	Total    int
	Message  string `json:"msg"`
	Data     json.RawMessage
	PageInfo struct{ PageSize, PageNumber, TotalSize int }
	Rows     []map[string]any `json:"-"`
}

type cmdbLogFixture struct {
	t *testing.T
	h http.Handler
}

func (f *cmdbLogFixture) bind(cookie *http.Cookie) testJSONRequest {
	return func(method, path, body string, status int) map[string]any {
		var response map[string]any
		if err := json.Unmarshal(f.send(cookie, method, path, body, status), &response); err != nil {
			f.t.Fatal(err)
		}
		return response
	}
}

func (f *cmdbLogFixture) call(cookie *http.Cookie, method, path, body string, status int) cmdbLogHTTPResult {
	f.t.Helper()
	raw := f.send(cookie, method, cmdb.Prefix+path, body, status)
	var result cmdbLogHTTPResult
	if method != "HEAD" && status == 200 {
		if err := json.Unmarshal(raw, &result); err != nil {
			f.t.Fatal(err)
		}
	}
	return result
}

func (f *cmdbLogFixture) send(cookie *http.Cookie, method, path, body string, status int) []byte {
	f.t.Helper()
	req := httptest.NewRequest(method, "https:/"+httpx.LegacyPrefix+".invalid"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("ops-appid", "private-spoof-app")
	req.Header.Set("userid", "private-spoof-user")
	req.Header.Set("X-USER-APPID", "private-spoof-user-app")
	req.Header.Set("X-Forwarded-For", "192.0.2.10")
	req.AddCookie(cookie)
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if rec.Code != status {
		f.t.Fatalf("%s %s got HTTP %d, want %d", method, path, rec.Code, status)
	}
	return rec.Body.Bytes()
}
