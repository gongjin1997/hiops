package workflow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/execution"
	"hiops/internal/httpx"
)

type resolutionItem struct {
	env, project, id, run, step, service, key, kind string
}

type resolutionTarget struct {
	id, step                   string
	itemAttempt, targetAttempt int
}

// A query of an external executor may take time. Resolve once without a
// lock, then verify the same binding again inside the kernel transaction.
func (item resolutionItem) target(ctx context.Context, q queryRunner, lock bool) (resolutionTarget, error) {
	query := `WITH targets AS (` + planReceiptTargets + `), pending AS (` + pendingPrerequisiteTargets + `)
 SELECT coalesce(x.id,t.id),coalesce(x.stage_id,t.step_id),i.attempt_count,coalesce(x.attempt_count,t.attempt_count)
 FROM delivery_v2_plan_items i
 JOIN targets t ON t.run_id=i.execution_id AND t.step_id=i.execution_step_id
    AND t.target_kind=i.target_kind AND t.target_key=i.target_key
 LEFT JOIN pending x ON x.script_id=t.step_id AND x.run_id=t.run_id
    AND x.target_kind=t.target_kind AND x.target_key=t.target_key
 JOIN delivery_v2_projects p ON p.id=i.project_id AND p.environment_id=i.environment_id AND p.execution_run_id=i.execution_id
 WHERE i.id=$4 AND i.environment_id=$2 AND i.project_id=$3 AND t.run_id=$5
 AND i.target_key=$6 AND i.service_name=$7 AND i.target_kind=$8 AND p.status NOT IN ('accepted','abandoned','verifying')`
	if lock {
		query += " FOR UPDATE OF i"
	}
	var target resolutionTarget
	err := q.QueryRowContext(ctx, query, pq.StringArray{item.step}, item.env, item.project, item.id,
		item.run, item.key, item.service, item.kind).Scan(&target.id, &target.step, &target.itemAttempt, &target.targetAttempt)
	if errors.Is(err, sql.ErrNoRows) {
		return resolutionTarget{}, &GateError{Status: http.StatusConflict, Message: "未找到与计划项匹配的执行目标，请刷新工程后核对"}
	}
	return target, err
}

type resolutionAction struct {
	label, event, audit string
	run                 func(context.Context, string, string, execution.ResolutionInput) (execution.Run, error)
}

