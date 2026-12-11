package app

import (
	"fmt"
	"hiops/internal/httpx"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"testing"

	auditpkg "hiops/internal/audit"
	"hiops/internal/configcenter"
	"hiops/internal/iam/menu"
)

func TestOriginalSystemOperationLogProjectsAnnotatedAdds(t *testing.T) {
	server, handler := projectionServer(t, Options{})
	admin := loginProjectionUser(t, handler, "admin")
	second := createProjectionEnvironment(t, handler, admin, "系统审计另一环境")
	delegate := grantProjectionUser(t, handler, admin, second, "environment-log-admin", "admin")
	member := loginProjectionUser(t, handler, delegate.Username)
	logPath := auditpkg.OperationLogPath
	identityRequest(t, handler, "GET", logPath+"?operation=add", nil, nil, 401, nil)
	identityRequest(t, handler, "GET", logPath+"?operation=add", nil, member, 403, nil)

	call := func(method, path string, body any, ok bool) httpx.PortalInput {
		t.Helper()
		var res httpx.PortalInput
		identityRequest(t, handler, method, path, body, admin, 200, &res)
		if (res["status"] == "0000") != ok {
			t.Fatalf("%s %s returned %v", method, path, res)
		}
		return res
	}
	methodName := func(class string) string {
		return httpx.LegacyAuditServicePrefix + class + ".add"
	}
	const secret = "do-not-copy-the-secret-field"
	const root = originalSystem + "/"
	dict := httpx.PortalInput{"dicCode": "audit-shared", "dicName": "Audit-shared", "dicExtValue1": secret, "createdBy": "spoofed-user"}
	created := call("POST", configcenter.DictionaryPath, dict, true)["data"].(map[string]any)
	call("POST", configcenter.DictionaryPath, dict, false)
	call("PUT", configcenter.DictionaryPath, httpx.PortalInput{"dicId": created["dicId"], "dicCode": "audit-shared", "dicName": "Edited-audit", "dicExtValue1": secret}, true)
	call("DELETE", configcenter.DictionaryPath, httpx.PortalInput{"id": created["dicId"]}, true)
	role := call("POST", root+"rolesmanager", httpx.PortalInput{"roleCode": "auditRole", "roleName": "Audit role", "description": secret}, true)["id"]
	call("POST", root+"rolesmanager", httpx.PortalInput{"roleCode": "auditRole", "roleName": "Duplicate"}, false)
	permission := call("POST", root+"permmanager", httpx.PortalInput{"permCode": "auditPermission", "permName": "Audit permission", "description": secret}, true)["id"]
	call("DELETE", root+"permmanager", httpx.PortalInput{"id": permission}, true)
	other := grantProjectionUser(t, handler, admin, "main", "main-audit-viewer", "viewer")
	group := call("POST", root+"userrolemanager", httpx.PortalInput{"userId": other.ID, "roleId": role, "description": secret}, true)["id"]
	call("DELETE", root+"userrolemanager", httpx.PortalInput{"userRoleId": group}, true)
	call("DELETE", root+"rolesmanager", httpx.PortalInput{"roleId": role}, true)
	link := func(suffix, source string) any {
		return call("POST", root+"projectAuth"+suffix, httpx.PortalInput{"enterprise": source, "enterpriseName": secret, "project": "main"}, true)["id"]
	}
	linkID := link("", "auditSource")
	saveID := link("/save", "directDaoSource")
	call("DELETE", root+"projectAuth", httpx.PortalInput{"id": linkID}, true)
	call("DELETE", root+"projectAuth/"+fmt.Sprint(saveID), nil, true)
	call("POST", menu.MenuPrefix, httpx.PortalInput{"menuItem": httpx.PortalInput{"name": "Audit menu", "url": "/audit-menu", "urlType": "block", "enabled": 1, "description": secret}}, true)

	// One administrator can see the global operation log, while every write
	// must still belong to its selected or explicitly authorized environment.
	identityRequest(t, handler, "POST", testNativeAPI+"/session/environment", httpx.PortalInput{"environmentId": second}, admin, 200, nil)
	call("POST", configcenter.DictionaryPath, dict, true)
	identityRequest(t, handler, "POST", testNativeAPI+"/session/environment", httpx.PortalInput{"environmentId": "main"}, admin, 200, nil)
	var distinct int
	if err := server.DB.QueryRow("SELECT count(DISTINCT project_id) FROM audit_env_events WHERE action='system.dictionary.POST' AND resource_id='audit-shared'").Scan(&distinct); err != nil || distinct != 2 {
		t.Fatalf("dictionary audit did not keep distinct environments: %d %v", distinct, err)
	}

	// Include migrated historical operation logs and earlier environment audit records in unified tables.
	if _, err := server.DB.Exec(`
SELECT hiops_ensure_audit_month_partition('audit_platform_logs', '2020-01-02T12:00:00Z'::timestamptz);
SELECT hiops_ensure_audit_month_partition('audit_env_events', '2020-01-02T12:00:00Z'::timestamptz);
INSERT INTO audit_platform_logs(occurred_at,actor_id,actor_name,action,resource_type,resource_id,detail) VALUES
 ('2020-01-02T12:00:00Z','initial-admin','admin','oplog.add','oplog','old.add','{"method":"old.add"}'),
 ('2020-01-02T12:00:00Z','initial-admin','admin','oplog.delete','oplog','old.delete','{"method":"old.delete"}');
INSERT INTO audit_env_events(project_id,occurred_at,actor_id,actor_name,action,resource_type,resource_id) VALUES
 ('main','2020-01-02T12:00:00Z','initial-admin','admin','system.dictionary.POST','dictionary','old-go'),
 ('main','2020-01-02T12:00:00Z','initial-admin','admin','system.policy.POST','system','projectAuth/save 23'),
 ('main','2020-01-02T12:00:00Z','initial-admin','admin','system.policy.POST','system','authManager/add 55');
`); err != nil {
		t.Fatal(err)
	}

	read := func(query string) httpx.PortalInput {
		t.Helper()
		out := call("GET", logPath+"?"+query, nil, true)
		encoded := fmt.Sprint(out)
		for _, forbidden := range []string{secret, "spoofed-user", "directDaoSource"} {
			if strings.Contains(encoded, forbidden) {
				t.Fatalf("unexpected field in history: %q", forbidden)
			}
		}
		return out
	}
	want := []string{"old.add", methodName("DictServiceImpl"), methodName("DictServiceImpl"), methodName("DictServiceImpl"),
		methodName("MenuItemServiceImpl"), methodName("PermManagerServiceImpl"), methodName("ProjectAuthServiceImpl"),
		methodName("RoleServiceImpl"), methodName("UserRoleServiceImpl")}
	var methods []string
	ids := map[float64]bool{}
	for number := range 5 {
		out := read("operation=add&pageNum=" + strconv.Itoa(number+1) + "&pageSize=2")
		if out["total"] != float64(len(want)) || out["pageNum"] != float64(number+1) {
			t.Fatal(out)
		}
		for _, raw := range out["list"].([]any) {
			row := raw.(map[string]any)
			id := row["id"].(float64)
			if row["operation"] != "add" || ids[id] {
				t.Fatal(row)
			}
			ids[id] = true
			methods = append(methods, row["method"].(string))
		}
	}
	sort.Strings(methods)
	sort.Strings(want)
	if strings.Join(methods, "|") != strings.Join(want, "|") {
		t.Fatalf("original add methods %v, want %v", methods, want)
	}
	if page := read("operation=add&pageNum=6&pageSize=2"); page["total"] != float64(len(want)) || len(page["list"].([]any)) != 0 {
		t.Fatal(page)
	}
	if old := read("operation=add&startTime=2020-01-02&endTime=2020-01-03"); old["total"] != float64(2) {
		t.Fatal(old)
	}
	if deleted := read("operation=delete"); deleted["total"] != float64(1) || deleted["list"].([]any)[0].(map[string]any)["method"] != "old.delete" {
		t.Fatal(deleted)
	}
	if current := read("operation=system.dictionary.POST"); current["total"] != float64(3) {
		t.Fatal(current)
	} else {
		for _, row := range current["list"].([]any) {
			if row.(map[string]any)["operation"] != "system.dictionary.POST" || !ids[row.(map[string]any)["id"].(float64)] {
				t.Fatal(row)
			}
		}
	}
	if native := read("operation=system.policy.DELETE"); native["total"] != float64(5) {
		t.Fatal(native)
	}
	if raw := read("pageNum=1&pageSize=2"); raw["total"].(float64) <= float64(len(want)) {
		t.Fatal(raw)
	}
	identityRequest(t, handler, http.MethodGet, logPath+"?operation=delete", nil, member, 403, nil)
}
