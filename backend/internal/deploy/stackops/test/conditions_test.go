package stackops_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
	"hiops/internal/observe"
	"hiops/internal/testkit/sampleproduct"
)

const one = `{"statusChecks":[{"id":"tcp","name":"A TCP","checkType":"tcp","timeoutSeconds":5,"config":{"host":"localhost","port":8123}}],"commands":[]}`
const commandOnly = `{"commands":[{"id":"cmd","commandName":"Demo","scriptId":"script-demo","paramMappings":{"zone":"PRIVATE_MARK"}}],"statusChecks":[]}`

// A second environment can use the same stack ID, even if its parameters
// happen to match the evidence from the current deployment.
func TestBoundStackSameIDPostgres(t *testing.T) {
	f := setup(t)
	f.save(t)
	seed(t, f.db, `INSERT INTO env_environments(id,name) VALUES ('other','Other');
    INSERT INTO deploy_stacks(environment_id,id,name,template_id,template_version,template_revision,parameters,execution_run_id,created_by,created_at)
    SELECT 'other',id,name,template_id,template_version,template_revision,parameters,'other-run',created_by,created_at
    FROM deploy_stacks WHERE environment_id='main'`)
	view := f.read(t, newURL)
	if len(view["members"].([]any)) != 2 {
		t.Fatal("the sibling deployment changed local membership")
	}
	seed(t, f.db, `UPDATE deploy_stacks SET parameters='{"nodes":"host-1"}' WHERE environment_id='main'`)
	f.expect(t, "POST", newURL+checkSuffix, "{}", 409)
	if f.calls.Load() != 0 {
		t.Fatal("the sibling deployment supplied missing local evidence")
	}
}

func TestBoundStackScopePostgres(t *testing.T) {
	for _, tc := range []struct {
		name, change string
		want         int
	}{
		{"hosts-drift", `UPDATE deploy_stacks SET parameters='{"nodes":"host-1"}'`, 409},
		{"repeated-host", `UPDATE deploy_stacks SET parameters='{}';UPDATE exec_steps SET input_json=jsonb_set(input_json,'{hosts}','["host-1","host-1"]') WHERE id='step'`, 409},
		{"invalid-host-list", `UPDATE exec_steps SET input_json=jsonb_set(input_json,'{hosts}','{"host-1":true}') WHERE id='step'`, 409},
		{"wrong-channel", `UPDATE exec_targets SET external_ref='other:main:t-1' WHERE id='target-1'; UPDATE exec_attempts SET external_ref='other:main:t-1' WHERE target_id='target-1'`, 409},
		{"receipt-failed", `UPDATE ops_job_targets SET receipt='{"success":false}' WHERE id='t-2'`, 409},
		{"receipt-other-step", `UPDATE ops_jobs SET fingerprint='other' WHERE id='job-2'`, 409},
		{"wrong-env", `INSERT INTO env_environments(id,name) VALUES ('outside','outside'); UPDATE exec_runs SET environment_id='outside'`, 404},
		{"revision", "UPDATE exec_runs SET inputs_json=inputs_json-'templateRevision'", 404},
		{"other-kind", "UPDATE exec_runs SET kind='ops_job'", 404},
		{"group", `UPDATE deploy_stacks SET run_group_id='bad',template_id=''`, 404},
		{"partial", `DELETE FROM exec_targets WHERE id='target-2'`, 409},
		{"attempt", `UPDATE exec_attempts SET status='failed' WHERE target_id='target-2'`, 409},
		{"foreign-receipt", `UPDATE ops_jobs SET run_id='another' WHERE id='job-1'`, 409},
		{"node-replaced", `UPDATE node_agents SET id='replacement' WHERE id='node-2'`, 409},
		{"inactive", `UPDATE node_agents SET disabled_at=now() WHERE id='node-2'`, 409},
		{"asset-retired", `UPDATE node_agents SET retired_at=now() WHERE id='node-1'`, 409},
		{"digest-drift", `UPDATE ops_jobs SET parameters='{}' WHERE id='job-2'`, 409},
		{"pending", `UPDATE exec_runs SET status='pending'`, 409},
		{"side-only", `UPDATE exec_steps SET step_key='missing' WHERE step_key='install'`, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.save(t)
			seed(t, f.db, tc.change)
			if tc.want == 409 {
				view := f.read(t, newURL)
				if view["checkBinding"] != nil || view["checkSequence"] != float64(0) || len(view["members"].([]any)) != 0 {
					t.Fatal("unproven members")
				}
			}
			f.expect(t, "POST", newURL+checkSuffix, "{}", tc.want)
			if f.calls.Load() != 0 {
				t.Fatal("admitted")
			}
		})
	}
	t.Log("evidence wrong scope, run, group, partial attempts, missing or wrong job or node, inactive and retired refused before checks")
}

