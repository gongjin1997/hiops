package jobsapi_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/app"
	execpkg "hiops/internal/exec"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/ops"
	"hiops/internal/ops/jobsapi"
	"hiops/internal/ops/scriptread"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

const jobBase = "/api/v1/environments/main"
const commandURL = jobBase + "/ops/commands"
const sampleCommand = `{"name":"参数核对","hosts":["node-demo"],"scriptId":"script-300","scriptName":"demo-300","scriptDigest":"03d711dc10d15aa8ff5f5de1c47ec2e69a73a518b816df6258b6ac9779cea09d","scriptType":"shell","executeUser":"runner","timeout":300,"params":{"zone":"east","enabled":"false"}}`
const sampleRules = `{"zone":"east|west","enabled":"true|false","HIOPS_HOST":".+"}`

type jobFixture struct {
	db     *sql.DB
	mux    *http.ServeMux
	kernel *execution.Service
	actor  string
}

func jobSQL(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

// Two environments on one connection, no workers or node clients. Pending
// rows are only inspected inside this test database.
func newJobFixture(t *testing.T) *jobFixture {
	t.Helper()
	db := testkit.Environment(t)
	f := &jobFixture{db: db, mux: http.NewServeMux(), actor: "alice"}
	f.db.SetMaxOpenConns(1)
	testkit.AddEnvironment(t, db, "other")
	testkit.AddAdmin(t, db, "admin")
	testkit.AddUser(t, db, "alice", "main", perm.LevelOperate)
	testkit.AddUser(t, db, "bob", "main", perm.LevelOperate)
	jobSQL(t, db, `
     UPDATE env_environments SET environment_class='development';
     INSERT INTO iam_memberships(environment_id,user_id,level) SELECT 'other',user_id,level FROM iam_memberships WHERE user_id='alice';
     INSERT INTO ops_execution_accounts(id,environment_id,name,username) VALUES ('a','main','local','local'),('b','other','other','away')`)
	routes := httpx.NewRouteRegistry(nil)
	auth := func(w http.ResponseWriter, _ *http.Request, _ perm.Level) (httpx.Actor, bool) {
		if f.actor == "" {
			httpx.Fail(w, 401, "请先登录")
			return httpx.Actor{}, false
		}
		return httpx.Actor{ID: f.actor, SubjectType: "user"}, true
	}
	routes.SetIdempotency(f.db, time.Hour, func(*http.Request) string { return f.actor })
	reg := execution.NewRegistry()
	execution.RegisterBuiltins(reg, execution.TemplateStepAdapter{Dispatch: func(context.Context, string, execution.DispatchRequest) (execution.DispatchResult, error) {
		panic("unexpected dispatch")
	}})
	f.kernel = execution.NewService(execution.Options{DB: f.db, Registry: reg, Routes: routes, ProjectAuth: auth})
	f.kernel.RegisterRoutes(f.mux)
	jobsapi.NewService(jobsapi.Options{DB: f.db, ExecutionService: f.kernel, Routes: routes, ProjectAuth: auth}).RegisterRoutes(f.mux)
	return f
}

func commandFixture(t *testing.T) *jobFixture {
	f := newJobFixture(t)
	jobSQL(t, f.db, `INSERT INTO ops_scripts(environment_id,id,script_name,type,execute_user,file_id,sha256,param_rules,script_status,registry_revision,created_date) VALUES ('main','script-300','demo-300','shell','runner',$3,
        $1,$2,'approved',3,now())`, commandRequest().ScriptDigest, sampleRules, testkit.ScriptFile(t, f.db, "main", "synthetic-script-300"))
	jobSQL(t, f.db, `INSERT INTO ops_scripts(environment_id,id,script_name,type,execute_user,file_id,sha256,param_rules,script_status,registry_revision,created_date)
 VALUES ('other','foreign','demo-300','shell','runner',$3,$1,$2,'approved',99,now())`, commandRequest().ScriptDigest, sampleRules, testkit.ScriptFile(t, f.db, "other", "synthetic-script-300"))
	return f
}

func commandRequest() jobsapi.OpsCommandRequest {
	var req jobsapi.OpsCommandRequest
	if json.Unmarshal([]byte(sampleCommand), &req) != nil {
		panic("bad sample")
	}
	return req
}

func plainCommand(t *testing.T, srv *app.Server, env string) jobsapi.OpsCommandRequest {
	t.Helper()
	db := srv.DB
	req := commandRequest()
	req.Name, req.ExecuteUser, req.Params = "测试命令", "", nil
	jobSQL(t, db, `INSERT INTO ops_scripts(environment_id,id,script_name,type,execute_user,file_id,sha256,param_rules,script_status,registry_revision,created_date)
 VALUES ($1,$2,$3,$4,'',$6,$5,'{}','approved',1,now())`, env, req.ScriptID, req.ScriptName, req.ScriptType, req.ScriptDigest, testkit.ScriptFile(t, db, env, "synthetic-script-300"))
	return req
}

func TestScriptPlatformParamsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	path := "/api/v1/environments/" + h.EnvID + "/ops/scripts"
	rules := scriptread.PlatformRules()
	rules["PORT"] = "[0-9]+"
	rules["HIOPS_REGION"] = ".+"
	rules["ZONE"] = "west|east|"
	rules["DIR"] = ".*"
	var rec ops.ScriptSummary
	h.API("POST", path, map[string]any{"scriptName": "platform-params", "type": "shell", "uploadId": h.UploadScript("echo ready"), "paramRules": rules}, 201, &rec)
	want := []string{"HIOPS_ACTION", "HIOPS_ARTIFACT_DIR", "HIOPS_FROM_VERSION", "HIOPS_HOST", "HIOPS_PORT", "HIOPS_PRODUCT", "HIOPS_SERVICE", "HIOPS_VERSION"}
	if !slices.Equal(rec.PlatformParams, want) || !slices.Equal(rec.OptionalParams, []string{"DIR", "ZONE"}) || !maps.Equal(rec.ParamRules, rules) {
		t.Errorf("parameter declaration lost its sources: %v", rec.PlatformParams)
	}
}

