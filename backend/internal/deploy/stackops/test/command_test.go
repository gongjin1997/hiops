package stackops_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
	"hiops/internal/deploy/stackops"
	"hiops/internal/exec"
	"hiops/internal/observe"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

const (
	cmdURL  = newURL + "/commands/restart"
	runURL  = cmdURL + "/run"
	jobsURL = cmdURL + "/jobs/"
)

func queueCommandFixture(ctx context.Context, tx *sql.Tx, env, job string, servers []exec.Target) ([]exec.Receipt, error) {
	if env != "main" || len(servers) != 2 || servers[0].HostName != "host-1" || servers[1].HostName != "host-2" {
		return nil, fmt.Errorf("unexpected dispatch: %s %+v", env, servers)
	}
	receipts := make([]exec.Receipt, len(servers))
	for i, srv := range servers {
		if srv.NodeID != fmt.Sprintf("node-%d", i+1) {
			return nil, fmt.Errorf("unexpected node: %s", srv.NodeID)
		}
		targetID := fmt.Sprintf("mtgt-%s-%d", job, i+1)
		if _, err := tx.ExecContext(ctx, `INSERT INTO ops_job_targets(environment_id,id,job,node_id,node_name,address,credential_hash,status) VALUES($1,$2,$3,$4,$5,$6,'fixture','queued')`, env, targetID, job, srv.NodeID, srv.HostName, srv.Address); err != nil {
			return nil, err
		}
		receipts[i] = exec.Receipt{JobID: job, TargetID: targetID, HostID: srv.NodeID, HostName: srv.HostName, Address: srv.Address, Status: "queued"}
	}
	return receipts, nil
}

func commandFixture(t *testing.T, timeout int) *fixture {
	t.Helper()
	f := setup(t)
	seed(t, f.db, `
    UPDATE deploy_template_versions SET parameters='[{"key":"nodes","type":"host","label":"nodes"},{"key":"envTag","type":"string","label":"envTag"},{"key":"secretKey","type":"string","sensitive":true,"label":"secret"}]';
    UPDATE deploy_stacks SET parameters='{"nodes":"host-1,host-2","envTag":"staging-1","secretKey":"PRIVATE_MARK"}';
    UPDATE ops_scripts SET param_rules='{"zone":"[a-z0-9-]+","fixed":"steady","sid":"[a-z0-9-]+"}'::jsonb WHERE id='script-demo';`)

	f.svc.DispatchStackTargets = func(ctx context.Context, tx *sql.Tx, env, job, scriptID string, servers []exec.Target, work agentproto.OperationWork) ([]exec.Receipt, error) {
		if work.User != "runner" || work.Timeout != timeout || work.Parameters["zone"] != "staging-1" || work.Parameters["fixed"] != "steady" || work.Parameters["sid"] != "stack-new" {
			return nil, fmt.Errorf("unexpected work: %+v", work)
		}
		f.calls.Add(1)
		return queueCommandFixture(ctx, tx, env, job, servers)
	}

	const tplCmd = `{"commands":[{"id":"cmd-1","commandName":"restart","scriptId":"script-demo","paramMappings":{"zone":"${envTag}","fixed":"steady","sid":"${stackId}"},"timeoutSeconds":60,"execUser":"runner"}],"statusChecks":[]}`
	f.expect(t, "PUT", cfgURL, tplCmd, 200)
	seed(t, f.db, "UPDATE deploy_template_stack_commands SET timeout_seconds=$1", timeout)
	return f
}

func (f *fixture) finishTarget(t *testing.T, targetID, status, receipt string) {
	t.Helper()
	seed(t, f.db, "UPDATE ops_job_targets SET status=$2,receipt=$3::jsonb,finished_at=clock_timestamp() WHERE id=$1", targetID, status, receipt)
}

func TestProjectCommandReceiptMissingAndIncompleteOffline(t *testing.T) {
	fin := sql.NullTime{Time: time.Date(2026, 12, 17, 19, 0, 0, 0, time.UTC), Valid: true}

	// Missing / NULL / JSON null / {} / missing-success / null-success / corrupt exitCode
	// MUST ALWAYS resolve to unknown with empty finishedAt and nil exitCode.
	unverifiedCases := []struct {
		name      string
		rawStatus string
		receipt   []byte
	}{
		{"fail-sql-null", "fail", nil},
		{"fail-empty-bytes", "fail", []byte("")},
		{"fail-json-null", "fail", []byte("null")},
		{"fail-empty-object", "fail", []byte("{}")},
		{"fail-missing-success", "fail", []byte(`{"message":"PRIVATE_MARK"}`)},
		{"fail-null-success", "fail", []byte(`{"success":null,"message":"PRIVATE_MARK"}`)},
		{"fail-string-success", "fail", []byte(`{"success":"false"}`)},
		{"fail-canceled-true", "fail", []byte(`{"success":false,"canceled":true}`)},
		{"fail-exitcode-zero", "fail", []byte(`{"success":false,"exitCode":0}`)},
		{"fail-exitcode-null", "fail", []byte(`{"success":false,"exitCode":null}`)},
		{"fail-exitcode-float", "fail", []byte(`{"success":false,"exitCode":1.5}`)},
		{"fail-exitcode-string", "fail", []byte(`{"success":false,"exitCode":"42"}`)},
		{"fail-exitcode-out-of-range", "fail", []byte(`{"success":false,"exitCode":256}`)},
		{"fail-trailing-json", "fail", []byte(`{"success":false}{}`)},
		{"success-empty-object", "success", []byte("{}")},
		{"success-null-success", "success", []byte(`{"success":null}`)},
		{"success-exitcode-missing", "success", []byte(`{"success":true}`)},
		{"success-exitcode-nonzero", "success", []byte(`{"success":true,"exitCode":1}`)},
		{"canceled-missing-success", "canceled", []byte(`{"canceled":true}`)},
		{"canceled-missing-canceled", "canceled", []byte(`{"success":false}`)},
		{"canceled-with-exitcode", "canceled", []byte(`{"success":false,"canceled":true,"exitCode":1}`)},
	}
	for _, tc := range unverifiedCases {
		t.Run(tc.name, func(t *testing.T) {
			st, at, code, diag := stackops.ProjectCommandReceipt(tc.rawStatus, tc.receipt, fin, false)
			if st != "unknown" || at != "" || code != nil || diag != "未收到可核验的节点执行回执" {
				t.Fatalf("%s => (%q, %q, %v, %q), want unknown/empty/nil", tc.name, st, at, code, diag)
			}
		})
	}

	// An explicit success:false without exitCode stays confirmed fail with nil exitCode.
	st, at, code, diag := stackops.ProjectCommandReceipt("fail", []byte(`{"success":false,"message":"PRIVATE_MARK"}`), fin, false)
	if st != "fail" || at == "" || code != nil || strings.Contains(diag, "PRIVATE_MARK") {
		t.Fatalf("fail receipt without exitCode => (%q, %q, %v, %q)", st, at, code, diag)
	}
	// Credible exitCode 0 and 42 stay intact.
	st, at, code, diag = stackops.ProjectCommandReceipt("success", []byte(`{"success":true,"exitCode":0,"message":"PRIVATE_MARK"}`), fin, false)
	if st != "success" || at == "" || code == nil || *code != 0 || diag != "" {
		t.Fatalf("success exitCode=0 => (%q, %q, %v, %q)", st, at, code, diag)
	}
	st, at, code, diag = stackops.ProjectCommandReceipt("fail", []byte(`{"success":false,"exitCode":42,"message":"PRIVATE_MARK"}`), fin, false)
	if st != "fail" || at == "" || code == nil || *code != 42 || diag != "已登记脚本非零退出" {
		t.Fatalf("fail exitCode=42 => (%q, %q, %v, %q)", st, at, code, diag)
	}
}