// Add seven more successful template steps on both nodes. Their target IDs
// differ, but membership still comes from the first step in key order.
func addStackMemberSteps(t *testing.T, f *fixture) {
	t.Helper()
	seed(t, f.db, `UPDATE deploy_template_versions SET steps=steps||
 (SELECT jsonb_agg(jsonb_set(steps->0,'{key}',to_jsonb('install-'||i))) FROM generate_series(2,8)i);
 INSERT INTO exec_steps(id,run_id,step_key,executor_type,status,input_json)
 SELECT 'extra-'||i,run_id,'install-'||i,executor_type,status,input_json FROM exec_steps CROSS JOIN generate_series(2,8)i WHERE id='step';
 INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key,status,attempt_count,external_ref)
 SELECT i||'-'||id,run_id,'extra-'||i,target_kind,target_key,status,attempt_count,'basic:main:'||i||'-'||id
 FROM exec_targets CROSS JOIN generate_series(2,8)i WHERE step_id='step';
 INSERT INTO exec_attempts(id,target_id,step_id,run_id,attempt_no,external_ref,status,idempotency_key)
 SELECT id,id,step_id,run_id,1,external_ref,status,id FROM exec_targets WHERE step_id LIKE 'extra-%';
 INSERT INTO ops_jobs(environment_id,id,name,run_id,status,kind,requester,deadline,parameters,fingerprint)
 SELECT 'main', t.id,'bound',t.run_id,'success','runscript','execution-kernel',now(),jsonb_build_object('scriptDigest',sha256),
 encode(sha256(convert_to('kernel:run:'||t.step_id||':'||t.target_key||':'||t.id,'UTF8')),'hex')
 FROM exec_targets t CROSS JOIN ops_scripts WHERE t.step_id LIKE 'extra-%';
 INSERT INTO ops_job_targets(environment_id,id,job,node_id,node_name,address,credential_hash,status,receipt)
 SELECT 'main', t.id,t.id,n.id,n.name,n.address,n.token_hash,'success','{"success":true}'
 FROM exec_targets t JOIN node_agents n ON n.name=t.target_key WHERE t.step_id LIKE 'extra-%'`)
}

func TestBoundStackAllMemberStepsPostgres(t *testing.T) {
	f := setup(t)
	f.save(t)
	before := f.read(t, newURL)
	addStackMemberSteps(t, f)
	view := f.read(t, newURL)
	if view["checkBinding"] != before["checkBinding"] || len(view["members"].([]any)) != 2 {
		t.Fatal("complete steps changed member identity")
	}
	seed(t, f.db, `UPDATE ops_job_targets SET receipt='{"success":false}' WHERE id='8-target-2'`)
	f.expect(t, "POST", newURL+checkSuffix, request(view), 409)
	seed(t, f.db, `UPDATE ops_job_targets SET receipt='{"success":true}' WHERE id='8-target-2';
 DELETE FROM exec_steps WHERE id='extra-4'`)
	f.expect(t, "POST", newURL+checkSuffix, "{}", 409)
	if f.calls.Load() != 0 {
		t.Fatal("dispatched with incomplete deployment evidence")
	}
}

func TestBoundStackVersionPostgres(t *testing.T) {
	f := setup(t)
	f.save(t)
	old := f.read(t, newURL)
	edited := demoTemplate("v1")
	edited.Steps = nil
	sampleproduct.SaveTemplate(t, f.db, "main", edited)
	sampleproduct.SaveTemplate(t, f.db, "main", demoTemplate("v2"))
	f.expect(t, "PUT", strings.Replace(cfgURL, "version=v1", "version=v2", 1), commandOnly, 200)
	view := f.read(t, newURL)
	if old["checkBinding"] != view["checkBinding"] || view["templateVersion"] != "v1" || view["hasNewerOpsConfig"] != true {
		t.Fatal("pinned revision changed")
	}
	f.expect(t, "POST", newURL+checkSuffix, request(old), 200)
	seed(t, f.db, "DELETE FROM deploy_template_versions WHERE NOT live")
	f.expect(t, "POST", newURL+checkSuffix, "{}", 409)
	if len(f.read(t, newURL)["statusCheckResults"].([]any)) != 0 {
		t.Fatal("old results carried over")
	}
	t.Log("evidence archived v1 retained after current moved to v2, same-version edit cannot silently rebind or retain earlier results")
}

