package app_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/app"
	"hiops/internal/recordformat"

	delivparam "hiops/internal/delivery/parameter"
	"hiops/internal/delivery/wire"
	"hiops/internal/environment"
	"hiops/internal/flow"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/store"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// --- from system_environments_test.go ---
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
	input := map[string]any{"name": "东京生产", "class": "production", "description": "东京机房", "maintenanceReadOnly": true, "changeApprovalRequired": true}
	request("POST", testSystemEnvironments, input, admin, 201, &production)
	request("POST", testSystemEnvironments, input, admin, 409, nil)
	request("POST", testSystemEnvironments, map[string]any{"name": "错误设置", "settings": map[string]any{"readOnlyWindow": true}}, admin, 400, nil)
	if production.Role != "admin" || production.Class != "production" || production.DefaultTarget != "production" || !production.Protected || !production.MaintenanceReadOnly || production.ChangeApprovalRequired || production.Revision != 1 || !production.LegacyDelivery {
		t.Fatalf("unexpected new environment: %+v", production)
	}
	var targets int
	var protection bool
	err = db.QueryRow("SELECT count(*),bool_and(slug='production' AND protected) FROM env_targets WHERE project_id=$1", production.ID).
		Scan(&targets, &protection)
	if err != nil || targets != 1 || !protection {
		t.Fatalf("production environment has %d automatically created targets, protected=%v: %v", targets, protection, err)
	}
	productionPath := testSystemEnvironments + "/" + production.ID
	var updated systemEnvironmentView
	request("PATCH", productionPath, map[string]any{"description": "东京生产", "changeApprovalRequired": true, "revision": 1}, admin, 200, &updated)
	request("PATCH", productionPath, map[string]any{"name": "覆盖更新", "revision": 1}, admin, 409, nil)
	request("GET", productionPath, nil, admin, 200, &updated)
	if updated.Revision != 2 || updated.Description != "东京生产" || !updated.MaintenanceReadOnly || !updated.Protected || updated.ChangeApprovalRequired {
		t.Fatalf("environment update lost metadata or enabled retired changeApprovalRequired: %+v", updated)
	}
	var selection environmentView
	request("POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": production.ID}, admin, 200, &selection)
	if !selection.Selected || selection.ID != production.ID {
		t.Fatalf("unexpected selected environment: %+v", selection)
	}
	sessionRequest := httptest.NewRequest("GET", httpx.LegacyPrefix+"/", nil)
	sessionRequest.AddCookie(admin)
	selection, err = s.EnvironmentService().ActiveEnvironment(sessionRequest, "initial-admin")
	if err != nil || selection.ID != production.ID {
		t.Fatalf("saved selection: %+v, %v", selection, err)
	}
	selection, err = s.EnvironmentService().ActiveEnvironment(httptest.NewRequest("GET", httpx.LegacyPrefix+"/", nil), "initial-admin")
	if err != nil || selection.ID != "main" || selection.Name != "默认环境" || !selection.LegacyDelivery {
		t.Fatalf("fallback without a session preference: %+v, %v", selection, err)
	}

	var account accountCredential
	request("POST", testNativeAPI+"/accounts", map[string]string{"username": "release-operator", "name": "交付人员"}, admin, 201, &account)
	var lookup environmentMember
	request("GET", productionPath+"/members/lookup?username=release", nil, admin, 404, nil)
	request("GET", productionPath+"/members/lookup?username=release-operator", nil, admin, 200, &lookup)
	if lookup.ID != account.Account.ID || lookup.Status != "active" {
		t.Fatalf("new local account lookup: %+v", lookup)
	}
	memberPath := productionPath + "/members/" + account.Account.ID
	request("PUT", memberPath, map[string]string{"role": "operator"}, admin, 200, nil)
	request("PUT", productionPath+"/members/initial-admin", map[string]string{"role": "viewer"}, admin, 409, nil)
	setFirstPassword(t, handler, account.Account.Username, account.TemporaryPassword, testEnvironmentPassword)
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
	err = db.QueryRow("SELECT environment_id FROM iam_sessions WHERE token_hash=$1", tokenDigest(operator.Value)).Scan(&stored)
	if err != nil || stored.Valid {
		t.Fatalf("revoked environment persisted in the session: %v, %v", stored, err)
	}
	request("DELETE", testSystemEnvironments+"/main/members/"+account.Account.ID, nil, admin, 200, nil)
	request("GET", testNativeAPI+"/environments", nil, operator, 200, &accessible)
	if len(accessible) != 0 || accessible == nil {
		t.Fatalf("expected an empty environment list: %+v", accessible)
	}
	if _, err = s.EnvironmentService().ActiveEnvironment(httptest.NewRequest("GET", httpx.LegacyPrefix+"/", nil), account.Account.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("no environment should return sql.ErrNoRows: %v", err)
	}
	request("PUT", testSystemEnvironments+"/main/members/"+account.Account.ID, map[string]string{"role": "viewer"}, admin, 200, nil)
	request("PATCH", testNativeAPI+"/accounts/"+account.Account.ID, map[string]bool{"enabled": false}, admin, 200, nil)
	if _, err = s.EnvironmentService().ActiveEnvironment(httptest.NewRequest("GET", httpx.LegacyPrefix+"/", nil), account.Account.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a disabled account with an existing grant has an environment: %v", err)
	}
	request("GET", productionPath+"/members/lookup?username=release-operator", nil, admin, 404, nil)
	request("PUT", memberPath, map[string]string{"role": "operator"}, admin, 409, nil)
	var events int
	err = db.QueryRow(`SELECT
 (SELECT count(*) FROM audit_platform_logs WHERE (detail->>'projectId'=$1 OR resource_id=$1) AND action IN ('environment.create','environment.update'))
 + (SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND action IN ('environment.member.set','environment.member.remove'))`, production.ID).Scan(&events)
	if err != nil || events != 4 {
		t.Fatalf("expected all four settings and grant operations to be audited: %d, %v", events, err)
	}
}

