package workflow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/lib/pq"

	"hiops/internal/agentproto"
	"hiops/internal/execution"
	"hiops/internal/httpx"
)

// 计划和依赖始终按全量核对。work 只含本次需要处理的实例，部分重试不会再次下发成功项。
type deploymentRequest struct {
	command     string
	actor       httpx.Actor
	options     ExecutionOverrides
	items, work []PlanItem
	gateDigest  string
}

func (d deploymentRequest) canReuse(in dispatchInputs) bool {
	ov := d.options
	return d.command == "retry" && in.previous != nil && !in.previous.RequiresNewRun() &&
		!ov.UseLatestParams && ov.OverallTimeoutSeconds == 0 && ov.BatchSize == nil && ov.MaxConcurrency == nil && ov.FailureTolerancePercent == nil &&
		in.stageRoot == in.previousStageRoot && in.registrations.Matches(in.previousRegistrations) &&
		!slices.ContainsFunc(d.work, func(it PlanItem) bool { return it.ExecutionID == "" })
}

func (s *Service) StartExecution(ctx context.Context, envID, projectID string, actor httpx.Actor, ov ExecutionOverrides) (Project, error) {
	if err := ov.validate(); err != nil {
		return Project{}, err
	}
	// Pre-load read-only context (immutable product versions & gate checks) outside FOR UPDATE tx
	// so concurrent callers never exhaust the connection pool while waiting on row locks.
	p, items, err := s.planSnapshot(ctx, envID, projectID, "start")
	if err != nil {
		return Project{}, err
	}
	if err := ov.checkRevision(p, items); err != nil {
		return Project{}, err
	}
	if len(items) == 0 || p.PlanDigest == "" {
		return Project{}, &GateError{
			Status:  http.StatusUnprocessableEntity,
			Message: "请先生成交付计划后再启动执行",
			Violations: []httpx.GateViolation{{
				Code:    "plan_missing",
				Message: "尚未生成交付计划",
			}},
		}
	}

	if p.Scenario == ScenarioDialingTest {
		return Project{}, &GateError{Status: http.StatusConflict, Message: "调测工程请使用“执行调测”"}
	}
	gate := s.projectPrechecks(ctx, nil, p, items, false)
	if len(gate.issues) > 0 {
		return Project{}, &GateError{Status: http.StatusUnprocessableEntity, Message: "启动执行前门控校验未通过", Violations: gate.issues}
	}

	if err := checkUnconfirmedItems(items); err != nil {
		return Project{}, err
	}
	if slices.ContainsFunc(items, PlanItem.pendingRemoval) {
		return Project{}, &GateError{Status: http.StatusConflict, Message: manualRemovalReason}
	}
	var work []PlanItem
	for _, it := range items {
		if needsExecution(it) {
			work = append(work, it)
		}
	}
	return s.dispatch(ctx, p, deploymentRequest{
		command: "start", actor: actor, options: ov, items: items, work: work, gateDigest: gate.digest,
	})
}

// The retry command and the displayed action must select the same items.
func retryableItem(it PlanItem) bool {
	return it.Action != ActionCheck && canSkipItem(it.Action, it.ExecutionStatus, it.CheckStatus, it.Waived)
}

// RetryFailed preserves the frozen parameters unless the operator requests a new snapshot.
func (s *Service) RetryFailed(ctx context.Context, envID, projectID string, actor httpx.Actor, ov ExecutionOverrides) (Project, error) {
	if err := ov.validate(); err != nil {
		return Project{}, err
	}
	before, err := readProjectRow(ctx, s.DB, envID, projectID)
	if err != nil {
		return Project{}, err
	}
	if before.ExecutionRunID != "" {
		if err := s.SyncExecution(ctx, envID, projectID); err != nil {
			return Project{}, retryUncertain(before.ExecutionRunID)
		}
	}
	// Read a single revision after syncing. Never silently retarget a retry
	// at a different run that appeared while waiting for the project lock.
	p, items, err := s.planSnapshot(ctx, envID, projectID, "")
	if err != nil {
		return Project{}, err
	}
	if p.ExecutionRunID != before.ExecutionRunID {
		return Project{}, retryUncertain(before.ExecutionRunID)
	}
	if err := ov.checkRevision(p, items); err != nil {
		return Project{}, err
	}
	// B19 #1: Block retry with HTTP 409 listing ALL unconfirmed items before attempting any re-dispatch.
	if err := checkUnconfirmedItems(items); err != nil {
		return Project{}, err
	}
	if err := p.ValidateCommand("retry"); err != nil {
		return Project{}, err
	}

	var work []PlanItem
	for _, it := range items {
		if retryableItem(it) {
			work = append(work, it)
		}
	}
	if len(work) == 0 {
		return Project{}, &GateError{Status: http.StatusUnprocessableEntity, Message: "当前没有可重试的失败、已取消或待执行计划项"}
	}
	return s.dispatch(ctx, p, deploymentRequest{
		command: "retry", actor: actor, options: ov, items: items, work: work,
	})
}