func TestBoundStackSelectorsPostgres(t *testing.T) {
	for _, change := range []string{
		`steps=jsonb_set(steps,'{0,config,hosts}','"${nodes[0]}"')`,
		`steps=jsonb_set(steps,'{0,disable}','true')`,
		`parameters=parameters||'[{"key":"more","type":"host"}]'`,
		`steps=steps#-'{0,config,scriptId}'`,
		`steps=steps#-'{0,config,scriptDigest}'`,
	} {
		f := setup(t)
		f.save(t)
		seed(t, f.db, "UPDATE deploy_template_versions SET "+change)
		f.expect(t, "POST", newURL+checkSuffix, "{}", 409)
		if f.calls.Load() != 0 {
			t.Fatal("unsupported member source dispatched")
		}
	}
	t.Log("evidence even matching revisions do not authorize indexed, disabled, multiple-group or unregistered selectors")
}

func TestBoundStackAccessPostgres(t *testing.T) {
	f := setup(t)
	f.actor = "reader"
	f.read(t, newURL)
	f.expect(t, "POST", newURL+checkSuffix, "{}", 403)
	f.actor = "operator"
	view := f.read(t, newURL)
	if view["templateId"] != "tpl-demo" || view["templateVersion"] != "v1" || view["checkState"] != "none" || view["checkSequence"] != float64(0) || view["checkBinding"] != nil {
		t.Fatal("empty view")
	}
	f.expect(t, "POST", newURL+checkSuffix, "{}", 422)
	f.expect(t, "PUT", cfgURL, commandOnly, 200)
	job := f.read(t, newURL)
	targets, _ := job["members"].([]any)
	binding, _ := job["commandBinding"].(string)
	if len(job["commands"].([]any)) != 1 || len(job["statusChecks"].([]any)) != 0 || len(targets) != 2 || len(binding) != 64 || job["checkBinding"] != nil {
		t.Fatal("only commands")
	}
	f.expect(t, "POST", newURL+checkSuffix, "{}", 422)
	f.expect(t, "POST", newURL+"/commands/Demo/run", "{}", 409)
	f.save(t)
	for _, raw := range []string{`{"hosts":["aux"]}`, "{}{}"} {
		f.expect(t, "POST", newURL+checkSuffix, raw, 400)
	}
	f.expect(t, "POST", newURL+checkSuffix, `{"expectedCheckSequence":-1}`, 409)
	seed(t, f.db, "UPDATE env_environments SET environment_class='production'")
	f.expect(t, "POST", newURL+checkSuffix, "{}", 422)
	f.expect(t, "POST", newURL+checkSuffix, `{"confirmEnvironment":"other"}`, 422)
	if f.calls.Load() != 0 {
		t.Fatal("unauthorized call")
	}
	f.expect(t, "POST", newURL+checkSuffix, `{"confirmEnvironment":"Main"}`, 200)
	seed(t, f.db, "DELETE FROM iam_memberships")
	f.expect(t, "GET", newURL, "", 403)
	f.expect(t, "POST", newURL+checkSuffix, `{"confirmEnvironment":"Main"}`, 403)
	t.Log("evidence no config, only commands, reader, production confirmation, client target override and revoked permission")
}

func TestBoundStackDriftPostgres(t *testing.T) {
	for _, tc := range []struct {
		name, change string
		want         int
	}{
		{"access", `UPDATE iam_memberships SET level='read'`, 403},
		{"target", `UPDATE node_agents SET address='192.0.2.31' WHERE id='node-1'`, 409},
		{"replaced-agent", `UPDATE node_agents SET token_hash='new-agent' WHERE id='node-2'`, 409},
		{"registration", `UPDATE ops_scripts SET registry_revision=8`, 409},
		{"config", `UPDATE deploy_template_stack_checks SET name='new' WHERE id='tcp'`, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.save(t)
			f.hook = func(*stack.OpsBinding, observe.CheckDefinition) { seed(t, f.db, tc.change) }
			f.expect(t, "POST", newURL+checkSuffix, "{}", tc.want)
			if f.calls.Load() != 0 {
				t.Fatal("dispatched after change")
			}
			if got := f.read(t, newURL); got["checkState"] == "running" {
				t.Fatal("left running")
			}
		})
	}
	f := setup(t)
	f.save(t)
	prior := f.read(t, newURL)
	seed(t, f.db, `UPDATE deploy_template_stack_checks SET config=config||'{"targetHosts":["host-3"]}' WHERE id='tcp'`)
	f.expect(t, "POST", newURL+checkSuffix, request(prior), 409)
	f.expect(t, "POST", newURL+checkSuffix, "{}", 409)
	if f.calls.Load() != 0 {
		t.Fatal("override executed")
	}
	t.Log("evidence after admission recheck grants, all member identities, script revision and configuration; configured host cannot redirect work")
}

