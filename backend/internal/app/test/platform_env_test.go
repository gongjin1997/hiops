package app_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hiops/internal/recordformat"

	"hiops/internal/delivery/wire"
	"hiops/internal/deploy/flow"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/testkit"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

func TestSystemEnvironmentsSelectAndManage(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(context.Background(), db, Options{
		AdminPassword: testEnvironmentPassword,
		DSN:           os.Getenv("HIOPS_TEST_DATABASE_URL"),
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
	created := identityRequest(t, handler, "POST", testSystemEnvironments, input, admin, 201, &production)
	if strings.Contains(created.Body.String(), `"appId":`) || production.ID == "" {
		t.Fatalf("environment must have a single identity: %s", created.Body.String())
	}
	request("POST", testSystemEnvironments, input, admin, 409, nil)
	request("POST", testSystemEnvironments, map[string]any{"name": "错误设置", "settings": map[string]any{"readOnlyWindow": true}}, admin, 400, nil)
	if production.Level != "manage" || production.Class != "production" || !production.MaintenanceReadOnly || production.Revision != 1 {
		t.Fatalf("unexpected new environment: %+v", production)
	}
	productionPath := testSystemEnvironments + "/" + production.ID
	var updated systemEnvironmentView
	request("PATCH", productionPath, map[string]any{"description": "东京生产", "revision": 1}, admin, 200, &updated)
	request("PATCH", productionPath, map[string]any{"name": "覆盖更新", "revision": 1}, admin, 409, nil)
	request("GET", productionPath, nil, admin, 200, &updated)
	if updated.Revision != 2 || updated.Description != "东京生产" || !updated.MaintenanceReadOnly {
		t.Fatalf("environment update lost metadata: %+v", updated)
	}
	var selection environmentView
	request("POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": production.ID}, admin, 200, &selection)
	if !selection.Selected || selection.ID != production.ID {
		t.Fatalf("unexpected selected environment: %+v", selection)
	}
	sessionRequest := httptest.NewRequest("GET", "/", nil)
	sessionRequest.AddCookie(admin)
	selection, err = s.EnvironmentService().ActiveEnvironment(sessionRequest, "initial-admin")
	if err != nil || selection.ID != production.ID {
		t.Fatalf("saved selection: %+v, %v", selection, err)
	}
	selection, err = s.EnvironmentService().ActiveEnvironment(httptest.NewRequest("GET", "/", nil), "initial-admin")
	if err != nil || selection.ID != "main" || selection.Name != "默认环境" {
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
	for _, bad := range []map[string]string{{"role": "admin"}, {"level": "operate", "role": "viewer"}} {
		request("PUT", memberPath, bad, admin, http.StatusBadRequest, nil)
	}
	for _, bad := range []map[string]string{{"level": "operator"}, {"level": "platform"}, {}} {
		request("PUT", memberPath, bad, admin, http.StatusUnprocessableEntity, nil)
	}
	var saved map[string]any
	request("PUT", memberPath, map[string]string{"level": "operate"}, admin, 200, &saved)
	if _, old := saved["role"]; old || saved["level"] != "operate" || saved["status"] != "active" {
		t.Fatalf("unexpected membership: %v", saved)
	}
	request("PUT", productionPath+"/members/initial-admin", map[string]string{"level": "read"}, admin, 409, nil)
	setFirstPassword(t, handler, account.Account.Username, account.TemporaryPassword, testEnvironmentPassword)
	operator := login(account.Account.Username)
	otherSession := login(account.Account.Username)
	var accessible []environmentView
	request("GET", testNativeAPI+"/environments", nil, operator, 200, &accessible)
	if len(accessible) != 1 || accessible[0].ID != production.ID || accessible[0].Level != "operate" || !accessible[0].Selected {
		t.Fatalf("unrelated environments were visible or operate level missing: %+v", accessible)
	}
	var public []map[string]any
	request("GET", testNativeAPI+"/environments/"+production.ID+"/members", nil, operator, 200, &public)
	if len(public) != 2 {
		t.Fatalf("wrong member count: %v", public)
	}
	for _, member := range public {
		_, status := member["status"]
		_, role := member["role"]
		if status || role || member["level"] == nil {
			t.Fatalf("unexpected public member: %v", member)
		}
	}
	var managed []environmentMember
	request("GET", productionPath+"/members", nil, admin, 200, &managed)
	if len(managed) != 2 || managed[1].Level != "operate" || managed[1].Status != "active" {
		t.Fatalf("wrong management list: %v", managed)
	}
	request("GET", testSystemEnvironments, nil, operator, 403, nil)
	request("GET", productionPath+"/members/lookup?username=admin", nil, operator, 404, nil)
	request("PUT", memberPath, map[string]string{"level": "manage"}, operator, 404, nil)
	request("POST", testNativeAPI+"/environments", map[string]string{"name": "越权"}, operator, 404, nil)
	request("POST", testNativeAPI+"/environments/"+production.ID+"/members", map[string]string{"level": "manage"}, operator, 404, nil)
	request("POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": "main"}, operator, 404, nil)
	request("PUT", testSystemEnvironments+"/main/members/"+account.Account.ID, map[string]string{"level": "read"}, admin, 200, nil)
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
	if _, err = s.EnvironmentService().ActiveEnvironment(httptest.NewRequest("GET", "/", nil), account.Account.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("no environment should return sql.ErrNoRows: %v", err)
	}
	request("PUT", testSystemEnvironments+"/main/members/"+account.Account.ID, map[string]string{"level": "read"}, admin, 200, nil)
	request("PATCH", testNativeAPI+"/accounts/"+account.Account.ID, map[string]bool{"enabled": false}, admin, 200, nil)
	if _, err = s.EnvironmentService().ActiveEnvironment(httptest.NewRequest("GET", "/", nil), account.Account.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("a disabled account with an existing grant has an environment: %v", err)
	}
	request("GET", productionPath+"/members/lookup?username=release-operator", nil, admin, 404, nil)
	request("PUT", memberPath, map[string]string{"level": "operate"}, admin, 409, nil)
	var events int
	err = db.QueryRow(`SELECT
 (SELECT count(*) FROM audit_platform_logs WHERE (detail->>'projectId'=$1 OR resource_id=$1) AND action IN ('environment.create','environment.update'))
 + (SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action IN ('environment.member.set','environment.member.remove'))`, production.ID).Scan(&events)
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
	func() {
		defer testkit.SkipWrite(t, s.DB, "INSERT", "env_environments")()
		request("POST", testSystemEnvironments, map[string]string{"name": "待删环境", "class": "staging"}, admin, 500, nil)
	}()
	request("POST", testSystemEnvironments, map[string]string{"name": "待删环境", "class": "staging"}, admin, 201, &env)
	if _, err := s.Envs.Open(ctx, env.ID); err != nil {
		t.Fatal(err)
	}
	account := grantProjectionUser(t, h, admin, env.ID, "delete-operator", "operate")
	member := loginProjectionUser(t, h, account.Username)
	request("POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": env.ID}, member, 200, nil)
	envPath := testSystemEnvironments + "/" + env.ID
	checkDictionaries := func(want int) {
		t.Helper()
		for _, space := range []string{"platform", "delivery"} {
			path := testNativeAPI + "/environments/" + env.ID + "/dictionaries?namespace=" + space
			request("GET", path, nil, admin, want, nil)
			request("GET", path, nil, member, want, nil)
		}
	}
	checkAccess := func(cookie *http.Cookie, want string) {
		t.Helper()
		req := iam.AuthzRequest{SubjectID: account.ID, ScopeType: perm.ScopeEnvironment, EnvID: env.ID, Permission: perm.PermOpsScriptWrite}
		if cookie == admin {
			req.SubjectID = "initial-admin"
		}
		checkDecision := func() {
			t.Helper()
			d, err := iam.Evaluate(ctx, s.DB, req)
			if err != nil || d.Allowed != (want != "") || d.HasEnvBinding != (want != "") {
				t.Errorf("scope %s, want level %q for %s, got %+v, err=%v", req.ScopeType, want, req.SubjectID, d, err)
			}
		}
		checkDecision()
		if cookie == member {
			req.ScopeType, req.EnvID = perm.ScopePlatform, ""
			checkDecision()
		}
		for _, suffix := range []string{"", "/permissions", "/navigation"} {
			var access perm.EffectiveAccess
			request("GET", testNativeAPI+"/me"+suffix+"?environment="+env.ID, nil, cookie, 200, &access)
			if access.EnvPermissions == nil || (len(access.EnvPermissions) > 0) != (want != "") ||
				access.PlatformPermissions == nil || (len(access.PlatformPermissions) > 0) != (cookie == admin) ||
				(suffix != "/navigation" && (access.Level != want || access.IsPlatformAdmin != (cookie == admin))) {
				t.Errorf("/me%s: want level %q, admin %t, got level %q, admin %t, platform %d env %d", suffix, want, cookie == admin, access.Level, access.IsPlatformAdmin, len(access.PlatformPermissions), len(access.EnvPermissions))
			}
		}
	}
	checkAccess(member, "operate")
	checkAccess(admin, "manage")
	checkDictionaries(200)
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
	exec(`INSERT INTO flow_templates(environment_id,id,name,revision) VALUES($1,'review','复核',1)`, env.ID)
	exec(`INSERT INTO flow_versions(environment_id,template,revision,spec) VALUES($1,'review',1,
 '{"name":"复核","steps":[{"key":"check","kind":"checkpoint","after":[]}]}')`, env.ID)
	exec(`WITH slot AS (SELECT date_trunc('minute',clock_timestamp())-interval '2 minutes' AS at)
INSERT INTO flow_schedules(environment_id,id,name,owner_id,template_id,revision,bindings,execution_spec,kind,
 timezone,local_start,missed_policy,state,next_run_at,fingerprint)
SELECT $1,'due','到期任务','initial-admin','review',1,'{}',v.spec,'once',
 'UTC',to_char(slot.at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI'),'latest','active',slot.at,'fixture'
FROM flow_versions v CROSS JOIN slot WHERE v.environment_id=$1 AND v.template='review' AND v.revision=1`, env.ID)

	request("DELETE", testSystemEnvironments+"/main", nil, admin, 409, nil)
	request("DELETE", envPath, nil, member, 403, nil)
	request("DELETE", envPath+"?revision=99", nil, admin, 409, nil)
	request("DELETE", envPath+"?revision=x", nil, admin, 422, nil)
	exec(`INSERT INTO exec_runs(id,environment_id,kind,status) VALUES('delete-guard',$1,'job','running')`, env.ID)
	request("DELETE", envPath, nil, admin, 409, nil)
	exec(`UPDATE exec_runs SET status='succeeded',finished_at=clock_timestamp() WHERE id='delete-guard'`)
	var deleted map[string]any
	delPath := envPath + "?revision=" + fmt.Sprint(env.Revision)
	func() {
		defer testkit.SkipWrite(t, s.DB, "UPDATE", "env_environments", "NEW.deleted_at IS NOT NULL")()
		request("DELETE", delPath, nil, admin, 500, nil)
	}()
	request("DELETE", delPath, nil, admin, 200, &deleted)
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
		{"POST", testNativeAPI + "/session/environment", member, map[string]string{"environmentId": env.ID}},
	} {
		request(c.method, c.path, c.body, c.cookie, 404, nil)
	}
	checkDictionaries(404)
	checkAccess(member, "")
	checkAccess(admin, "")
	var selected sql.NullString
	if err := s.DB.QueryRow("SELECT environment_id FROM iam_sessions WHERE token_hash=$1", tokenDigest(member.Value)).Scan(&selected); err != nil || selected.Valid {
		t.Fatalf("sessions keep the deleted environment selected: %v, %v", selected, err)
	}
	var deletedBy string
	var members, audits int
	err := s.DB.QueryRow(`SELECT e.deleted_by,
 (SELECT count(*) FROM iam_memberships WHERE environment_id=e.id),
 (SELECT count(*) FROM audit_platform_logs WHERE (detail->>'projectId'=e.id OR resource_id=e.id) AND action='environment.delete')
 FROM env_environments e WHERE e.id=$1 AND e.deleted_at IS NOT NULL`, env.ID).Scan(&deletedBy, &members, &audits)
	if err != nil || deletedBy != "initial-admin" || members != 2 || audits != 1 {
		t.Fatalf("deleted environment row: by=%q members=%d audits=%d err=%v", deletedBy, members, audits, err)
	}

	// 已入队的计划可能在删除事务提交后才拿到环境锁。任务正常结束，不推进计划。
	if err := s.FlowService().ExecuteDueSchedule(ctx, env.ID, "due", time.Time{}); err != nil {
		t.Fatalf("task queued before deletion: %v", err)
	}
	var active bool
	if err := s.DB.QueryRow(`SELECT state='active' AND next_run_at IS NOT NULL FROM flow_schedules WHERE environment_id=$1 AND id='due'`, env.ID).Scan(&active); err != nil || !active {
		t.Fatalf("deleted environment's queued schedule advanced: active=%t err=%v", active, err)
	}
	// Background work: the due schedule does not fire.
	runner := s.SchedulerRunner()
	if worked, err := runner.ProcessKindOnceForTest(ctx, flow.KindFlowSchedule); err != nil || worked {
		t.Fatalf("deleted environment's schedule fired: worked=%t err=%v", worked, err)
	}
	// Control: the same schedule fires once the mark is taken away.
	exec(`UPDATE env_environments SET deleted_at=NULL WHERE id=$1`, env.ID)
	if worked, err := runner.ProcessKindOnceForTest(ctx, flow.KindFlowSchedule); err != nil || !worked {
		t.Fatalf("restored environment's schedule did not fire: worked=%t err=%v", worked, err)
	}
	exec(`UPDATE env_environments SET deleted_at=clock_timestamp() WHERE id=$1`, env.ID)

	// The name is free again.
	var again systemEnvironmentView
	request("POST", testSystemEnvironments, map[string]string{"name": "待删环境", "class": "staging"}, admin, 201, &again)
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
	identityRequest(t, handler, "PUT", grants+account.Account.ID, map[string]string{"level": "manage"}, admin, 200, nil)
	envAdmin := login(account.Account.Username)
	start := make(chan struct{})
	results := make(chan int, 2)
	demote := func(actor *http.Cookie, target string) {
		<-start
		r := httptest.NewRequest("PUT", grants+target, strings.NewReader(`{"level": "read"}`))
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
	err = db.QueryRow(`SELECT count(*),COALESCE(min(user_id),'') FROM iam_memberships WHERE environment_id='main' AND level='manage'`).Scan(&administratorCount, &lastAdmin)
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

func TestEnvironmentRegistrySettingsPostgres(t *testing.T) {
	db := environmentTestDB(t)
	const key = "1616161616161616161616161616161616161616161616161616161616161616"
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, Delivery: wire.Options{CredentialKey: key}})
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
	if view.Source != "unset" {
		t.Fatalf("no registry is configured yet, got %+v", view)
	}
	identityRequest(t, h, "GET", path(a), nil, login, 200, &view)
	if view.Source != "unset" {
		t.Fatal("a new environment has no registry")
	}
	target := map[string]any{"url": "https://registry.invalid", "namespace": "release", "mode": "basic", "revision": 0, "credentials": map[string]string{"username": "fixture-one", "password": "registry-fixture-secret"}}
	put := func(env string, status int) {
		t.Helper()
		w := identityRequest(t, h, "PUT", path(env), target, login, status, &view)
		if strings.Contains(w.Body.String(), "registry-fixture-secret") || strings.Contains(w.Body.String(), "fixture-one") {
			t.Fatal("credentials returned from settings API")
		}
	}
	func() {
		defer testkit.SkipWrite(t, db, "INSERT", "env_registries")()
		put(a, 500)
	}()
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
	func() {
		defer testkit.SkipWrite(t, db, "UPDATE", "env_registries")()
		put(a, 500)
	}()
	put(a, 200)
	if view.Revision != 2 {
		t.Fatal(view)
	}
	identityRequest(t, h, "GET", path(a), nil, nil, 401, nil)
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action='environment.registry.update'`, a).Scan(&n); err != nil || n != 2 {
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