// 外部作业探测必须在锁前完成。进入事务后重新核对同一工程与计划，再按相同顺序锁定
// 上次执行、参数、数据库和脚本。原任务复用与新任务创建只在全部校验通过后分开。
func (s *Service) dispatch(ctx context.Context, p Project, d deploymentRequest) (Project, error) {
	retry := d.command == "retry"
	scope, reason := d.items, "启动执行前门控校验未通过"
	if retry {
		scope, reason = d.work, "重试前门控校验未通过"
	}
	if err := checkPlanIssues(scope); err != nil {
		return Project{}, err
	}
	digest, err := checkedPlanDigest(p, d.items)
	if err != nil {
		return Project{}, err
	}
	in, err := s.prepareDispatch(ctx, p, d.work, d.actor)
	if err != nil {
		return Project{}, err
	}

	tx, batch, err := s.beginPlanChange(ctx, p, d.items, d.work, d.command, d.actor)
	if err != nil {
		return Project{}, err
	}
	defer tx.Rollback()
	if err := lockTerminalProjectRuns(ctx, tx, p, false); err != nil {
		if retry {
			return Project{}, retryUncertain(p.ExecutionRunID)
		}
		return Project{}, err
	}
	p.PlanDigest = digest
	snap, err := s.dispatchParamsTx(ctx, tx, p, d)
	if err != nil {
		return Project{}, err
	}
	p.ParamSnapshotID = snap.ID
	if err := in.lockDatabases(ctx, tx, p, d.work); err != nil {
		return Project{}, err
	}
	// 预检、重试决策和制品下发使用同一个目录，环境修改不能在三者之间生效。
	if slices.ContainsFunc(d.work, func(it PlanItem) bool { return it.TargetKind == "host" && !it.manualRemoval() }) {
		err := tx.QueryRowContext(ctx, `SELECT stage_root FROM env_environments WHERE id=$1 AND deleted_at IS NULL FOR SHARE NOWAIT`, p.EnvID).Scan(&in.stageRoot)
		if err != nil {
			return Project{}, executionLockError(err)
		}
		if !agentproto.ValidStageRoot(in.stageRoot) {
			return Project{}, &GateError{Status: http.StatusConflict, Message: "请先核对环境的制品暂存根目录"}
		}
	}
	if issues := s.admissionPrechecksTx(ctx, tx, p, scope, snap.sourceDigest); len(issues) > 0 {
		return Project{}, &GateError{Status: http.StatusUnprocessableEntity, Message: reason, Violations: issues}
	}
	reuse := d.canReuse(in)
	if err := resolvePlanScripts(ctx, tx, batch, p, d.work, reuse, in.versions); err != nil {
		return Project{}, err
	}
	if err := lockPlanSourcesTx(ctx, tx, p, d.work, in.chains); err != nil {
		return Project{}, err
	}
	if err := s.validateContainersTx(ctx, tx, p, d.work, in.versions, snap.Plain); err != nil {
		return Project{}, err
	}
	if in.previous != nil && !reuse {
		if _, err := in.previous.RecheckTx(ctx, tx); err != nil {
			return Project{}, retryUncertain(p.ExecutionRunID)
		}
	}
	return s.submitDeploymentTx(ctx, tx, p, d, in, snap.Digest, reuse)
}