func TestBoundStackOutOfOrderPostgres(t *testing.T) {
	f := setup(t)
	f.expect(t, "PUT", cfgURL, one, 200)
	ready, release := make(chan struct{}), make(chan struct{})
	f.result = func(b *stack.OpsBinding, r *observe.CheckRun) error {
		if b.State.Sequence == 1 {
			close(ready)
			<-release
		} else {
			r.Results[0].Verdict = "failed"
		}
		return nil
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- f.send("POST", newURL+checkSuffix, "{}") }()
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("first submission not intercepted")
	}
	mid := f.read(t, newURL)
	if mid["checkState"] != "running" || mid["checkSequence"] != float64(1) {
		t.Fatal("pending")
	}
	newer := f.expect(t, "POST", newURL+checkSuffix, request(mid), 200)
	close(release)
	if (<-done).Code != 409 {
		t.Fatal("late response")
	}
	last := f.read(t, newURL)
	if newer["verdict"] != "failed" || last["checkSequence"] != float64(2) || last["checkState"] != "complete" {
		t.Fatal("overwritten")
	}
	t.Log("evidence hold first passed result, accept second failed, first returns 409, refresh retains sequence 2 failed")
}

func TestBoundStackResultPostgres(t *testing.T) {
	f := setup(t)
	f.save(t)
	f.result = func(b *stack.OpsBinding, r *observe.CheckRun) error {
		r.Results[0].Verdict = "timeout"
		if r.Results[1].CheckType == "script" {
			r.Results[1].TargetHost = "host-3"
		}
		return nil
	}
	r := f.expect(t, "POST", newURL+checkSuffix, "{}", 200)
	raw, _ := json.Marshal(r["results"])
	if r["checkState"] != "unknown" || strings.Contains(string(raw), "host-3") || strings.Count(string(raw), `"timeout"`) != 4 {
		t.Fatal("terminal projection")
	}
	f.result = func(*stack.OpsBinding, *observe.CheckRun) error { return errors.New("PRIVATE_MARK") }
	f.expect(t, "POST", newURL+checkSuffix, "{}", 500)
	if f.read(t, newURL)["checkState"] != "unknown" {
		t.Fatal("ambiguous error")
	}
	f.result = nil
	f.expect(t, "POST", newURL+checkSuffix, "{}", 200)
	var record string
	if err := f.db.QueryRow("SELECT coalesce(ops_check::text,'') FROM deploy_stacks").Scan(&record); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(record, "PRIVATE_MARK") || f.read(t, newURL)["checkSequence"] != float64(3) {
		t.Fatal("recovery")
	}
	t.Log("evidence timeout, wrong host projected unknown, failure sanitized and terminal, explicit retry recovered without stale data")
}

