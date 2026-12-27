package stackops

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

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
	Status          string                  `json:"status" label:"执行状态"`
	FinishedAt      string                  `json:"finishedAt,omitempty" label:"完成时间"`
	Targets         []StackCommandJobTarget `json:"targets" label:"逐机执行结果"`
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
	env, cleanup, err := s.OpenEnvScope(ctx, r.PathValue("environment"))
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
	if b.Config.TemplateVersion == "" || b.Config.TemplateID == "" {
		return nil
	}
	if b.Doc.String("id") != b.ID || b.Doc.String("templateId") != b.Config.TemplateID || b.Doc.String("templateVersion") != b.Config.TemplateVersion {
		return nil
	}
	for i := range b.Config.Commands {
		c := &b.Config.Commands[i]
		if c.CommandName == name && c.ID != "" {
			return c
		}
	}
	return nil
}

// receiptEnvelope checks explicit presence of boolean fields so NULL, {},
// JSON null, or missing/null "success" can never default to false and be
// misclassified as a confirmed failure.
type receiptEnvelope struct {
	Success  *bool           `json:"success"`
	Canceled *bool           `json:"canceled"`
	ExitCode json.RawMessage `json:"exitCode"`
	Message  string          `json:"message"`
}

func parseReceiptExitCode(raw json.RawMessage) (int, bool, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return 0, false, true
	}
	// Reject JSON null, strings, floats, booleans, or non-decimal tokens.
	if bytes.Equal(trimmed, []byte("null")) {
		return 0, true, false
	}
	for i, b := range trimmed {
		if i == 0 && b == '-' {
			continue
		}
		if b < '0' || b > '9' {
			return 0, true, false
		}
	}
	code, err := strconv.Atoi(string(trimmed))
	if err != nil {
		return 0, true, false
	}
	return code, true, true
}

// ProjectCommandReceipt projects a stored ops_basic_targets receipt into safe
// terminal status, trusted finish timestamp, optional credible exitCode and
// closed-set diagnostic. Missing, NULL, empty, or non-boolean success receipts
// always project to unknown with no finish timestamp and no exitCode.
func ProjectCommandReceipt(rawStatus string, receiptRaw []byte, finished sql.NullTime, expired bool) (status, finishedAt string, exitCode *int, diagnostic string) {
	switch rawStatus {
	case "queued", "running":
		if expired {
			return "timeout", "", nil, "目标节点执行超时，未获得可靠退出码"
		}
		return rawStatus, "", nil, ""
	case "success", "fail", "canceled":
		trimmed := bytes.TrimSpace(receiptRaw)
		if !finished.Valid || len(trimmed) == 0 || trimmed[0] != '{' {
			return "unknown", "", nil, "未收到可核验的节点执行回执"
		}
		var env receiptEnvelope
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		if dec.Decode(&env) != nil || dec.Decode(new(any)) != io.EOF || env.Success == nil {
			return "unknown", "", nil, "未收到可核验的节点执行回执"
		}
		canceled := env.Canceled != nil && *env.Canceled
		var stateOK bool
		switch rawStatus {
		case "success":
			stateOK = *env.Success && !canceled
		case "fail":
			stateOK = !*env.Success && !canceled
		case "canceled":
			stateOK = !*env.Success && env.Canceled != nil && *env.Canceled
		}
		if !stateOK {
			return "unknown", "", nil, "未收到可核验的节点执行回执"
		}
		var credibleCode *int
		code, present, okInt := parseReceiptExitCode(env.ExitCode)
		if present {
			valid := okInt && code >= 0 && code <= 255 &&
				((rawStatus == "success" && code == 0) || (rawStatus == "fail" && code > 0))
			if !valid {
				return "unknown", "", nil, "未收到可核验的节点执行回执"
			}
			credibleCode = &code
		}
		at := finished.Time.UTC().Format(time.RFC3339Nano)
		switch rawStatus {
		case "success":
			return "success", at, credibleCode, ""
		case "canceled":
			return "canceled", at, nil, "目标节点作业已取消"
		default:
			if credibleCode != nil {
				return "fail", at, credibleCode, "已登记脚本非零退出"
			}
			return "fail", at, nil, closedSetFailureDiagnostic(env.Message)
		}
	default:
		return "unknown", "", nil, "未收到可核验的节点执行回执"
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
