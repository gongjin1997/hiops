package app

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/httpx"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

const testSystemEnvironments = testNativeAPI + "/system/environments"
const testEnvironmentPassword = "Isolated-Env-Test-Pass-01"

func environmentTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	return freshIntegrationDB(t, dsn)
}

func TestSystemEnvironmentMigrationPreservesScopes(t *testing.T) {
	db := environmentTestDB(t)
	if _, err := db.Exec(baseSchema + catalogSchema + releaseSchema + environmentSchema); err != nil {
		t.Fatal(err)
	}
	const seed = `
INSERT INTO projects(id,name) VALUES
 ('main','默认项目'),('demo','演示项目'),('custom-1','已有环境 1'),('custom-2','已有环境 2'),
 ('custom-3','已有环境 3'),('custom-4','已有环境 4'),('custom-5','已有环境 5'),('custom-6','已有环境 6');
INSERT INTO users(id,username,name,password_hash) VALUES ('fixture','fixture','迁移验收','fixture');
INSERT INTO memberships(project_id,user_id,role) SELECT id,'fixture','operator' FROM projects;
INSERT INTO nodes(id,project_id,name,environment,address,token_hash)
 SELECT id || '-node',id,'各环境同名主机','staging','验收地址','fixture' FROM projects;
INSERT INTO artifacts(id,project_id,name,version,filename,sha256,body)
 SELECT id || '-artifact',id,'交付件','1.0','payload','hash','a'::bytea FROM projects;
INSERT INTO config_versions(id,project_id,config_id,name,version,content,environment)
 SELECT id || '-version',id,id || '-config','应用参数',1,'{}','staging' FROM projects;
INSERT INTO relay_releases(id,project_id,name,application,environment,artifact_id,artifact_name,artifact_version,
 artifact_filename,artifact_sha256,artifact_size,config_version_id,config_content,config_sha256,status,requested_by)
 SELECT id || '-release',id,'同名上线','example','staging',id || '-artifact','交付件','1.0',
 'payload','hash',1,id || '-version','{}','hash','succeeded','fixture' FROM projects;
INSERT INTO audit_events(project_id,actor,action,target) SELECT id,'fixture','release.create','各环境同名发布' FROM projects;
INSERT INTO sessions(token_hash,user_id,expires_at) VALUES('fixture-session','fixture',now()+interval '1 hour');`
	if _, err := db.Exec(seed); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(systemEnvironmentSchema); err != nil {
		t.Fatal(err)
	}
	var intact bool
	err := db.QueryRow(`SELECT (SELECT count(*) FROM projects WHERE environment_class='custom')=8
 AND EXISTS(SELECT 1 FROM projects WHERE id='main' AND name='默认环境')
 AND EXISTS(SELECT 1 FROM projects WHERE id='demo' AND name='演示环境')
 AND (SELECT count(*) FROM project_environments)=24
 AND (SELECT count(*) FROM project_environments WHERE slug='production' AND protected)=8
 AND (SELECT count(*) FROM memberships WHERE role='operator')=8
 AND (SELECT count(*) FROM nodes WHERE environment='staging')=8
 AND (SELECT count(*) FROM relay_releases WHERE environment='staging' AND status='succeeded')=8
 AND (SELECT count(*) FROM audit_events WHERE action='release.create')=8
 AND EXISTS(SELECT 1 FROM sessions WHERE token_hash='fixture-session' AND environment_id IS NULL)`).Scan(&intact)
	if err != nil || !intact {
		t.Fatalf("migration changed historical scopes, deployment targets, sessions or grants: %v", err)
	}
}