func TestCommandNoParamsPostgres(t *testing.T) {
	f := commandFixture(t)
	req := commandRequest()
	req.Params = nil
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	// Omitting params must not bypass the rules of a parameterized script.
	f.expect(t, commandURL, "plain", string(raw), 422, "params.zone")
	jobSQL(t, f.db, `UPDATE ops_scripts SET param_rules='{}' WHERE id='script-300'`)
	f.expect(t, commandURL, "plain", sampleCommand, 422, "params")
	stale := strings.Replace(string(raw), req.ScriptID, "old-registration", 1)
	f.expect(t, commandURL, "plain", stale, 409, "")
	f.counts(t, 0)
	w := f.expect(t, commandURL, "plain", string(raw), 202, "")
	step := f.inspect(t, w)
	var in jobsapi.OpsCommandRequest
	if step.StepKey != execution.StepOpsCommand || json.Unmarshal(step.Input, &in) != nil || in.ScriptID != req.ScriptID || in.ExecuteUser != req.ExecuteUser || len(in.Params) != 0 {
		t.Fatal("selected script was not preserved")
	}
	replay := f.expect(t, commandURL, "plain", string(raw), 202, "")
	if replay.Header().Get("Idempotency-Replayed") != "true" || replay.Body.String() != w.Body.String() {
		t.Fatal("plain command replay")
	}
	f.expect(t, commandURL, "plain", stale, 409, "")
	f.counts(t, 1)
}

func (f *jobFixture) do(url, key, body string) *httptest.ResponseRecorder {
	method := "POST"
	if body == "" {
		method = "GET"
	}
	r := httptest.NewRequest(method, url, strings.NewReader(body))
	if key != "" {
		r.Header.Set(httpx.IdempotencyKeyHeader, key)
	}
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	return w
}

func (f *jobFixture) expect(t *testing.T, url, key, body string, status int, field string) *httptest.ResponseRecorder {
	t.Helper()
	w := f.do(url, key, body)
	if w.Code != status || strings.Contains(w.Body.String(), "PRIVATE_MARK") {
		t.Fatalf("status %d want %d or value leak", w.Code, status)
	}
	if field != "" && !strings.Contains(w.Body.String(), `"field":"`+field+`"`) {
		t.Fatalf("expected field %s", field)
	}
	return w
}

