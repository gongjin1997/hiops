package platform

import (
	"net/http"
	"testing"

	"liveops/internal/legacyagent"
	"liveops/internal/legacycmdb"
)

func TestCMDBHeartbeatReportChecksBothEnvironmentActions(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	member := grantProjectionUser(t, h, admin, "main", "report-reader", "operator")
	manage := func(suffix string, body portalInput) any {
		t.Helper()
		var result portalInput
		identityRequest(t, h, http.MethodPost, originalSystem+"/"+suffix, body, admin, 200, &result)
		if result["status"] != "0000" {
			t.Fatalf("system configuration rejected %s", suffix)
		}
		return result["id"]
	}
	perm := func(code, uri string) any {
		t.Helper()
		id := manage("permmanager", portalInput{"permCode": code, "permName": code})
		manage("authManager/add", portalInput{"permId": id, "uriPattern": uri, "method": "POST"})
		return id
	}
	check := func(want bool) {
		t.Helper()
		tx, err := s.DB.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		got, err := s.authorizeAgentCMDBReport(t.Context(), tx, member.ID)
		if err != nil || got != want {
			t.Fatalf("report action got %v, want %v (%v)", got, want, err)
		}
	}
	check(true)
	read := perm("topology.sync", legacyagent.BrowserPrefix+"/refresh")
	report := perm("host.report", legacycmdb.Prefix+"/host/report")
	role := manage("rolesmanager", portalInput{"roleCode": "topology.writer", "roleName": "目录登记"})
	manage("userrolemanager", portalInput{"roleId": role, "userId": member.ID})
	set := func(ids ...any) {
		t.Helper()
		items := make([]portalInput, 0, len(ids))
		for _, id := range ids {
			items = append(items, portalInput{"permId": id})
		}
		manage("rolepermmanager/updatePermListForRole", portalInput{"id": role, "rolePermList": items})
	}
	check(false)
	set(read)
	check(false)
	set(report)
	check(false)
	set(read, report)
	check(true)
	identityRequest(t, h, "PUT", testNativeAPI+"/system/environments/main/members/"+member.ID, portalInput{"role": "viewer"}, admin, 200, nil)
	check(false)
}
