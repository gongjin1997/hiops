package hostaction

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"hiops/internal/agentproto"
	"hiops/internal/execution"
	"hiops/internal/execution/hoststep"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

// Prefix is written by the server in the same transaction as the kernel
// attempt. A user-provided step name never selects a transport or projection.
const Prefix = "deploy-host-v1/"

var errQueue = errors.New("主机操作的执行登记或目标核对失败")

type binding struct {
	Run, Step, Target, Host, Attempt, Job, Task, TransportID string
}

func (b binding) fingerprint(p hoststep.Plan) string {
	data, _ := json.Marshal([]any{b, p})
	return Prefix + store.TokenDigest(string(data))
}

type version struct{ Key, TemplateID, TemplateVersion, TemplateRevision string }

func (p version) matches(plan hoststep.Plan) bool {
	return p.Key == plan.Member && p.TemplateID == plan.Template && p.TemplateVersion == plan.Version && p.TemplateRevision == plan.TemplateRevision
}

func matchesVersion(source string, raw []byte, p hoststep.Plan) bool {
	var input struct {
		version
		RunGroupID string
		Members    []version
	}
	if json.Unmarshal(raw, &input) != nil || source == "" {
		return false
	}
	if p.Member == "" {
		return source == p.Template && input.RunGroupID == "" && input.version.matches(p)
	}
	if input.RunGroupID != source || !strings.HasPrefix(p.Step, p.Member+":") {
		return false
	}
	count := 0
	for _, m := range input.Members {
		if m.Key == p.Member {
			if !m.matches(p) {
				return false
			}
			count++
		}
	}
	return count == 1
}

func one(ctx context.Context, tx *sql.Tx, q string, args ...any) bool {
	res, err := tx.ExecContext(ctx, q, args...)
	if err != nil {
		return false
	}
	n, err := res.RowsAffected()
	return err == nil && n == 1
}

