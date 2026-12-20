package jobsapi_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/openapi"
	"hiops/internal/ops/jobsapi"
	"hiops/internal/testkit"
)

const jobBase = "/api/v1/environments/main"
const withParams = jobBase + "/ops/commands/with-params"
const sampleCommand = `{"name":"参数核对","hosts":["node-demo"],"scriptId":"script-300","scriptName":"demo-300","scriptDigest":"03d711dc10d15aa8ff5f5de1c47ec2e69a73a518b816df6258b6ac9779cea09d","scriptType":"shell","executeUser":"runner","timeout":300,"params":{"zone":"east","enabled":"false"}}`
const sampleRules = `{"zone":"east|west","enabled":"true|false","HIOPS_HOST":".+"}`

type jobFixture struct {
	db, env    *sql.DB
	mux        *http.ServeMux
	kernel     *execution.Service
	app, actor string
}

func jobSQL(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

// Isolated schemas, no workers, transport tables or node clients. Pending
// rows are only inspected inside this test database.
func newJobFixture(t *testing.T) *jobFixture {
	t.Helper()
	f := &jobFixture{db: testkit.Postgres(t), env: testkit.Postgres(t), mux: http.NewServeMux(), app: "app-demo", actor: "alice"}
	var control, local string
	for pool, dst := range map[*sql.DB]*string{f.db: &control, f.env: &local} {
		if err := pool.QueryRow("SELECT current_schema()").Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	f.env.SetMaxOpenConns(1)
	jobSQL(t, f.env, "SET search_path="+local+","+control)
	jobSQL(t, f.db, execution.Schema+httpx.IdempotencySchema+jobsapi.Schema+jobsapi.SoftDeleteSchema+`
     CREATE TABLE env_storages(environment_id text,namespace text);
     CREATE TABLE env_environments(id text,name text,environment_class text,maintenance_readonly bool);
     CREATE TABLE iam_users(id text,is_admin bool,account_status text);
     CREATE TABLE iam_memberships(project_id text,user_id text,level text);
     CREATE TABLE audit_env_events(id bigserial,project_id text,occurred_at timestamptz,actor_type text,actor_id text,actor_name text,
         action text,resource_type text,resource_id text,outcome text,source_ip text,request_id text,
         detail jsonb,signature text,sign_algorithm text,legacy_ref text,sign_key_id text);
     INSERT INTO env_environments VALUES ('main','Demo','development',false),('other','Other','development',false);
     INSERT INTO iam_users VALUES ('alice',false,'active'),('admin',true,'active'),('bob',false,'active');
     INSERT INTO iam_memberships VALUES ('main','alice','operate'),('main','bob','operate'),('other','alice','operate');
     INSERT INTO ops_execution_accounts(id,env_id,name,username) VALUES ('a','main','local','local'),('b','other','other','away');`)
	jobSQL(t, f.db, "INSERT INTO env_storages VALUES ('main',$1)", local)
	routes := httpx.NewRouteRegistry("", nil)
	auth := func(w http.ResponseWriter, _ *http.Request, _ string) (httpx.Actor, bool) {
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
	jobsapi.NewService(jobsapi.Options{ControlDB: f.db, ExecutionService: f.kernel, Routes: routes, ProjectAuth: auth,
		OpenEnvDB: func(context.Context, string) (*sql.DB, string, error) { return f.env, f.app, nil },
	}).RegisterRoutes(f.mux)
	return f
}

func commandFixture(t *testing.T) *jobFixture {
	f := newJobFixture(t)
	jobSQL(t, f.env, `CREATE TABLE ops_scripts(id text,appid text,script_name text,type text,execute_user text,content text,
        sha256 text,param_rules jsonb,script_status text,registry_revision bigint,created_date timestamp)`)
	jobSQL(t, f.env, `INSERT INTO ops_scripts VALUES ('script-300','app-demo','demo-300','shell','runner','synthetic-script-300',
        $1,$2,'approved',3,now())`, commandRequest().ScriptDigest, sampleRules)
	jobSQL(t, f.env, `INSERT INTO ops_scripts SELECT 'foreign','foreign',script_name,type,execute_user,content,sha256,param_rules,script_status,99,now() FROM ops_scripts`)
	return f
}

func commandRequest() jobsapi.OpsCommandParamsRequest {
	var req jobsapi.OpsCommandParamsRequest
	if json.Unmarshal([]byte(sampleCommand), &req) != nil {
		panic("bad sample")
	}
	return req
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
	f.expect(t, jobBase+"/ops/jobs", "", "", 200, "")
	events := httptest.NewRecorder()
	f.kernel.ServeEventsSSE(events, httptest.NewRequest("GET", url+"/events?follow=false", nil), "main", ack.ID)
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
	jobSQL(t, f.env, `UPDATE ops_scripts SET param_rules='{"zone":".+","enabled":"true|false","count":"0","empty":".*","HIOPS_HOST":".+"}'`)
	raw, _ := json.Marshal(req)
	w := f.expect(t, withParams, "key", string(raw), 202, "")
	st := f.inspect(t, w)
	var in jobsapi.OpsCommandParamsRequest
	if st.StepKey != execution.StepCommandWithParams || st.ExecutorType != "script" || json.Unmarshal(st.Input, &in) != nil ||
		!maps.Equal(in.Params, req.Params) || in.ExecuteUser != "runner" || in.ScriptID != req.ScriptID || in.ScriptDigest != req.ScriptDigest {
		t.Fatal("internal params")
	}
	again := f.expect(t, withParams, "key", string(raw), 202, "")
	if w.Body.String() != again.Body.String() || again.Header().Get("Idempotency-Replayed") != "true" {
		t.Fatal("replay")
	}
	f.expect(t, withParams, "key", sampleCommand, 409, "")
	f.counts(t, 1)
	f.actor = "bob"
	f.expect(t, withParams, "key", string(raw), 202, "")
	f.counts(t, 2)
	t.Log("evidence text spaces, empty, false and 0 preserved, fixed variables excluded, 202 detail list SSE audit replay clean, actor isolation, no attempts")

	// A-11: a declared parameter whose rule accepts an empty value may be left
	// out; it is sent empty. One whose rule needs a value is still required.
	jobSQL(t, f.env, `UPDATE ops_scripts SET param_rules='{"zone":".+","note":".*"}'`)
	optional := commandRequest()
	optional.Params = map[string]string{"zone": "east"}
	raw, _ = json.Marshal(optional)
	w = f.expect(t, withParams, "optional", string(raw), 202, "")
	st = f.inspect(t, w)
	in = jobsapi.OpsCommandParamsRequest{}
	if json.Unmarshal(st.Input, &in) != nil || !maps.Equal(in.Params, map[string]string{"zone": "east", "note": ""}) {
		t.Fatalf("optional parameter not sent empty: %v", in.Params)
	}
	optional.Params = map[string]string{"note": "x"}
	raw, _ = json.Marshal(optional)
	f.expect(t, withParams, "required", string(raw), 422, "params.zone")
}

func TestCommandParamsValidationPostgres(t *testing.T) {
	f := commandFixture(t)
	// A-11: with no parameters at all, the required one is named.
	for _, none := range []string{"{}"} {
		f.expect(t, withParams, "key", strings.Replace(sampleCommand, `{"zone":"east","enabled":"false"}`, none, 1), 422, "params.zone")
	}
	for _, bad := range []string{
		"null", "[]", `{"enabled":null,"zone":"east"}`, `{"enabled":false,"zone":"east"}`,
		`{"enabled":"false","zone":0}`, `{"zone":"east","\u007aone":"west","enabled":"true"}`,
		`{"zone":"east","enabled":"true","PRIVATE_MARK":"unknown"}`,
	} {
		f.expect(t, withParams, "key", strings.Replace(sampleCommand, `{"zone":"east","enabled":"false"}`, bad, 1), 422, "params")
	}
	for _, bad := range []string{"[]", sampleCommand + "{}", strings.Replace(sampleCommand, "east", "\\ud800", 1),
		strings.Replace(sampleCommand, "east", "\xff", 1), strings.Replace(sampleCommand, "params", "Params", 1),
		`{"params":{},` + sampleCommand[1:], `{"scriptId":null,` + sampleCommand[1:], `{"paramRules":{},` + sampleCommand[1:]} {
		f.expect(t, withParams, "key", bad, 400, "")
	}
	for _, value := range []string{"", "PRIVATE_MARKeast", "eastx", `east\u0000`} {
		f.expect(t, withParams, "key", strings.Replace(sampleCommand, "east", value, 1), 422, "params.zone")
	}
	f.expect(t, withParams, "key", strings.Replace(sampleCommand, `"zone":"east",`, "", 1), 422, "params.zone")
	f.expect(t, withParams, "", sampleCommand, 400, "")
	for _, key := range []string{"HIOPS_ACTION", "HIOPS_SERVICE", "HIOPS_VERSION", "HIOPS_FROM_VERSION", "HIOPS_HOST", "HIOPS_ARTIFACT_DIR"} {
		f.expect(t, withParams, "key", strings.Replace(sampleCommand, `"zone":`, `"`+key+`":"PRIVATE_MARK","zone":`, 1), 422, "params")
	}
	for _, expr := range []string{`{}`, `{"HIOPS_HOST":".*"}`, `{"zone":"("}`, `{"zone":null}`, `{"zone":34}`, `{"zone":"[a-z]+","enabled":"true|false","PATH":".*"}`} {
		jobSQL(t, f.env, "UPDATE ops_scripts SET param_rules=$1", expr)
		f.expect(t, withParams, "key", sampleCommand, 422, "params")
	}
	for _, k := range []string{"PATH", "LD_DEBUG", "PYTHONPATH", "BASH_ENV", "TMPDIR", "access_token", "Password"} {
		jobSQL(t, f.env, "UPDATE ops_scripts SET param_rules=$1", `{"`+k+`":".*","enabled":".*"}`)
		f.expect(t, withParams, "key", strings.Replace(sampleCommand, "zone", k, 1), 422, "")
	}
	jobSQL(t, f.env, `UPDATE ops_scripts SET param_rules='{"zone":".+","enabled":".*"}'`)
	f.expect(t, withParams, "key", strings.Replace(sampleCommand, "east", "Bearer PRIVATE_MARK", 1), 422, "params.zone")
	f.expect(t, withParams, "key", strings.Replace(sampleCommand, "east", `a\u0000b`, 1), 422, "params.zone")
	f.counts(t, 0)
	jobSQL(t, f.env, "UPDATE ops_scripts SET param_rules=$1", sampleRules)
	f.expect(t, withParams, "key", sampleCommand, 202, "")
	f.counts(t, 1)
	t.Log("evidence malformed and duplicate fields, hidden input, non-string, undeclared, reserved and all six fixed key overrides rejected, zero admission until corrected")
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
		jobSQL(t, f.env, "UPDATE ops_scripts SET param_rules=$1", raw)
		body, _ := json.Marshal(req)
		f.expect(t, withParams, "limit", string(body), status, field)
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
	jobSQL(t, f.env, `INSERT INTO ops_scripts SELECT 'second',appid,'demo-second',type,'other',content,sha256,param_rules,script_status,4,now()
 FROM ops_scripts WHERE id='script-300'`)
	f.expect(t, withParams, "mismatch", strings.Replace(sampleCommand, "runner", "other", 1), 409, "")
	f.expect(t, withParams, "first", sampleCommand, 202, "")
	second := strings.NewReplacer("script-300", "second", "demo-300", "demo-second", "runner", "other").Replace(sampleCommand)
	f.expect(t, withParams, "second", second, 202, "")
	f.counts(t, 2)
	tx, err := f.env.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, tc := range []struct{ user, name string }{{"runner", "demo-300"}, {"other", "demo-second"}} {
		r, err := jobsapi.ResolveCommandRegistration(t.Context(), tx, f.app, commandRequest().ScriptDigest, "", tc.name, "shell", tc.user)
		if err != nil || r.User != tc.user {
			t.Fatal("plain command resolved the wrong account", err)
		}
	}
	if _, err := jobsapi.ResolveCommandRegistration(t.Context(), tx, f.app, commandRequest().ScriptDigest, "", "", "shell", ""); err != sql.ErrNoRows {
		t.Fatal("ambiguous command should require a selection")
	}
}

func TestCommandParamsRegistrationPostgres(t *testing.T) {
	f := commandFixture(t)
	for _, s := range []string{"script-300", "demo-300", "shell", commandRequest().ScriptDigest, "runner"} {
		f.expect(t, withParams, "key", strings.Replace(sampleCommand, s, "other", 1), 409, "")
	}
	f.app = "elsewhere"
	f.expect(t, withParams, "key", sampleCommand, 409, "")
	f.app = "app-demo"
	f.expect(t, strings.Replace(withParams, "main", "other", 1), "key", sampleCommand, 403, "")
	jobSQL(t, f.env, `INSERT INTO ops_scripts SELECT 'newer',appid,'second',type,'runner',content,sha256,param_rules,script_status,4,created_date-interval '2 days'
 FROM ops_scripts WHERE id='script-300'`)
	f.expect(t, withParams, "key", sampleCommand, 409, "")
	jobSQL(t, f.env, `UPDATE ops_scripts SET registry_revision=3,created_date=now()+interval '1 hour' WHERE id='newer'`)
	f.expect(t, withParams, "key", sampleCommand, 409, "")
	jobSQL(t, f.env, `UPDATE ops_scripts SET script_status='revoked'`)
	f.expect(t, withParams, "key", sampleCommand, 409, "")
	jobSQL(t, f.env, `UPDATE ops_scripts SET script_status='approved',content='changed' WHERE id='script-300'`)
	f.expect(t, withParams, "key", sampleCommand, 409, "")
	jobSQL(t, f.env, `UPDATE ops_scripts SET content='synthetic-script-300',execute_user='' WHERE id='script-300'`)
	f.expect(t, withParams, "key", strings.Replace(sampleCommand, "runner", "away", 1), 422, "executeUser")
	f.counts(t, 0)
	f.expect(t, withParams, "key", strings.Replace(sampleCommand, "runner", "local", 1), 202, "")
	f.expect(t, withParams, "second", strings.Replace(sampleCommand, `"executeUser":"runner",`, "", 1), 202, "")
	f.counts(t, 2)
	t.Log("evidence same digest ordered by revision then creation, stale registration, foreign app and environment, actual content drift, bound and unbound accounts")
}

// D61: a deleted execution account no longer admits commands; the row is
// still in the table, only the admission check skips it.
func TestCommandDeletedAccountPostgres(t *testing.T) {
	f := commandFixture(t)
	jobSQL(t, f.env, `UPDATE ops_scripts SET execute_user='' WHERE id='script-300'`)
	local := strings.Replace(sampleCommand, "runner", "local", 1)
	f.expect(t, withParams, "live", local, 202, "")
	jobSQL(t, f.db, `UPDATE ops_execution_accounts SET deleted_at=now(), deleted_by='admin' WHERE id='a'`)
	f.expect(t, withParams, "deleted", local, 422, "executeUser")
	f.counts(t, 1)
}

func TestCommandParamsAccessPostgres(t *testing.T) {
	f := commandFixture(t)
	f.actor = ""
	f.expect(t, withParams, "key", sampleCommand, 401, "")
	f.actor = "admin"
	f.expect(t, withParams, "key", sampleCommand, 404, "")
	f.actor = "alice"
	jobSQL(t, f.db, `UPDATE iam_users SET account_status='inactive' WHERE id='alice'`)
	f.expect(t, withParams, "key", sampleCommand, 403, "")
	jobSQL(t, f.db, `UPDATE iam_users SET account_status='active';UPDATE env_environments SET maintenance_readonly=true`)
	f.expect(t, withParams, "key", sampleCommand, 403, "")
	jobSQL(t, f.db, `UPDATE env_environments SET maintenance_readonly=false,environment_class='production'`)
	f.expect(t, withParams, "key", sampleCommand, 422, "")
	f.counts(t, 0)
	confirmed := `{"confirmEnvironment":"Demo",` + sampleCommand[1:]
	f.expect(t, withParams, "key", confirmed, 202, "")
	jobSQL(t, f.db, `UPDATE iam_memberships SET level='read'`)
	f.expect(t, withParams, "key", confirmed, 403, "")
	jobSQL(t, f.db, `DELETE FROM iam_memberships`)
	f.expect(t, withParams, "key", confirmed, 404, "")
	f.counts(t, 1)
	t.Log("evidence active member and both grants before replay, maintenance, production confirmation, downgrade and removal")
}

func TestCommandParamsRevokeWhileWaitingPostgres(t *testing.T) {
	f := commandFixture(t)
	tx, err := f.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err = tx.Exec(`SELECT pg_advisory_xact_lock(hashtextextended('basic-script:app-demo',0))`); err != nil {
		t.Fatal(err)
	}
	ch := make(chan int, 1)
	go func() { ch <- f.do(withParams, "wait", sampleCommand).Code }()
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

func TestCommandParamsWrongSchemaPostgres(t *testing.T) {
	f := commandFixture(t)
	jobSQL(t, f.env, "DROP TABLE ops_scripts")
	jobSQL(t, f.db, "CREATE TABLE ops_scripts(id text)")
	f.expect(t, withParams, "key", sampleCommand, 404, "")
	f.env = f.db
	f.expect(t, withParams, "key", sampleCommand, 500, "")
	f.counts(t, 0)
	t.Log("evidence control fallback and mismatched connection rejected")
}

func TestCommandParamsRollbackPostgres(t *testing.T) {
	f := commandFixture(t)
	jobSQL(t, f.db, `ALTER TABLE audit_env_events ADD CONSTRAINT no_audit CHECK (false)`)
	f.expect(t, withParams, "key", sampleCommand, 500, "")
	f.counts(t, 0)
	jobSQL(t, f.db, `ALTER TABLE audit_env_events DROP CONSTRAINT no_audit; ALTER TABLE api_idempotency_keys ADD CONSTRAINT no_cache CHECK (false)`)
	f.expect(t, withParams, "key", sampleCommand, 500, "")
	f.counts(t, 0)
	t.Log("evidence audit and cache insert failures roll back run step target event and audit")
}

func TestCommandParamsContract(t *testing.T) {
	const path = "/environments/{project}/ops/commands/with-params"
	doc, specs := app.CollectOpenAPIWithSpecs()
	if p := openapi.ValidateDomainWriteContracts(specs, doc, func(s httpx.RouteSpec) bool { return s.Pattern == path }); len(p) != 0 {
		t.Fatal(p)
	}
	op := doc.Paths[path]["post"].(map[string]any)
	if op["responses"].(map[string]any)["202"] == nil || op["x-hiops-permissions"].([]string)[0] != perm.PermOpsCommandExecute {
		t.Fatal("operation")
	}
	props := doc.Components.Schemas["OpsCommandParamsRequest"].(map[string]any)["properties"].(map[string]any)
	params := props["params"].(map[string]any)
	if params["writeOnly"] != true || params["additionalProperties"].(map[string]any)["type"] != "string" {
		t.Fatal("write-only text")
	}
	for _, v := range []struct {
		key, typ string
		hide     bool
	}{{"command-exec", "script", false}, {"command-with-params", "script", true}, {"command-with-params", "sendFile", false}} {
		step := execution.Step{StepKey: v.key, ExecutorType: v.typ, Input: json.RawMessage(`{"a":"value"}`)}
		data, err := json.Marshal(step)
		if err != nil || strings.Contains(string(data), "value") == v.hide || len(step.Input) == 0 {
			t.Fatal("projection")
		}
	}
}