func (s *Service) dispatchParamsTx(ctx context.Context, tx *sql.Tx, p Project, d deploymentRequest) (ParamSnapshot, error) {
	if d.command == "retry" && !d.options.UseLatestParams {
		plain, err := s.readFrozenParamsTx(ctx, tx, p, d.work)
		return ParamSnapshot{ID: p.ParamSnapshotID, Plain: plain}, err
	}
	snap, err := s.createParamSnapshotTx(ctx, tx, p, d.work)
	if err != nil {
		return ParamSnapshot{}, err
	}
	if d.gateDigest != "" && d.gateDigest != snap.sourceDigest {
		return ParamSnapshot{}, &GateError{Status: http.StatusUnprocessableEntity, Message: "启动执行前门控校验未通过",
			Violations: []httpx.GateViolation{changedParamsViolation()}}
	}
	if d.command == "retry" {
		var oldDigest string
		if p.ParamSnapshotID != "" {
			err = tx.QueryRowContext(ctx, `SELECT digest FROM delivery_v2_param_snapshots WHERE id=$1 AND project_id=$2`, p.ParamSnapshotID, p.ID).Scan(&oldDigest)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return ParamSnapshot{}, paramsUnavailableError(err)
			}
		}
		if err := s.appendEventTx(ctx, tx, p.ID, p.EnvID, "params.snapshot_refreshed", "deploy_run", StatusRunning,
			fmt.Sprintf("重试已切换为最新参数快照（旧摘要 %s → 新摘要 %s）", shortDigest(oldDigest), shortDigest(snap.Digest)), d.actor.ID,
			map[string]any{"oldSnapshotId": p.ParamSnapshotID, "oldDigest": oldDigest, "newSnapshotId": snap.ID, "newDigest": snap.Digest}); err != nil {
			return ParamSnapshot{}, planWriteError()
		}
	}
	return snap, nil
}

