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
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
	"hiops/internal/deploy/stackops"
	"hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/observe"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

const (
	stackBase   = "/api/v1/environments/main/deploy/"
	newURL      = stackBase + "stacks/stack-new/ops"
	cfgURL      = stackBase + "templates/tpl-demo/stack-ops?version=v1"
	checkSuffix = "/status/check"
	four        = `{"commands":[],"statusChecks":[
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

func demoTemplate(version string) api.TemplateRecord {
	return api.TemplateRecord{ID: "tpl-demo", Name: "demo", Version: version,
		Parameters: []contract.TemplateParam{{Key: "nodes", Type: "host", Label: "nodes"}},
		Steps: []api.TemplateStep{
			{Key: "install", Type: "script", Config: map[string]any{"hosts": "${nodes}", "scriptId": "script-demo", "scriptDigest": store.TokenDigest("SYNTHETIC")}},
			{Key: "side", Type: "script", Config: map[string]any{"hosts": []string{"aux"}, "scriptId": "script-demo", "scriptDigest": store.TokenDigest("SYNTHETIC")}},
		}}
}

// Only inert receipt tables. There are no agents, job queues, network
// listeners or background workers. The injected callback stops at validation.
func setup(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{db: testkit.Environment(t), mux: http.NewServeMux(), actor: "operator"}
	testkit.AddUser(t, f.db, "operator", "main", perm.LevelOperate)
	testkit.AddUser(t, f.db, "reader", "main", perm.LevelRead)
	seed(t, f.db, `
    UPDATE env_environments SET name='Main',environment_class='development';
    INSERT INTO node_agents(id,environment_id,name,address,token_hash)
        SELECT 'node-'||i,'main','host-'||i,'192.0.2.'||i,'fixture' FROM generate_series(1,3)i;
    INSERT INTO ops_scripts(id,appid,script_name,type,content,sha256,script_status,execute_user,param_rules,registry_revision)
        VALUES ('script-demo','app-demo','demo','shell','SYNTHETIC',encode(sha256('SYNTHETIC'::bytea),'hex'),'approved','runner','{"zone":".*"}',7);
    INSERT INTO exec_runs(id,environment_id,kind,source_ref,actor,status) VALUES ('run','main','template','tpl-demo','operator','succeeded');
    INSERT INTO exec_steps(id,run_id,step_key,executor_type,status,input_json)
        SELECT 'step','run','install','script','succeeded',jsonb_build_object('hosts',jsonb_build_array('host-1','host-2'),'scriptName','demo','scriptDigest',sha256) FROM ops_scripts;
    INSERT INTO exec_steps(id,run_id,step_key,executor_type,status,input_json)
        SELECT 'aux','run','side','script','succeeded',jsonb_build_object('hosts',jsonb_build_array('host-3'),'scriptName','demo','scriptDigest',sha256) FROM ops_scripts;
    INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key,status,attempt_count,external_ref)
        SELECT 'target-'||i,'run',CASE WHEN i=3 THEN 'aux' ELSE 'step' END,'host','host-'||i,'succeeded',1,'basic:main:t-'||i FROM generate_series(1,3)i;
    INSERT INTO exec_attempts(id,target_id,step_id,run_id,attempt_no,external_ref,status,idempotency_key)
        SELECT 'attempt-'||id,id,step_id,run_id,1,external_ref,status,'attempt-'||id FROM exec_targets;
    INSERT INTO ops_jobs(job_oid,appid,four_name,created_by,status,timeout,apply_type)
        SELECT 'job-'||i,'app-demo','run','execution-kernel','success',300,0 FROM generate_series(1,3)i;
    INSERT INTO ops_tasks(id,job_oid,task_type) SELECT 'kernel-task-'||i,'job-'||i,'runscript' FROM generate_series(1,3)i;
    INSERT INTO ops_basic_jobs(job,kind,requester,deadline,parameters,fingerprint)
        SELECT 'job-'||substr(t.id,8),'runscript','execution-kernel',now(),jsonb_build_object('scriptDigest',sha256),
        encode(sha256(convert_to('kernel:'||t.run_id||':'||t.step_id||':'||t.target_key||':attempt-'||t.id,'UTF8')),'hex') FROM exec_targets t CROSS JOIN ops_scripts;
    INSERT INTO ops_basic_targets(id,job,task,node_id,node_name,address,credential_hash,ordinal,status,receipt)
        SELECT 't-'||i,'job-'||i,'kernel-task-'||i,'node-'||i,'host-'||i,'192.0.2.'||i,'fixture',1,'success','{"success":true}' FROM generate_series(1,3)i`)
	routes := httpx.NewRouteRegistry(nil)
	auth := func(w http.ResponseWriter, r *http.Request, role string) (httpx.Actor, bool) {
		if f.actor == "" {
			httpx.Fail(w, 401, "请登录")
			return httpx.Actor{}, false
		}
		return httpx.Actor{ID: f.actor, Role: role, SubjectType: "user"}, true
	}
	open := func(context.Context, string) (*sql.DB, string, error) { return f.db, "app-demo", nil }
	api.NewService(api.Options{Routes: routes, ControlDB: f.db, ProjectAuth: auth, OpenEnvDB: open}).RegisterRoutes(f.mux)
	f.svc = &stackops.Service{DB: f.db, Routes: routes, ProjectAuth: auth, LegacyProject: func() string { return "main" },
		SelectMemberSteps: api.StackOpsMemberSteps, ReadStackSharedParams: api.StackOpsSharedParams, SharedParamKeys: api.StackOpsParamKeys, GetTemplateStackOpsTx: stack.GetTemplateStackOpsTx, SaveTemplateStackOpsTx: stack.SaveTemplateStackOpsTx,
		AuditPlatformEvent: func(context.Context, string, string, string, string) error { return nil },
		OpenEnvScope: func(context.Context, string) (stackops.EnvScope, func(), error) {
			return stackops.EnvScope{DB: f.db, AppID: "app-demo", Service: f.svc}, func() {}, nil
		}, RunNodeServiceCheck: f.intercept}
	f.svc.RegisterRoutes(f.mux)
	rev := sampleproduct.SaveTemplate(t, f.db, demoTemplate("v1")).Revision
	seed(t, f.db, `UPDATE exec_runs SET inputs_json=jsonb_build_object('templateId','tpl-demo','templateVersion','v1','templateRevision',$1::text)`, rev)
	seed(t, f.db, `INSERT INTO deploy_stacks(id,name,template_id,template_version,template_revision,parameters,execution_run_id,created_by,created_at)
		VALUES('stack-new','Synthetic','tpl-demo','v1',$1,'{"nodes":"host-1,host-2"}','run','operator',now())`, rev)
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
		if target.CredentialHash == "" {
			return zero, errors.New("target without an agent")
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
	before := f.read(t, newURL)
	if len(before["members"].([]any)) != 2 || before["checkState"] != "none" {
		t.Fatal("members", before["members"])
	}
	ack := f.expect(t, "POST", newURL+checkSuffix, request(before), 200)
	after := f.read(t, newURL)
	a, _ := json.Marshal(ack["results"])
	got, _ := json.Marshal(after["statusCheckResults"])
	if len(ack["results"].([]any)) != 8 || string(a) != string(got) || ack["verdict"] != "passed" || after["checkSequence"] != float64(1) || after["checkState"] != "complete" {
		t.Fatal("readback")
	}
	f.expect(t, "POST", newURL+checkSuffix, request(before), 409)
	if f.calls.Load() != 4 {
		t.Fatal("unexpected calls")
	}
	t.Log("evidence PUT same version and reopen four checks, two members plus auxiliary excluded, 8 projected results match refresh, stale sequence denied")
}
