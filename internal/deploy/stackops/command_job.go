package stackops

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
	"hiops/internal/exec"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

// StackCommandJob is a projection for one server-selected stack member.
// Ordinary runscript receipts do not carry a typed exit code or safe stdout.
type StackCommandJob struct {
	JobID           string `json:"jobId"`
	StackID         string `json:"stackId"`
	TemplateID      string `json:"templateId"`
	TemplateVersion string `json:"templateVersion"`
	CommandID       string `json:"commandId"`
	CommandName     string `json:"commandName"`
	TargetID        string `json:"targetId"`
	HostName        string `json:"hostName"`
	Channel         string `json:"channel"`
	Status          string `json:"status"`
	FinishedAt      string `json:"finishedAt,omitempty"`
}

func (s *Service) getStackCommandJob(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	ctx := r.Context()
	job, name := r.PathValue("jobId"), r.PathValue("commandName")
	if len(job) != 32 || name == "" || name != strings.TrimSpace(name) || strings.Trim(job, "0123456789abcdef") != "" {
		httpx.Fail(w, 400, "命令名称或作业编号无效")
		return
	}
	env, cleanup, err := s.OpenEnvScope(ctx, r.PathValue("project"))
	if err != nil {
		statusError(w, err)
		return
	}
	defer cleanup()
	tx, err := env.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		statusError(w, err)
		return
	}
	defer tx.Rollback()
	scope := s.scope(r, env.AppID, actor.ID, "")
	if err = scope.Authorize(ctx, tx, false); err != nil {
		statusError(w, err)
		return
	}
	d, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: actor.ID, EnvID: scope.Env, ScopeType: perm.ScopeEnvironment, Permission: perm.PermOpsRecordRead})
	if err != nil {
		statusError(w, err)
		return
	}
	if !d.Allowed {
		statusError(w, stack.ErrCheckDenied)
		return
	}
	b, err := scope.Read(ctx, tx, false)
	if err != nil {
		statusError(w, err)
		return
	}
	cmd := stackCommand(b, name)
	if cmd == nil {
		commandReadError(w, sql.ErrNoRows)
		return
	}
	jobView, fp, expected, err := readCommandJob(ctx, tx, b, *cmd, job, "")
	if err != nil {
		commandReadError(w, err)
		return
	}
	if fp != expected {
		commandReadError(w, sql.ErrNoRows)
		return
	}
	httpx.WriteJSON(w, 200, jobView)
}

func commandReadError(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, 404, "堆栈命令作业不存在或不可访问")
		return
	}
	httpx.InternalError(w, err)
}

func stackCommand(b *stack.OpsBinding, name string) *contract.StackOpsCommand {
	if !b.Legacy || b.Config.TemplateVersion == "" || b.Config.TemplateID == "" {
		return nil
	}
	for key, want := range map[string]string{"id": b.ID, "templateId": b.Config.TemplateID, "templateVersion": b.Config.TemplateVersion} {
		if v := b.Doc[key]; v != nil && v != "" && v != want {
			return nil
		}
	}
	for i := range b.Config.Commands {
		c := &b.Config.Commands[i]
		if c.CommandName == name && c.ID != "" {
			return c
		}
	}
	return nil
}

// Both the admission and the read path use the same ownership proof. Include
// immutable transport identity and configuration, never mutable job status.
// Only a digest of private input leaves PostgreSQL.
const commandJobSQL = `SELECT j.fingerprint,t.id,t.node_name,t.transport,t.status,t.finished_at,j.deadline<=clock_timestamp(),
 CASE t.status
  WHEN 'success' THEN coalesce(t.receipt->'success'='true'::jsonb AND NOT coalesce(t.receipt->'canceled'='true'::jsonb,false),false)
  WHEN 'fail' THEN coalesce(t.receipt->'success'='false'::jsonb AND NOT coalesce(t.receipt->'canceled'='true'::jsonb,false),false)
  WHEN 'canceled' THEN coalesce(t.receipt->'canceled'='true'::jsonb AND t.receipt->'success'='false'::jsonb,false)
  ELSE false END,
 encode(sha256(convert_to(jsonb_build_array(j.requester,j.digest,j.parameters,extract(epoch from j.deadline),
    x.registry_revision,x.execute_user,x.type,t.task,t.node_id,t.address,t.environment,t.credential_hash,
    a.asset_id,a.grant_id,a.master_id,a.master_revision,a.minion_id)::text,'UTF8')),'hex')
 FROM ops_jobs o JOIN ops_basic_jobs j ON j.job=o.job_oid AND j.kind='runscript' AND j.requester=o.created_by
 JOIN ops_basic_targets t ON t.job=j.job AND t.node_name=$4 AND t.address=$5
 JOIN ops_tasks k ON k.id=t.task AND k.job_oid=j.job AND k.task_type='runscript'
 JOIN ops_scripts x ON x.appid=o.appid AND x.id=$6 AND x.script_status='approved' AND lower(x.sha256)=j.digest
 LEFT JOIN node_basic_salt_ops a ON a.target=t.id
 WHERE o.job_oid=$1 AND o.appid=$2 AND o.job_group='runscript' AND o.job_name=$3
   AND j.parameters->>'scriptDigest'=j.digest AND ($9='' OR coalesce(t.node_id,a.asset_id)=$9)
   AND (SELECT count(*) FROM ops_basic_targets WHERE job=j.job)=1
   AND (SELECT count(*)=1 AND bool_and(host_name=t.node_name) FROM ops_task_hosts WHERE task_oid=t.task)
   AND ((t.transport='agent' AND a.target IS NULL AND t.node_id=$7 AND EXISTS (
       SELECT FROM node_agents n WHERE n.project_id=$8 AND n.id=t.node_id AND n.name=t.node_name AND n.address=t.address
       AND n.environment=t.environment AND n.token_hash=t.credential_hash AND n.disabled_at IS NULL AND n.retired_at IS NULL))
     OR (t.transport='salt' AND t.node_id IS NULL AND $7='' AND a.kind='runscript' AND a.app_id=$2 AND a.script_digest=j.digest))`

