package stackops_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/deploy/api"
	"hiops/internal/deploy/stack"
	"hiops/internal/deploy/stackops"
	"hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/testkit"
)

const (
	stackBase   = "/api/v1/environments/main/deploy/"
	newURL      = stackBase + "stacks/stack-new/ops"
	oldURL      = stackBase + "stacks/stack-old/ops"
	cfgURL      = stackBase + "templates/tpl-demo/stack-ops?version=v1"
	checkSuffix = "/status/check"
	four        = `{"templateVersion":"v1","commands":[],"statusChecks":[
      {"id":"tcp","name":"A TCP","checkType":"tcp","timeoutSeconds":5,"config":{"host":"localhost","port":8123}},
      {"id":"process","name":"B Process","checkType":"process","timeoutSeconds":10,"config":{"processName":"PRIVATE_MARK","minInstances":1}},
      {"id":"http","name":"C HTTP","checkType":"http","timeoutSeconds":8,"config":{"method":"HEAD","url":"https://PRIVATE_MARK.invalid/demo","expectStatusMin":200,"expectStatusMax":399}},
      {"id":"script","name":"D Script","checkType":"script","timeoutSeconds":15,"config":{"scriptId":"script-demo","scriptType":"shell","executeUser":"runner","scriptArgs":{"zone":"PRIVATE_MARK"}}}
    ]}`
)

type fixture struct {
	db     *sql.DB
	svc    *stackops.Service
	mux    *http.ServeMux
	actor  string
	calls  atomic.Int64
	hook   func(*stack.OpsBinding, observe.CheckDefinition)
	result func(*stack.OpsBinding, *observe.CheckRun) error
}

func seed(t *testing.T, db *sql.DB, q string, args ...any) {
	t.Helper()
	if _, err := db.Exec(q, args...); err != nil {
		t.Fatal(err)
	}
}