// ResolvePlanItem invokes one of the three audited kernel decisions on a
// single delivery item. The kernel owns the run lock and commits both records.
func (s *Service) ResolvePlanItem(ctx context.Context, envID, projectID, mode string, req ActionRequest, actorID, actorName, actorType string) (Project, error) {
	item := resolutionItem{env: envID, project: projectID, id: strings.TrimSpace(req.PlanItemID)}
	if item.id == "" {
		return Project{}, &GateError{Status: http.StatusUnprocessableEntity, Message: "必须指定要处理的计划项（planItemId）"}
	}
	if s.ExecutionService == nil {
		return Project{}, httpx.Rejection("未挂载统一执行内核")
	}
	var action resolutionAction
	switch mode {
	case "reconcile":
		action = resolutionAction{"核对", "item.reconciled", "delivery.item.reconcile", s.ExecutionService.ReconcileTarget}
	case "confirm-succeeded":
		action = resolutionAction{"确认成功", "item.confirm_succeeded", "delivery.item.confirm_succeeded", s.ExecutionService.ConfirmSucceeded}
	case "abandon-item":
		action = resolutionAction{"放弃处理", "item.abandoned", "delivery.item.abandon", s.ExecutionService.AbandonTarget}
	default:
		return Project{}, &GateError{Status: http.StatusBadRequest, Message: "不支持的处理动作：" + mode}
	}
	var before Project
	err := s.DB.QueryRowContext(ctx, `SELECT p.status,p.current_step,p.execution_run_id,p.verify_run_id,i.execution_id,i.execution_step_id,i.service_name,i.target_key,i.target_kind
 FROM delivery_v2_projects p JOIN delivery_v2_plan_items i ON i.environment_id=p.environment_id AND i.project_id=p.id
 WHERE p.environment_id=$1 AND p.id=$2 AND i.id=$3`, envID, projectID, item.id).Scan(
		&before.Status, &before.CurrentStep, &before.ExecutionRunID, &before.VerifyRunID, &item.run, &item.step, &item.service, &item.key, &item.kind)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, &GateError{Status: http.StatusNotFound, Message: "计划项不存在"}
	}
	if err != nil {
		return Project{}, err
	}
	if err := req.checkProjectSnapshot(before); err != nil {
		return Project{}, err
	}
	if before.Status == StatusAccepted || before.Status == StatusAbandoned {
		return Project{}, &GateError{Status: http.StatusConflict, Message: "工程已结束，不能处理待核对项"}
	}
	if item.run == "" || item.step == "" || item.run != before.ExecutionRunID {
		return Project{}, &GateError{Status: http.StatusConflict, Message: "计划项未关联当前执行，无法核对或人工处理"}
	}
	target, err := item.target(ctx, s.DB, false)
	if err != nil {
		return Project{}, err
	}
	if target.step != item.step {
		if target.id != req.ExpectedPrerequisiteTargetID || req.ExpectedPrerequisiteAttemptCount == nil || target.targetAttempt != *req.ExpectedPrerequisiteAttemptCount {
			return Project{}, &GateError{Status: http.StatusConflict, Message: "当前待核对的是前置步骤，请刷新后核对目标和尝试次数"}
		}
	} else if req.ExpectedPrerequisiteTargetID != "" || req.ExpectedPrerequisiteAttemptCount != nil {
		return Project{}, &GateError{Status: http.StatusConflict, Message: "前置步骤已处理，请刷新后核对当前执行"}
	}
	if err := req.checkItemAttempt(target.itemAttempt); err != nil {
		return Project{}, err
	}
	reason := reasonOrDefault(req.Reason)
	detail := map[string]any{"projectId": projectID, "planItemId": item.id, "serviceName": item.service, "targetKey": item.key,
		"targetId": target.id, "stepId": target.step, "targetAttempt": target.targetAttempt, "mode": mode, "reason": reason}
	origin := &execution.ActionOrigin{
		Action: action.audit, ResourceType: "delivery_project", ResourceID: item.id, Detail: detail,
		BeforeResolveTx: func(ctx context.Context, tx *sql.Tx) error {
			proj, err := s.lockProjectRowTx(ctx, tx, envID, projectID)
			if err != nil {
				return err
			}
			current, err := item.target(ctx, tx, true)
			if err != nil {
				return err
			}
			if target != current || proj.Status != before.Status || proj.CurrentStep != before.CurrentStep ||
				proj.VerifyRunID != before.VerifyRunID {
				return &GateError{Status: http.StatusConflict, Message: "工程或执行目标已更新，请刷新后核对"}
			}
			return nil
		},
		ApplyTx: func(ctx context.Context, tx *sql.Tx, run execution.Run) error {
			if run.ID != item.run || run.EnvID != envID || run.Kind != execution.KindDeliveryPlan || run.SourceRef != projectID {
				return &GateError{Status: http.StatusConflict, Message: "工程与执行不匹配，请刷新后核对"}
			}
			// A successful resolution may have advanced the project to verify.
			proj, err := readProjectRow(ctx, tx, envID, projectID)
			if err != nil {
				return err
			}
			if err := s.finishResolutionTx(ctx, tx, &proj, &run); err != nil {
				return err
			}
			return s.appendEventTx(ctx, tx, projectID, envID, action.event, "deploy_run", proj.Status,
				fmt.Sprintf("已对 %s [%s] 执行%s，理由：%s", item.service, item.key, action.label, reason), actorID, detail)
		},
	}
	_, err = action.run(ctx, envID, item.run, execution.ResolutionInput{
		TargetID: target.id, StepID: target.step, Rationale: reason, ActorID: actorID, ActorName: actorName, ActorType: actorType, Origin: origin,
	})
	if err != nil {
		var gate *GateError
		var rejection httpx.Rejection
		switch {
		case errors.As(err, &gate):
			return Project{}, gate
		case errors.As(err, &rejection):
			return Project{}, &GateError{Status: http.StatusConflict, Message: rejection.Error()}
		default:
			return Project{}, planWriteError()
		}
	}
	return s.GetProject(ctx, envID, projectID)
}

// Target callbacks normally settled these rows already. Cover the
// offline-probe and missing-callback cases from the very same run snapshot.
func (s *Service) finishResolutionTx(ctx context.Context, tx *sql.Tx, proj *Project, run *execution.Run) error {
	items, err := openReceiptItemsTx(ctx, tx, *proj)
	if err != nil {
		return err
	}
	if _, err = s.syncPlanReceipts(ctx, tx, *proj, run, items, true); err != nil {
		return err
	}
	// Resolving a prerequisite can put the kernel back in motion. Do not
	// leave an active script on a failed project with a new Start button.
	if proj.Status == StatusFailed && (run.Status == execution.StatusRunning || run.Status == execution.StatusPending) {
		if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_projects SET status=$3,current_step='deploy_run',updated_at=now()
 WHERE environment_id=$1 AND id=$2 AND status=$4 AND execution_run_id=$5`, proj.EnvID, proj.ID, StatusRunning, proj.Status, run.ID); err != nil {
			return err
		}
		proj.Status, proj.CurrentStep = StatusRunning, "deploy_run"
		return nil
	}
	if (proj.Status != StatusStopped && proj.Status != StatusFailed && proj.Status != StatusRunning) ||
		(run.Status != execution.StatusSucceeded && run.Status != execution.StatusSucceededWithWarnings) {
		return nil
	}
	var ready bool
	if err := tx.QueryRowContext(ctx, `SELECT coalesce(bool_and(waived OR execution_status IN ('succeeded','succeeded_with_warnings')),false)
 FROM delivery_v2_plan_items WHERE environment_id=$1 AND project_id=$2 AND action NOT IN ('skip','check')`, proj.EnvID, proj.ID).Scan(&ready); err != nil || !ready {
		return err
	}
	if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_projects SET status=$3,current_step='verify',updated_at=now()
 WHERE environment_id=$1 AND id=$2 AND status=$4 AND execution_run_id=$5`, proj.EnvID, proj.ID, StatusPendingAcceptance, proj.Status, run.ID); err != nil {
		return err
	}
	proj.Status = StatusPendingAcceptance
	return nil
}