func (f *jobFixture) counts(t *testing.T, n int) {
	t.Helper()
	for _, table := range []string{"exec_runs", "exec_steps", "exec_targets", "exec_events", "audit_env_events", "api_idempotency_keys", "exec_attempts"} {
		var count int
		if err := f.db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		want := n
		if table == "exec_attempts" {
			want = 0
		}
		if count != want {
			t.Fatalf("%s rows %d want %d", table, count, want)
		}
	}
}

func (f *jobFixture) inspect(t *testing.T, w *httptest.ResponseRecorder) execution.Step {
	t.Helper()
	var ack execution.Run
	if json.Unmarshal(w.Body.Bytes(), &ack) != nil || ack.Status != "pending" || ack.Kind != "ops_job" || len(ack.Steps) != 1 || len(ack.Steps[0].Input) > 0 {
		t.Fatal("unsafe admission")
	}
	url := jobBase + "/executions/" + ack.ID
	detail := f.expect(t, url, "", "", 200, "")
	if strings.Contains(detail.Body.String(), `"input":`) {
		t.Fatal("unsafe detail")
	}
	events := httptest.NewRecorder()
	f.mux.ServeHTTP(events, httptest.NewRequest("GET", url+"/events?follow=false", nil))
	if !strings.Contains(events.Body.String(), "run.created") || strings.Contains(events.Body.String(), "PRIVATE_MARK") {
		t.Fatal("unsafe event")
	}
	var clean bool
	err := f.db.QueryRow(`SELECT NOT EXISTS(SELECT FROM audit_env_events WHERE detail::text LIKE '%PRIVATE_MARK%')
       AND NOT EXISTS(SELECT FROM api_idempotency_keys WHERE convert_from(response_body,'UTF8') LIKE '%PRIVATE_MARK%')
       AND NOT EXISTS(SELECT FROM exec_events e WHERE e::text LIKE '%PRIVATE_MARK%')`).Scan(&clean)
	if err != nil || !clean {
		t.Fatal("unsafe public persistence", err)
	}
	run, err := f.kernel.GetRun(context.Background(), "main", ack.ID)
	if err != nil || len(run.Steps) != 1 || len(run.Steps[0].Targets) != 1 || run.Steps[0].Targets[0].AttemptCount != 0 {
		t.Fatal("unexpected attempt", err)
	}
	return run.Steps[0]
}

func TestCommandParamsAdmissionPostgres(t *testing.T) {
	f := commandFixture(t)
	req := commandRequest()
	req.Params = map[string]string{"zone": " PRIVATE_MARK  ", "enabled": "false", "empty": "", "count": "0"}
	jobSQL(t, f.db, `UPDATE ops_scripts SET param_rules='{"zone":".+","enabled":"true|false","count":"0","empty":".*","HIOPS_HOST":".+"}'`)
	raw, _ := json.Marshal(req)
	w := f.expect(t, commandURL, "key", string(raw), 202, "")
	st := f.inspect(t, w)
	var in jobsapi.OpsCommandRequest
	if st.StepKey != execution.StepOpsCommand || st.ExecutorType != "script" || json.Unmarshal(st.Input, &in) != nil ||
		!maps.Equal(in.Params, req.Params) || in.ExecuteUser != "runner" || in.ScriptID != req.ScriptID || in.ScriptDigest != req.ScriptDigest {
		t.Fatal("internal params")
	}
	again := f.expect(t, commandURL, "key", string(raw), 202, "")
	if w.Body.String() != again.Body.String() || again.Header().Get("Idempotency-Replayed") != "true" {
		t.Fatal("replay")
	}
	f.expect(t, commandURL, "key", sampleCommand, 409, "")
	f.counts(t, 1)
	f.actor = "bob"
	f.expect(t, commandURL, "key", string(raw), 202, "")
	f.counts(t, 2)
	t.Log("evidence text spaces, empty, false and 0 preserved, fixed variables excluded, 202 detail list SSE audit replay clean, actor isolation, no attempts")

	// A-11: a declared parameter whose rule accepts an empty value may be left
	// out; it is sent empty. One whose rule needs a value is still required.
	jobSQL(t, f.db, `UPDATE ops_scripts SET param_rules='{"zone":".+","note":".*"}'`)
	optional := commandRequest()
	optional.Params = map[string]string{"zone": "east"}
	raw, _ = json.Marshal(optional)
	w = f.expect(t, commandURL, "optional", string(raw), 202, "")
	st = f.inspect(t, w)
	in = jobsapi.OpsCommandRequest{}
	if json.Unmarshal(st.Input, &in) != nil || !maps.Equal(in.Params, map[string]string{"zone": "east", "note": ""}) {
		t.Fatalf("optional parameter not sent empty: %v", in.Params)
	}
	optional.Params = map[string]string{"note": "x"}
	raw, _ = json.Marshal(optional)
	f.expect(t, commandURL, "required", string(raw), 422, "params.zone")
}

