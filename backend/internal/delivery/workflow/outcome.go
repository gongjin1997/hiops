package workflow

import (
	"context"
	"database/sql"
	"fmt"

	"hiops/internal/delivery/k8s"
	"hiops/internal/execution"
	"hiops/internal/store"
)

// 汇总详情行和数据库分组使用相同的执行与调测判断。结果中不加载参数、脚本或原始日志。
func (s *ProjectSummary) add(it *PlanItem, n int) {
	s.TotalItems += n
	s.countChecks(it.Action, it.ExecutionStatus, it.CheckStatus, it.Waived, n)
	if it.Action == ActionSkip {
		s.SkippedItems += n
		return
	}
	if it.Action == ActionCheck {
		return
	}
	s.ExecutableItems += n
	switch {
	case it.executionWaived():
		s.WaivedItems += n
	case it.pendingRemoval():
		s.manualConfirmation = true
	case receiptSucceeded(it.ExecutionStatus):
		s.SucceededItems += n
	case it.ExecutionStatus == execution.StatusRunning:
		s.RunningItems += n
	case it.ExecutionStatus == execution.StatusUnconfirmed || it.ExecutionStatus == execution.StatusManualIntervention:
		s.UnconfirmedItems += n
	case it.ExecutionStatus == execution.StatusFailed:
		s.FailedItems += n
	case it.ExecutionStatus == execution.StatusCancelled:
		s.CancelledItems += n
	}
}

// Count one outcome per plan item. Only actual successful checks contribute
// to the pass rate. A waiver or exclusion can settle a gate on its own.
func (s *ProjectSummary) countChecks(action, status, check string, waived bool, n int) {
	switch {
	case skipsCheck(action, status, check, waived) || action == ActionRemove && check == "skipped":
		s.ChecksSkipped += n
	case check == "failed":
		s.ChecksFailed += n
	case check == "waived" && waived:
		s.ChecksWaived += n
	case check == "unconfigured":
		s.ChecksUnconfig += n
	case check == "passed" && action != ActionRemove:
		s.ChecksPassed += n
	default:
		s.ChecksPending += n
	}
}

// Read a bounded number of groups instead of loading full items and check
// details in a terminal callback. Use the same rules as project detail.
func projectSummaryTx(ctx context.Context, tx *sql.Tx, envID, projectID string) (ProjectSummary, error) {
	var sum ProjectSummary
	err := store.EachRow(ctx, tx, func(rows *sql.Rows) error {
		var it PlanItem
		var n int
		if err := rows.Scan(&it.Action, &it.ExecutionStatus, &it.CheckStatus, &it.Waived, &n); err != nil {
			return err
		}
		sum.add(&it, n)
		return nil
	}, `SELECT action,execution_status,check_status,waived,count(*)
 FROM delivery_v2_plan_items WHERE environment_id=$1 AND project_id=$2
 GROUP BY action,execution_status,check_status,waived`, envID, projectID)
	return sum, err
}

// A dialing test has a single execution step. Other scenarios place
// health checks on a child step below deployment and verification.
func computeProjectSummary(proj Project, items []PlanItem) ProjectSummary {
	var sum ProjectSummary
	for i := range items {
		sum.add(&items[i], 1)
	}

	switch {
	case len(items) == 0 || proj.PlanDigest == "":
		sum.AcceptBlocker = "尚未生成交付计划"
	case proj.Status == StatusVerifying:
		sum.AcceptBlocker = "服务验证正在内核中执行"
	case proj.Scenario == ScenarioRollback && !proj.PlanFrozen:
		sum.AcceptBlocker = "尚未启动回滚并冻结交付计划"
	case sum.RunningItems > 0:
		sum.AcceptBlocker = fmt.Sprintf("仍有 %d 项服务在执行中", sum.RunningItems)
	case sum.hasExecutionBlocker():
		sum.AcceptBlocker = sum.executionBlocker(items)
	case sum.manualConfirmation:
		sum.AcceptBlocker = manualRemovalReason
	case !sum.deploymentComplete():
		sum.AcceptBlocker = "存在尚未执行的服务计划项"
	case sum.ChecksFailed > 0:
		sum.AcceptBlocker = withDetail(fmt.Sprintf("存在 %d 项服务健康检查未通过，请修复重测或带理由豁免", sum.ChecksFailed), firstCheckFailure(items))
	case sum.ChecksPending > 0:
		sum.AcceptBlocker = fmt.Sprintf("仍有 %d 项服务尚未执行健康检查（请先运行调测）", sum.ChecksPending)
	case proj.Status == StatusVerifyFailed:
		sum.AcceptBlocker = failedVerification
	case missingExecutionSnapshot(proj, items):
		sum.AcceptBlocker = "未找到执行时的参数快照，不能验收"
	case proj.hasUnsettledRun:
		sum.AcceptBlocker = "工程关联的执行或调测尚未结束或记录不完整"
	default:
		sum.CanAccept = true
	}
	return sum
}

// 只有存在待测或可以重测的目标才提供调测命令。未配置不计入通过数。
func (s ProjectSummary) hasChecks() bool {
	return s.ChecksPending+s.ChecksFailed+s.ChecksPassed+s.ChecksWaived > 0
}

// 部署结束后只依据本工程的明细推进。确认下线、跳过的实例不需要重复调测。
func (s ProjectSummary) afterDeployment() (string, string) {
	switch {
	case s.hasExecutionBlocker():
		return StatusFailed, "deploy_run"
	case s.manualConfirmation:
		return StatusRunning, "deploy_run"
	case !s.deploymentComplete() || s.TotalItems == 0:
		return StatusFailed, "deploy_run"
	case s.ChecksPending > 0 || s.ChecksFailed > 0:
		return StatusPendingVerification, "verify"
	default:
		return StatusPendingAcceptance, "accept"
	}
}

// 结束回调和主动刷新都持有工程行锁。容器回执超时时可能仍在等待集群回退。
func deploymentOutcomeTx(ctx context.Context, tx *sql.Tx, run execution.Run) (status, step string, err error) {
	switch {
	case run.Status == execution.StatusPending || run.Status == execution.StatusRunning || k8s.HasPendingRollout(run):
		return StatusRunning, "deploy_run", nil
	case !receiptSucceeded(run.Status):
		return StatusFailed, "deploy_run", nil
	default:
		sum, err := projectSummaryTx(ctx, tx, run.EnvID, run.SourceRef)
		if err != nil {
			return "", "", err
		}
		status, step = sum.afterDeployment()
		return status, step, nil
	}
}