func TestStackCommandDualMemberLifecycleAndExitCodesPostgres(t *testing.T) {
	f := commandFixture(t, 60)

	// 1. GET /ops returns members[], independent commandBinding.
	viewBefore := f.read(t, newURL)
	binding := viewBefore["commandBinding"].(string)
	targets := viewBefore["members"].([]any)
	if len(binding) != 64 || len(targets) != 2 || viewBefore["checkBinding"] != nil || viewBefore["unavailableReason"] != nil {
		t.Fatalf("unexpected ops view: %+v", viewBefore)
	}
	for i, wantHost := range []string{"host-1", "host-2"} {
		m := targets[i].(map[string]any)
		if m["hostName"] != wantHost || m["memberId"] == "" || m["address"] != nil || m["nodeId"] != nil {
			t.Fatalf("unsafe or mismatched commandTarget[%d]: %+v", i, m)
		}
	}

	// Editing statusChecks adds checkBinding without changing independent commandBinding.
	f.expect(t, "PUT", cfgURL, `{"commands":[{"id":"cmd-1","commandName":"restart","scriptId":"script-demo","paramMappings":{"zone":"${envTag}","fixed":"steady","sid":"${stackId}"},"timeoutSeconds":60,"execUser":"runner"}],"statusChecks":[{"id":"tcp","name":"A TCP","checkType":"tcp","timeoutSeconds":5,"config":{"host":"localhost","port":8123}}]}`, 200)
	viewWithCheck := f.read(t, newURL)
	if viewWithCheck["commandBinding"] != binding || viewWithCheck["checkBinding"] == nil || viewWithCheck["checkBinding"] == binding {
		t.Fatalf("commandBinding must be independent of checkBinding: cmd=%v chk=%v", viewWithCheck["commandBinding"], viewWithCheck["checkBinding"])
	}

	// 2. POST /run with exact expectedBinding -> 200, single jobId, receipts[] len 2, no singular receipt.
	runBody := fmt.Sprintf(`{"expectedBinding":%q}`, binding)
	ack := f.expect(t, "POST", runURL, runBody, 200)
	jobID := ack["jobId"].(string)
	receipts := ack["receipts"].([]any)
	if ack["stackId"] != "stack-new" || ack["commandName"] != "restart" || ack["commandBinding"] != binding || ack["receipt"] != nil || len(receipts) != 2 {
		t.Fatalf("unexpected run ack: %+v", ack)
	}
	t1ID := receipts[0].(map[string]any)["targetId"].(string)
	t2ID := receipts[1].(map[string]any)["targetId"].(string)

	// The command stores its binding and worker parameters together.
	var storedOK bool
	if err := f.db.QueryRow(`SELECT j.run_id IS NULL AND j.fingerprint LIKE 'stack-cmd/stack-new/'||j.id||'/%'
		AND j.parameters#>>'{parameters,zone}'='staging-1' AND j.parameters#>>'{parameters,fixed}'='steady'
		AND j.parameters#>>'{parameters,sid}'='stack-new' AND j.parameters->>'user'='runner'
		FROM ops_jobs j WHERE j.id=$1`, jobID).Scan(&storedOK); err != nil || !storedOK {
		t.Fatalf("unexpected persisted job state: ok=%v err=%v", storedOK, err)
	}

	// 3. Repeat-submission protection: second POST while queued returns 409 without dispatching.
	f.expect(t, "POST", runURL, runBody, 409)
	if f.calls.Load() != 1 {
		t.Fatalf("repeat submission dispatched: calls=%d", f.calls.Load())
	}

	// 4. GET /jobs/{jobId} while queued.
	qView := f.read(t, jobsURL+jobID)
	if qView["status"] != "queued" || qView["finishedAt"] != nil || qView["targetId"] != nil || len(qView["targets"].([]any)) != 2 {
		t.Fatalf("unexpected queued job view: %+v", qView)
	}

	// 5. Partial completion: host-1 succeeds with exitCode=0, host-2 still running -> overall status=running.
	f.finishTarget(t, t1ID, "success", `{"success":true,"exitCode":0,"message":"PRIVATE_MARK"}`)
	seed(t, f.db, "UPDATE ops_job_targets SET status='running' WHERE id=$1", t2ID)
	partView := f.read(t, jobsURL+jobID)
	partTargets := partView["targets"].([]any)
	if partView["status"] != "running" || partView["finishedAt"] != nil {
		t.Fatalf("expected running overall status: %+v", partView)
	}
	if partTargets[0].(map[string]any)["status"] != "success" || partTargets[0].(map[string]any)["exitCode"] != float64(0) || partTargets[0].(map[string]any)["diagnostic"] != nil {
		t.Fatalf("unexpected targets[0]: %+v", partTargets[0])
	}
	if partTargets[1].(map[string]any)["status"] != "running" || partTargets[1].(map[string]any)["exitCode"] != nil {
		t.Fatalf("unexpected targets[1]: %+v", partTargets[1])
	}

	// 6. Mixed terminal: host-2 fails with exitCode=42 -> overall status=fail, exitCodes 0 and 42, zero raw message leak.
	f.finishTarget(t, t2ID, "fail", `{"success":false,"exitCode":42,"message":"PRIVATE_MARK raw stderr"}`)
	termView := f.read(t, jobsURL+jobID)
	termRaw, _ := json.Marshal(termView)
	if strings.Contains(string(termRaw), "PRIVATE_MARK") || strings.Contains(string(termRaw), "raw stderr") || strings.Contains(string(termRaw), `"message"`) {
		t.Fatalf("raw message leaked in job view: %s", string(termRaw))
	}
	termTargets := termView["targets"].([]any)
	if termView["status"] != "fail" || termView["finishedAt"] == nil ||
		termTargets[0].(map[string]any)["exitCode"] != float64(0) ||
		termTargets[1].(map[string]any)["exitCode"] != float64(42) ||
		termTargets[1].(map[string]any)["diagnostic"] != "已登记脚本非零退出" {
		t.Fatalf("unexpected mixed terminal view: %+v", termView)
	}

	// 7. Incomplete success and a failure before starting the interpreter.
	ack2 := f.expect(t, "POST", runURL, runBody, 200)
	job2 := ack2["jobId"].(string)
	r2 := ack2["receipts"].([]any)
	f.finishTarget(t, r2[0].(map[string]any)["targetId"].(string), "success", `{"success":true,"message":"PRIVATE_MARK"}`)
	f.finishTarget(t, r2[1].(map[string]any)["targetId"].(string), "fail", `{"success":false,"message":"节点运维脚本失败 /bin/sh: 1: python3: not found PRIVATE_MARK"}`)
	v2 := f.read(t, jobsURL+job2)
	t2List := v2["targets"].([]any)
	if t2List[0].(map[string]any)["status"] != "unknown" || t2List[0].(map[string]any)["exitCode"] != nil || v2["finishedAt"] != nil {
		t.Fatalf("success without exit code is unconfirmed: %+v", t2List[0])
	}
	if t2List[1].(map[string]any)["status"] != "fail" || t2List[1].(map[string]any)["exitCode"] != nil || t2List[1].(map[string]any)["diagnostic"] != "目标节点受限环境缺少 /usr/bin/python3" {
		t.Fatalf("failure before start must report a bounded diagnostic: %+v", t2List[1])
	}

	// Contradictory exitCode (success with exitCode=1) and incomplete/NULL/empty fail receipts
	// MUST project unknown with no finishedAt and no exitCode (never confirmed fail).
	f.finishTarget(t, r2[0].(map[string]any)["targetId"].(string), "success", `{"success":true,"exitCode":1,"message":"PRIVATE_MARK"}`)
	vBad := f.read(t, jobsURL+job2)
	if vBad["status"] != "unknown" || vBad["finishedAt"] != nil || vBad["targets"].([]any)[0].(map[string]any)["status"] != "unknown" || vBad["targets"].([]any)[0].(map[string]any)["exitCode"] != nil {
		t.Fatalf("contradictory exitCode must project unknown: %+v", vBad)
	}
	f.finishTarget(t, r2[0].(map[string]any)["targetId"].(string), "success", `{"success":true,"exitCode":0}`)
	for _, incomplete := range []string{"NULL", "'null'::jsonb", "'{}'::jsonb", `'{"message":"PRIVATE_MARK"}'::jsonb`, `'{"success":null}'::jsonb`} {
		seed(t, f.db, "UPDATE ops_job_targets SET status='fail',receipt="+incomplete+",finished_at=clock_timestamp() WHERE id=$1", r2[1].(map[string]any)["targetId"].(string))
		vInc := f.read(t, jobsURL+job2)
		tg1 := vInc["targets"].([]any)[1].(map[string]any)
		if vInc["status"] != "unknown" || vInc["finishedAt"] != nil || tg1["status"] != "unknown" || tg1["finishedAt"] != nil || tg1["exitCode"] != nil {
			t.Fatalf("incomplete fail receipt %s must project unknown: %+v", incomplete, vInc)
		}
	}

	// 8. Deadline timeout -> status=timeout, exitCode=nil, and repeat guard lifts after deadline expiry.
	fast := commandFixture(t, 1)
	fastBind := fast.read(t, newURL)["commandBinding"].(string)
	fastRunBody := fmt.Sprintf(`{"expectedBinding":%q}`, fastBind)
	fastJob := fast.expect(t, "POST", runURL, fastRunBody, 200)["jobId"].(string)
	deadline := time.Now().Add(4 * time.Second)
	for fast.read(t, jobsURL+fastJob)["status"] != "timeout" {
		if time.Now().After(deadline) {
			t.Fatal("job did not time out after deadline")
		}
		time.Sleep(100 * time.Millisecond)
	}
	tv := fast.read(t, jobsURL+fastJob)
	if tv["finishedAt"] != nil || tv["targets"].([]any)[0].(map[string]any)["exitCode"] != nil {
		t.Fatalf("timeout must not fabricate finishedAt or exitCode: %+v", tv)
	}
	fast.expect(t, "POST", runURL, fastRunBody, 200)
}