func TestCommandParamsValidationPostgres(t *testing.T) {
	f := commandFixture(t)
	// A-11: with no parameters at all, the required one is named.
	for _, none := range []string{"{}"} {
		f.expect(t, commandURL, "key", strings.Replace(sampleCommand, `{"zone":"east","enabled":"false"}`, none, 1), 422, "params.zone")
	}
	for _, bad := range []string{
		"null", "[]", `{"enabled":null,"zone":"east"}`, `{"enabled":false,"zone":"east"}`,
		`{"enabled":"false","zone":0}`, `{"zone":"east","\u007aone":"west","enabled":"true"}`,
		`{"zone":"east","enabled":"true","PRIVATE_MARK":"unknown"}`,
	} {
		f.expect(t, commandURL, "key", strings.Replace(sampleCommand, `{"zone":"east","enabled":"false"}`, bad, 1), 422, "params")
	}
	for _, bad := range []string{"[]", sampleCommand + "{}", strings.Replace(sampleCommand, "east", "\\ud800", 1),
		strings.Replace(sampleCommand, "east", "\xff", 1), strings.Replace(sampleCommand, "params", "Params", 1),
		`{"params":{},` + sampleCommand[1:], `{"scriptId":null,` + sampleCommand[1:], `{"paramRules":{},` + sampleCommand[1:]} {
		f.expect(t, commandURL, "key", bad, 422, "")
	}
	for _, value := range []string{"", "PRIVATE_MARKeast", "eastx", `east\u0000`} {
		f.expect(t, commandURL, "key", strings.Replace(sampleCommand, "east", value, 1), 422, "params.zone")
	}
	f.expect(t, commandURL, "key", strings.Replace(sampleCommand, `"zone":"east",`, "", 1), 422, "params.zone")
	f.expect(t, commandURL, "", sampleCommand, 400, "")
	for _, key := range []string{"HIOPS_ACTION", "HIOPS_PRODUCT", "HIOPS_PORT", "HIOPS_SERVICE", "HIOPS_VERSION", "HIOPS_FROM_VERSION", "HIOPS_HOST", "HIOPS_ARTIFACT_DIR"} {
		f.expect(t, commandURL, "key", strings.Replace(sampleCommand, `"zone":`, `"`+key+`":"PRIVATE_MARK","zone":`, 1), 422, "params")
	}
	for _, expr := range []string{`{}`, `{"HIOPS_HOST":".*"}`, `{"zone":"("}`, `{"zone":null}`, `{"zone":34}`, `{"zone":"[a-z]+","enabled":"true|false","PATH":".*"}`} {
		jobSQL(t, f.db, "UPDATE ops_scripts SET param_rules=$1", expr)
		f.expect(t, commandURL, "key", sampleCommand, 422, "params")
	}
	for _, k := range []string{"PATH", "LD_DEBUG", "PYTHONPATH", "BASH_ENV", "TMPDIR", "access_token", "Password"} {
		jobSQL(t, f.db, "UPDATE ops_scripts SET param_rules=$1", `{"`+k+`":".*","enabled":".*"}`)
		f.expect(t, commandURL, "key", strings.Replace(sampleCommand, "zone", k, 1), 422, "")
	}
	jobSQL(t, f.db, `UPDATE ops_scripts SET param_rules='{"zone":".+","enabled":".*"}'`)
	f.expect(t, commandURL, "key", strings.Replace(sampleCommand, "east", "Bearer PRIVATE_MARK", 1), 422, "params.zone")
	f.expect(t, commandURL, "key", strings.Replace(sampleCommand, "east", `a\u0000b`, 1), 422, "params.zone")
	f.counts(t, 0)
	jobSQL(t, f.db, "UPDATE ops_scripts SET param_rules=$1", sampleRules)
	f.expect(t, commandURL, "key", sampleCommand, 202, "")
	f.counts(t, 1)
	t.Log("evidence malformed and duplicate fields, hidden input, non-string, undeclared, reserved and all eight fixed key overrides rejected, zero admission until corrected")
}