// Dispatch only queues a signed digest. Never copy compiled text, a password
// or the admission envelope into ops_jobs or a transport argument. The
// credential stays encrypted on the original step until authenticated claim.
func Dispatch(ctx context.Context, db *sql.DB, app, kind string, r execution.DispatchRequest) (execution.DispatchResult, error) {
	fail := execution.DispatchResult{Done: true, Status: execution.StatusFailed, Message: errQueue.Error()}
	p, err := hoststep.Read(r.StepInput, kind)
	if err != nil || p.Env != r.EnvID || p.App != app || p.Actor != r.Actor || p.Step != r.StepKey || r.TargetKind != execution.TargetHost || p.Nodes[r.TargetKey] == "" || r.IdempotencyKey == "" {
		return fail, nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fail, nil
	}
	defer tx.Rollback()
	if execution.LockRunTx(ctx, tx, p.Env, r.RunID) != nil {
		return fail, nil
	}
	var source string
	var input []byte
	err = tx.QueryRowContext(ctx, `SELECT r.source_ref,r.inputs_json FROM exec_targets t
 JOIN exec_runs r ON r.id=t.run_id JOIN exec_steps s ON s.run_id=r.id AND s.id=t.step_id
 JOIN exec_attempts a ON a.run_id=r.id AND a.step_id=s.id AND a.target_id=t.id AND a.attempt_no=t.attempt_count
 WHERE t.id=$1 AND t.run_id=$2 AND t.step_id=$3 AND t.target_key=$4 AND t.target_kind='host'
 AND t.attempt_count=$5 AND a.idempotency_key=$6 AND t.external_ref='' AND a.external_ref=''
 AND r.kind='template' AND r.env_id=$7 AND r.actor=$8 AND s.step_key=$9 AND s.executor_type=$10 AND s.input_json=$11::jsonb
 AND r.status='running' AND s.status='running' AND t.status='running' AND a.status='running'
 AND (r.deadline IS NULL OR r.deadline>clock_timestamp()) AND (t.deadline IS NULL OR t.deadline>clock_timestamp())
 FOR UPDATE OF t,a`, r.TargetID, r.RunID, r.StepID, r.TargetKey, r.AttemptNo, r.IdempotencyKey, p.Env, p.Actor, p.Step, kind, string(r.StepInput)).Scan(&source, &input)
	if err != nil || !matchesVersion(source, input, p) || authorize(ctx, tx, p) != nil {
		return fail, nil
	}
	if _, err = registration(ctx, tx, &p, false); err != nil {
		return fail, nil
	}
	targets, err := resolve(ctx, tx, &p, []string{r.TargetKey}, false)
	if err != nil {
		return fail, nil
	}
	n := targets[0]
	b := binding{r.RunID, r.StepID, r.TargetID, r.TargetKey, r.IdempotencyKey, store.UID(), store.UID(), store.UID()}
	fp := b.fingerprint(p)
	params, _ := json.Marshal(agentproto.OperationWork{User: p.User, Timeout: p.Timeout, ScriptType: "shell", ScriptDigest: p.Digest})
	if !one(ctx, tx, `INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,four_name,created_by,last_updated_by,created_date,last_updated_date,start_time)
 VALUES($1,$2,$3,'runscript','running','{}',$4,1,$5,'execution-kernel','execution-kernel',clock_timestamp(),clock_timestamp(),clock_timestamp())`, b.Job, "kernel:"+kind, p.App, p.Timeout, b.Run) ||
		!one(ctx, tx, `INSERT INTO ops_basic_jobs(job,kind,parameters,requester,request_key,fingerprint,deadline)
 VALUES($1,'runscript',$2,'execution-kernel',$3,$4,clock_timestamp()+make_interval(secs=>$5))`, b.Job, string(params), Prefix+b.Attempt, fp, p.Timeout+30) ||
		!one(ctx, tx, `INSERT INTO ops_tasks(id,job_oid,status,task_type,order_by_task,timeout_second,created_date)
 VALUES($1,$2,'new','runscript',1,$3,clock_timestamp())`, b.Task, b.Job, p.Timeout) ||
		!one(ctx, tx, `INSERT INTO ops_task_hosts(task_oid,host_name) VALUES($1,$2)`, b.Task, b.Host) ||
		!one(ctx, tx, `INSERT INTO ops_basic_targets(id,job,task,node_id,node_name,address,environment,credential_hash,ordinal,status,transport)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,1,'queued','agent')`, b.TransportID, b.Job, b.Task, n.NodeID, b.Host, n.Address, n.NodeEnvironment, n.CredentialHash) ||
		!one(ctx, tx, `UPDATE exec_targets SET external_ref=$1 WHERE id=$2 AND external_ref=''`, fp, b.Target) ||
		!one(ctx, tx, `UPDATE exec_attempts SET external_ref=$1 WHERE target_id=$2 AND attempt_no=$3 AND external_ref=''`, fp, b.Target, r.AttemptNo) {
		return fail, nil
	}
	if tx.Commit() != nil {
		return execution.DispatchResult{}, errQueue
	}
	return execution.DispatchResult{Status: execution.StatusRunning, ExternalRef: fp, Message: "主机操作已排队，等待节点回执"}, nil
}

// The claim and query paths share an exact join through the active attempt.
// A substituted reference, target, task, host, run or revision cannot match.
const boundJob = ` FROM ops_basic_jobs j JOIN ops_basic_targets b ON b.job=j.job
 JOIN ops_jobs o ON o.job_oid=j.job AND o.appid=$2 AND o.job_group='runscript'
 JOIN ops_tasks k ON k.id=b.task AND k.job_oid=o.job_oid AND k.task_type='runscript'
 JOIN exec_runs r ON r.id=o.four_name AND r.kind='template' AND r.env_id=$1
 JOIN exec_steps s ON s.run_id=r.id
 JOIN exec_targets t ON t.run_id=r.id AND t.step_id=s.id AND t.external_ref=j.fingerprint
 JOIN exec_attempts a ON a.target_id=t.id AND a.step_id=s.id AND a.run_id=r.id AND a.attempt_no=t.attempt_count AND a.external_ref=t.external_ref
 WHERE j.fingerprint=$3 AND j.requester='execution-kernel' AND j.kind='runscript'
 AND j.parameters->>'scriptDigest'=s.input_json->>'Digest' AND j.parameters->>'user'=s.input_json->>'User'
 AND j.parameters->>'scriptType'='shell' AND j.parameters->>'timeout'=s.input_json->>'Timeout'
 AND j.request_key=$4||a.idempotency_key AND b.node_name=t.target_key AND t.target_kind='host'
 AND b.transport='agent' AND b.ordinal=1
 AND NOT EXISTS(SELECT 1 FROM ops_basic_targets x WHERE x.job=j.job AND x.id<>b.id)`