func readCommandJob(ctx context.Context, tx *sql.Tx, b *stack.OpsBinding, cmd contract.StackOpsCommand, job, hostID string) (StackCommandJob, string, string, error) {
	view := StackCommandJob{JobID: job, StackID: b.ID, TemplateID: b.Config.TemplateID, TemplateVersion: b.Config.TemplateVersion, CommandID: cmd.ID, CommandName: cmd.CommandName}
	var node, fp, proof string
	if len(b.Members) == 1 && b.Members[0].MemberID == b.ID {
		node = b.Members[0].NodeID
	}
	host, addr := b.Doc.String("hostName"), b.Doc.String("hostIp")
	if !b.Legacy || host == "" || addr == "" || cmd.ScriptStatus != "approved" {
		return view, "", "", sql.ErrNoRows
	}
	var finished sql.NullTime
	var expired, confirmed bool
	err := tx.QueryRowContext(ctx, commandJobSQL, job, b.App, "堆栈运维:"+cmd.CommandName, host, addr, cmd.ScriptID, node, b.Env, hostID).
		Scan(&fp, &view.TargetID, &view.HostName, &view.Channel, &view.Status, &finished, &expired, &confirmed, &proof)
	if err != nil {
		return view, "", "", err
	}
	if view.TargetID == "" || view.Channel == "agent" && node == "" {
		return view, "", "", sql.ErrNoRows
	}
	if view.Channel == string(exec.ChannelSalt) {
		valid, err := b.SaltCommandBound(ctx, tx, view.TargetID)
		if err != nil {
			return view, "", "", err
		}
		if !valid {
			return view, "", "", sql.ErrNoRows
		}
	}
	// Do not link command jobs to the independently editable status checks.
	stamp, err := json.Marshal([]any{b.Env, b.App, b.ID, b.Doc.String("groupId"), b.Doc.String("runUser"), b.Doc.String("port"),
		cmd.ID, cmd.CommandName, cmd.TemplateID, cmd.TemplateVersion, cmd.ScriptID, cmd.TimeoutSeconds, cmd.ExecUser,
		cmd.ParamMappings, stack.ResolveStackParamMappings(b.Doc, cmd.ParamMappings), job, view.TargetID, view.HostName, view.Channel, proof})
	if err != nil {
		return view, "", "", err
	}
	expected := stackCommandFingerprintPrefix + b.ID + "/" + job + "/" + store.TokenDigest(string(stamp))
	switch view.Status {
	case "queued", "running":
		if expired {
			view.Status = "timeout"
		}
	case "success", "fail", "canceled":
		if confirmed && finished.Valid {
			view.FinishedAt = finished.Time.UTC().Format(time.RFC3339Nano)
		} else {
			view.Status = "unknown"
		}
	default:
		view.Status = "unknown"
	}
	return view, fp, expected, nil
}

// The new v1 job is still private to this transaction. A mismatch rolls back
// admission, including target rows. Pre-existing fingerprints stay untouched.
func bindCommandJob(ctx context.Context, tx *sql.Tx, b *stack.OpsBinding, c contract.StackOpsCommand, job string, ack exec.Receipt) (exec.Receipt, error) {
	v, fp, expected, err := readCommandJob(ctx, tx, b, c, job, ack.HostID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return exec.Receipt{}, err
	}
	if err != nil || fp != stackCommandFingerprintPrefix+b.ID+"/"+job || v.Status != "queued" ||
		ack.HostID == "" || ack.Status != "queued" || ack.JobID != job || ack.TargetID != v.TargetID || string(ack.Channel) != v.Channel || ack.HostName != v.HostName || ack.Address != b.Doc.String("hostIp") {
		return exec.Receipt{}, stack.ErrCheckChanged
	}
	r, err := tx.ExecContext(ctx, "UPDATE ops_basic_jobs SET fingerprint=$3 WHERE job=$1 AND fingerprint=$2", job, fp, expected)
	if err != nil {
		return exec.Receipt{}, err
	}
	if n, e := r.RowsAffected(); e != nil || n != 1 {
		return exec.Receipt{}, stack.ErrCheckChanged
	}
	return exec.Receipt{JobID: job, TargetID: v.TargetID, Channel: ack.Channel, HostName: v.HostName, Status: v.Status}, nil
}