func TestCommandParamsLimitsPostgres(t *testing.T) {
	f := commandFixture(t)
	req := commandRequest()
	req.Params = map[string]string{}
	rules := map[string]string{}
	for i := range 65 {
		k := fmt.Sprintf("p%d", i)
		rules[k] = ".*"
		req.Params[k] = ""
	}
	try := func(status int, field string) {
		t.Helper()
		raw, _ := json.Marshal(rules)
		jobSQL(t, f.db, "UPDATE ops_scripts SET param_rules=$1", raw)
		body, _ := json.Marshal(req)
		f.expect(t, commandURL, "limit", string(body), status, field)
	}
	try(422, "params")
	delete(req.Params, "p64")
	try(422, "params")
	delete(rules, "p64")
	req.Params["p0"] = strings.Repeat("界", 683)
	try(422, "params.p0")
	f.counts(t, 0)
	req.Params["p0"] = strings.Repeat("界", 682) + "01"
	try(202, "")
	f.counts(t, 1)
	t.Log("evidence 65 keys, 65 declarations and 2049 bytes rejected, 64 keys and UTF-8 2048 bytes accepted")
}

func TestCommandRegistrationByAccountPostgres(t *testing.T) {
	f := commandFixture(t)
	jobSQL(t, f.db, `INSERT INTO ops_scripts(environment_id,id,script_name,type,execute_user,file_id,sha256,param_rules,script_status,registry_revision,created_date) SELECT 'main', 'second','demo-second',type,'other',file_id,sha256,param_rules,script_status,4,now()
 FROM ops_scripts WHERE environment_id='main' AND id='script-300'`)
	f.expect(t, commandURL, "mismatch", strings.Replace(sampleCommand, "runner", "other", 1), 409, "")
	f.expect(t, commandURL, "first", sampleCommand, 202, "")
	second := strings.NewReplacer("script-300", "second", "demo-300", "demo-second", "runner", "other").Replace(sampleCommand)
	f.expect(t, commandURL, "second", second, 202, "")
	f.counts(t, 2)
	tx, err := f.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, tc := range []struct{ id, user, name string }{{"script-300", "runner", "demo-300"}, {"second", "other", "demo-second"}} {
		r, err := scriptread.ResolveCommand(t.Context(), tx, "main", commandRequest().ScriptDigest, tc.id, tc.name, "shell", tc.user)
		if err != nil || r.User != tc.user {
			t.Fatal("plain command resolved the wrong account", err)
		}
	}
	if _, err := scriptread.ResolveCommand(t.Context(), tx, "main", commandRequest().ScriptDigest, "", "", "shell", ""); err != sql.ErrNoRows {
		t.Fatal("ambiguous command should require a selection")
	}
	if _, err := tx.ExecContext(t.Context(), `INSERT INTO ops_scripts(environment_id,id,script_name,type,execute_user,file_id,sha256,param_rules,script_status,registry_revision)
 SELECT environment_id,'updated','updated',type,execute_user,file_id,sha256,'{}',script_status,5 FROM ops_scripts WHERE environment_id='main' AND id='script-300'`); err != nil {
		t.Fatal(err)
	}
	digest := commandRequest().ScriptDigest
	if row, err := scriptread.ResolveCommand(t.Context(), tx, "main", digest, "script-300", "demo-300", "shell", "runner"); err != nil || row.ScriptID != "script-300" || !strings.Contains(string(row.Rules), "zone") {
		t.Fatal("lost original parameter rules", err)
	}
	if row, err := scriptread.ResolveCommand(t.Context(), tx, "main", digest, "second", "demo-second", "shell", "other"); err != nil || row.User != "other" {
		t.Fatal("another account was affected", err)
	}
}