// Claim is called only after BasicAgentTx has authenticated the exact node
// and the queue has locked its pending job. Rebuild work from the kernel.
func Claim(ctx context.Context, tx *sql.Tx, key, env, app, node, host, id, job, fp string) (agentproto.OperationWork, bool) {
	var b binding
	var input, raw []byte
	var kind, source, actor, step string
	err := tx.QueryRowContext(ctx, `SELECT r.id,s.id,t.id,t.target_key,a.idempotency_key,j.job,b.task,b.id,
 r.source_ref,r.inputs_json,r.actor,s.step_key,s.executor_type,s.input_json`+boundJob+`
 AND b.id=$5 AND b.job=$6 AND b.node_id=$7 AND b.node_name=$8 AND b.status='queued'
 AND r.status='running' AND s.status='running' AND t.status='running' AND a.status='running'
 AND (r.deadline IS NULL OR r.deadline>clock_timestamp()) AND (t.deadline IS NULL OR t.deadline>clock_timestamp())
 AND j.deadline>clock_timestamp() FOR SHARE OF r,s,t,a NOWAIT`, env, app, fp, Prefix, id, job, node, host).Scan(&b.Run, &b.Step, &b.Target, &b.Host, &b.Attempt, &b.Job, &b.Task, &b.TransportID, &source, &input, &actor, &step, &kind, &raw)
	var no agentproto.OperationWork
	if err != nil {
		return no, false
	}
	p, err := hoststep.Read(raw, kind)
	if err != nil || p.Env != env || p.App != app || p.Actor != actor || p.Step != step || fp != b.fingerprint(p) || !matchesVersion(source, input, p) || authorize(ctx, tx, p) != nil {
		return no, false
	}
	re, err := registration(ctx, tx, &p, false)
	if err != nil {
		return no, false
	}
	nodes, err := resolve(ctx, tx, &p, []string{host}, false)
	if err != nil || nodes[0].NodeID != node {
		return no, false
	}
	work := agentproto.OperationWork{User: p.User, ScriptType: "shell", ScriptDigest: p.Digest, Timeout: p.Timeout}
	if len(p.Password) > 0 {
		pass, err := keyring.OpenCredential(key, p.CredentialOwner, p.Password)
		if err != nil || !ValidPassword(pass) || re == nil || !re.MatchString(pass) {
			return no, false
		}
		work.Parameters = map[string]string{passwordParam: pass}
	}
	return work, true
}

func Query(ctx context.Context, db *sql.DB, app, kind string, r execution.QueryRequest) (execution.QueryResult, error) {
	fail := execution.QueryResult{Done: true, Status: execution.StatusFailed, Message: "无法核对原主机操作回执"}
	p, err := hoststep.Read(r.StepInput, kind)
	if err != nil || p.Env != r.EnvID || p.App != app || p.Actor != r.Actor || p.Step != r.StepKey || r.TargetKind != execution.TargetHost || !strings.HasPrefix(r.ExternalRef, Prefix) {
		return fail, nil
	}
	b := binding{Run: r.RunID, Step: r.StepID, Target: r.TargetID, Host: r.TargetKey}
	var state, source, node, zone, tokenHash, address string
	var input, receipt []byte
	var finished bool
	err = db.QueryRowContext(ctx, `SELECT a.idempotency_key,j.job,b.task,b.id,b.status,b.receipt,b.finished_at IS NOT NULL AND coalesce(b.lease_hash,'')<>'',r.source_ref,r.inputs_json,b.node_id,b.environment,b.credential_hash,b.address`+boundJob+`
 AND r.id=$5 AND s.id=$6 AND t.id=$7 AND t.target_key=$8 AND s.executor_type=$9
 AND s.input_json=$10::jsonb AND r.actor=$11 AND s.step_key=$12`, p.Env, app, r.ExternalRef, Prefix, b.Run, b.Step, b.Target, b.Host, kind, string(r.StepInput), p.Actor, p.Step).Scan(&b.Attempt, &b.Job, &b.Task, &b.TransportID, &state, &receipt, &finished, &source, &input, &node, &zone, &tokenHash, &address)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return execution.QueryResult{}, errQueue
	}
	if err != nil || p.Nodes[b.Host] != nodeStamp(node, zone, tokenHash, b.Host, address) || b.fingerprint(p) != r.ExternalRef || !matchesVersion(source, input, p) {
		return fail, nil
	}
	switch state {
	case "queued", "running":
		return execution.QueryResult{Status: execution.StatusRunning, Message: "等待主机操作回执"}, nil
	case "canceled":
		return execution.QueryResult{Done: true, Status: execution.StatusCancelled, Message: "主机操作已取消"}, nil
	case "fail":
		msg := hostActionFailedMessage
		var result agentproto.OperationResult
		if finished && json.Unmarshal(receipt, &result) == nil && !result.Success && !result.Canceled && result.Equal(Project(result)) && result.Message != "" {
			msg = result.Message
		}
		return execution.QueryResult{Done: true, Status: execution.StatusFailed, Message: msg}, nil
	case "success":
		var result agentproto.OperationResult
		if finished && json.Unmarshal(receipt, &result) == nil && result.Success && !result.Canceled && result.Equal(Project(result)) {
			return execution.QueryResult{Done: true, Status: execution.StatusSucceeded, Message: hostActionDoneMessage}, nil
		}
	}
	return fail, nil
}

