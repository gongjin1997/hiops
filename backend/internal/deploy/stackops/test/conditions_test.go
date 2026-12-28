package stackops_test

import (
	"context"

	"database/sql"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
	"hiops/internal/observe"
)

const one = `{"statusChecks":[{"id":"tcp","name":"A TCP","checkType":"tcp","timeoutSeconds":5,"config":{"host":"localhost","port":8123}}]}`
const commandOnly = `{"commands":[{"id":"cmd","commandName":"Demo","scriptId":"script-demo","paramMappings":{"x":"PRIVATE_MARK"}}]}`

func TestBoundStackScopePostgres(t *testing.T) {
	for _, tc := range []struct {
		name, change string
		want         int
	}{
		{"wrong-app", `UPDATE deploy_stacks SET app_id='outside'`, 404},
		{"wrong-owner", `UPDATE deploy_stacks SET created_by='other'`, 404},
		{"hosts-drift", `UPDATE deploy_stacks SET parameters='{"nodes":"host-1"}'`, 409},
		{"receipt-failed", `UPDATE ops_basic_targets SET receipt='{"success":false}' WHERE id='t-2'`, 409},
		{"receipt-other-step", `UPDATE ops_basic_jobs SET fingerprint='other' WHERE job='job-2'`, 409},
		{"wrong-env", "UPDATE exec_runs SET environment_id='outside'", 404},
		{"revision", "UPDATE exec_runs SET inputs_json=inputs_json-'templateRevision'", 404},
		{"other-kind", "UPDATE exec_runs SET kind='ops_job'", 404},
		{"group", `UPDATE deploy_stacks SET binding='{"runGroupId":"bad","runGroupVersion":"v1","members":[{"key":"m1","templateId":"tpl-demo","templateVersion":"v1","templateRevision":"r"}]}'`, 404},
		{"partial", `DELETE FROM exec_targets WHERE id='target-2'`, 409},
		{"attempt", `UPDATE exec_attempts SET status='failed' WHERE target_id='target-2'`, 409},
		{"foreign-receipt", `UPDATE ops_jobs SET four_name='another' WHERE job_oid='job-1'`, 409},
		{"node-replaced", `UPDATE node_agents SET id='replacement' WHERE id='node-2'`, 409},
		{"inactive", `UPDATE node_agents SET disabled_at=now() WHERE id='node-2'`, 409},
		{"asset-retired", `UPDATE node_agents SET retired_at=now() WHERE id='node-1'`, 409},
		{"digest-drift", `UPDATE ops_basic_jobs SET parameters='{}' WHERE job='job-2'`, 409},
		{"pending", `UPDATE exec_runs SET status='pending'`, 409},
		{"side-only", `UPDATE exec_steps SET step_key='missing' WHERE step_key='install'`, 409},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := setup(t)
			f.save(t)
			seed(t, f.db, tc.change)
			if tc.want == 409 {
				view := f.read(t, newURL)
				if view["bindingState"] != "unverified" || view["checkBinding"] != nil || view["checkSequence"] != float64(0) || len(view["members"].([]any)) != 0 {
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

func TestBoundStackVersionPostgres(t *testing.T) {
	f := setup(t)
	f.save(t)
	old := f.read(t, newURL)
	seed(t, f.db, `UPDATE deploy_template_versions SET is_current=false,archived_at=now() WHERE template_id='tpl-demo';
INSERT INTO deploy_template_versions(template_id,version,name,steps,is_current,created_by,updated_by)
 VALUES ('tpl-demo','v1','demo','[]',false,'operator','operator'),('tpl-demo','v2','demo','[]',true,'operator','operator')`)
	f.expect(t, "PUT", strings.Replace(cfgURL, "version=v1", "version=v2", 1), commandOnly, 200)
	view := f.read(t, newURL)
	if old["checkBinding"] != view["checkBinding"] || view["templateVersion"] != "v1" || view["hasNewerOpsConfig"] != true {
		t.Fatal("pinned revision changed")
	}
	f.expect(t, "POST", newURL+checkSuffix, request(old), 200)
	seed(t, f.db, "UPDATE deploy_template_versions SET revision=DEFAULT WHERE archived_at IS NOT NULL")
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
	} {
		f := setup(t)
		f.save(t)
		seed(t, f.db, "UPDATE deploy_template_versions SET revision=DEFAULT,"+change)
		rev := f.read(t, stackBase+"templates/tpl-demo")["revision"]
		seed(t, f.db, `UPDATE deploy_stacks SET binding=jsonb_set(binding,'{templateRevision}',to_jsonb($1::text))`, rev)
		seed(t, f.db, `UPDATE exec_runs SET inputs_json=jsonb_set(inputs_json,'{templateRevision}',to_jsonb($1::text))`, rev)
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
	targets, _ := job["commandTargets"].([]any)
	binding, _ := job["commandBinding"].(string)
	if len(job["commands"].([]any)) != 1 || len(job["statusChecks"].([]any)) != 0 || job["commandExecutionAvailable"] != true || len(targets) != 2 || len(binding) != 64 || job["checkBinding"] != nil {
		t.Fatal("only commands")
	}
	f.expect(t, "POST", newURL+checkSuffix, "{}", 422)
	f.expect(t, "POST", newURL+"/commands/Demo/run", "{}", 409)
	f.save(t)
	for _, raw := range []string{`{"hosts":["aux"]}`, `{"expectedCheckSequence":-1}`, `{"expectedCheckSequence":0,"expectedCheckSequence":1}`, `{"expectedBinding":""}`, "{}{}"} {
		f.expect(t, "POST", newURL+checkSuffix, raw, 400)
	}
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
	if newer["verdict"] != "failed" || last["checkSequence"] != float64(2) || last["serviceStatus"] != "abnormal" {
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
	if err := f.db.QueryRow("SELECT ops_check FROM deploy_stacks WHERE id='stack-new'").Scan(&record); err != nil && !errors.Is(err, sql.ErrNoRows) {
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
	if err := contract.LockModelWrites(t.Context(), tx); err != nil {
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
		"content='modified'",
		`param_rules='{"zone":"digits[0-9]+"}'`,
		`param_rules='{"zone":".*","unknown":".*"}'`,
	} {
		seed(t, f.db, "UPDATE ops_scripts SET "+change)
		f.expect(t, "POST", newURL+checkSuffix, "{}", 422)
		seed(t, f.db, `UPDATE ops_scripts SET execute_user='runner',script_status='approved',content='SYNTHETIC',param_rules='{"zone":".*"}'`)
	}
	if f.calls.Load() != 0 || f.read(t, newURL)["checkSequence"] != float64(0) {
		t.Fatal("partial checks before invalid script")
	}
	t.Log("evidence account, approval, digest, rule and missing argument errors stop the complete set before admission")
}

func TestBoundStackScriptIDPostgres(t *testing.T) {
	f := setup(t)
	f.save(t)
	var digest string
	if err := f.db.QueryRow(`SELECT sha256 FROM ops_scripts WHERE id='script-demo'`).Scan(&digest); err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"scriptName":"demo"`, `"scriptDigest":"` + digest + `"`, `"scriptId":"script-demo","scriptName":"demo"`} {
		bad := strings.Replace(four, `"scriptId":"script-demo"`, field, 1)
		if got := f.send("PUT", cfgURL, bad).Code; got != 422 {
			t.Errorf("unexpected script selector accepted on save: HTTP %d", got)
		}
	}
	f.save(t)
	for _, field := range []string{`{"scriptName":"demo"}`, `{"scriptDigest":"` + digest + `"}`} {
		seed(t, f.db, `UPDATE deploy_template_stack_checks SET config=(config-'scriptId'-'scriptDigest'-'scriptName') || $1::jsonb WHERE id='script'`, field)
		if got := f.send("POST", newURL+checkSuffix, "{}").Code; got != 422 {
			t.Errorf("invalid binding reached check admission: HTTP %d", got)
		}
	}
	if f.calls.Load() != 0 {
		t.Error("script check dispatched without a registration ID")
	}
}

func TestBoundStackCheckTimeoutPostgres(t *testing.T) {
	f := setup(t)
	for _, value := range []string{"-1", "121", "300"} {
		f.expect(t, "PUT", cfgURL, strings.Replace(four, `"timeoutSeconds":5`, `"timeoutSeconds":`+value, 1), 422)
	}
	config := strings.Replace(four, `"timeoutSeconds":5`, `"timeoutSeconds":0`, 1)
	config = strings.Replace(config, `"timeoutSeconds":10`, `"timeoutSeconds":120`, 1)
	f.expect(t, "PUT", cfgURL, config, 200)
	checks := f.read(t, cfgURL)["statusChecks"].([]any)
	if len(checks) != 4 || checks[0].(map[string]any)["timeoutSeconds"] != float64(15) || checks[1].(map[string]any)["timeoutSeconds"] != float64(120) {
		t.Fatal("stack check timeouts differ from the execution limits")
	}
}
