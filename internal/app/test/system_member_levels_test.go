package app_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"hiops/internal/iam"
	"hiops/internal/iam/perm"
)

func TestSystemMemberLevelRecoveryPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	env := createProjectionEnvironment(t, h, admin, "成员级别验收")
	target := grantProjectionUser(t, h, admin, env, "level-member", "viewer")
	manager := grantProjectionUser(t, h, admin, env, "level-manager", "admin")
	editor := loginProjectionUser(t, h, manager.Username)
	user := loginProjectionUser(t, h, target.Username)
	members := "/api/v1/system/environments/" + env + "/members"
	path := members + "/" + target.ID
	const catalog = "/api/v1/system/permissions"
	var guide iam.PermissionCatalog
	identityRequest(t, h, "GET", catalog, nil, admin, 200, &guide)
	identityRequest(t, h, "GET", catalog, nil, editor, 403, nil)
	if len(guide.Items) == 0 {
		t.Fatal("missing level guide")
	}
	check := func(level string) {
		t.Helper()
		var got struct {
			Level                               string
			EnvPermissions, PlatformPermissions []string
		}
		identityRequest(t, h, "GET", "/api/v1/me/permissions?environment="+env, nil, user, 200, &got)
		if got.Level != level || len(got.PlatformPermissions) != 0 {
			t.Fatalf("wanted %q, got %q", level, got.Level)
		}
		order := map[string]int{"read": 1, "operate": 2, "manage": 3}
		for _, p := range guide.Items {
			if p.ScopeType != perm.ScopeEnvironment {
				continue
			}
			expected := order[p.Level] > 0 && order[p.Level] <= order[level]
			if slices.Contains(got.EnvPermissions, p.Code) != expected {
				t.Fatalf("guide mismatch for %s at %q", p.Code, level)
			}
		}
		status := 404
		if level == "manage" {
			status = 200
		}
		identityRequest(t, h, "GET", members, nil, user, status, nil)
		identityRequest(t, h, "GET", catalog, nil, user, 403, nil)
		var saved []environmentMember
		identityRequest(t, h, "GET", members, nil, editor, 200, &saved)
		found := slices.IndexFunc(saved, func(m environmentMember) bool { return m.ID == target.ID })
		if (found >= 0) != (level != "") || found >= 0 && saved[found].Level != level {
			t.Fatalf("member list mismatch for %q", level)
		}
	}
	set := func(level string) {
		t.Helper()
		var saved environmentMember
		identityRequest(t, h, "PUT", path, map[string]string{"level": level}, editor, 200, &saved)
		if saved.ID != target.ID || saved.Level != level {
			t.Fatal("wrong member or level returned")
		}
		check(level)
	}
	check("read")
	set("operate")
	// An interrupted write must not change the persisted level or leave a success event.
	req := httptest.NewRequest("PUT", path, strings.NewReader(`{"level":"man`))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(editor)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("interrupted write returned %d", rec.Code)
	}
	check("operate")
	set("manage")
	identityRequest(t, h, "PUT", path, map[string]string{"level": "read"}, user, 409, nil)
	check("manage")
	set("read")
	identityRequest(t, h, "DELETE", path, nil, editor, 200, nil)
	check("")
	set("operate")
	set("operate")
	user = loginProjectionUser(t, h, target.Username)
	check("operate")
	var changes int
	if err := s.DB.QueryRowContext(t.Context(), `SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND actor_id=$2 AND action IN ('environment.member.set','environment.member.remove')`, env, manager.ID).Scan(&changes); err != nil || changes != 5 {
		t.Fatalf("expected five effective changes, got %d (%v)", changes, err)
	}
}