func TestStackCommandInputValidationAndAuthPostgres(t *testing.T) {
	f := commandFixture(t, 60)
	binding := f.read(t, newURL)["commandBinding"].(string)
	validBody := fmt.Sprintf(`{"expectedBinding":%q}`, binding)

	// 1. Strict decoder: reject client-specified members, hosts, parameters, trailing content -> 400.
	for _, bad := range []string{
		fmt.Sprintf(`{"expectedBinding":%q,"memberId":"target-1"}`, binding),
		fmt.Sprintf(`{"expectedBinding":%q,"memberIds":["target-1"]}`, binding),
		fmt.Sprintf(`{"expectedBinding":%q,"hosts":["host-1"]}`, binding),
		fmt.Sprintf(`{"expectedBinding":%q,"targets":["host-1"]}`, binding),
		fmt.Sprintf(`{"expectedBinding":%q,"parameters":{"zone":"x"}}`, binding),
		validBody + "{}",
	} {
		f.expect(t, "POST", runURL, bad, 400)
	}

	// 2. Missing or mismatched expectedBinding -> 409, zero DB rows.
	for _, conflictBody := range []string{"{}", `{"expectedBinding":"short"}`, fmt.Sprintf(`{"expectedBinding":%q}`, strings.Repeat("0", 64))} {
		f.expect(t, "POST", runURL, conflictBody, 409)
	}

	// 3. Execution user & script rules: stale expectedBinding -> 409; refreshed binding -> 422.
	freshRunBody := func() string {
		b := f.read(t, newURL)["commandBinding"].(string)
		if b == binding {
			t.Fatalf("expected commandBinding to drift from %s after command config mutation", binding)
		}
		return fmt.Sprintf(`{"expectedBinding":%q}`, b)
	}
	seed(t, f.db, "UPDATE deploy_template_stack_commands SET exec_user='' WHERE id='cmd-1'")
	f.expect(t, "POST", runURL, validBody, 409)
	f.expect(t, "POST", runURL, freshRunBody(), 422)
	seed(t, f.db, "UPDATE deploy_template_stack_commands SET exec_user='wronguser' WHERE id='cmd-1'")
	f.expect(t, "POST", runURL, validBody, 409)
	f.expect(t, "POST", runURL, freshRunBody(), 422)
	seed(t, f.db, "UPDATE deploy_template_stack_commands SET exec_user='runner' WHERE id='cmd-1'")

	// 4. Forbidden per-host placeholders, sensitive params, host params, undeclared params, malformed expr, param_rules mismatch:
	//    stale expectedBinding -> 409; refreshed binding -> 422.
	for _, badMapping := range []string{
		`{"zone":"${hostName}","fixed":"steady","sid":"${stackId}"}`,
		`{"zone":"${hostIp}","fixed":"steady","sid":"${stackId}"}`,
		`{"zone":"${port}","fixed":"steady","sid":"${stackId}"}`,
		`{"zone":"${workPath}","fixed":"steady","sid":"${stackId}"}`,
		`{"zone":"${runUser}","fixed":"steady","sid":"${stackId}"}`,
		`{"zone":"${secretKey}","fixed":"steady","sid":"${stackId}"}`,
		`{"zone":"${nodes}","fixed":"steady","sid":"${stackId}"}`,
		`{"zone":"${undeclared}","fixed":"steady","sid":"${stackId}"}`,
		`{"zone":"${unclosed","fixed":"steady","sid":"${stackId}"}`,
		`{"zone":"INVALID_UPPER","fixed":"steady","sid":"${stackId}"}`,
		`{"zone":"staging-1","fixed":"steady"}`,
		`{"zone":"staging-1","fixed":"steady","sid":"${stackId}","extra":"1"}`,
	} {
		seed(t, f.db, "UPDATE deploy_template_stack_commands SET param_mappings=$1::jsonb WHERE id='cmd-1'", badMapping)
		f.expect(t, "POST", runURL, validBody, 409)
		f.expect(t, "POST", runURL, freshRunBody(), 422)
	}
	seed(t, f.db, `UPDATE deploy_template_stack_commands SET param_mappings='{"zone":"${envTag}","fixed":"steady","sid":"${stackId}"}'::jsonb WHERE id='cmd-1'`)

	// 5. Members whose node is no longer registered here: whole group unavailable, zero checkBinding pollution, 409 on run.
	for _, tc := range []struct {
		name string
		sql  string
	}{
		{"one-member-without-a-node", "UPDATE ops_job_targets SET node_id='gone' WHERE id='t-2'"},
		{"all-members-without-a-node", "UPDATE ops_job_targets SET node_id='gone-'||id WHERE id IN ('t-1','t-2')"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := commandFixture(t, 60)
			seed(t, g.db, tc.sql)
			v := g.read(t, newURL)
			reason, _ := v["unavailableReason"].(string)
			if len(v["members"].([]any)) != 0 || v["commandBinding"] != nil || v["checkBinding"] != nil || !strings.Contains(reason, "hiops-agent") {
				t.Fatalf("%s unexpected ops view: %+v", tc.name, v)
			}
			g.expect(t, "POST", runURL, fmt.Sprintf(`{"expectedBinding":%q}`, strings.Repeat("a", 64)), 409)
			if g.calls.Load() != 0 {
				t.Fatalf("%s must not dispatch", tc.name)
			}
		})
	}

	// 6. Permissions & production confirmation.
	f.actor = "reader"
	f.expect(t, "POST", runURL, validBody, 403)
	f.actor = "operator"
	seed(t, f.db, "UPDATE env_environments SET environment_class='production'")
	f.expect(t, "POST", runURL, validBody, 422)
	f.expect(t, "POST", runURL, fmt.Sprintf(`{"expectedBinding":%q,"confirmEnvironment":"Wrong"}`, binding), 422)
	if f.calls.Load() != 0 {
		t.Fatalf("rejected runs must never dispatch: calls=%d", f.calls.Load())
	}
	jobID := f.expect(t, "POST", runURL, fmt.Sprintf(`{"expectedBinding":%q,"confirmEnvironment":"Main"}`, binding), 200)["jobId"].(string)

	// Reader can read job, but losing membership denies both GET /ops and GET /jobs/{jobId} with 403.
	f.actor = "reader"
	if got := f.read(t, jobsURL+jobID); got["jobId"] != jobID || len(got["targets"].([]any)) != 2 {
		t.Fatalf("reader job read failed: %+v", got)
	}
	seed(t, f.db, "DELETE FROM iam_memberships WHERE user_id='reader'")
	f.expect(t, "GET", newURL, "", 403)
	f.expect(t, "GET", jobsURL+jobID, "", 403)
}