func TestSystemEnvironmentsSelectAndManage(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(context.Background(), db, Options{
		AdminPassword:  testEnvironmentPassword,
		EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"),
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler(nil)
	request := func(method, path string, body any, cookie *http.Cookie, status int, out any) {
		t.Helper()
		identityRequest(t, handler, method, path, body, cookie, status, out)
	}
	login := func(username string) *http.Cookie {
		t.Helper()
		w := identityRequest(t, handler, "POST", testNativeAPI+"/login",
			map[string]string{"username": username, "password": testEnvironmentPassword}, nil, 200, nil)
		return w.Result().Cookies()[0]
	}
	admin := login("admin")
	var production systemEnvironmentView
	input := map[string]any{"name": "东京生产", "class": "production", "description": "东京机房", "maintenanceReadOnly": true}
	request("POST", testSystemEnvironments, input, admin, 201, &production)
	request("POST", testSystemEnvironments, input, admin, 409, nil)
	request("POST", testSystemEnvironments, map[string]any{"name": "错误设置", "settings": map[string]any{"readOnlyWindow": true}}, admin, 400, nil)
	if production.Role != "admin" || production.Class != "production" || production.DefaultTarget != "production" || !production.Protected || !production.MaintenanceReadOnly || production.Revision != 1 || !production.LegacyDelivery {
		t.Fatalf("unexpected new environment: %+v", production)
	}
	var targets int
	var protection bool
	err = db.QueryRow("SELECT count(*),bool_and(slug='production' AND protected) FROM project_environments WHERE project_id=$1", production.ID).
		Scan(&targets, &protection)
	if err != nil || targets != 1 || !protection {
		t.Fatalf("production environment has %d automatically created targets, protected=%v: %v", targets, protection, err)
	}
	productionPath := testSystemEnvironments + "/" + production.ID
	var updated systemEnvironmentView
	request("PATCH", productionPath, map[string]any{"description": "东京生产", "revision": 1}, admin, 200, &updated)
	request("PATCH", productionPath, map[string]any{"name": "覆盖更新", "revision": 1}, admin, 409, nil)
	request("GET", productionPath, nil, admin, 200, &updated)
	if updated.Revision != 2 || updated.Description != "东京生产" || !updated.MaintenanceReadOnly || !updated.Protected {
		t.Fatalf("environment update lost metadata: %+v", updated)
	}
	var selection environmentView
	request("POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": production.ID}, admin, 200, &selection)
	if !selection.Selected || selection.ID != production.ID {
		t.Fatalf("unexpected selected environment: %+v", selection)
	}
	sessionRequest := httptest.NewRequest("GET", httpx.LegacyPrefix+"/", nil)
	sessionRequest.AddCookie(admin)
	selection, err = s.activeEnvironment(sessionRequest, "initial-admin")
	if err != nil || selection.ID != production.ID {
		t.Fatalf("saved selection: %+v, %v", selection, err)
	}
	selection, err = s.activeEnvironment(httptest.NewRequest("GET", httpx.LegacyPrefix+"/", nil), "initial-admin")
	if err != nil || selection.ID != "main" || selection.Name != "默认环境" || !selection.LegacyDelivery {
		t.Fatalf("fallback without a session preference: %+v, %v", selection, err)
	}

	var account accountCredential
	request("POST", testNativeAPI+"/accounts", map[string]string{"username": "release-operator", "name": "交付人员"}, admin, 201, &account)
	var lookup environmentMember
	request("GET", productionPath+"/members/lookup?username=release", nil, admin, 404, nil)
	request("GET", productionPath+"/members/lookup?username=release-operator", nil, admin, 200, &lookup)
	if lookup.ID != account.Account.ID || lookup.Status != "pending" {
		t.Fatalf("pending local account lookup: %+v", lookup)
	}
	memberPath := productionPath + "/members/" + account.Account.ID
	request("PUT", memberPath, map[string]string{"role": "operator"}, admin, 200, nil)
	request("PUT", productionPath+"/members/initial-admin", map[string]string{"role": "viewer"}, admin, 409, nil)
	request("POST", testNativeAPI+"/account/activate", map[string]string{"code": account.Code, "password": testEnvironmentPassword}, nil, 200, nil)
	operator := login(account.Account.Username)
	otherSession := login(account.Account.Username)
	var accessible []environmentView
	request("GET", testNativeAPI+"/environments", nil, operator, 200, &accessible)
	if len(accessible) != 1 || accessible[0].ID != production.ID || accessible[0].Role != "operator" || !accessible[0].Selected {
		t.Fatalf("unrelated environments were visible or operator role missing: %+v", accessible)
	}
	request("GET", testSystemEnvironments, nil, operator, 403, nil)
	request("GET", productionPath+"/members/lookup?username=admin", nil, operator, 404, nil)
	request("PUT", memberPath, map[string]string{"role": "admin"}, operator, 404, nil)
	request("POST", testNativeAPI+"/environments", map[string]string{"name": "越权"}, operator, 404, nil)
	request("POST", testNativeAPI+"/environments/"+production.ID+"/members", map[string]string{"role": "admin"}, operator, 404, nil)
	request("POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": "main"}, operator, 404, nil)
	request("PUT", testSystemEnvironments+"/main/members/"+account.Account.ID, map[string]string{"role": "viewer"}, admin, 200, nil)
	request("POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": production.ID}, operator, 200, nil)
	request("GET", testNativeAPI+"/environments", nil, otherSession, 200, &accessible)
	if len(accessible) != 2 || accessible[0].ID != "main" || !accessible[0].Selected {
		t.Fatalf("choice from another session leaked: %+v", accessible)
	}
	request("DELETE", memberPath, nil, admin, 200, nil)
	request("GET", testNativeAPI+"/environments", nil, operator, 200, &accessible)
	if len(accessible) != 1 || accessible[0].ID != "main" || !accessible[0].Selected {
		t.Fatalf("environment selection did not fall back after revocation: %+v", accessible)
	}
	var stored sql.NullString
	err = db.QueryRow("SELECT environment_id FROM sessions WHERE token_hash=$1", tokenDigest(operator.Value)).Scan(&stored)
	if err != nil || stored.Valid {
		t.Fatalf("revoked environment persisted in the session: %v, %v", stored, err)
	}
	request("DELETE", testSystemEnvironments+"/main/members/"+account.Account.ID, nil, admin, 200, nil)
	request("GET", testNativeAPI+"/environments", nil, operator, 200, &accessible)
	if len(accessible) != 0 || accessible == nil {
		t.Fatalf("expected an empty environment list: %+v", accessible)
	}
	if _, err = s.activeEnvironment(httptest.NewRequest("GET", httpx.LegacyPrefix+"/", nil), account.Account.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("no environment should return sql.ErrNoRows: %v", err)
	}
	request("PUT", testSystemEnvironments+"/main/members/"+account.Account.ID, map[string]string{"role": "viewer"}, admin, 200, nil)
	request("PATCH", testNativeAPI+"/accounts/"+account.Account.ID, map[string]bool{"enabled": false}, admin, 200, nil)
	if _, err = s.activeEnvironment(httptest.NewRequest("GET", httpx.LegacyPrefix+"/", nil), account.Account.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a disabled account with an existing grant has an environment: %v", err)
	}
	request("GET", productionPath+"/members/lookup?username=release-operator", nil, admin, 404, nil)
	request("PUT", memberPath, map[string]string{"role": "operator"}, admin, 409, nil)
	var events int
	err = db.QueryRow(`SELECT count(*) FROM audit_events WHERE project_id=$1
 AND action IN ('environment.create','environment.update','environment.member.set','environment.member.remove')`, production.ID).Scan(&events)
	if err != nil || events != 4 {
		t.Fatalf("expected all four settings and grant operations to be audited: %d, %v", events, err)
	}
}