// P6-15: deleting an environment only marks the row. The environment leaves
// every list and route, frees its name and gets no more background work, while
// its members, schedules and audit stay in the database.
func TestSystemEnvironmentSoftDeletePostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	ctx := t.Context()
	request := func(method, path string, body any, cookie *http.Cookie, status int, out any) {
		t.Helper()
		identityRequest(t, h, method, path, body, cookie, status, out)
	}
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	admin := loginProjectionUser(t, h, "admin")
	var env systemEnvironmentView
	request("POST", testSystemEnvironments, map[string]string{"name": "待删环境", "class": "staging"}, admin, 201, &env)
	if _, err := s.OpenEnvironment(ctx, env.ID); err != nil {
		t.Fatal(err)
	}
	account := grantProjectionUser(t, h, admin, env.ID, "delete-operator", "operator")
	member := loginProjectionUser(t, h, account.Username)
	request("POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": env.ID}, member, 200, nil)
	envPath := testSystemEnvironments + "/" + env.ID
	dictionaries := testNativeAPI + "/environments/" + env.ID + "/dictionaries"
	request("GET", dictionaries, nil, admin, 200, nil)
	request("GET", dictionaries, nil, member, 200, nil)
	var listed []systemEnvironmentView
	request("GET", testSystemEnvironments, nil, admin, 200, &listed)
	builtin := map[string]bool{}
	for _, v := range listed {
		builtin[v.ID] = v.Builtin
	}
	if len(listed) != 2 || !builtin["main"] || builtin[env.ID] {
		t.Fatalf("only the installed environment is builtin: %+v", listed)
	}
	// A due schedule in the environment, used below to show deletion stops it.
	exec(`INSERT INTO flow_templates(project_id,id,name,revision) VALUES($1,'review','复核',1)`, env.ID)
	exec(`INSERT INTO flow_versions(project_id,template,revision,spec) VALUES($1,'review',1,
 '{"name":"复核","steps":[{"key":"check","kind":"checkpoint","after":[]}]}')`, env.ID)
	exec(`WITH slot AS (SELECT date_trunc('minute',clock_timestamp())-interval '2 minutes' AS at)
INSERT INTO flow_schedules(project_id,id,name,owner_id,template_id,revision,bindings,execution_spec,kind,
 timezone,local_start,missed_policy,state,next_run_at,fingerprint)
SELECT $1,'due','到期任务','initial-admin','review',1,'{}',v.spec,'once',
 'UTC',to_char(slot.at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI'),'latest','active',slot.at,'fixture'
FROM flow_versions v CROSS JOIN slot WHERE v.project_id=$1 AND v.template='review' AND v.revision=1`, env.ID)

	request("DELETE", testSystemEnvironments+"/main", nil, admin, 409, nil)
	request("DELETE", envPath, nil, member, 403, nil)
	request("DELETE", envPath+"?revision=99", nil, admin, 409, nil)
	request("DELETE", envPath+"?revision=x", nil, admin, 422, nil)
	exec(`INSERT INTO exec_runs(id,env_id,kind,status) VALUES('delete-guard',$1,'job','running')`, env.ID)
	request("DELETE", envPath, nil, admin, 409, nil)
	exec(`UPDATE exec_runs SET status='succeeded',finished_at=clock_timestamp() WHERE id='delete-guard'`)
	var deleted map[string]any
	request("DELETE", envPath+"?revision="+fmt.Sprint(env.Revision), nil, admin, 200, &deleted)
	if deleted["deleted"] != true || deleted["id"] != env.ID {
		t.Fatalf("unexpected delete response: %v", deleted)
	}

	request("GET", testSystemEnvironments, nil, admin, 200, &listed)
	if len(listed) != 1 || listed[0].ID != "main" {
		t.Fatalf("deleted environment still listed: %+v", listed)
	}
	var accessible []environmentView
	request("GET", testNativeAPI+"/environments", nil, member, 200, &accessible)
	if len(accessible) != 0 {
		t.Fatalf("deleted environment still open to its member: %+v", accessible)
	}
	for _, c := range []struct {
		method, path string
		cookie       *http.Cookie
		body         any
	}{
		{"GET", envPath, admin, nil},
		{"PATCH", envPath, admin, map[string]any{"description": "删后修改"}},
		{"DELETE", envPath, admin, nil},
		{"GET", envPath + "/members", admin, nil},
		{"GET", dictionaries, admin, nil},
		{"GET", dictionaries, member, nil},
		{"POST", testNativeAPI + "/session/environment", member, map[string]string{"environmentId": env.ID}},
	} {
		request(c.method, c.path, c.body, c.cookie, 404, nil)
	}
	var selected sql.NullString
	if err := s.DB.QueryRow("SELECT environment_id FROM iam_sessions WHERE token_hash=$1", tokenDigest(member.Value)).Scan(&selected); err != nil || selected.Valid {
		t.Fatalf("sessions keep the deleted environment selected: %v, %v", selected, err)
	}
	var deletedBy string
	var members, audits int
	err := s.DB.QueryRow(`SELECT e.deleted_by,
 (SELECT count(*) FROM iam_memberships WHERE project_id=e.id),
 (SELECT count(*) FROM audit_platform_logs WHERE (detail->>'projectId'=e.id OR resource_id=e.id) AND action='environment.delete')
 FROM env_environments e WHERE e.id=$1 AND e.deleted_at IS NOT NULL`, env.ID).Scan(&deletedBy, &members, &audits)
	if err != nil || deletedBy != "initial-admin" || members != 2 || audits != 1 {
		t.Fatalf("deleted environment row: by=%q members=%d audits=%d err=%v", deletedBy, members, audits, err)
	}

	// Background work: the due schedule does not fire and per-environment queues skip the environment.
	runner := s.SchedulerRunner()
	if worked, err := runner.ProcessKindOnce(ctx, flow.KindFlowSchedule); err != nil || worked {
		t.Fatalf("deleted environment's schedule fired: worked=%t err=%v", worked, err)
	}
	seen := make(chan string, 8)
	queueCtx, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.RunEnvironmentQueues(queueCtx, app.NewEnvironmentQueue(time.Hour, func(scope *Server, _ context.Context) (bool, error) {
			seen <- scope.LegacyProject()
			return false, nil
		}))
	}()
	ticked := map[string]bool{}
	for wait := time.After(4 * time.Second); !ticked["main"]; {
		select {
		case id := <-seen:
			ticked[id] = true
		case <-wait:
			t.Fatal("the installed environment got no queue tick")
		}
	}
	for grace := time.After(500 * time.Millisecond); ; {
		select {
		case id := <-seen:
			ticked[id] = true
			continue
		case <-grace:
		}
		break
	}
	stop()
	<-done
	if ticked[env.ID] {
		t.Fatalf("deleted environment got a queue tick: %v", ticked)
	}
	// Control: the same schedule fires once the mark is taken away.
	exec(`UPDATE env_environments SET deleted_at=NULL WHERE id=$1`, env.ID)
	if worked, err := runner.ProcessKindOnce(ctx, flow.KindFlowSchedule); err != nil || !worked {
		t.Fatalf("restored environment's schedule did not fire: worked=%t err=%v", worked, err)
	}
	exec(`UPDATE env_environments SET deleted_at=clock_timestamp() WHERE id=$1`, env.ID)

	// The name is free again; replaying the migration keeps the partial unique index.
	var again systemEnvironmentView
	request("POST", testSystemEnvironments, map[string]string{"name": "待删环境", "class": "staging"}, admin, 201, &again)
	request("POST", testSystemEnvironments, map[string]string{"name": "待删环境", "class": "staging"}, admin, 409, nil)
	exec(environment.SoftDeleteSchema)
	request("POST", testSystemEnvironments, map[string]string{"name": "待删环境", "class": "staging"}, admin, 409, nil)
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
	setFirstPassword(t, handler, account.Account.Username, account.TemporaryPassword, testEnvironmentPassword)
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
	err = db.QueryRow(`SELECT count(*),COALESCE(min(user_id),'') FROM iam_memberships WHERE project_id='main' AND role='admin'`).Scan(&administratorCount, &lastAdmin)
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