func TestCommandParamsRegistrationPostgres(t *testing.T) {
	f := commandFixture(t)
	for _, s := range []string{"script-300", "demo-300", "shell", commandRequest().ScriptDigest, "runner"} {
		f.expect(t, commandURL, "key", strings.Replace(sampleCommand, s, "other", 1), 409, "")
	}
	jobSQL(t, f.db, `UPDATE ops_scripts SET script_status='revoked' WHERE id='script-300'`)
	f.expect(t, commandURL, "key", sampleCommand, 409, "")
	jobSQL(t, f.db, `UPDATE ops_scripts SET script_status='approved' WHERE id='script-300'`)
	f.expect(t, strings.Replace(commandURL, "main", "other", 1), "key", sampleCommand, 409, "")
	jobSQL(t, f.db, `UPDATE ops_scripts SET script_status='revoked'`)
	f.expect(t, commandURL, "key", sampleCommand, 409, "")
	jobSQL(t, f.db, `UPDATE ops_scripts SET script_status='approved',file_id=$1 WHERE id='script-300'`, testkit.ScriptFile(t, f.db, "main", "changed"))
	f.expect(t, commandURL, "key", sampleCommand, 409, "")
	jobSQL(t, f.db, `UPDATE ops_scripts SET file_id=$1,execute_user='' WHERE id='script-300'`, testkit.ScriptFile(t, f.db, "main", "synthetic-script-300"))
	f.expect(t, commandURL, "key", strings.Replace(sampleCommand, "runner", "away", 1), 422, "executeUser")
	f.counts(t, 0)
	f.expect(t, commandURL, "key", strings.Replace(sampleCommand, "runner", "local", 1), 202, "")
	f.expect(t, commandURL, "second", strings.Replace(sampleCommand, `"executeUser":"runner",`, "", 1), 202, "")
	f.counts(t, 2)
	t.Log("evidence selected registration, foreign registration and environment, actual content drift, bound and unbound accounts")
}

// D61: a deleted execution account no longer admits commands; the row is
// still in the table, only the admission check skips it.
func TestCommandDeletedAccountPostgres(t *testing.T) {
	f := commandFixture(t)
	jobSQL(t, f.db, `UPDATE ops_scripts SET execute_user='' WHERE id='script-300'`)
	local := strings.Replace(sampleCommand, "runner", "local", 1)
	f.expect(t, commandURL, "live", local, 202, "")
	jobSQL(t, f.db, `UPDATE ops_execution_accounts SET deleted_at=now(), deleted_by='admin' WHERE id='a'`)
	f.expect(t, commandURL, "deleted", local, 422, "executeUser")
	f.counts(t, 1)
}

func TestCommandParamsAccessPostgres(t *testing.T) {
	f := commandFixture(t)
	f.actor = ""
	f.expect(t, commandURL, "key", sampleCommand, 401, "")
	f.actor = "admin"
	f.expect(t, commandURL, "key", sampleCommand, 404, "")
	f.actor = "alice"
	jobSQL(t, f.db, `UPDATE iam_users SET account_status='disabled' WHERE id='alice'`)
	f.expect(t, commandURL, "key", sampleCommand, 403, "")
	jobSQL(t, f.db, `UPDATE iam_users SET account_status='active';UPDATE env_environments SET environment_class='production'`)
	f.expect(t, commandURL, "key", sampleCommand, 422, "")
	f.counts(t, 0)
	confirmed := `{"confirmEnvironment":"main",` + sampleCommand[1:]
	f.expect(t, commandURL, "key", confirmed, 202, "")
	jobSQL(t, f.db, `UPDATE iam_memberships SET level='read'`)
	f.expect(t, commandURL, "key", confirmed, 403, "")
	jobSQL(t, f.db, `DELETE FROM iam_memberships`)
	f.expect(t, commandURL, "key", confirmed, 404, "")
	f.counts(t, 1)
	t.Log("evidence active member and both grants before replay, maintenance, production confirmation, downgrade and removal")
}

