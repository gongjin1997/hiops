package stackops

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
)

// StackCommandJobTarget is a safe per-member execution projection of a stack
// command job. Raw node messages, parameters, scripts, credentials
// and unverified stdout/stderr are never exposed.
type StackCommandJobTarget struct {
	MemberID   string `json:"memberId" label:"成员编号"`
	TargetID   string `json:"targetId" label:"目标作业编号"`
	HostName   string `json:"hostName" label:"主机名"`
	Status     string `json:"status" label:"执行状态" enum:"queued,running,success,fail,canceled,timeout,unknown"`
	FinishedAt string `json:"finishedAt,omitempty" label:"完成时间"`
	ExitCode   *int   `json:"exitCode,omitempty" label:"退出码"`
	Diagnostic string `json:"diagnostic,omitempty" label:"安全诊断说明"`
}

// StackCommandJob is the job readback projection for stack ops commands.
// targets[] carries the per-member status, an optional trusted exitCode and
// closed-set diagnostics, without exposing raw node output.
type StackCommandJob struct {
	JobID           string                  `json:"jobId" label:"作业编号"`
	StackID         string                  `json:"stackId" label:"堆栈编号"`
	TemplateID      string                  `json:"templateId" label:"模板编号"`
	TemplateVersion string                  `json:"templateVersion" label:"模板版本"`
	CommandID       string                  `json:"commandId" label:"命令编号"`
	CommandName     string                  `json:"commandName" label:"运维命令名称"`
	Status          string                  `json:"status" label:"执行状态" enum:"queued,running,success,fail,canceled,timeout,unknown"`
	FinishedAt      string                  `json:"finishedAt,omitempty" label:"完成时间"`
	Targets         []StackCommandJobTarget `json:"targets" label:"逐机执行结果" required:"true"`
}

func (s *Service) getStackCommandJob(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.ProjectAuth(w, r, perm.LevelRead)
	if !ok {
		return
	}
	ctx := r.Context()
	job, name := r.PathValue("jobId"), r.PathValue("commandName")
	if len(job) != 32 || name == "" || name != strings.TrimSpace(name) || strings.Trim(job, "0123456789abcdef") != "" {
		httpx.Fail(w, 400, "命令名称或作业编号无效")
		return
	}
	env, err := s.open(ctx, r.PathValue("environment"))
	if err != nil {
		statusError(w, err)
		return
	}
	tx, err := env.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		statusError(w, err)
		return
	}
	defer tx.Rollback()
	scope := s.scope(r, actor.ID, "")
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
	b, err := scope.Read(ctx, tx, stack.CommandReceipt)
	if err != nil {
		statusError(w, err)
		return
	}
	cmd := stackCommand(b, name)
	if cmd == nil {
		commandReadError(w, sql.ErrNoRows)
		return
	}
	jobView, fp, expected, err := s.readCommandJob(ctx, tx, b, *cmd, job)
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
	for i := range b.Config.Commands {
		c := &b.Config.Commands[i]
		if c.CommandName == name && c.ID != "" {
			return c
		}
	}
	return nil
}

// ProjectCommandReceipt uses the same rules as the report endpoint. Incomplete
// or contradictory evidence cannot confirm a terminal state.
func ProjectCommandReceipt(rawStatus string, receiptRaw []byte, finished sql.NullTime, expired bool) (status, finishedAt string, exitCode *int, diagnostic string) {
	if rawStatus == "queued" || rawStatus == "running" {
		if expired {
			return "timeout", "", nil, "目标节点执行超时，未获得可靠退出码"
		}
		return rawStatus, "", nil, ""
	}
	const unknown = "未收到可核验的节点执行回执"
	var report agentproto.OperationReport
	if !finished.Valid || json.Unmarshal(receiptRaw, &report) != nil {
		return "unknown", "", nil, unknown
	}
	out, ok := report.Result(true)
	if !ok || out.Status() != rawStatus {
		return "unknown", "", nil, unknown
	}
	at := finished.Time.UTC().Format(time.RFC3339Nano)
	switch {
	case out.Success:
		return rawStatus, at, out.ExitCode, ""
	case out.Canceled:
		return rawStatus, at, nil, "目标节点作业已取消"
	case out.ExitCode != nil:
		return rawStatus, at, out.ExitCode, "已登记脚本非零退出"
	default:
		return rawStatus, at, nil, closedSetFailureDiagnostic(out.Message)
	}
}

func closedSetFailureDiagnostic(msg string) string {
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(msg, "缺少 /usr/bin/python3") ||
		strings.Contains(lower, "python3: not found") ||
		strings.Contains(lower, "python3: command not found") ||
		strings.Contains(lower, "\"/usr/bin/python3\": no such file or directory"):
		return "目标节点受限环境缺少 /usr/bin/python3"
	case strings.Contains(msg, "超时"):
		return "目标节点执行超时，未获得可靠退出码"
	case strings.Contains(msg, "未登记") || strings.Contains(msg, "摘要"):
		return "目标节点脚本登记或摘要校验未通过"
	case strings.Contains(msg, "参数"):
		return "目标节点脚本参数规则校验未通过"
	default:
		return "目标节点执行失败（未回报进程退出码）"
	}
}