// Only inert receipt tables. There are no agents, job queues, network
// listeners or background workers. The injected callback stops at validation.
func setup(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{db: testkit.Postgres(t), mux: http.NewServeMux(), actor: "operator"}
	seed(t, f.db, stack.StackOpsSchema+`
    CREATE TABLE iam_users(id text,is_admin bool,account_status text);
    INSERT INTO iam_users VALUES ('operator',false,'active'),('reader',false,'active');
    CREATE TABLE iam_memberships(project_id text,user_id text,level text);
    INSERT INTO iam_memberships VALUES ('main','operator','operate'),('main','reader','read');
    CREATE TABLE env_environments(id text,name text,environment_class text,maintenance_readonly bool);
    INSERT INTO env_environments VALUES ('main','Main','development',false);
    CREATE TABLE env_storages(environment_id text,namespace text);
    INSERT INTO env_storages VALUES ('main',current_schema());
    CREATE TABLE deploy_template_versions(id text,payload jsonb);
    CREATE TABLE deploy_templates(id text,family text,payload jsonb);
    INSERT INTO deploy_templates VALUES ('tpl-demo','dp_appmodel_t','{"appId":"app-demo","version":"v1","name":"demo","parameters":[{"key":"nodes","type":"host","label":"nodes"}],"steps":[{"key":"install","type":"script","config":{"hosts":"${nodes}","scriptId":"script-demo"}},{"key":"side","type":"script","config":{"hosts":["aux"],"scriptId":"script-demo"}}]}');
    CREATE TABLE deploy_stacks(id text PRIMARY KEY,family text,payload jsonb);
    CREATE TABLE deploy_stack_entries(id text PRIMARY KEY,payload jsonb);
    CREATE TABLE deploy_stack_groups(id text PRIMARY KEY,payload jsonb);
    INSERT INTO deploy_stack_entries VALUES ('stack-old','{"stackId":"stack-old","appId":"app-demo","groupId":"legacy","hostName":"host-1","hostIp":"192.0.2.1"}');
    INSERT INTO deploy_stack_groups VALUES ('legacy','{"groupId":"legacy","appId":"app-demo","appModelId":"tpl-demo","amVersion":"v1","appStackId":["stack-old"]}');
    CREATE TABLE node_agents(id text,project_id text,name text,address text,environment text,token_hash text,disabled_at timestamptz,retired_at timestamptz);
    INSERT INTO node_agents SELECT 'node-'||i,'main','host-'||i,'192.0.2.'||i,'site','fixture',null,null FROM generate_series(1,3)i;
    CREATE TABLE cmdb_inventory_assets(node_id text,project_id text,retired_at timestamptz);
    CREATE TABLE ops_scripts(id text,appid text,script_name text,type text,content text,sha256 text,script_status text,execute_user text,param_rules jsonb,registry_revision bigint);
    INSERT INTO ops_scripts VALUES ('script-demo','app-demo','demo','shell','SYNTHETIC',encode(sha256('SYNTHETIC'::bytea),'hex'),'approved','runner','{"zone":".*"}',7);
    CREATE TABLE exec_runs(id text,env_id text,kind text,source_ref text,actor text,status text,inputs_json jsonb);
    CREATE TABLE exec_steps(id text,run_id text,step_key text,executor_type text,status text,input_json jsonb);
    INSERT INTO exec_steps SELECT 'step','run','install','script','succeeded',jsonb_build_object('hosts',jsonb_build_array('host-1','host-2'),'scriptName','demo','scriptDigest',sha256) FROM ops_scripts;
    INSERT INTO exec_steps SELECT 'aux','run','side','script','succeeded',jsonb_build_object('hosts',jsonb_build_array('host-3'),'scriptName','demo','scriptDigest',sha256) FROM ops_scripts;
    CREATE TABLE exec_targets AS SELECT 'target-'||i AS id,'run'::text run_id,CASE WHEN i=3 THEN 'aux' ELSE 'step' END step_id,'host'::text target_kind,
        'host-'||i target_key,'succeeded'::text status,1 attempt_count,'basic:main:t-'||i external_ref FROM generate_series(1,3)i;
    CREATE TABLE exec_attempts AS SELECT id target_id,step_id,run_id,1 attempt_no,external_ref,status,'attempt-'||id idempotency_key FROM exec_targets;
    CREATE TABLE ops_basic_targets AS SELECT 't-'||i AS id,'job-'||i job,'node-'||i node_id,'host-'||i node_name,'192.0.2.'||i address,'site'::text environment,
        'fixture'::text credential_hash,'agent'::text transport,'success'::text status,'{"success":true}'::jsonb receipt FROM generate_series(1,3)i;
    CREATE TABLE ops_basic_jobs AS SELECT job,'runscript'::text kind,'execution-kernel'::text requester,jsonb_build_object('scriptDigest',sha256) AS parameters,
        encode(sha256(convert_to('kernel:'||t.run_id||':'||t.step_id||':'||t.target_key||':attempt-'||t.id,'UTF8')),'hex') AS fingerprint
        FROM ops_basic_targets b JOIN exec_targets t ON t.external_ref='basic:main:'||b.id CROSS JOIN ops_scripts;
    CREATE TABLE ops_jobs AS SELECT job job_oid,'app-demo'::text appid,'run'::text four_name,'execution-kernel'::text created_by FROM ops_basic_targets;
    CREATE TABLE observe_checks(id text PRIMARY KEY,project_id text,scope_type text,scope_id text,stage text,name text,check_type text,executor text,status text,config jsonb,startup_delay_seconds int,attempts int,interval_seconds int,timeout_seconds int,pass_threshold_percent int,period_seconds int,alert_after_failures int,created_by text,updated_by text,updated_at timestamptz);`)
	routes := httpx.NewRouteRegistry("", nil)
	auth := func(w http.ResponseWriter, r *http.Request, role string) (httpx.Actor, bool) {
		if f.actor == "" {
			httpx.Fail(w, 401, "请登录")
			return httpx.Actor{}, false
		}
		return httpx.Actor{ID: f.actor, Role: role, SubjectType: "user"}, true
	}
	open := func(context.Context, string) (*sql.DB, string, error) { return f.db, "app-demo", nil }
	api.NewService(api.Options{Routes: routes, ControlDB: f.db, ProjectAuth: auth, OpenEnvDB: open}).RegisterRoutes(f.mux)
	f.svc = &stackops.Service{DB: f.db, Routes: routes, ProjectAuth: auth, LegacyProject: func() string { return "main" }, LegacyAppID: func() string { return "app-demo" },
		SelectMemberSteps: api.StackOpsMemberSteps, ReadStackSharedParams: api.StackOpsSharedParams, GetTemplateStackOpsTx: stack.GetTemplateStackOpsTx, SaveTemplateStackOpsTx: stack.SaveTemplateStackOpsTx,
		AuditPlatformEvent: func(context.Context, string, string, string, string) error { return nil },
		OpenEnvScope: func(context.Context, string) (stackops.EnvScope, func(), error) {
			return stackops.EnvScope{DB: f.db, AppID: "app-demo", Service: f.svc}, func() {}, nil
		}, RunNodeServiceCheck: f.intercept}
	f.svc.RegisterRoutes(f.mux)
	tpl := f.read(t, stackBase+"templates/tpl-demo/versions/v1")
	rev := tpl["revision"].(string)
	seed(t, f.db, `INSERT INTO exec_runs VALUES ('run','main','template','tpl-demo','operator','succeeded',
        jsonb_build_object('templateId','tpl-demo','templateVersion','v1','templateRevision',$1::text))`, rev)
	seed(t, f.db, `INSERT INTO deploy_stacks SELECT 'stack-new','dp_stack_v1',inputs_json||'{"id":"stack-new","name":"Synthetic","status":"succeeded","parameters":{"nodes":"host-1,host-2"},"appId":"app-demo","executionRunId":"run","createdBy":"operator"}' FROM exec_runs`)
	return f
}

