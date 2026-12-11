package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/httpx"
	iammenu "hiops/internal/iam/menu"
)

func TestEnvironmentBusinessAccessPolicies(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(s) })
	h := s.Handler(nil)
	login := func(name string) *http.Cookie {
		return identityRequest(t, h, "POST", testNativeAPI+"/login", httpx.PortalInput{"username": name, "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	}
	admin := login("admin")
	account := grantProjectionUser(t, h, admin, "main", "rule-reader", "viewer")
	viewer := login(account.Username)
	call := func(method, path string, body any, cookie *http.Cookie, status int) httpx.PortalInput {
		t.Helper()
		var out httpx.PortalInput
		identityRequest(t, h, method, path, body, cookie, status, &out)
		return out
	}
	const base = originalSystem + "/"
	const pinned = testSystemEnvironments + "/main/policies/"
	act := func(method, path string, body any, success bool) httpx.PortalInput {
		t.Helper()
		out := call(method, base+path, body, admin, 200)
		if (out["status"] == "0000") != success {
			t.Fatalf("%s %s = %v", method, path, out)
		}
		return out
	}
	created := act("POST", "rolesmanager", httpx.PortalInput{"roleCode": "db.read", "roleName": "数据库巡查"}, true)
	role := created["id"]
	act("POST", "rolesmanager", httpx.PortalInput{"roleCode": "db.read", "roleName": "重复"}, false)
	act("POST", "rolesmanager", httpx.PortalInput{"roleCode": "Administrator", "roleName": "自选管理员"}, false)
	act("POST", "rolesmanager", httpx.PortalInput{"roleCode": "auto", "roleName": "自动", "isDefault": 1}, false)
	act("PUT", "rolesmanager", httpx.PortalInput{"roleId": role, "roleName": "仓库巡查"}, true)
	if page := act("GET", "rolesmanager?pageSize=1&roleCode=db", nil, true); page["total"] != float64(1) {
		t.Fatal(page)
	}
	perm := act("POST", "permmanager", httpx.PortalInput{"permCode": "warehouse.review", "permName": "仓库查阅"}, true)["id"]
	act("PUT", "permmanager", httpx.PortalInput{"permId": perm, "description": "业务授权"}, true)
	if page := act("GET", "permmanager?permCode=warehouse.review", nil, true); page["total"] != float64(1) {
		t.Fatal(page)
	}
	uri := configcenter.DictionaryPath
	verb := "GET"
	match := httpx.PortalInput{"uriPattern": uri, "method": verb, "permId": perm}
	rule := act("POST", "authManager/add", match, true)["id"]
	act("POST", "authManager/add", match, false)
	readDict := func(expect int) { t.Helper(); call("GET", uri, nil, viewer, expect) }
	readDict(403)
	call("GET", pinned+"rolesmanager", nil, viewer, 403)
	assign := func(perms []any, ok bool) {
		t.Helper()
		act("POST", "rolepermmanager/updatePermListForRole", httpx.PortalInput{"id": role, "rolePermList": perms}, ok)
	}
	assignment := []any{httpx.PortalInput{"permId": perm}}
	assign(assignment, true)
	act("POST", "rolepermmanager/updatePermListForRole", httpx.PortalInput{"id": role, "rolePermList": []any{}, "expectedPermIds": []any{}}, false)
	assign([]any{httpx.PortalInput{"permId": 999999}}, false)
	if list := act("POST", "rolepermmanager/searchByRole", httpx.PortalInput{"id": role}, true)["list"].([]any); len(list) != 1 {
		t.Fatal("failed assignment erased existing rights", list)
	}
	readDict(403)
	group := act("POST", "userrolemanager", httpx.PortalInput{"roleId": role, "userId": account.ID}, true)["id"]
	act("POST", "userrolemanager", httpx.PortalInput{"roleId": role, "userId": account.ID}, false)
	act("PUT", "userrolemanager", httpx.PortalInput{"userRoleId": group, "description": "审批通过"}, true)
	readDict(200)
	rows := act("GET", "userrolemanager?userId="+account.ID, nil, true)["list"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["description"] != "审批通过" {
		t.Fatal(rows)
	}
	directoryID := rows[0].(map[string]any)["userId"]
	if list := act("POST", "userrolemanager/searchone", httpx.PortalInput{"userId": directoryID, "roleId": role}, true)["list"].([]any); len(list) != 1 {
		t.Fatal(list)
	}
	for kind, key := range map[string]httpx.PortalInput{"user": {"userid": account.Username}, "perm": {"permId": perm}, "role": {"roleCode": "db.read"}} {
		key["type"] = kind
		data := act("POST", "authManager/query", key, true)["data"].([]any)
		if len(data) != 1 || data[0].(map[string]any)["auth"] != true {
			t.Fatal(kind, data)
		}
	}
	conditions := act("POST", "authManager/findAuthConditions", match, true)["data"].(map[string]any)
	if len(conditions["perms"].([]any)) != 1 || len(conditions["roles"].([]any)) != 2 {
		t.Fatal(conditions)
	}
	if _, err = db.Exec(`INSERT INTO iam_menu_overrides(name,url,permission,parent_id,enabled) VALUES('权限组专栏','project-lookup','warehouse.review',0,1)`); err != nil {
		t.Fatal(err)
	}
	hasMenu := func(want bool) {
		t.Helper()
		menu := call("POST", iammenu.MenuPrefix+"/root", httpx.PortalInput{}, viewer, 200)
		raw, _ := json.Marshal(menu)
		if strings.Contains(string(raw), "权限组专栏") != want {
			t.Fatalf("menu grant expected %t", want)
		}
	}
	hasMenu(true)
	act("PUT", "rolesmanager", httpx.PortalInput{"roleId": role, "enabled": false}, true)
	readDict(403)
	hasMenu(false)
	act("PUT", "rolesmanager", httpx.PortalInput{"roleId": role, "enabled": true}, true)
	call("POST", uri, httpx.PortalInput{"dicCode": "bad", "dicName": "bad"}, viewer, 403)
	// Replacing an enabled rule affects already-issued sessions immediately.
	act("POST", "authManager/edit", httpx.PortalInput{"id": rule, "permId": perm, "method": "POST", "uriPattern": httpx.LegacyPrefix + "/runtime/routerManage/lis*"}, true)
	act("DELETE", "userrolemanager", httpx.PortalInput{"id": group}, true)
	readDict(200)
	call("POST", httpx.LegacyPrefix+"/runtime/routerManage/list", httpx.PortalInput{}, viewer, 403)
	act("DELETE", "permmanager", httpx.PortalInput{"id": perm}, false)
	act("DELETE", "authManager/delete", httpx.PortalInput{"permId": perm, "ids": []any{rule}}, true)
	call("POST", httpx.LegacyPrefix+"/runtime/routerManage/list", httpx.PortalInput{}, viewer, 200)
	rule = act("POST", "authManager/add", match, true)["id"]
	act("DELETE", "authManager/deleteApi", match, true)
	readDict(200)
	// All nine inherited writes use real concrete routes and share the native state.
	source := act("POST", "projectAuth", httpx.PortalInput{"project": "main", "enterprise": "internal", httpx.LegacyFieldIsEnabled: 0}, true)["id"]
	readDict(403)
	if rows := act("GET", "projectAuth?enterprise=internal&"+httpx.LegacyFieldIsEnabled+"=0", nil, true); rows["total"] != float64(1) {
		t.Fatal(rows)
	}
	act("PUT", "projectAuth", httpx.PortalInput{"id": source, httpx.LegacyFieldIsEnabled: 1}, true)
	readDict(200)
	act("POST", "projectAuth/save", httpx.PortalInput{"id": source, "project": "foreign", httpx.LegacyFieldIsEnabled: 0}, false)
	act("DELETE", "projectAuth", httpx.PortalInput{"id": source}, true)
	source = act("POST", "projectAuth/save", httpx.PortalInput{"project": "main", "enterprise": "backup", "enterpriseName": "本地来源"}, true)["id"]
	act("DELETE", "projectAuth/"+fmt.Sprint(source), nil, true)
	group = act("POST", "userrolemanager", httpx.PortalInput{"roleId": role, "userId": directoryID}, true)["id"]
	call("DELETE", testSystemEnvironments+"/main/members/"+account.ID, nil, admin, 200)
	if list := act("POST", "userrolemanager/searchone", httpx.PortalInput{"userRoleId": group}, true)["list"].([]any); len(list) != 0 {
		t.Fatal("membership revoke didn't clear custom grant", list)
	}
	env := call("POST", testSystemEnvironments, httpx.PortalInput{"name": "独立规则环境", "class": "development"}, admin, 201)["id"].(string)
	other := testSystemEnvironments + "/" + env + "/policies/"
	if result := call("GET", other+"rolesmanager", nil, admin, 200); result["total"] != float64(0) {
		t.Fatal("groups leaked", result)
	}
	if result := call("POST", other+"authManager/add", match, admin, 200); result["status"] != "1001" {
		t.Fatal("foreign permission", result)
	}
	call("POST", testNativeAPI+"/session/environment", httpx.PortalInput{"environmentId": env}, admin, 200)
	if page := act("GET", "rolesmanager", nil, true); page["total"] != float64(0) {
		t.Fatal(page)
	}
	defer s.scopes[env].db.Close()
	if result := call("GET", pinned+"rolesmanager", nil, admin, 200); result["total"] != float64(1) {
		t.Fatal("explicit scope changed with session", result)
	}
	call("POST", testNativeAPI+"/session/environment", httpx.PortalInput{"environmentId": "main"}, admin, 200)
	assign([]any{}, true)
	act("DELETE", "rolesmanager", httpx.PortalInput{"roleId": role}, true)
	act("DELETE", "permmanager", httpx.PortalInput{"id": perm}, true)
	var audits int
	if err := db.QueryRow("SELECT count(*) FROM audit_env_events WHERE project_id='main' AND action LIKE 'system.policy.%'").Scan(&audits); err != nil || audits < 20 {
		t.Fatal(audits, err)
	}
}