func TestStackCommandOwnershipDriftAndRollbackPostgres(t *testing.T) {
	for _, tc := range []struct{ name, change string }{
		{"prior-fingerprint", `UPDATE ops_jobs SET fingerprint='stack-cmd/stack-new/'||id WHERE requester='operator'`},
		{"wrong-environment", `INSERT INTO env_environments(id,name) VALUES('outside','outside'); UPDATE node_agents SET environment_id='outside' WHERE id='node-1'`},
		{"wrong-host", `UPDATE ops_job_targets SET node_name='host-3' WHERE id LIKE 'mtgt-%-2'`},
		{"other-node", `UPDATE ops_job_targets SET node_id='node-3' WHERE id LIKE 'mtgt-%-2'`},
		{"missing-target", `DELETE FROM ops_job_targets WHERE id LIKE 'mtgt-%-2'`},
		{"extra-target", `INSERT INTO ops_job_targets(environment_id,id,job,node_id,node_name,address,credential_hash,status,receipt,finished_at) SELECT 'main', id||'-x',job,'node-3',node_name,address,credential_hash,status,receipt,finished_at FROM ops_job_targets WHERE id LIKE 'mtgt-%-1'`},
		{"node-gone", `UPDATE ops_job_targets SET node_id='gone' WHERE id LIKE 'mtgt-%-2'`},
		{"duplicate-host", `UPDATE ops_job_targets SET node_name='host-1' WHERE id LIKE 'mtgt-%-2'`},
		{"replaced-target-id", `UPDATE ops_job_targets SET id=id||'-changed' WHERE id LIKE 'mtgt-%-2'`},
		{"other-mapping", `UPDATE deploy_template_stack_commands SET param_mappings='{"zone":"staging-1","fixed":"steady","sid":"${stackId}"}'::jsonb WHERE id='cmd-1'`},
		{"renamed-command", `UPDATE deploy_template_stack_commands SET command_name='other' WHERE id='cmd-1'`},
		{"other-account", `UPDATE deploy_template_stack_commands SET exec_user='other' WHERE id='cmd-1'`},
		{"script-revision-bumped", `UPDATE ops_scripts SET registry_revision=8 WHERE id='script-demo'`},
		{"script-revoked", `UPDATE ops_scripts SET script_status='revoked' WHERE id='script-demo'`},
		{"node-disabled", `UPDATE node_agents SET disabled_at=now() WHERE id='node-2'`},
		{"asset-retired", `UPDATE node_agents SET retired_at=now() WHERE id='node-1'`},
		{"shared-param-changed", `UPDATE deploy_stacks SET parameters=jsonb_set(parameters,'{envTag}','"other-env"')`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := commandFixture(t, 60)
			binding := f.read(t, newURL)["commandBinding"].(string)
			jobID := f.expect(t, "POST", runURL, fmt.Sprintf(`{"expectedBinding":%q}`, binding), 200)["jobId"].(string)
			seed(t, f.db, tc.change)
			f.expect(t, "GET", jobsURL+jobID, "", 404)
			if f.calls.Load() != 1 {
				t.Fatal("unexpected resubmission")
			}
		})
	}

	// Cross-command and cross-stack read rejected with 404.
	f := commandFixture(t, 60)
	binding := f.read(t, newURL)["commandBinding"].(string)
	jobID := f.expect(t, "POST", runURL, fmt.Sprintf(`{"expectedBinding":%q}`, binding), 200)["jobId"].(string)
	f.expect(t, "GET", newURL+"/commands/other/jobs/"+jobID, "", 404)
	f.expect(t, "GET", stackBase+"stacks/stack-other/ops/commands/restart/jobs/"+jobID, "", 404)

	// Target acknowledgement mismatch rolls back ALL inserts atomically (0 leftover rows).
	rb := commandFixture(t, 60)
	rbBind := rb.read(t, newURL)["commandBinding"].(string)
	prior := rb.svc.DispatchStackTargets
	rb.svc.DispatchStackTargets = func(ctx context.Context, tx *sql.Tx, env, job, scriptID string, servers []exec.Target, work agentproto.OperationWork) ([]exec.Receipt, error) {
		rows, err := prior(ctx, tx, env, job, scriptID, servers, work)
		if err == nil && len(rows) == 2 {
			rows[1].TargetID = "mismatched-target"
		}
		return rows, err
	}
	rb.expect(t, "POST", runURL, fmt.Sprintf(`{"expectedBinding":%q}`, rbBind), 409)
	var leftover int
	if err := rb.db.QueryRow(`SELECT (SELECT count(*) FROM ops_jobs WHERE requester='operator')+
		(SELECT count(*) FROM ops_job_targets WHERE id LIKE 'mtgt-%')+
		(SELECT count(*) FROM ops_job_logs)`).Scan(&leftover); err != nil || leftover != 0 {
		t.Fatalf("failed admission must roll back completely: leftover=%d err=%v", leftover, err)
	}
}

func TestStackCommandDualRealAgentEndToEndPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 2)
	currentUser, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	execUser := currentUser.Username
	base := "/api/v1/environments/" + h.EnvID
	db := h.DB

	node1, node2 := h.Agents[0].Name, h.Agents[1].Name
	markerDir := t.TempDir()
	okMarker := filepath.Join(markerDir, "cmd-ok")

	registerAndWait := func(name, content string, paramRules map[string]string) (string, string) {
		t.Helper()
		var reg struct {
			ID     string `json:"id"`
			SHA256 string `json:"sha256"`
		}
		h.API(http.MethodPost, base+"/ops/scripts", map[string]any{
			"scriptName": name, "type": "shell",
			"executeUser": execUser, "uploadId": h.UploadScript(content), "paramRules": paramRules,
		}, http.StatusCreated, &reg)
		deadline := time.Now().Add(15 * time.Second)
		for {
			var synced int
			if err := db.QueryRow(`SELECT count(*) FROM ops_node_script_sync WHERE environment_id=$1 AND node_name IN ($2,$3) AND synced_digests @> jsonb_build_array($4::text)`,
				h.EnvID, node1, node2, reg.SHA256).Scan(&synced); err == nil && synced == 2 {
				return reg.ID, reg.SHA256
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for both real hiops-agent nodes to sync %s", name)
			}
			time.Sleep(150 * time.Millisecond)
		}
	}

	deployScriptID, _ := registerAndWait("sp608d-deploy", "#!/bin/sh\necho DEPLOY_OK\n", map[string]string{})
	okScriptID, _ := registerAndWait("sp608d-ok", fmt.Sprintf("#!/bin/sh\nprintf '%%s:%%s:%%s' \"$ENV_TAG\" \"$MODE\" \"$SID\" > %q.$(hostname)\necho SECRET_STDOUT_CANARY\nexit 0\n", okMarker),
		map[string]string{"ENV_TAG": "^[a-z0-9-]+$", "MODE": "^steady$", "SID": "^[a-z0-9-]+$"})
	failScriptID, _ := registerAndWait("sp608d-fail42", "#!/bin/sh\necho SECRET_FAIL_STDOUT_CANARY\nexit 42\n", map[string]string{})

	// Create the template and deploy real 2-node stack.
	var tpl struct {
		ID      string `json:"id"`
		Version string `json:"version"`
	}
	h.API(http.MethodPost, base+"/deploy/templates", map[string]any{
		"name": "sp608d-dual-e2e", "version": "1.0.0",
		"parameters": []map[string]any{
			{"key": "nodes", "type": "host", "required": true},
			{"key": "envTag", "type": "string", "required": true},
			{"key": "secretVal", "type": "string", "sensitive": true},
		},
		"steps": []map[string]any{{
			"key": "install", "type": "script", "name": "双机安装",
			"config": map[string]any{"scriptId": deployScriptID, "execUser": execUser, "hosts": "${nodes}"},
		}},
	}, http.StatusCreated, &tpl)

	var st struct {
		ID             string `json:"id"`
		ExecutionRunID string `json:"executionRunId"`
	}
	h.API(http.MethodPost, base+"/deploy/stacks", map[string]any{
		"templateId": tpl.ID, "templateVersion": tpl.Version,
		"parameters": map[string]any{"nodes": node1 + "," + node2, "envTag": "prod-blue", "secretVal": "SUPER_SECRET_DO_NOT_LEAK"},
	}, http.StatusAccepted, &st)

	runDeadline := time.Now().Add(20 * time.Second)
	for {
		_, _ = h.Server.Execution.AdvanceRun(t.Context(), st.ExecutionRunID)
		var detail struct {
			Status string `json:"status"`
		}
		h.API(http.MethodGet, base+"/deploy/stacks/"+st.ID, nil, http.StatusOK, &detail)
		if detail.Status == "succeeded" {
			break
		}
		if detail.Status == "failed" || time.Now().After(runDeadline) {
			t.Fatalf("stack deploy did not succeed: status=%s", detail.Status)
		}
		time.Sleep(150 * time.Millisecond)
	}

	// Save fixed-version stack ops commands (ok + fail42).
	opsPath := base + "/deploy/templates/" + tpl.ID + "/stack-ops?version=" + tpl.Version
	var before struct{ Revision string }
	h.API(http.MethodGet, opsPath, nil, 200, &before)
	h.API(http.MethodPut, opsPath, map[string]any{
		"expectedRevision": before.Revision,
		"commands": []map[string]any{
			{
				"commandName": "start", "scriptId": okScriptID, "execUser": execUser, "timeoutSeconds": 60,
				"paramMappings": map[string]string{"ENV_TAG": "${envTag}", "MODE": "steady", "SID": "${stackId}"},
			},
			{
				"commandName": "probe42", "scriptId": failScriptID, "execUser": execUser, "timeoutSeconds": 60,
				"paramMappings": map[string]string{},
			},
		},
		"statusChecks": []map[string]any{},
	}, http.StatusOK, nil)

	// Verify GET /ops exposes 2 verified hiops-agent members and independent 64-hex commandBinding.
	var opsView map[string]any
	h.API(http.MethodGet, base+"/deploy/stacks/"+st.ID+"/ops", nil, http.StatusOK, &opsView)
	cmdBinding, _ := opsView["commandBinding"].(string)
	cmdTargets, _ := opsView["members"].([]any)
	if len(cmdBinding) != 64 || len(cmdTargets) != 2 || opsView["checkBinding"] != nil {
		t.Fatalf("unexpected real dual-agent ops view: %+v", opsView)
	}

	pollJob := func(cmdName, jobID string) stackops.StackCommandJob {
		t.Helper()
		deadline := time.Now().Add(20 * time.Second)
		for {
			resp := h.DoRaw(http.MethodGet, base+"/deploy/stacks/"+st.ID+"/ops/commands/"+cmdName+"/jobs/"+jobID, nil, nil)
			var raw bytes.Buffer
			_, err := raw.ReadFrom(resp.Body)
			resp.Body.Close()
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("GET job %s/%s HTTP %d: %s", cmdName, jobID, resp.StatusCode, raw.String())
			}
			bodyStr := raw.String()
			for _, secret := range []string{"SECRET_STDOUT_CANARY", "SECRET_FAIL_STDOUT_CANARY", "SUPER_SECRET_DO_NOT_LEAK", `"message"`} {
				if strings.Contains(bodyStr, secret) {
					t.Fatalf("job response leaked %s: %s", secret, bodyStr)
				}
			}
			var view stackops.StackCommandJob
			if err := json.Unmarshal(raw.Bytes(), &view); err != nil {
				t.Fatal(err)
			}
			if view.Status != "queued" && view.Status != "running" {
				return view
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for job %s/%s: %+v", cmdName, jobID, view)
			}
			time.Sleep(150 * time.Millisecond)
		}
	}

	// Execute "start" (exit 0) across both real hiops-agent nodes under ONE jobId.
	var runOK stackops.DeployStackOpsCommandRunResponse
	h.API(http.MethodPost, base+"/deploy/stacks/"+st.ID+"/ops/commands/start/run", map[string]any{
		"expectedBinding": cmdBinding,
	}, http.StatusOK, &runOK)
	if runOK.JobID == "" || len(runOK.Receipts) != 2 {
		t.Fatalf("unexpected start run response: %+v", runOK)
	}
	okJob := pollJob("start", runOK.JobID)
	if okJob.Status != "success" || okJob.FinishedAt == "" || len(okJob.Targets) != 2 {
		t.Fatalf("expected 2-node success job: %+v", okJob)
	}
	for _, tg := range okJob.Targets {
		if tg.Status != "success" || tg.ExitCode == nil || *tg.ExitCode != 0 || tg.FinishedAt == "" || tg.Diagnostic != "" {
			t.Fatalf("expected real exitCode=0 on %+v", tg)
		}
	}
	// Verify shared parameter + literal + stackId reached the real agent execution.
	matches, _ := filepath.Glob(okMarker + ".*")
	if len(matches) == 0 {
		t.Fatal("expected marker file written by real hiops-agent script")
	}
	content, err := os.ReadFile(matches[0])
	if err != nil || string(content) != "prod-blue:steady:"+st.ID {
		t.Fatalf("unexpected marker file content %q (err=%v)", string(content), err)
	}

	// Execute "probe42" (exit 42) across both real hiops-agent nodes under ONE jobId.
	var run42 stackops.DeployStackOpsCommandRunResponse
	h.API(http.MethodPost, base+"/deploy/stacks/"+st.ID+"/ops/commands/probe42/run", map[string]any{
		"expectedBinding": cmdBinding,
	}, http.StatusOK, &run42)
	failJob := pollJob("probe42", run42.JobID)
	if failJob.Status != "fail" || failJob.FinishedAt == "" || len(failJob.Targets) != 2 {
		t.Fatalf("expected 2-node fail job: %+v", failJob)
	}
	for _, tg := range failJob.Targets {
		if tg.Status != "fail" || tg.ExitCode == nil || *tg.ExitCode != 42 || tg.FinishedAt == "" || tg.Diagnostic != "已登记脚本非零退出" {
			t.Fatalf("expected real exitCode=42 on %+v", tg)
		}
	}
	for job, want := range map[string]string{runOK.JobID: "success", run42.JobID: "fail"} {
		var settled bool
		if err := db.QueryRow(`SELECT o.status=$2 AND o.file_id IS NULL AND o.finished_at IS NOT NULL AND jsonb_array_length(l.running_log::jsonb)=2
 AND l.running_log::jsonb#>>'{1,taskType}'='end' AND l.running_log::jsonb#>>'{1,message}'=$2
 FROM ops_jobs o JOIN ops_job_logs l ON l.job=o.id WHERE o.id=$1`, job, want).Scan(&settled); err != nil || !settled {
			t.Fatalf("expected %s with no file attached and one terminal entry for %s: %v", want, job, err)
		}
	}

	// Reject inconsistent or missing evidence, then accept one confirmed success and its replay.
	var node1ID, node1Token string
	for _, ag := range h.Agents {
		if ag.Name == node1 {
			node1ID = ag.NodeID
			tokRaw, rerr := os.ReadFile(ag.TokenFile)
			if rerr != nil {
				t.Fatal(rerr)
			}
			node1Token = strings.TrimSpace(string(tokRaw))
		}
	}
	if node1ID == "" || node1Token == "" {
		t.Fatal("missing node1 agent credentials")
	}
	// Pause background agent loops isn't needed if we claim directly for a synthetic non-stack script job or inject a claimed target.
	// Insert a minimal claimed runscript target in the same environment to test /agent/v1/operations/{id}/result validation.
	synJob := "0123456789abcdef0123456789abcdef"
	synTarget := "tgt-" + synJob
	synLease := strings.Repeat("a", 64)
	if _, err := db.Exec(`INSERT INTO ops_jobs(environment_id,id,name,kind,parameters,size_bytes,digest,requester,fingerprint,deadline)
VALUES($1,$2,'exitcode-validation','runscript','{}',7,$3,'initial-admin','exitcode-check',clock_timestamp()+interval '5 minutes')`, h.EnvID, synJob, agentproto.ScriptContentDigest("echo hi")); err != nil {
		t.Fatal(err)
	}
	var credHash, node1Addr string
	if err := h.DB.QueryRow(`SELECT token_hash,coalesce(address,'') FROM node_agents WHERE id=$1`, node1ID).Scan(&credHash, &node1Addr); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ops_job_targets(environment_id,id,job,node_id,node_name,address,credential_hash,status,lease_hash)
 VALUES($1,$2,$3,$4,$5,$6,$7,'running',$8)`, h.EnvID,
		synTarget, synJob, node1ID, node1, node1Addr, credHash, store.TokenDigest(synLease)); err != nil {
		t.Fatal(err)
	}
	postAgentResult := func(payload map[string]any) *http.Response {
		t.Helper()
		rawBody, _ := json.Marshal(payload)
		req, err := http.NewRequest(http.MethodPost, h.HTTP.URL+agentproto.OperationPrefix+synTarget+"/result", bytes.NewReader(rawBody))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Node-ID", node1ID)
		req.Header.Set("Authorization", "Bearer "+node1Token)
		req.Header.Set("X-Lease-Token", synLease)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	for _, bad := range []map[string]any{
		{"message": "missing-status"},
		{"success": nil},
		{"success": true},
		{"success": true, "exitCode": nil},
		{"success": false, "exitCode": nil},
		{"success": true, "canceled": true, "exitCode": 0},
		{"success": true, "exitCode": 1, "message": "contradictory-ok"},
		{"success": false, "exitCode": 0, "message": "contradictory-fail"},
		{"success": false, "canceled": true, "exitCode": 1, "message": "contradictory-cancel"},
		{"success": false, "exitCode": 256, "message": "out-of-range"},
		{"success": false, "exitCode": -1, "message": "negative"},
	} {
		resp := postAgentResult(bad)
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnprocessableEntity {
			t.Fatalf("bad agent exitCode %+v: got HTTP %d want 422", bad, resp.StatusCode)
		}
	}
	for range 2 {
		resp := postAgentResult(map[string]any{"success": true, "exitCode": 0, "message": "confirmed"})
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("confirmed receipt: got HTTP %d", resp.StatusCode)
		}
	}
	var storedReceipt []byte
	if err := db.QueryRow(`SELECT receipt FROM ops_job_targets WHERE id=$1`, synTarget).Scan(&storedReceipt); err != nil {
		t.Fatal(err)
	}
	var parsed agentproto.OperationResult
	if err := json.Unmarshal(storedReceipt, &parsed); err != nil || !parsed.Success || parsed.ExitCode == nil || *parsed.ExitCode != 0 {
		t.Fatalf("expected confirmed success: %s", storedReceipt)
	}
}

func TestStackCommandLocksSelectionPostgres(t *testing.T) {
	f := commandFixture(t, 60)
	seed(t, f.db, `INSERT INTO deploy_template_stack_checks(environment_id,id,template_id,template_version,name,check_type,config)
 VALUES ('main','tcp','tpl-demo','v1','tcp','tcp','{"host":"localhost","port":8123}')`)
	dispatch := f.svc.DispatchStackTargets
	f.svc.DispatchStackTargets = func(ctx context.Context, tx *sql.Tx, env, job, script string, hosts []exec.Target, work agentproto.OperationWork) ([]exec.Receipt, error) {
		for _, query := range []string{
			"SELECT id FROM deploy_template_stack_commands WHERE id='cmd-1' FOR UPDATE NOWAIT",
			"SELECT id FROM ops_scripts WHERE id='script-demo' FOR UPDATE NOWAIT",
		} {
			var id string
			err := f.db.QueryRowContext(ctx, query).Scan(&id)
			var pg *pq.Error
			if !errors.As(err, &pg) || pg.Code != "55P03" {
				t.Fatalf("expected locked row during handoff, got %q %v", id, err)
			}
		}
		if _, err := f.db.ExecContext(ctx, "SELECT id FROM deploy_template_stack_checks WHERE id='tcp' FOR UPDATE NOWAIT"); err != nil {
			t.Fatalf("unrelated status check locked by command: %v", err)
		}
		return dispatch(ctx, tx, env, job, script, hosts, work)
	}
	binding := f.read(t, newURL)["commandBinding"]
	f.expect(t, "POST", runURL, fmt.Sprintf(`{"expectedBinding":%q}`, binding), 200)
	if f.calls.Load() != 1 {
		t.Fatal("missing handoff")
	}
	f.hook = func(b *stack.OpsBinding, _ observe.CheckDefinition) {
		if len(b.Config.Commands) > 0 || b.CommandBinding != "" {
			t.Fatal("check loaded unrelated commands")
		}
	}
	f.expect(t, "POST", newURL+checkSuffix, "{}", 200)
}

func TestStackCommandBindingReferencedScriptsPostgres(t *testing.T) {
	f := commandFixture(t, 60)
	seed(t, f.db, `INSERT INTO ops_scripts(environment_id,id,script_name,type,file_id,sha256,script_status,execute_user,param_rules)
 SELECT 'main', 'second','第二项',type,file_id,sha256,script_status,execute_user,param_rules FROM ops_scripts WHERE id='script-demo';
 INSERT INTO deploy_template_stack_commands(environment_id,id,template_id,template_version,command_name,script_id,exec_user,param_mappings)
 SELECT 'main', 'cmd-'||i,template_id,template_version,'cmd-'||i,CASE WHEN i=2 THEN 'second' ELSE script_id END,exec_user,param_mappings
 FROM deploy_template_stack_commands CROSS JOIN generate_series(2,64) i WHERE id='cmd-1'`)
	binding := func() string { return f.read(t, newURL)["commandBinding"].(string) }
	before := binding()
	seed(t, f.db, `UPDATE deploy_template_stack_commands SET updated_at=clock_timestamp(),id='new-'||id;
 UPDATE ops_scripts SET script_name='改名' WHERE id='second'`)
	if binding() != before {
		t.Fatal("display-only edits changed command binding")
	}
	seed(t, f.db, `UPDATE ops_scripts SET file_id=$1 WHERE id='second'`, testkit.ScriptFile(t, f.db, "main", "SYNTHETIC变化"))
	changed := binding()
	if changed == before {
		t.Fatal("referenced script body change went unnoticed")
	}
	f.expect(t, "POST", runURL, fmt.Sprintf(`{"expectedBinding":%q}`, before), 409)
	seed(t, f.db, `UPDATE ops_scripts SET id='moved' WHERE id='second'`)
	missing := binding()
	if missing == changed || missing == before {
		t.Fatal("missing registration did not change binding")
	}
	seed(t, f.db, `UPDATE ops_scripts SET registry_revision=111 WHERE id='moved'`)
	if binding() != missing {
		t.Fatal("unreferenced script affected command binding")
	}
}

func TestStackCommandSameVersionConfigDriftAndConcurrencyPostgres(t *testing.T) {
	f := commandFixture(t, 60)
	var expWork struct {
		user, zone, digest, scriptType string
		timeout                        int
	}
	f.svc.DispatchStackTargets = func(ctx context.Context, tx *sql.Tx, env, job, scriptID string, servers []exec.Target, work agentproto.OperationWork) ([]exec.Receipt, error) {
		if work.User != expWork.user || work.Timeout != expWork.timeout || work.ScriptDigest != expWork.digest ||
			work.ScriptType != expWork.scriptType || work.Parameters["zone"] != expWork.zone ||
			work.Parameters["fixed"] != "steady" || work.Parameters["sid"] != "stack-new" {
			return nil, fmt.Errorf("dispatched work mismatch: got=%+v want=%+v", work, expWork)
		}
		f.calls.Add(1)
		return queueCommandFixture(ctx, tx, env, job, servers)
	}

	altContent := "#!/bin/sh\necho alt-script-v1\n"
	altSum := sha256.Sum256([]byte(altContent))
	altDigest := hex.EncodeToString(altSum[:])

	user2Content := "#!/bin/sh\necho runner2-script-v1\n"
	user2Sum := sha256.Sum256([]byte(user2Content))
	user2Digest := hex.EncodeToString(user2Sum[:])

	seed(t, f.db, `INSERT INTO ops_scripts(environment_id,id,script_name,type,file_id,sha256,script_status,execute_user,param_rules,registry_revision)
		VALUES
		('main','script-alt','alt','shell',$1,$2,'approved','runner','{"zone":"[a-z0-9-]+","fixed":"steady","sid":"[a-z0-9-]+"}'::jsonb,8),
		('main','script-runner2','runner2','shell',$3,$4,'approved','runner2','{"zone":"[a-z0-9-]+","fixed":"steady","sid":"[a-z0-9-]+"}'::jsonb,9)`,
		testkit.ScriptFile(t, f.db, "main", altContent), altDigest, testkit.ScriptFile(t, f.db, "main", user2Content), user2Digest)

	queuedCount := func() int {
		var n int
		if err := f.db.QueryRow(`SELECT (SELECT count(*) FROM ops_jobs WHERE requester='operator')+
			(SELECT count(*) FROM ops_job_targets WHERE id LIKE 'mtgt-%')+
			(SELECT count(*) FROM ops_job_logs)`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	finishJob := func(receipts []any) {
		for _, r := range receipts {
			tid := r.(map[string]any)["targetId"].(string)
			f.finishTarget(t, tid, "success", `{"success":true,"exitCode":0}`)
		}
	}

	view0 := f.read(t, newURL)
	bind0 := view0["commandBinding"].(string)

	// 1. Saving ONLY statusChecks via PUT /stack-ops WITHOUT passing command IDs rewrites row IDs and updated_at,
	//    but MUST keep commandBinding byte-for-byte identical while changing checkBinding.
	f.expect(t, "PUT", cfgURL, `{"commands":[{"commandName":"restart","scriptId":"script-demo","paramMappings":{"zone":"${envTag}","fixed":"steady","sid":"${stackId}"},"timeoutSeconds":60,"execUser":"runner"}],"statusChecks":[{"name":"A TCP","checkType":"tcp","timeoutSeconds":5,"config":{"host":"localhost","port":8123}}]}`, 200)
	viewChk1 := f.read(t, newURL)
	chkBind1 := viewChk1["checkBinding"].(string)
	if viewChk1["commandBinding"] != bind0 || chkBind1 == "" || chkBind1 == bind0 {
		t.Fatalf("statusChecks-only save must preserve commandBinding despite regenerated row ID/timestamp: before=%s after=%v chk=%s", bind0, viewChk1["commandBinding"], chkBind1)
	}
	f.expect(t, "PUT", cfgURL, `{"commands":[{"commandName":"restart","scriptId":"script-demo","paramMappings":{"zone":"${envTag}","fixed":"steady","sid":"${stackId}"},"timeoutSeconds":60,"execUser":"runner"}],"statusChecks":[{"name":"A TCP","checkType":"tcp","timeoutSeconds":10,"config":{"host":"localhost","port":8124}}]}`, 200)
	viewChk2 := f.read(t, newURL)
	if viewChk2["commandBinding"] != bind0 || viewChk2["checkBinding"] == chkBind1 {
		t.Fatalf("second statusChecks-only edit must change checkBinding only: cmdBefore=%s cmdAfter=%v chk1=%s chk2=%v", bind0, viewChk2["commandBinding"], chkBind1, viewChk2["checkBinding"])
	}

	// 2. Semantic replacement of the same command ("restart") on the SAME template version v1 via PUT /stack-ops:
	//    scriptId, execUser, paramMappings, timeoutSeconds, and sibling command list.
	//    Every change MUST alter commandBinding, reject stale expectedBinding with 409 + ZERO enqueued rows,
	//    and succeed with exact new parameters/script/account/timeout only after refreshing expectedBinding.
	semanticCases := []struct {
		name        string
		putBody     string
		wantDigest  string
		wantUser    string
		wantZone    string
		wantTimeout int
	}{
		{
			name:        "replace-scriptId",
			putBody:     `{"commands":[{"commandName":"restart","scriptId":"script-alt","paramMappings":{"zone":"${envTag}","fixed":"steady","sid":"${stackId}"},"timeoutSeconds":60,"execUser":"runner"}],"statusChecks":[]}`,
			wantDigest:  altDigest,
			wantUser:    "runner",
			wantZone:    "staging-1",
			wantTimeout: 60,
		},
		{
			name:        "change-execUser",
			putBody:     `{"commands":[{"commandName":"restart","scriptId":"script-runner2","paramMappings":{"zone":"${envTag}","fixed":"steady","sid":"${stackId}"},"timeoutSeconds":60,"execUser":"runner2"}],"statusChecks":[]}`,
			wantDigest:  user2Digest,
			wantUser:    "runner2",
			wantZone:    "staging-1",
			wantTimeout: 60,
		},
		{
			name:        "change-paramMappings",
			putBody:     `{"commands":[{"commandName":"restart","scriptId":"script-runner2","paramMappings":{"zone":"fixed-zone-2","fixed":"steady","sid":"${stackId}"},"timeoutSeconds":60,"execUser":"runner2"}],"statusChecks":[]}`,
			wantDigest:  user2Digest,
			wantUser:    "runner2",
			wantZone:    "fixed-zone-2",
			wantTimeout: 60,
		},
		{
			name:        "change-timeoutSeconds",
			putBody:     `{"commands":[{"commandName":"restart","scriptId":"script-runner2","paramMappings":{"zone":"fixed-zone-2","fixed":"steady","sid":"${stackId}"},"timeoutSeconds":120,"execUser":"runner2"}],"statusChecks":[]}`,
			wantDigest:  user2Digest,
			wantUser:    "runner2",
			wantZone:    "fixed-zone-2",
			wantTimeout: 120,
		},
		{
			name:        "add-sibling-command",
			putBody:     `{"commands":[{"commandName":"restart","scriptId":"script-runner2","paramMappings":{"zone":"fixed-zone-2","fixed":"steady","sid":"${stackId}"},"timeoutSeconds":120,"execUser":"runner2"},{"commandName":"reload","scriptId":"script-alt","paramMappings":{"zone":"${envTag}","fixed":"steady","sid":"${stackId}"},"timeoutSeconds":45,"execUser":"runner"}],"statusChecks":[]}`,
			wantDigest:  user2Digest,
			wantUser:    "runner2",
			wantZone:    "fixed-zone-2",
			wantTimeout: 120,
		},
	}

	prevBind := bind0
	for _, tc := range semanticCases {
		t.Run(tc.name, func(t *testing.T) {
			f.expect(t, "PUT", cfgURL, tc.putBody, 200)
			curBind := f.read(t, newURL)["commandBinding"].(string)
			if len(curBind) != 64 || curBind == prevBind {
				t.Fatalf("%s: commandBinding did not change after drift: prev=%s cur=%s", tc.name, prevBind, curBind)
			}
			beforeRows := queuedCount()
			beforeCalls := f.calls.Load()
			// Stale confirmation MUST fail 409 with zero enqueued rows.
			f.expect(t, "POST", runURL, fmt.Sprintf(`{"expectedBinding":%q}`, prevBind), 409)
			if queuedCount() != beforeRows || f.calls.Load() != beforeCalls {
				t.Fatalf("%s: stale expectedBinding enqueued rows or dispatched", tc.name)
			}
			// Refreshed binding succeeds and persists exact new script digest, execUser, mapping, and timeout.
			expWork.user = tc.wantUser
			expWork.zone = tc.wantZone
			expWork.digest = tc.wantDigest
			expWork.scriptType = "shell"
			expWork.timeout = tc.wantTimeout
			ack := f.expect(t, "POST", runURL, fmt.Sprintf(`{"expectedBinding":%q}`, curBind), 200)
			jobID := ack["jobId"].(string)
			var gotDigest, gotUser, gotZone string
			var gotTimeout int
			if err := f.db.QueryRow(`SELECT j.digest, j.parameters->>'user', j.parameters#>>'{parameters,zone}', (j.parameters->>'timeout')::int
				FROM ops_jobs j WHERE j.id=$1`, jobID).
				Scan(&gotDigest, &gotUser, &gotZone, &gotTimeout); err != nil {
				t.Fatal(err)
			}
			if gotDigest != tc.wantDigest || gotUser != tc.wantUser || gotZone != tc.wantZone || gotTimeout != tc.wantTimeout {
				t.Fatalf("%s persisted mismatch: digest=%s user=%s zone=%s timeout=%d", tc.name, gotDigest, gotUser, gotZone, gotTimeout)
			}
			finishJob(ack["receipts"].([]any))
			if jv := f.read(t, jobsURL+jobID); jv["status"] != "success" {
				t.Fatalf("%s job readback unexpected: %+v", tc.name, jv)
			}
			prevBind = curBind
		})
	}

	// 3. Direct ops_scripts registration drift on the same scriptId (WITHOUT touching deploy_template_stack_commands):
	//    content+sha256+registry_revision, type, execute_user, param_rules, and script revocation.
	v2Content := "#!/bin/sh\necho runner2-script-v2\n"
	v2Sum := sha256.Sum256([]byte(v2Content))
	v2Digest := hex.EncodeToString(v2Sum[:])
	seed(t, f.db, `UPDATE ops_scripts SET file_id=$1, sha256=$2, registry_revision=10 WHERE id='script-runner2'`, testkit.ScriptFile(t, f.db, "main", v2Content), v2Digest)
	bindAfterScriptV2 := f.read(t, newURL)["commandBinding"].(string)
	if bindAfterScriptV2 == prevBind {
		t.Fatal("commandBinding did not change after ops_scripts content/revision update")
	}
	beforeRows := queuedCount()
	f.expect(t, "POST", runURL, fmt.Sprintf(`{"expectedBinding":%q}`, prevBind), 409)
	if queuedCount() != beforeRows {
		t.Fatal("stale binding after script update enqueued rows")
	}
	expWork.user = "runner2"
	expWork.zone = "fixed-zone-2"
	expWork.digest = v2Digest
	expWork.scriptType = "shell"
	expWork.timeout = 120
	ackV2 := f.expect(t, "POST", runURL, fmt.Sprintf(`{"expectedBinding":%q}`, bindAfterScriptV2), 200)
	var dispatchedDigest string
	if err := f.db.QueryRow(`SELECT digest FROM ops_jobs WHERE id=$1`, ackV2["jobId"].(string)).Scan(&dispatchedDigest); err != nil || dispatchedDigest != v2Digest {
		t.Fatalf("expected updated script digest %s, got %s err=%v", v2Digest, dispatchedDigest, err)
	}
	finishJob(ackV2["receipts"].([]any))
	prevBind = bindAfterScriptV2

	// Changing script type / param_rules / execute_user / revoking script each change commandBinding -> old binding 409.
	for _, scriptDrift := range []struct {
		name      string
		sql       string
		afterCode int
	}{
		{"script-type-drift", `UPDATE ops_scripts SET type='python', registry_revision=11 WHERE id='script-runner2'`, 200},
		{"script-param-rules-drift", `UPDATE ops_scripts SET param_rules='{"zone":"only-new","fixed":"steady","sid":"[a-z0-9-]+"}'::jsonb, registry_revision=12 WHERE id='script-runner2'`, 422},
		{"script-exec-user-drift", `UPDATE ops_scripts SET execute_user='runner3', registry_revision=13 WHERE id='script-runner2'`, 422},
		{"script-revoked", `UPDATE ops_scripts SET script_status='revoked', registry_revision=14 WHERE id='script-runner2'`, 422},
	} {
		t.Run(scriptDrift.name, func(t *testing.T) {
			seed(t, f.db, scriptDrift.sql)
			driftedBind := f.read(t, newURL)["commandBinding"].(string)
			if driftedBind == prevBind {
				t.Fatalf("%s: commandBinding did not change", scriptDrift.name)
			}
			rowsBefore := queuedCount()
			f.expect(t, "POST", runURL, fmt.Sprintf(`{"expectedBinding":%q}`, prevBind), 409)
			if queuedCount() != rowsBefore {
				t.Fatalf("%s: stale binding enqueued rows", scriptDrift.name)
			}
			if scriptDrift.afterCode == 200 {
				expWork.scriptType = "python"
			}
			resp := f.expect(t, "POST", runURL, fmt.Sprintf(`{"expectedBinding":%q}`, driftedBind), scriptDrift.afterCode)
			if scriptDrift.afterCode == 200 {
				finishJob(resp["receipts"].([]any))
			} else if queuedCount() != rowsBefore {
				t.Fatalf("%s: rejected refreshed run enqueued rows", scriptDrift.name)
			}
			prevBind = driftedBind
		})
	}

	// Restore valid state on script-runner2 for concurrency tests.
	seed(t, f.db, `UPDATE ops_scripts SET type='shell', script_status='approved', execute_user='runner2',
		param_rules='{"zone":"[a-z0-9-]+","fixed":"steady","sid":"[a-z0-9-]+"}'::jsonb, registry_revision=15 WHERE id='script-runner2'`)
	concBind1 := f.read(t, newURL)["commandBinding"].(string)

	// 4. Concurrency consistency A: SaveTemplateStackOpsTx holds LockModelWrites while POST /run waits on lock;
	//    once SaveTemplateStackOpsTx commits a replacement for "restart", the waiting POST /run MUST reject 409 with zero queued rows.
	waitForWaitingAdvisorLock := func() {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			var waiting int
			if err := f.db.QueryRow(`SELECT count(*) FROM pg_locks WHERE locktype='advisory' AND NOT granted`).Scan(&waiting); err == nil && waiting > 0 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("timed out waiting for POST /run to block on advisory lock")
	}

	revision := f.read(t, cfgURL)["revision"].(string)
	tx1, err := f.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stack.SaveTemplateStackOpsTx(t.Context(), tx1, "main", "admin", contract.StackOpsConfig{Revision: revision, TemplateID: "tpl-demo", TemplateVersion: "v1", Commands: []contract.StackOpsCommand{{
		CommandName:    "restart",
		ScriptID:       "script-alt",
		ParamMappings:  map[string]string{"zone": "${envTag}", "fixed": "steady", "sid": "${stackId}"},
		TimeoutSeconds: 60,
	}}}); err != nil {
		_ = tx1.Rollback()
		t.Fatal(err)
	}
	rowsBeforeConc1 := queuedCount()
	callsBeforeConc1 := f.calls.Load()
	done1 := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done1 <- f.send("POST", runURL, fmt.Sprintf(`{"expectedBinding":%q}`, concBind1))
	}()
	waitForWaitingAdvisorLock()
	if err := tx1.Commit(); err != nil {
		t.Fatal(err)
	}
	rec1 := <-done1
	if rec1.Code != 409 || queuedCount() != rowsBeforeConc1 || f.calls.Load() != callsBeforeConc1 {
		t.Fatalf("concurrent SaveTemplateStackOpsTx drift must reject waiting POST /run with 409 and zero enqueue: code=%d body=%s", rec1.Code, rec1.Body.String())
	}

	// 5. Concurrency consistency B: concurrent ops_scripts update holds basic-script advisory lock while POST /run waits;
	//    once script update commits, waiting POST /run with pre-update expectedBinding MUST reject 409 with zero queued rows,
	//    and refreshed expectedBinding succeeds with the new script digest.
	concBind2 := f.read(t, newURL)["commandBinding"].(string)
	altV2Content := "#!/bin/sh\necho alt-script-v2-concurrent\n"
	altV2Sum := sha256.Sum256([]byte(altV2Content))
	altV2Digest := hex.EncodeToString(altV2Sum[:])

	altV2File := testkit.ScriptFile(t, f.db, "main", altV2Content)
	tx2, err := f.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.LockScripts(t.Context(), tx2, "main", false); err != nil {
		_ = tx2.Rollback()
		t.Fatal(err)
	}
	if _, err := tx2.ExecContext(t.Context(), `UPDATE ops_scripts SET file_id=$1, sha256=$2, registry_revision=16 WHERE id='script-alt'`, altV2File, altV2Digest); err != nil {
		_ = tx2.Rollback()
		t.Fatal(err)
	}
	rowsBeforeConc2 := queuedCount()
	callsBeforeConc2 := f.calls.Load()
	done2 := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		done2 <- f.send("POST", runURL, fmt.Sprintf(`{"expectedBinding":%q}`, concBind2))
	}()
	waitForWaitingAdvisorLock()
	if err := tx2.Commit(); err != nil {
		t.Fatal(err)
	}
	rec2 := <-done2
	if rec2.Code != 409 || queuedCount() != rowsBeforeConc2 || f.calls.Load() != callsBeforeConc2 {
		t.Fatalf("concurrent script update must reject waiting POST /run with 409 and zero enqueue: code=%d body=%s", rec2.Code, rec2.Body.String())
	}
	concBind3 := f.read(t, newURL)["commandBinding"].(string)
	if concBind3 == concBind2 {
		t.Fatal("commandBinding did not change after concurrent script update")
	}
	expWork.user = "runner"
	expWork.zone = "staging-1"
	expWork.digest = altV2Digest
	expWork.scriptType = "shell"
	expWork.timeout = 60
	ackConc := f.expect(t, "POST", runURL, fmt.Sprintf(`{"expectedBinding":%q}`, concBind3), 200)
	var concDigest string
	if err := f.db.QueryRow(`SELECT digest FROM ops_jobs WHERE id=$1`, ackConc["jobId"].(string)).Scan(&concDigest); err != nil || concDigest != altV2Digest {
		t.Fatalf("expected post-concurrent digest %s, got %s err=%v", altV2Digest, concDigest, err)
	}
	finishJob(ackConc["receipts"].([]any))
}

func TestStackCommandMappingContractPostgres(t *testing.T) {
	f := commandFixture(t, 60)
	const good = `{"commands":[{"commandName":"restart","scriptId":"script-demo","paramMappings":{"zone":"${envTag}","fixed":"steady","sid":"${stackId}"}}],"statusChecks":[]}`
	f.expect(t, "PUT", cfgURL, good, 200)
	seed(t, f.db, `UPDATE ops_scripts SET script_name='renamed' WHERE id='script-demo'`)
	for _, invalid := range []string{`${hostName}`, `${hostIp}`, `${nodes}`, `${secretKey}`, `${unknown}`, `prefix-${envTag}`, `${envTag}${stackId}`, `${}`, `${envTag`} {
		bad := strings.Replace(good, `${envTag}`, invalid, 1)
		if code := f.send("PUT", cfgURL, bad).Code; code != 422 {
			t.Errorf("unsupported parameter source accepted: %s (%d)", invalid, code)
		}
	}
	for _, wrong := range []string{"missing", ""} {
		path := strings.Replace(cfgURL, "version=v1", "version="+wrong, 1)
		if code := f.send("PUT", path, good).Code; code < 400 || code >= 500 {
			t.Errorf("saved command without an active version: %q (%d)", wrong, code)
		}
	}
	commands := f.read(t, cfgURL)["commands"].([]any)
	item := commands[0].(map[string]any)
	if item["scriptName"] != "renamed" || item["paramMappings"].(map[string]any)["zone"] != `${envTag}` {
		t.Fatal("rejected write changed configuration or read stale registration name")
	}
	var staleColumn bool
	if err := f.db.QueryRow(`SELECT EXISTS(SELECT FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='deploy_template_stack_commands' AND column_name='script_name')`).Scan(&staleColumn); err != nil || staleColumn {
		t.Error("command duplicates the script registration name", err)
	}
}

func TestStackOperationAuditRollbackPostgres(t *testing.T) {
	// Suppress a signed audit insert without raising a database exception.
	// The configuration, queue and status check must all remain retryable.
	const stop = `CREATE FUNCTION suppress_stack_event() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN RETURN NULL; END $$;
 CREATE TRIGGER stop_stack_event BEFORE INSERT ON audit_env_events
 FOR EACH ROW WHEN (NEW.action LIKE 'deploy.%') EXECUTE FUNCTION suppress_stack_event()`
	const resume = "DROP TRIGGER stop_stack_event ON audit_env_events"
	t.Run("inventory write", func(t *testing.T) {
		f := commandFixture(t, 60)
		f.svc.RecordCommandTx = func(ctx context.Context, tx *sql.Tx, b *stack.OpsBinding, job, cmd, actor string) error {
			var queued bool
			if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM ops_jobs WHERE id=$1)", job).Scan(&queued); err != nil || !queued {
				t.Fatal("not in queue transaction", err)
			}
			return fmt.Errorf("inventory unavailable")
		}
		binding := f.read(t, newURL)["commandBinding"].(string)
		f.expect(t, "POST", runURL, fmt.Sprintf(`{"expectedBinding":%q}`, binding), 500)
		var jobs int
		if err := f.db.QueryRow("SELECT count(*) FROM ops_jobs WHERE requester='operator'").Scan(&jobs); err != nil || jobs != 0 {
			t.Fatal("untracked job committed", jobs, err)
		}
	})
	t.Run("config and queue", func(t *testing.T) {
		f := commandFixture(t, 60)
		binding := f.read(t, newURL)["commandBinding"].(string)
		run := fmt.Sprintf(`{"expectedBinding":%q}`, binding)
		seed(t, f.db, stop)
		f.expect(t, "PUT", cfgURL, `{"commands":[],"statusChecks":[]}`, 500)
		if f.read(t, newURL)["commandBinding"] != binding {
			t.Fatal("unaudited configuration saved")
		}
		f.expect(t, "POST", runURL, run, 500)
		var jobs int
		if err := f.db.QueryRow("SELECT count(*) FROM ops_jobs WHERE requester='operator'").Scan(&jobs); err != nil || jobs != 0 {
			t.Fatal("unaudited job committed", jobs, err)
		}
		seed(t, f.db, resume)
		f.expect(t, "POST", runURL, run, 200)
		var events int
		if err := f.db.QueryRow("SELECT count(*) FROM audit_env_events WHERE action IN ('deploy.template.stack_ops.save','deploy.stack.command.run') AND actor_id='operator'").Scan(&events); err != nil || events != 2 {
			t.Fatal("wrong number of committed operations", events, err)
		}
	})
	t.Run("check", func(t *testing.T) {
		f := setup(t)
		f.save(t)
		body := request(f.read(t, newURL))
		seed(t, f.db, stop)
		f.expect(t, "POST", newURL+checkSuffix, body, 500)
		if f.calls.Load() != 0 {
			t.Fatal("unaudited checks started")
		}
		seed(t, f.db, resume)
		f.expect(t, "POST", newURL+checkSuffix, body, 200)
		if f.calls.Load() != 4 {
			t.Fatal("check retry did not run once")
		}
	})
}