func (f *fixture) intercept(ctx context.Context, env, actor string, def observe.CheckDefinition, hosts []string, kind, id string) (observe.CheckRun, error) {
	b := stack.ActiveCheck(ctx)
	if f.hook != nil {
		f.hook(b, def)
	}
	var zero observe.CheckRun
	tx, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	var targets []exec.Target
	for i, node := range hosts {
		targets = append(targets, exec.Target{HostID: node, HostName: fmt.Sprintf("host-%d", i+1), Address: fmt.Sprintf("192.0.2.%d", i+1)})
	}
	if err = b.PrepareDispatch(ctx, tx, env, "app-demo", actor, id, def, targets); err != nil {
		return zero, err
	}
	if err = tx.Rollback(); err != nil {
		return zero, err
	}
	f.calls.Add(1)
	run := observe.CheckRun{ID: "private", ProjectID: env, CheckID: def.ID, TriggerRef: id, TriggerType: kind, Status: "passed"}
	for _, target := range targets {
		if target.Channel != exec.ChannelAgent {
			return zero, errors.New("wrong channel")
		}
		run.Results = append(run.Results, observe.CheckResult{RunID: run.ID, CheckID: def.ID, CheckName: def.Name, CheckType: def.CheckType,
			TargetHost: target.HostName, Executor: "node", Attempt: 1, Verdict: "passed", CheckedAt: time.Now().UTC(), Message: "PRIVATE_MARK", Detail: map[string]any{"body": "PRIVATE_MARK"}})
	}
	if f.result != nil {
		err = f.result(b, &run)
	}
	return run, err
}

func (f *fixture) send(method, path, raw string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, strings.NewReader(raw))
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, req)
	return w
}
func (f *fixture) expect(t *testing.T, method, path, raw string, status int) map[string]any {
	t.Helper()
	w := f.send(method, path, raw)
	if w.Code != status {
		t.Fatalf("%s %s HTTP %d want %d", method, path, w.Code, status)
	}
	var result map[string]any
	if json.Unmarshal(w.Body.Bytes(), &result) != nil {
		t.Fatal("bad response")
	}
	if strings.Contains(path, "/ops") &&
		(strings.Contains(w.Body.String(), "PRIVATE_MARK") || strings.Contains(w.Body.String(), "192.0.2.") || strings.Contains(w.Body.String(), `"config":`)) {
		t.Fatal("exposed private input")
	}
	return result
}
func (f *fixture) read(t *testing.T, path string) map[string]any {
	t.Helper()
	return f.expect(t, "GET", path, "", 200)
}
func (f *fixture) save(t *testing.T) {
	t.Helper()
	f.expect(t, "PUT", cfgURL, four, 200)
	p := f.read(t, cfgURL)
	if len(p["statusChecks"].([]any)) != 4 {
		t.Fatal("configuration not reopened")
	}
}
func request(view map[string]any) string {
	raw, _ := json.Marshal(map[string]any{"expectedCheckSequence": view["checkSequence"], "expectedBinding": view["checkBinding"]})
	return string(raw)
}

func TestBoundStackFourKindsPostgres(t *testing.T) {
	f := setup(t)
	f.save(t)
	for _, url := range []string{newURL, oldURL} {
		before := f.read(t, url)
		n := 2
		if url == oldURL {
			n = 1
		}
		if before["bindingState"] != "verified" || len(before["members"].([]any)) != n || before["checkState"] != "none" {
			t.Fatal("members", url, before["bindingState"])
		}
		ack := f.expect(t, "POST", url+checkSuffix, request(before), 200)
		after := f.read(t, url)
		a, _ := json.Marshal(ack["results"])
		got, _ := json.Marshal(after["statusCheckResults"])
		if len(ack["results"].([]any)) != 4*n || string(a) != string(got) || ack["verdict"] != "passed" || after["checkSequence"] != float64(1) || after["serviceStatus"] != "normal" {
			t.Fatal("readback")
		}
		f.expect(t, "POST", url+checkSuffix, request(before), 409)
	}
	if f.calls.Load() != 8 {
		t.Fatal("unexpected calls")
	}
	t.Log("evidence PUT same version and reopen four checks, v1 two members plus auxiliary excluded, legacy group one, 8 and 4 projected results match refresh, stale sequence denied")
}