// --- from system_registry_test.go ---
func TestEnvironmentRegistrySettingsPostgres(t *testing.T) {
	db := environmentTestDB(t)
	const key = "1616161616161616161616161616161616161616161616161616161616161616"
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, Delivery: wire.Options{CredentialKey: key, KittingRegistryURL: "https://installation.invalid", KittingRegistryNamespace: "legacy", KittingRegistryAuth: "{}"}})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	login := identityRequest(t, h, "POST", testNativeAPI+"/login", map[string]string{"username": "admin", "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	create := func(name string) string {
		t.Helper()
		var v systemEnvironmentView
		identityRequest(t, h, "POST", testSystemEnvironments, map[string]any{"name": name}, login, 201, &v)
		return v.ID
	}
	a, b := create("仓库独立 A"), create("仓库独立 B")
	path := func(env string) string { return testSystemEnvironments + "/" + env + "/registry" }
	var view registrySettingsView
	identityRequest(t, h, "GET", path("main"), nil, login, 200, &view)
	if view.Source != "installation" {
		t.Fatal("installation configuration not preserved")
	}
	identityRequest(t, h, "GET", path(a), nil, login, 200, &view)
	if view.Source != "unset" {
		t.Fatal("new environment reused installation configuration")
	}
	target := map[string]any{"url": "https://registry.invalid", "namespace": "release", "mode": "basic", "revision": 0, "credentials": map[string]string{"username": "fixture-one", "password": "registry-fixture-secret"}}
	put := func(env string, status int) {
		t.Helper()
		w := identityRequest(t, h, "PUT", path(env), target, login, status, &view)
		if strings.Contains(w.Body.String(), "registry-fixture-secret") || strings.Contains(w.Body.String(), "fixture-one") {
			t.Fatal("credentials returned from settings API")
		}
	}
	put(a, 200)
	if view.Revision != 1 || !view.HasCredentials {
		t.Fatal(view)
	}
	put(a, 409)
	target["revision"] = 1
	delete(target, "credentials")
	target["namespace"] = "other"
	put(a, 422)
	target["namespace"] = "release"
	target["tokenRealm"] = "https://token.invalid/exchange"
	put(a, 422)
	target["tokenRealm"] = ""
	target["url"] = "https://different.invalid"
	put(a, 422)
	target["url"] = "https://registry.invalid"
	put(a, 200)
	if view.Revision != 2 {
		t.Fatal(view)
	}
	identityRequest(t, h, "GET", path(a), nil, nil, 401, nil)
	runtime := func(env string, credentialKey string) wire.EnvironmentRegistry {
		t.Helper()
		child := app.NewChildWithRoot(s, Options{LegacyProject: env, Delivery: wire.Options{CredentialKey: credentialKey}})
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		result, err := child.EnvironmentService().RegistryDeliveryOptions().ResolveRegistry(t.Context(), tx)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := runtime(a, key)
	secret, err := first.Credentials(first.Target)
	if err != nil || !strings.Contains(secret, "registry-fixture-secret") {
		t.Fatal("same scope lookup failed", err)
	}
	wrong := first.Target
	wrong.Namespace = "other"
	secret, err = first.Credentials(wrong)
	if err != nil || secret != "" {
		t.Fatal("a different namespace received a credential")
	}
	second := runtime(b, key)
	if second.Credentials != nil || second.Target.URL != "" {
		t.Fatal("new environment received other registry's configuration")
	}
	wrongKey := runtime(a, strings.Repeat("29", 32))
	if secret, err := wrongKey.Credentials(wrongKey.Target); err == nil || secret != "" {
		t.Fatal("wrong key did not fail closed")
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND action='environment.registry.update'`, a).Scan(&n); err != nil || n != 2 {
		t.Fatal(n, err)
	}
	target["revision"], target["mode"] = 2, "anonymous"
	put(a, 200)
	if view.HasCredentials {
		t.Fatal("anonymous mode retained credentials")
	}

	statuses := make(chan int, 2)
	for range 2 {
		go func() {
			request := httptest.NewRequest(http.MethodPut, path(b), strings.NewReader(`{"url":"https://registry.invalid","namespace":"test","mode":"anonymous","revision":0}`))
			request.Header.Set("Content-Type", "application/json")
			request.AddCookie(login)
			response := httptest.NewRecorder()
			h.ServeHTTP(response, request)
			statuses <- response.Code
		}()
	}
	firstStatus, secondStatus := <-statuses, <-statuses
	if !(firstStatus == 200 && secondStatus == 409 || firstStatus == 409 && secondStatus == 200) {
		t.Fatal("concurrent first registration did not reject the stale revision", firstStatus, secondStatus)
	}
}

func TestInstalledRegistryOmitsInvalidCredentialBearingURL(t *testing.T) {
	server := app.NewWithDB(nil, Options{Delivery: wire.Options{
		KittingRegistryURL:       "https://accidental-user:fixture-secret@invalid.example",
		KittingRegistryNamespace: "legacy",
	}})
	if got := server.EnvironmentService().InstalledRegistry(server.LegacyProject()); got.Source != "unset" || got.URL != "" {
		t.Fatal("installation settings exposed an invalid credential-bearing URL")
	}
}

func TestRegistryCredentialsModes(t *testing.T) {
	for _, tc := range []struct {
		mode  string
		value registrySecret
	}{
		{"anonymous", registrySecret{}},
		{"basic", registrySecret{Username: "test", Password: "sample"}},
		{"bearer", registrySecret{Token: "test-token"}},
		{recordformat.V1().Reference.RegistryMode, registrySecret{RegionalProject: "test-region", AccessKey: "sample-ak", SecretKey: "sample-sk"}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			if _, err := registryCredentialsWire(registryConfiguration{URL: "https://registry.invalid", Namespace: "release", TokenRealm: "https://auth.invalid/v2/token", Mode: tc.mode}, tc.value); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// --- from environment_connections_test.go ---
type environmentSessionProbe struct {
	scope string
	path  string
	db    *sql.DB
}

func prepareEnvironmentSessionProbes(t *testing.T, n int) (*Server, []environmentSessionProbe) {
	t.Helper()
	s, _ := projectionServer(t, Options{})
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := t.Context()
	probes := make([]environmentSessionProbe, 0, n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("connection-probe-%02d", i)
		if _, err := s.DB.ExecContext(ctx, "INSERT INTO env_environments(id,name) VALUES($1,$1)", id); err != nil {
			t.Fatal(err)
		}
		scope, err := s.OpenEnvironment(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := scope.DB.ExecContext(ctx, "CREATE TABLE environment_session_probe (value text)"); err != nil {
			t.Fatal(err)
		}
		if _, err := scope.DB.ExecContext(ctx, "INSERT INTO environment_session_probe VALUES($1)", id); err != nil {
			t.Fatal(err)
		}
		var path string
		if err := scope.DB.QueryRowContext(ctx, "SHOW search_path").Scan(&path); err != nil {
			t.Fatal(err)
		}
		probes = append(probes, environmentSessionProbe{id, path, scope.DB})
	}
	return s, probes
}

func TestSharedEnvironmentSessionsResetBeforeReassignment(t *testing.T) {
	s, probes := prepareEnvironmentSessionProbes(t, 2)
	ctx := t.Context()
	var pool store.EnvironmentConnections
	defer pool.Close()
	left, err := pool.Open(s.ServerOptions().EnvironmentDSN, probes[0].path)
	if err != nil {
		t.Fatal(err)
	}
	defer left.Close()
	right, err := pool.Open(s.ServerOptions().EnvironmentDSN, probes[1].path)
	if err != nil {
		t.Fatal(err)
	}
	defer right.Close()
	conn, err := left.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "SET lock_timeout='17ms'; CREATE TEMP TABLE environment_temp_probe(value text); PREPARE environment_session_probe_before_switch AS SELECT value FROM environment_session_probe"); err != nil {
		t.Fatal(err)
	}
	var first, second int
	if err = conn.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&first); err != nil {
		t.Fatal(err)
	}
	if err = conn.Close(); err != nil {
		t.Fatal(err)
	}
	tx, err := right.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var scope, timeout string
	var temp, statement bool
	err = tx.QueryRowContext(ctx, "SELECT pg_backend_pid(), value, current_setting('lock_timeout'), to_regclass('pg_temp.environment_temp_probe') IS NOT NULL, EXISTS(SELECT FROM pg_prepared_statements WHERE name='environment_session_probe_before_switch') FROM environment_session_probe").Scan(&second, &scope, &timeout, &temp, &statement)
	if err != nil || first != second || scope != probes[1].scope || timeout != "0" || temp || statement {
		t.Fatalf("switch result %d/%d scope=%s timeout=%s temp=%t prepare=%t err=%v", first, second, scope, timeout, temp, statement, err)
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO environment_session_probe VALUES('rolled-back')"); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err = tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil || second != pid {
		t.Fatalf("unpinned transaction pid %d/%d: %v", second, pid, err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = right.QueryRowContext(ctx, "SELECT count(*) FROM environment_session_probe").Scan(&count); err != nil || count != 1 {
		t.Fatalf("rollback count %d: %v", count, err)
	}
	if err = left.QueryRowContext(ctx, "SELECT value FROM environment_session_probe").Scan(&scope); err != nil || scope != probes[0].scope {
		t.Fatalf("reattached old schema %s: %v", scope, err)
	}
}

func TestMeasureEnvironmentConnectionPolicies(t *testing.T) {
	const n = 12
	s, probes := prepareEnvironmentSessionProbes(t, n)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, policy := range []string{"per-environment", "disconnect-idle", "shared-idle"} {
		t.Run(policy, func(t *testing.T) {
			var pool store.EnvironmentConnections
			defer pool.Close()
			dsn := environmentMeasurementDSN(t, s.ServerOptions().EnvironmentDSN, policy)
			dbs := make([]*sql.DB, 0, n)
			for _, probe := range probes {
				var db *sql.DB
				var err error
				if policy == "shared-idle" {
					db, err = pool.Open(dsn, probe.path)
				} else {
					db, err = sql.Open("postgres", environmentMeasurementDSN(t, dsn, policy, probe.path))
				}
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { db.Close() })
				db.SetMaxOpenConns(4)
				if policy == "per-environment" {
					db.SetMaxIdleConns(1)
				} else {
					db.SetMaxIdleConns(0)
				}
				dbs = append(dbs, db)
			}
			ctx := t.Context()
			const query = "SELECT pg_backend_pid(),value FROM environment_session_probe"
			stats := func() int {
				var count int
				if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM pg_stat_activity WHERE application_name=$1 AND state='idle'", policy).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			pids := map[int]bool{}
			start := time.Now()
			for range 8 {
				for i, db := range dbs {
					pid, err := environmentMeasurementProbe(ctx, db, query, probes[i].scope)
					if err != nil {
						t.Fatal(err)
					}
					pids[pid] = true
				}
			}
			serial := time.Since(start)
			t.Logf("serial polls=96 idle=%d backend-sessions=%d elapsed=%s", stats(), len(pids), serial)
			if policy == "shared-idle" && (len(pids) != 1 || stats() != 1) {
				t.Fatal("serial polling created additional physical sessions", len(pids))
			}
			const clients = 8
			const rounds = 100
			type event struct {
				pid      int
				duration time.Duration
				err      error
			}
			events := make(chan event, clients*rounds)
			var wg sync.WaitGroup
			start = time.Now()
			for client := range clients {
				wg.Go(func() {
					for range rounds {
						i := client % 4
						at := time.Now()
						pid, err := environmentMeasurementProbe(ctx, dbs[i], query, probes[i].scope)
						events <- event{pid, time.Since(at), err}
					}
				})
			}
			wg.Wait()
			total := time.Since(start)
			close(events)
			pids = map[int]bool{}
			latencies := make([]time.Duration, 0, rounds*clients)
			for result := range events {
				if result.err != nil {
					t.Fatal(result.err)
				}
				pids[result.pid] = true
				latencies = append(latencies, result.duration)
			}
			sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
			t.Logf("hot concurrent clients=%d operations=%d idle=%d used-pids=%d elapsed=%s qps=%.0f p95=%s", clients, len(latencies), stats(), len(pids), total, float64(len(latencies))/total.Seconds(), latencies[len(latencies)*95/100])
			txs := make([]*sql.Tx, 0, n)
			defer func() {
				for _, tx := range txs {
					_ = tx.Rollback()
				}
			}()
			active := map[int]bool{}
			for i, db := range dbs {
				tx, err := db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				txs = append(txs, tx)
				pid, err := environmentMeasurementProbe(ctx, tx, query, probes[i].scope)
				if err != nil {
					t.Fatal(err)
				}
				active[pid] = true
			}
			if len(active) != n {
				t.Fatal("active transactions did not own separate sessions", len(active))
			}
			for _, tx := range txs {
				if err := tx.Rollback(); err != nil {
					t.Fatal(err)
				}
			}
			// Session counting is a server snapshot. The wire close can complete
			// asynchronously relative to the next statistics collector read.
			deadline := time.Now().Add(time.Second)
			want := map[string]int{"per-environment": n, "disconnect-idle": 0, "shared-idle": store.EnvironmentIdleConnections}[policy]
			for stats() > want && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if got := stats(); got != want {
				t.Fatalf("after active burst idle %d, want %d", got, want)
			}
			t.Logf("active burst peak=%d idle-after=%d", len(active), stats())
		})
	}
}

type environmentProbeQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func environmentMeasurementProbe(ctx context.Context, db environmentProbeQuery, query, expected string) (int, error) {
	var pid int
	var value string
	err := db.QueryRowContext(ctx, query).Scan(&pid, &value)
	if err == nil && value != expected {
		err = fmt.Errorf("desired scope %s, returned %s", expected, value)
	}
	return pid, err
}

func environmentMeasurementDSN(t *testing.T, dsn, app string, path ...string) string {
	t.Helper()
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("application_name", app)
		if len(path) != 0 {
			q.Set("search_path", path[0])
		}
		u.RawQuery = q.Encode()
		return u.String()
	}
	dsn += " application_name=" + app
	if len(path) != 0 {
		dsn += " search_path='" + strings.ReplaceAll(path[0], "'", "\\'") + "'"
	}
	return dsn
}

func TestSharedEnvironmentSessionsDiscardDeadConnectionsAndClose(t *testing.T) {
	s, probes := prepareEnvironmentSessionProbes(t, 2)
	ctx := t.Context()
	const query = "SELECT pg_backend_pid(),value FROM environment_session_probe"
	first, err := environmentMeasurementProbe(ctx, probes[0].db, query, probes[0].scope)
	if err != nil {
		t.Fatal(err)
	}
	var ended bool
	if err := s.DB.QueryRowContext(ctx, "SELECT pg_terminate_backend($1)", first).Scan(&ended); err != nil || !ended {
		t.Fatalf("cannot close the isolated test session: %t %v", ended, err)
	}
	fresh, err := environmentMeasurementProbe(ctx, probes[1].db, query, probes[1].scope)
	if err != nil || fresh == first {
		t.Fatalf("dead session reused: %d/%d (%v)", first, fresh, err)
	}

	tx, err := probes[1].db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "INSERT INTO environment_session_probe VALUES('temporary-change')"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	var inFlight int
	if err := tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&inFlight); err != nil || inFlight != fresh {
		t.Fatalf("closing the idle pool interrupted an active user: %d/%d (%v)", fresh, inFlight, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenEnvironment(ctx, probes[1].scope); !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("closed root accepted a scope: %v", err)
	}
	if err := s.DB.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
}

// --- from environment_queue_test.go ---
func TestSlowEnvironmentDoesNotHoldOtherArtifactQueues(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"slow-env", "healthy-env"} {
		if _, err = db.Exec("INSERT INTO env_environments(id,name) VALUES($1,$1)", id); err != nil {
			t.Fatal(err)
		}
		if _, err = s.OpenEnvironment(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	closed := make(chan struct{})
	defer func() { cancel(); <-closed }()
	started := make(chan struct{})
	scanned := make(chan struct{}, 1)
	finished := make(chan struct{})
	ready := atomic.Bool{}
	var passes, slowCalls, concurrent atomic.Int32
	go func() {
		defer close(closed)
		s.RunEnvironmentQueues(ctx, app.NewEnvironmentQueue(50*time.Millisecond, func(env *Server, c context.Context) (bool, error) {
			switch env.LegacyProject() {
			case s.LegacyProject():
				if slowCalls.Add(1) == 1 {
					close(started)
				}
				<-c.Done()
				return false, c.Err()
			case "slow-env":
				return false, errors.New("isolated provider unavailable")
			case "healthy-env":
				if concurrent.Add(1) != 1 {
					t.Error("same environment claimed by this worker twice")
				}
				defer concurrent.Add(-1)
				if !ready.Load() {
					select {
					case scanned <- struct{}{}:
					default:
					}
					return false, nil
				}
				switch passes.Add(1) {
				case 1:
					return true, nil
				case 2:
					close(finished)
				}
			}
			return false, nil
		}))
	}()
	wait := func(c <-chan struct{}) {
		t.Helper()
		select {
		case <-c:
		case <-time.After(4 * time.Second):
			t.Fatal("healthy scope stopped behind a busy or failed scope")
		}
	}
	wait(started)
	wait(scanned)
	ready.Store(true)
	wait(finished)
	if slowCalls.Load() != 1 {
		t.Fatal("slow scope was executed concurrently", slowCalls.Load())
	}
}

func TestQueuesReadOneSharedEnvironmentDirectory(t *testing.T) {
	s, _ := projectionServer(t, Options{})
	const other = "shared-directory-fixture"
	if _, err := s.DB.Exec("INSERT INTO env_environments(id,name) VALUES($1,$1)", other); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenEnvironment(t.Context(), "main"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.OpenEnvironment(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	// Count executions in PostgreSQL instead of inferring them from Go timers.
	_, err := s.DB.Exec(`CREATE SEQUENCE env_directory_reads;
ALTER TABLE env_storages RENAME TO directory_entries;
CREATE VIEW env_storages AS WITH tick AS MATERIALIZED (SELECT nextval('env_directory_reads') AS n) SELECT d.* FROM directory_entries d CROSS JOIN tick WHERE tick.n > 0`)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := s.DB.Exec("DROP VIEW env_storages; ALTER TABLE directory_entries RENAME TO env_storages"); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	completed := make(chan struct{})
	seen := make(chan int, 6)
	defer func() { cancel(); <-completed }()
	var queues []app.EnvironmentQueue
	for i := 0; i < 6; i++ {
		queues = append(queues, app.NewEnvironmentQueue(time.Hour, func(env *Server, ctx context.Context) (bool, error) {
			if env.LegacyProject() == other {
				seen <- i
			}
			return false, nil
		}))
	}
	go func() { defer close(completed); s.RunEnvironmentQueues(ctx, queues...) }()
	delivered := map[int]bool{}
	for len(delivered) < len(queues) {
		select {
		case i := <-seen:
			delivered[i] = true
		case <-time.After(4 * time.Second):
			t.Fatal("scheduled scope missing", delivered)
		}
	}
	var reads int
	if err := s.DB.QueryRow("SELECT last_value FROM env_directory_reads").Scan(&reads); err != nil || reads != 1 {
		t.Fatalf("six queues should share the initial database read: %d, %v", reads, err)
	}
}

func TestColdEnvironmentDoesNotExhaustOtherScopeConnections(t *testing.T) {
	s, _ := projectionServer(t, Options{})
	s.DB.SetMaxOpenConns(3)
	const slow, healthy = "scope-open-wait", "scope-open-other"
	if _, err := s.DB.Exec("INSERT INTO env_environments(id,name) VALUES($1,$1),($2,$2)", slow, healthy); err != nil {
		t.Fatal(err)
	}
	block, err := s.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer block.Rollback()
	var base string
	var locker int
	if err := block.QueryRow("SELECT current_schema(),pg_backend_pid()").Scan(&base, &locker); err != nil {
		t.Fatal(err)
	}
	key := "hiops:env-storage:" + environmentNamespace(base, slow)
	if _, err := block.Exec("SELECT pg_advisory_xact_lock(hashtextextended($1,0))", key); err != nil {
		t.Fatal(err)
	}
	observe, err := sql.Open("postgres", os.Getenv("HIOPS_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer observe.Close()
	leaderCtx, stopLeader := context.WithCancel(t.Context())
	defer stopLeader()
	first := make(chan error, 1)
	go func() { _, err := s.OpenEnvironment(leaderCtx, slow); first <- err }()
	blocked := func() int {
		t.Helper()
		var n int
		if err := observe.QueryRow("SELECT count(*) FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid))", locker).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	deadline := time.Now().Add(4 * time.Second)
	for blocked() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("initial scope did not block on its migration")
		}
		time.Sleep(10 * time.Millisecond)
	}
	waitCtx, stopWait := context.WithTimeout(t.Context(), 12*time.Second)
	defer stopWait()
	type result struct {
		scope *Server
		err   error
	}
	const count = 8
	started := make(chan bool, count)
	results := make(chan result, count)
	for range count {
		go func() { started <- true; v, e := s.OpenEnvironment(waitCtx, slow); results <- result{v, e} }()
	}
	for range count {
		<-started
	}
	short, release := context.WithTimeout(t.Context(), 150*time.Millisecond)
	_, err = s.OpenEnvironment(short, slow)
	release()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("waiter cancellation", err)
	}
	if used := s.DB.Stats().InUse; used != 2 {
		t.Fatalf("expected one open transaction and one scope migration, got %d active connections", used)
	}
	if n := blocked(); n != 1 {
		t.Fatalf("one environment should have one waiting migration, got %d", n)
	}
	other, e := s.OpenEnvironment(waitCtx, healthy)
	if e != nil || other == nil {
		t.Fatal("unrelated scope failed during cold initialization", e)
	}
	stopLeader()
	if e = <-first; !errors.Is(e, context.Canceled) {
		t.Fatal("leader cancellation", e)
	}
	if e = block.Rollback(); e != nil {
		t.Fatal(e)
	}
	var common *Server
	for range count {
		got := <-results
		if got.err != nil || got.scope == nil || (common != nil && got.scope != common) {
			t.Fatal("scope was lost or opened twice after cancellation", got.err)
		}
		common = got.scope
	}
	if common == other {
		t.Fatal("unrelated scope shared a handler")
	}
}

// --- from deployment_background_test.go ---
func TestDeploymentBackgroundResumesAfterProcessRestart(t *testing.T) {
	if schema := os.Getenv("HIOPS_TEST_BACKGROUND_SCHEMA"); schema != "" {
		runDeploymentSchedulerProcess(t, schema)
		return
	}
	server, h := previousProjection(t, Options{})
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	admin := loginProjectionUser(t, h, "admin")
	peer := createProjectionEnvironment(t, h, admin, "后台隔离回放")
	other, err := server.OpenEnvironment(ctx, peer)
	if err != nil {
		t.Fatal(err)
	}
	const fixture = "bg-project"
	seed := func(db *sql.DB, app, parameter string) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO delivery_projects(id,name,version,type)
 VALUES ('bg-project','测试工程','1','upgrade')`); err != nil {
			t.Fatal(err)
		}
		progress := portalInput{
			"6": portalInput{"keep": true},
			"8": portalInput{"templateList": []portalInput{{"id": "bg-validate", "appid": app, "deployType": "appDeploy", "templateType": "model", "status": "success"}}},
		}
		if _, err := db.Exec("INSERT INTO delivery_project_progresses(id,deploy_preparation) VALUES($1,$2)", fixture, marshalEngineering(progress)); err != nil {
			t.Fatal(err)
		}
		for _, model := range []portalInput{
			{"amId": "bg-validate", "appId": app, "stepParams": []portalInput{{"name": parameter}}},
			{"amId": "bg-check", "appId": app, "steps": []portalInput{{"stepType": "startStep", "stepName": "检查"}}},
		} {
			if _, err := db.Exec("INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t',$1,$2)", model["amId"], marshalEngineering(model)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := db.Exec(`INSERT INTO delivery_service_logs(id,project_id,app_id,service_id,service_name,deploy_type,deploy_level,batch_id,stage,status,dialing_test)
 VALUES ('bg-service',$1,$2,'bg-check','安全本地检查','appDeploy','M2',1,'test','fail',
 '{"delay":60,"config":{"scriptTestConfig":"require","scriptTest":{"testScriptId":"bg-check"}}}')`, fixture, app); err != nil {
			t.Fatal(err)
		}
	}
	mainDB := mainEnvDB(t, server)
	seed(mainDB, "main", "provided")
	seed(other.DB, peer, "absent")
	if _, err = mainDB.Exec(`INSERT INTO delivery_parameter_versions(id,key_name,key_value,parameter_type,version_tag,appid,version_time)
 VALUES('bg-param','provided','present','global','last','main',1)`); err != nil {
		t.Fatal(err)
	}
	queue := func(environment string, test bool) {
		t.Helper()
		identityRequest(t, h, "POST", testNativeAPI+"/session/environment", portalInput{"environmentId": environment}, admin, 200, nil)
		var result portalInput
		identityRequest(t, h, "POST", engineeringTemplatePrefix+"/validate/async?projectId="+fixture, []string{"bg-validate", "bg-validate"}, admin, 200, &result)
		if !recSuccess(result) {
			t.Fatal(result)
		}
		if test {
			identityRequest(t, h, "POST", engineeringAPI+"/start/test/single?projectId="+fixture+"&deployLevel=M2&id=bg-service", nil, admin, 200, &result)
			if !recSuccess(result) {
				t.Fatal(result)
			}
		}
	}
	queue("main", true)
	queue(peer, false)
	if _, err = mainDB.Exec("UPDATE delivery_template_works SET state=CASE WHEN validation_inputs IS NULL THEN 'running' ELSE 'snapshot_running' END,lease='previous-process',expires=clock_timestamp()-interval '1 second'"); err != nil {
		t.Fatal(err)
	}
	var schema string
	if err = server.DB.QueryRow("SELECT current_schema()").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	verify := func(db *sql.DB, templateStatus string, jobs int) error {
		var state, raw, preparation string
		var count int
		err := db.QueryRow(`SELECT state,result::text,(SELECT count(*) FROM deploy_stacks WHERE family='dp_appmodel_job_t'),
 (SELECT deploy_preparation FROM delivery_project_progresses WHERE id='bg-project')
 FROM delivery_template_works WHERE entry_key='bg-validate' AND result IS NOT NULL`).Scan(&state, &raw, &count, &preparation)
		var result portalInput
		if err != nil || json.Unmarshal([]byte(raw), &result) != nil || state != "done" || portalText(result, "status") != templateStatus || count != jobs {
			return fmt.Errorf("template status=%s jobs=%d (%v)", raw, count, err)
		}
		var progress portalInput
		if json.Unmarshal([]byte(preparation), &progress) != nil || mapField(progress, "6")["keep"] != true ||
			portalText(mapField(mapField(mapField(progress, "8"), "templateValidate"), "bg-validate"), "status") != templateStatus {
			return fmt.Errorf("legacy preparation and queue result diverged")
		}
		return nil
	}
	wait := func(label string, check func() error) {
		t.Helper()
		deadline := time.NewTimer(10 * time.Second)
		defer deadline.Stop()
		interval := time.NewTicker(75 * time.Millisecond)
		defer interval.Stop()
		for {
			if err := check(); err == nil {
				return
			}
			select {
			case <-deadline.C:
				t.Fatalf("%s: %v", label, check())
			case <-interval.C:
			}
		}
	}
	start := func() func() {
		t.Helper()
		worker, stop := context.WithCancel(ctx)
		binary, err := os.Executable()
		if err != nil {
			stop()
			t.Fatal(err)
		}
		command := exec.CommandContext(worker, binary, "-test.run", "^TestDeploymentBackgroundResumesAfterProcessRestart$")
		command.Env = append(os.Environ(), "HIOPS_TEST_BACKGROUND_SCHEMA="+schema)
		if err = command.Start(); err != nil {
			stop()
			t.Fatal(err)
		}
		return sync.OnceFunc(func() { stop(); _ = command.Wait() })
	}
	first := start()
	defer first()
	wait("reclaimed expired validation lease", func() error { return verify(mainDB, "success", 0) })
	wait("second environment produced its own failed validation", func() error { return verify(other.DB, "fail", 0) })
	first()
	var pending bool
	if err = mainDB.QueryRow("SELECT state='waiting' AND due>clock_timestamp() FROM delivery_engineering_items WHERE service='bg-service'").Scan(&pending); err != nil || !pending {
		t.Fatal(pending, err)
	}
	if _, err = mainDB.Exec("UPDATE delivery_engineering_items SET due=clock_timestamp() WHERE service='bg-service'"); err != nil {
		t.Fatal(err)
	}
	second := start()
	defer second()
	wait("registered worker resumed delayed script test and committed receipt", func() error {
		if err := verify(mainDB, "success", 1); err != nil {
			return err
		}
		var phase string
		if err := mainDB.QueryRow("SELECT stage||'/'||status FROM delivery_service_logs WHERE id='bg-service'").Scan(&phase); err != nil {
			return err
		}
		if phase != "test/success" {
			return fmt.Errorf("stage %s", phase)
		}
		return verify(other.DB, "fail", 0)
	})
}

func runDeploymentSchedulerProcess(t *testing.T, schema string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	u, err := url.Parse(dsn)
	if err != nil || u.Scheme != "postgres" && u.Scheme != "postgresql" {
		t.Fatal("expected isolated PostgreSQL URL")
	}
	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	server, err := New(ctx, db, Options{
		AdminPassword:  testEnvironmentPassword,
		EnvironmentDSN: dsn,
		Delivery:       wire.Options{CredentialKey: strings.Repeat("5c", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	// The production runner must not write the retired first-track progress.
	for _, kind := range server.SchedulerRunner().Kinds() {
		if kind.Name == "engineering.template" || kind.Name == "delivery.param_import" {
			t.Fatalf("retired progress writer still registered: %s", kind.Name)
		}
	}
	// Only this pre-upgrade fixture replays the historical validation lease.
	go server.RunEnvironmentQueues(ctx, app.NewEnvironmentQueue(time.Second, (*Server).ProcessEngineeringTemplates))
	server.RunSchedulers(ctx)
}

// --- from parameter_import_worker_test.go ---
func TestParameterImportUsesTheAcceptedEnvironment(t *testing.T) {
	s, handler := previousProjection(t, Options{LegacyAppID: "installed-app"})
	admin := loginProjectionUser(t, handler, "admin")
	mainScope, err := s.OpenEnvironment(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	childID := createProjectionEnvironment(t, handler, admin, "Parameter files")
	child, err := s.OpenEnvironment(t.Context(), childID)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []*Server{mainScope, child} {
		if _, err := target.DB.Exec(`INSERT INTO delivery_projects(id,name,version) VALUES('same-project','fixture','v1');
 INSERT INTO delivery_project_progresses(id,deploy_preparation) VALUES('same-project','{"6":{"keep":true}}')`); err != nil {
			t.Fatal(err)
		}
		body := fmt.Sprintf(`[{"mapping":"same-stack","name":"same-key","appid":%q,"value":%q}]`, target.LegacyAppID(), target.LegacyProject())
		deliveryOpts := target.ServerOptions().Delivery
		if err := deliveryOpts.Storage.PutStream(t.Context(), deliveryOpts.VersionSourceBucket, "v1/service_config/same.json", strings.NewReader(body), int64(len(body))); err != nil {
			t.Fatal(err)
		}
		var accepted portalInput
		path := delivparam.ServiceParameterImportPath + "?projectId=same-project&viewEnvironment=" + url.QueryEscape(target.LegacyProject())
		identityRequest(t, handler, "POST", path, []portalInput{{"filePath": "same.json"}}, admin, 200, &accepted)
		if accepted["data"] != "成功导入1个文件" {
			t.Fatal("import was not accepted in its requested environment")
		}
		var environment, app, actor string
		if err := target.DB.QueryRow(`SELECT environment,application,actor FROM delivery_parameter_import_works WHERE project='same-project'`).Scan(&environment, &app, &actor); err != nil ||
			environment != target.LegacyProject() || app != target.LegacyAppID() || actor != "initial-admin" {
			t.Fatal("queue scope was not taken from the authenticated environment", err)
		}
		target.DB.SetMaxOpenConns(1)
	}
	if did, err := s.ProcessParameterImports(t.Context()); !did || err != nil {
		t.Fatal("root environment made no progress", did, err)
	}
	var pending, written int
	if err := child.DB.QueryRow(`SELECT (SELECT count(*) FROM delivery_parameter_import_works),
 (SELECT count(*) FROM delivery_parameter_versions WHERE key_name='same-key')`).Scan(&pending, &written); err != nil || pending != 1 || written != 0 {
		t.Fatal("root worker touched the child environment", pending, written, err)
	}
	if did, err := child.ProcessParameterImports(t.Context()); !did || err != nil {
		t.Fatal("child environment made no progress", did, err)
	}
	for _, target := range []*Server{mainScope, child} {
		var app, value string
		if err := target.DB.QueryRow(`SELECT appid,key_value FROM delivery_parameter_versions WHERE key_name='same-key'`).Scan(&app, &value); err != nil ||
			app != target.LegacyAppID() || value != target.LegacyProject() {
			t.Fatal("native file or parameters crossed environment identity", err)
		}
	}
}

func TestParameterImportRechecksApplicationGrantAndRoute(t *testing.T) {
	var calls atomic.Int32
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		io.WriteString(w, `[{"mapping":"fixture","name":"allowed","value":"fixture","appid":"bound-app"}]`)
	}))
	defer store.Close()
	s, handler := previousProjection(t, Options{LegacyAppID: "bound-app", Delivery: wire.Options{
		VersionSourceBucket: "versions", Storage: objectstore.ObjectStore{Endpoint: store.URL, AccessKey: "fixture", SecretKey: "fixture"},
	}})
	admin := loginProjectionUser(t, handler, "admin")
	operator := grantProjectionUser(t, handler, admin, "main", "import-operator", "operator")
	user := loginProjectionUser(t, handler, operator.Username)
	mainDB := mainEnvDB(t, s)
	if _, err := s.DB.Exec(`INSERT INTO env_apps(project_id,slug,name) VALUES('main','bound-app','fixture')`); err != nil {
		t.Fatal(err)
	}
	if _, err := mainDB.Exec(`INSERT INTO delivery_projects(id,name,version) VALUES('permissions','fixture','v1');
 INSERT INTO delivery_project_progresses(id,deploy_preparation) VALUES('permissions','{}')`); err != nil {
		t.Fatal(err)
	}
	path := delivparam.ServiceParameterImportPath + "?projectId=permissions"
	file := []portalInput{{"filePath": "params.json"}}
	var accepted portalInput
	identityRequest(t, handler, "POST", path, file, user, 200, &accepted)
	if accepted["data"] != "成功导入1个文件" {
		t.Fatal("fixture was not accepted before app restriction")
	}
	// Z7: app-access and runtime policy management endpoints are retired (404);
	// parameter import rechecks the actor's active environment membership level.
	appAccess := testSystemEnvironments + "/main/apps/bound-app/access"
	identityRequest(t, handler, "GET", appAccess, nil, admin, 404, nil)
	identityRequest(t, handler, "PUT", appAccess, portalInput{"revision": 1, "restricted": true, "users": []string{}}, admin, 404, nil)
	identityRequest(t, handler, "GET", testSystemEnvironments+"/main/policies/rolesmanager", nil, admin, 404, nil)

	memberPath := testSystemEnvironments + "/main/members/" + operator.ID
	identityRequest(t, handler, "PUT", memberPath, map[string]string{"level": "read"}, admin, 200, nil)
	if did, err := s.ProcessParameterImports(t.Context()); !did || err != nil || calls.Load() != 0 {
		t.Fatal("downgraded membership level allowed an object read", did, err, calls.Load())
	}
	identityRequest(t, handler, "POST", path, file, user, 403, nil)

	identityRequest(t, handler, "PUT", memberPath, map[string]string{"level": "operate"}, admin, 200, nil)
	identityRequest(t, handler, "POST", path, file, user, 200, &accepted)
	if accepted["data"] != "成功导入1个文件" {
		t.Fatal("restored operate membership did not admit import")
	}
	if did, err := s.ProcessParameterImports(t.Context()); !did || err != nil || calls.Load() != 1 {
		t.Fatal("permitted object read did not complete exactly once", did, err, calls.Load())
	}
	var actor string
	if err := mainDB.QueryRow(`SELECT created_by FROM delivery_parameter_versions WHERE key_name='allowed'`).Scan(&actor); err != nil || actor != operator.ID {
		t.Fatal("row audit actor differs from original authenticated writer", err)
	}
}
