package stackops

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/stack"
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

var errCommandJobMissing = errors.New("堆栈命令作业不存在或不可访问")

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