func TestBoundStackLockLossPostgres(t *testing.T) {
	f := setup(t)
	f.expect(t, "PUT", cfgURL, one, 200)
	// Admission commits first. Hold the model writer before the check runner
	// can acquire it, then revoke access during the actual lock wait.
	admitted, proceed := make(chan struct{}), make(chan struct{})
	f.hook = func(*stack.OpsBinding, observe.CheckDefinition) { close(admitted); <-proceed }
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- f.send("POST", newURL+checkSuffix, "{}") }()
	select {
	case <-admitted:
	case <-time.After(5 * time.Second):
		t.Fatal("no admission")
	}
	tx, err := f.db.Begin()
	if err != nil {
		close(proceed)
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := contract.LockModelWrites(t.Context(), tx, "main"); err != nil {
		close(proceed)
		t.Fatal(err)
	}
	close(proceed)
	for end := time.Now().Add(5 * time.Second); ; {
		var waiting bool
		if err = tx.QueryRow(`SELECT EXISTS(SELECT FROM pg_locks WHERE NOT granted AND pg_backend_pid()=ANY(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(end) {
			t.Fatal("dispatch did not wait")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if _, err := tx.Exec("UPDATE iam_memberships SET level='read' WHERE user_id='operator'"); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.Code != 403 || f.calls.Load() != 0 || f.read(t, newURL)["checkState"] != "unknown" {
		t.Fatal("revoked waiter", r.Code)
	}
	t.Log("evidence blocked transaction observed before revocation, rechecked after lock, 403 no handoff and terminal unknown")
}

func TestBoundStackCancellationPostgres(t *testing.T) {
	f := setup(t)
	f.expect(t, "PUT", cfgURL, one, 200)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.result = func(*stack.OpsBinding, *observe.CheckRun) error { cancel(); return ctx.Err() }
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "POST", newURL+checkSuffix, strings.NewReader("{}")))
	v := f.read(t, newURL)
	if v["checkState"] != "unknown" || v["checkSequence"] != float64(1) || f.calls.Load() != 1 {
		t.Fatal("abandoned submission")
	}
	f.result = nil
	f.expect(t, "POST", newURL+checkSuffix, request(v), 200)
	if f.read(t, newURL)["checkState"] != "complete" || f.calls.Load() != 2 {
		t.Fatal("retry")
	}
	t.Log("evidence client cancelled after admission, cleanup independent of request, GET unknown then explicit retry only")
}

func TestBoundStackScriptRejectionsPostgres(t *testing.T) {
	f := setup(t)
	f.save(t)
	for _, change := range []string{
		"execute_user='another'",
		"script_status='revoked'",
		"sha256=repeat('a',64)",
		`param_rules='{"zone":"digits[0-9]+"}'`,
		`param_rules='{"zone":".*","unknown":".*"}'`,
	} {
		seed(t, f.db, "UPDATE ops_scripts SET "+change)
		f.expect(t, "POST", newURL+checkSuffix, "{}", 422)
		seed(t, f.db, `UPDATE ops_scripts SET execute_user='runner',script_status='approved',sha256=encode(sha256('SYNTHETIC'::bytea),'hex'),param_rules='{"zone":".*"}'`)
	}
	if f.calls.Load() != 0 || f.read(t, newURL)["checkSequence"] != float64(0) {
		t.Fatal("partial checks before invalid script")
	}
	t.Log("evidence account, approval, digest, rule and missing argument errors stop the complete set before admission")
}

func TestBoundStackBatchScriptChecksPostgres(t *testing.T) {
	f := setup(t)
	seed(t, f.db, `INSERT INTO ops_scripts(environment_id,id,script_name,type,file_id,sha256,script_status,execute_user,param_rules)
 SELECT 'main', 'other','other',type,file_id,sha256,script_status,execute_user,param_rules FROM ops_scripts WHERE id='script-demo'`)
	f.expect(t, "PUT", cfgURL, `{"statusChecks":[
 {"name":"A","checkType":"script","config":{"scriptId":"script-demo","scriptArgs":{"zone":"a"}}},
 {"name":"B","checkType":"script","config":{"scriptId":"script-demo","scriptArgs":{"zone":"b"}}},
 {"name":"C","checkType":"script","config":{"scriptId":"other","scriptArgs":{"zone":"c"}}}],"commands":[]}`, 200)
	// 同一个登记的第二处引用也必须逐项校验。
	seed(t, f.db, `UPDATE ops_scripts SET param_rules='{"zone":"a"}' WHERE id='script-demo'`)
	f.expect(t, "POST", newURL+checkSuffix, "{}", 422)
	if f.calls.Load() != 0 {
		t.Fatal("ran checks before validating all references")
	}
	seed(t, f.db, `UPDATE ops_scripts SET param_rules='{"zone":".*"}' WHERE id='script-demo'`)
	f.hook = func(*stack.OpsBinding, observe.CheckDefinition) {
		if f.calls.Load() == 1 {
			seed(t, f.db, "UPDATE ops_scripts SET registry_revision=2 WHERE id='other'")
		}
	}
	f.expect(t, "POST", newURL+checkSuffix, "{}", 409)
	if f.calls.Load() != 1 || f.read(t, newURL)["checkState"] != "unknown" {
		t.Fatal("continued with a stale registration")
	}
	f.hook = nil
	ack := f.expect(t, "POST", newURL+checkSuffix, "{}", 200)
	if len(ack["results"].([]any)) != 6 || f.calls.Load() != 4 {
		t.Fatal("missing results after refresh")
	}
}