func TestCommandParamsRevokeWhileWaitingPostgres(t *testing.T) {
	f := commandFixture(t)
	f.db.SetMaxOpenConns(2)
	tx, err := f.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err = store.LockScripts(t.Context(), tx, "main", false); err != nil {
		t.Fatal(err)
	}
	ch := make(chan int, 1)
	go func() { ch <- f.do(commandURL, "wait", sampleCommand).Code }()
	until := time.Now().Add(5 * time.Second)
	for {
		var waiting bool
		if err = tx.QueryRow(`SELECT EXISTS(SELECT FROM pg_locks WHERE pid<>pg_backend_pid() AND NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(until) {
			t.Fatal("registry lock not observed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err = tx.Exec("DELETE FROM iam_memberships"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if got := <-ch; got != 403 {
		t.Fatal(got)
	}
	f.counts(t, 0)
	t.Log("evidence membership removed while waiting for registry lock, zero writes")
}

func TestCommandRegistrationByEnvironmentPostgres(t *testing.T) {
	f := commandFixture(t)
	// The same ID and name in another environment must not supply a missing registration or supersede the local one.
	jobSQL(t, f.db, `UPDATE ops_scripts SET id='script-300',registry_revision=100 WHERE environment_id='other'`)
	jobSQL(t, f.db, `UPDATE ops_scripts SET script_status='revoked' WHERE environment_id='main'`)
	f.expect(t, commandURL, "key", sampleCommand, 409, "")
	f.counts(t, 0)
	f.expect(t, strings.Replace(commandURL, "main", "other", 1), "key", sampleCommand, 202, "")
	var env string
	if err := f.db.QueryRow("SELECT environment_id FROM exec_runs").Scan(&env); err != nil || env != "other" {
		t.Fatalf("job environment %q: %v", env, err)
	}
	f.counts(t, 1)
}

func TestCommandParamsRollbackPostgres(t *testing.T) {
	f := commandFixture(t)
	jobSQL(t, f.db, `ALTER TABLE audit_env_events ADD CONSTRAINT no_audit CHECK (false)`)
	f.expect(t, commandURL, "key", sampleCommand, 500, "")
	f.counts(t, 0)
	jobSQL(t, f.db, `ALTER TABLE audit_env_events DROP CONSTRAINT no_audit; ALTER TABLE api_idempotency_keys ADD CONSTRAINT no_cache CHECK (false)`)
	f.expect(t, commandURL, "key", sampleCommand, 500, "")
	f.counts(t, 0)
	t.Log("evidence audit and cache insert failures roll back run step target event and audit")
}

func TestOpsCommandCommitFailurePostgres(t *testing.T) {
	for _, mode := range []string{"commit", "omitted row"} {
		t.Run(mode, func(t *testing.T) {
			f := commandFixture(t)
			ddl := `CREATE FUNCTION refuse_admission() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
    CREATE TRIGGER failed_audit BEFORE INSERT ON audit_env_events FOR EACH ROW EXECUTE FUNCTION refuse_admission()`
			if mode == "commit" {
				ddl = `CREATE FUNCTION refuse_admission() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic audit fault'; END $$;
    CREATE CONSTRAINT TRIGGER failed_audit AFTER INSERT ON audit_env_events DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION refuse_admission()`
			}
			jobSQL(t, f.db, ddl)
			w := f.expect(t, commandURL, "atomic", sampleCommand, 500, "")
			if strings.Contains(w.Body.String(), "synthetic audit fault") {
				t.Fatal("internal error exposed")
			}
			f.counts(t, 0)
		})
	}
}

func TestCommandParamsContract(t *testing.T) {
	const path = "/environments/{environment}/ops/commands"
	doc, specs := app.CollectOpenAPIWithSpecs()
	if p := openapi.ValidateDomainWriteContracts(specs, doc, func(s httpx.RouteSpec) bool { return s.Pattern == path }); len(p) != 0 {
		t.Fatal(p)
	}
	op := doc.Paths[path]["post"].(map[string]any)
	if op["responses"].(map[string]any)["202"] == nil || op["x-hiops-permissions"].([]string)[0] != perm.PermOpsCommandExecute {
		t.Fatal("operation")
	}
	props := doc.Components.Schemas["OpsCommandRequest"].(map[string]any)["properties"].(map[string]any)
	params := props["params"].(map[string]any)
	if params["writeOnly"] != true || params["additionalProperties"].(map[string]any)["type"] != "string" {
		t.Fatal("write-only text")
	}
	for _, v := range []struct {
		key, typ string
		hide     bool
	}{{execution.StepOpsCommand, "script", true}, {"other", "script", false}, {execution.StepOpsCommand, "sendFile", true}} {
		step := execution.Step{StepKey: v.key, ExecutorType: v.typ, Input: json.RawMessage(`{"a":"value"}`)}
		data, err := json.Marshal(step)
		if err != nil || strings.Contains(string(data), "value") == v.hide || len(step.Input) == 0 {
			t.Fatal("projection")
		}
	}
}

// 排队到领取之间换了登记规则或撤销脚本，旧任务都不能被节点取走。
func TestScriptClaimRegistrationPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	peer := newPeer(t, h, "queued-script")
	env := h.EnvID
	var script ops.ScriptSummary
	h.API("POST", "/api/v1/environments/"+env+"/ops/scripts", map[string]string{"scriptName": "queued", "type": "shell", "uploadId": h.UploadScript("echo ok")}, 201, &script)
	dispatcher, ok := h.Server.Execution.Registry.Get("script")
	if !ok {
		t.Fatal("missing script executor")
	}
	input, err := json.Marshal(map[string]string{"scriptId": script.ID, "scriptDigest": script.Digest, "scriptName": "queued", "scriptType": "shell"})
	if err != nil {
		t.Fatal(err)
	}
	dispatch := func(run string) {
		t.Helper()
		res, err := dispatcher.Dispatch(ctx, execution.DispatchRequest{RunID: run, EnvID: env, TargetKey: peer.host, StepKey: execution.StepOpsCommand, StepInput: input})
		if err != nil || res.Done || res.ExternalRef == "" {
			t.Fatalf("queue failed: %+v %v", res, err)
		}
	}
	rejected := func(expected int) {
		t.Helper()
		if peer.claimAs(t, peer.headers()) != nil {
			t.Fatal("outdated registration reached the node")
		}
		var count int
		if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM ops_job_targets WHERE environment_id=$1 AND status='fail' AND receipt->>'message' LIKE '%登记已变化%'`, env).Scan(&count); err != nil || count != expected {
			t.Fatalf("missing failure receipt: count=%d err=%v", count, err)
		}
	}
	dispatch("stale")
	jobSQL(t, h.DB, `UPDATE ops_scripts SET registry_revision=registry_revision+1 WHERE environment_id=$1 AND id=$2`, env, script.ID)
	rejected(1)
	dispatch("current")
	work := peer.claimAs(t, peer.headers())
	if work == nil || work.ScriptID != script.ID || work.ScriptRevision != script.Revision+1 || work.ScriptDigest != script.Digest {
		t.Fatalf("unexpected script registration on claim, initial revision %d", script.Revision)
	}

	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	nodes, err := execpkg.ResolveTargetsTx(ctx, tx, env, []execpkg.Target{{HostName: peer.host}})
	if err != nil {
		t.Fatal(err)
	}
	spec := &agentproto.ServiceCheckWork{CheckType: "script", ScriptBinding: work.ScriptBinding, TimeoutSeconds: 15}
	if _, err := execpkg.QueueNodeChecksTx(ctx, tx, env, execpkg.NodeCheck{Name: "version check", Actor: "test", Origin: "claim", Spec: spec}, nodes); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	jobSQL(t, h.DB, `UPDATE ops_scripts SET script_status='revoked' WHERE environment_id=$1 AND id=$2`, env, script.ID)
	rejected(2)
}