func Cancel(ctx context.Context, db *sql.DB, app string, r execution.CancelRequest) error {
	if !strings.HasPrefix(r.ExternalRef, Prefix) {
		return errQueue
	}
	_, err := db.ExecContext(ctx, `UPDATE ops_basic_targets SET
 status=CASE WHEN status='queued' THEN 'canceled' ELSE status END,
 finished_at=CASE WHEN status='queued' THEN clock_timestamp() ELSE finished_at END,
 cancel_requested_at=coalesce(cancel_requested_at,clock_timestamp())
 WHERE status IN ('queued','running') AND id IN (SELECT b.id`+boundJob+` AND r.id=$5 AND s.id=$6 AND t.id=$7 AND t.target_key=$8)`, r.EnvID, app, r.ExternalRef, Prefix, r.RunID, r.StepID, r.TargetID, r.TargetKey)
	if err != nil {
		return errQueue
	}
	return nil
}

const (
	hostActionDoneMessage              = "主机操作已完成"
	hostActionCanceledMessage          = "主机操作已取消"
	hostActionFailedMessage            = "主机操作失败"
	hostActionMissingPythonMessage     = "主机操作失败：目标节点受限环境（PATH=/usr/bin:/bin）缺少 python3，请确认 /usr/bin/python3 可用"
	hostActionMissingAccountCmdMessage = "主机操作失败：目标节点缺少所需的系统账号管理工具，请确认 /usr/sbin 或 /sbin 下对应工具可用"
)

func isMissingRestrictedPython(msg string) bool {
	if msg == hostActionMissingPythonMessage || strings.Contains(msg, "缺少 /usr/bin/python3") {
		return true
	}
	lower := strings.ToLower(msg)
	return strings.Contains(lower, "python3: not found") ||
		strings.Contains(lower, "python3: command not found") ||
		strings.Contains(lower, "python3: no such file or directory") ||
		strings.Contains(lower, "\"/usr/bin/python3\": no such file or directory") ||
		strings.Contains(lower, "/usr/bin/python3: not found")
}

func isMissingAccountCommand(msg string) bool {
	if msg == hostActionMissingAccountCmdMessage {
		return true
	}
	for _, cmd := range []string{"groupadd", "groupdel", "useradd", "userdel", "usermod", "chpasswd"} {
		if strings.Contains(msg, "missing required account command: "+cmd) {
			return true
		}
	}
	return false
}

func Project(out agentproto.OperationResult) agentproto.OperationResult {
	switch {
	case out.Success && !out.Canceled:
		return agentproto.OperationResult{Success: true, Message: hostActionDoneMessage}
	case out.Canceled && !out.Success:
		return agentproto.OperationResult{Canceled: true, Message: hostActionCanceledMessage}
	case isMissingRestrictedPython(out.Message):
		return agentproto.OperationResult{Message: hostActionMissingPythonMessage}
	case isMissingAccountCommand(out.Message):
		return agentproto.OperationResult{Message: hostActionMissingAccountCmdMessage}
	default:
		return agentproto.OperationResult{Message: hostActionFailedMessage}
	}
}