// 仅有手工下线或全跳过的计划不建内核任务。其余计划的派发、绑定、记录和提交只走这一处。
func (s *Service) submitDeploymentTx(ctx context.Context, tx *sql.Tx, p Project, d deploymentRequest, in dispatchInputs, snapshotDigest string, reuse bool) (Project, error) {
	envID, projectID := p.EnvID, p.ID
	targets := d.work
	var manualRemoveIDs pq.StringArray
	for _, it := range targets {
		if it.manualRemoval() {
			manualRemoveIDs = append(manualRemoveIDs, it.ID)
		}
	}
	if len(manualRemoveIDs) > 0 {
		targets = slices.DeleteFunc(slices.Clone(targets), func(it PlanItem) bool { return it.manualRemoval() })
		if err := writePlanRows(ctx, tx, len(manualRemoveIDs), `UPDATE delivery_v2_plan_items
 SET execution_status=$4, reason=$5, check_status='pending', check_details='{}', duration_ms=0,
     started_at=NULL, finished_at=NULL, last_error=''
 WHERE environment_id=$1 AND project_id=$2 AND id=ANY($3)`,
			envID, projectID, manualRemoveIDs, ExecStatusPendingManualConfirm,
			"版本未提供卸载脚本，请在主机手工处理后点击“确认已下线”"); err != nil {
			return Project{}, err
		}
	}

	var run execution.Run
	var timeout int
	var err error
	event, step, status := "execution.started", "deploy_run", StatusRunning
	switch {
	case reuse:
		run, err = in.previous.ApplyTx(ctx, tx)
		if err != nil || run.ID != p.ExecutionRunID {
			return Project{}, retryUncertain(p.ExecutionRunID)
		}
	case len(targets) > 0:
		run, timeout, err = s.dispatchKernelRunTx(ctx, tx, p, targets, in, d.actor.ID, d.options)
		if err != nil {
			return Project{}, err
		}
	case len(manualRemoveIDs) == 0:
		event = "execution.terminal"
		status, step = computeProjectSummary(p, d.items).afterDeployment()
	}
	if run.ID != "" {
		if err := p.checkHostOwnersTx(ctx, tx, run.ID); err != nil {
			return Project{}, err
		}
	}
	scope := d.items
	if d.command == "retry" {
		scope = d.work
	}
	if it, err := p.changedSource(ctx, tx, scope, true); err != nil {
		return Project{}, planWriteError()
	} else if it != nil {
		return Project{}, staleSource(*it, "现网实例已变化")
	}
	writeError := planWriteError()
	if reuse {
		writeError = retryUncertain(run.ID)
	}
	if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_projects
 SET status=$3,plan_digest=$4,plan_frozen=true,current_step=$5,execution_run_id=$6,param_snapshot_id=$7,verify_run_id='',updated_at=now()
 WHERE environment_id=$1 AND id=$2 AND execution_run_id=$8`, envID, projectID, status, p.PlanDigest, step, run.ID, p.ParamSnapshotID, p.ExecutionRunID); err != nil {
		return Project{}, writeError
	}
	if len(targets) > 0 {
		if err := bindAttemptTx(ctx, tx, p, run.ID, targets, reuse); err != nil {
			return Project{}, writeError
		}
		if d.command == "start" && s.BeforeStartCommitTx != nil {
			if err := s.BeforeStartCommitTx(ctx, tx, p.ID, run.ID); err != nil {
				return Project{}, err
			}
		}
	}

	actor := d.actor
	var message string
	var detail map[string]any
	if d.command == "retry" {
		event = "execution.retried"
		message, detail = d.retryEvent(p, run.ID, timeout, reuse, in.previous != nil && in.previous.RequiresNewRun())
	} else {
		message, detail = d.startEvent(p, status, snapshotDigest, len(manualRemoveIDs), timeout)
	}
	if err := s.appendEventTx(ctx, tx, projectID, envID, event, step, status, message, actor.ID, detail); err != nil {
		return Project{}, writeError
	}
	if err := recordPlanAudit(ctx, tx, envID, actor.ID, actor.Username, actor.SubjectType, "delivery.project."+d.command, projectID, detail); err != nil {
		return Project{}, writeError
	}
	// 在释放事务前读取本次提交的工程，避免读到后续调度进度或新的现场参数。
	admitted, err := commitProjectSnapshot(ctx, tx, envID, projectID)
	if err != nil {
		return Project{}, writeError
	}
	specs := s.rolloutInputs(ctx, admitted, admitted.PlanItems, in.versions)
	return projectView(EvalContext{Project: admitted, ParamsValid: true, PrecheckOK: true}, specs), nil
}

func (d deploymentRequest) startEvent(proj Project, status, snapshotDigest string, manualCount, overallTimeout int) (string, map[string]any) {
	ov := d.options
	instances := len(d.work) - manualCount
	startPayload := map[string]any{
		"itemCount":                len(d.work),
		"planDigest":               proj.PlanDigest,
		"paramSnapshotId":          proj.ParamSnapshotID,
		"paramSnapshotDigest":      snapshotDigest,
		"overallTimeoutSeconds":    overallTimeout,
		"overallTimeoutOverridden": ov.OverallTimeoutSeconds > 0,
	}
	if ov.BatchSize != nil {
		startPayload["batchSizeOverride"] = *ov.BatchSize
	}
	if ov.MaxConcurrency != nil {
		startPayload["maxConcurrencyOverride"] = *ov.MaxConcurrency
	}
	if ov.FailureTolerancePercent != nil {
		startPayload["failureTolerancePercentOverride"] = *ov.FailureTolerancePercent
	}
	message := fmt.Sprintf("已通过统一执行内核启动 %d 个服务实例的%s执行（参数快照 %s，整体超时 %d 秒）", instances, scenarioLabel(proj.Scenario), shortDigest(snapshotDigest), overallTimeout)
	if len(d.work) == 0 {
		message = "没有待执行的服务实例，已冻结计划，可继续调测和验收"
		startPayload["projectStatus"] = status
	} else if manualCount > 0 {
		manual := fmt.Sprintf("有 %d 个实例待人工确认下线", manualCount)
		if instances == 0 {
			message = manual
		} else {
			message += "，" + manual
		}
	}

	return message, startPayload
}

func (d deploymentRequest) retryEvent(proj Project, runID string, overallTimeout int, reuse, scopeChanged bool) (string, map[string]any) {
	detail := map[string]any{
		"retryCount": len(d.work), "useLatestParams": d.options.UseLatestParams, "paramSnapshotId": proj.ParamSnapshotID,
		"runId": runID, "previousRunId": proj.ExecutionRunID, "reusedRun": reuse,
		"scopeChanged": scopeChanged,
	}
	message := fmt.Sprintf("已在原内核执行 %s 上重试 %d 个失败/已取消项", runID, len(d.work))
	if !reuse {
		detail["overallTimeoutSeconds"] = overallTimeout
		message = fmt.Sprintf("已对 %d 个失败/未完成项发起重试（整体超时 %d 秒）", len(d.work), overallTimeout)
	}
	return message, detail
}

func retryUncertain(runID string) error {
	return &GateError{Status: http.StatusConflict, Message: "原执行重试未能确认，请按原运行编号核对", Violations: []httpx.GateViolation{{Gate: "execution", Code: "retry_requires_reconciliation", Target: runID, Message: "请核对原执行状态，未另建执行"}}}
}