func TestConcurrentEnvironmentDemotionsKeepOneAdministrator(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(context.Background(), db, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler(nil)
	login := func(username string) *http.Cookie {
		t.Helper()
		w := identityRequest(t, handler, "POST", testNativeAPI+"/login", map[string]string{"username": username, "password": testEnvironmentPassword}, nil, 200, nil)
		return w.Result().Cookies()[0]
	}
	admin := login("admin")
	var account accountCredential
	identityRequest(t, handler, "POST", testNativeAPI+"/accounts", map[string]string{"username": "environment-admin", "name": "环境管理员"}, admin, 201, &account)
	identityRequest(t, handler, "POST", testNativeAPI+"/account/activate", map[string]string{"code": account.Code, "password": testEnvironmentPassword}, nil, 200, nil)
	const grants = testSystemEnvironments + "/main/members/"
	identityRequest(t, handler, "PUT", grants+account.Account.ID, map[string]string{"role": "admin"}, admin, 200, nil)
	envAdmin := login(account.Account.Username)
	start := make(chan struct{})
	results := make(chan int, 2)
	demote := func(actor *http.Cookie, target string) {
		<-start
		r := httptest.NewRequest("PUT", grants+target, strings.NewReader(`{"role":"viewer"}`))
		r.AddCookie(actor)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		results <- w.Code
	}
	go demote(admin, account.Account.ID)
	go demote(envAdmin, "initial-admin")
	close(start)
	first, second := <-results, <-results
	if second == 200 {
		first, second = second, first
	}
	if first != 200 || (second != 404 && second != 409) {
		t.Fatalf("competing demotions returned %d and %d", first, second)
	}
	var lastAdmin string
	var administratorCount int
	err = db.QueryRow(`SELECT count(*),COALESCE(min(user_id),'') FROM memberships WHERE project_id='main' AND role='admin'`).Scan(&administratorCount, &lastAdmin)
	if err != nil || administratorCount != 1 || lastAdmin == "" {
		t.Fatalf("expected exactly one environment administrator, got %d: %v", administratorCount, err)
	}
	cookie := admin
	if lastAdmin == "initial-admin" {
		cookie = envAdmin
	}
	want := 409
	if cookie == envAdmin {
		want = 404
	}
	identityRequest(t, handler, "DELETE", grants+lastAdmin, nil, cookie, want, nil)
}
