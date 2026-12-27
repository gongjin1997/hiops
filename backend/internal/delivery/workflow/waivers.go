package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// Waiving a health check does not change a successful deployment or
// remove its receipt from the rollback report.
func (it PlanItem) executionWaived() bool {
	return it.Waived && (it.ExecutionStatus == execution.StatusFailed || it.ExecutionStatus == execution.StatusSkipped)
}

// A check-only plan starts with a skipped deployment and a pending check.
// Only a plan exclusion or an explicit skip decision omits the check.
func skipsCheck(action, status, check string, waived bool) bool {
	return action == ActionSkip || waived && status == execution.StatusSkipped && check == "skipped"
}

func canSkipItem(action, status, check string, waived bool) bool {
	if action == ActionSkip || waived {
		return false
	}
	if action == ActionCheck {
		return check == "pending" && (status == execution.StatusSkipped || status == execution.StatusPending)
	}
	switch status {
	case execution.StatusPending, execution.StatusFailed, execution.StatusCancelled:
		return true
	}
	return false
}

func canWaiveItem(action, status, check string, waived bool) bool {
	if action == ActionSkip || status == execution.StatusRunning {
		return false
	}
	return !waived && status == execution.StatusFailed || check == "failed"
}

type waiverItem struct {
	attemptCount                                       int
	id, service, action, execStatus, chkStatus, reason string
	waived                                             bool
	dependsOn                                          []string
}

// Only a skip affects dependent services. A waiver needs just one row.
// Lock the skip set in plan order and retain the target by index.
func lockWaiverItemsTx(ctx context.Context, tx *sql.Tx, envID, projectID, itemID string, skip bool) ([]waiverItem, *waiverItem, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id,service_name,action,execution_status,check_status,reason,waived,attempt_count,depends_on,
 CASE WHEN id=$4 AND target_kind='host' THEN execution_step_id ELSE '' END, target_key
 FROM delivery_v2_plan_items WHERE environment_id=$1 AND project_id=$2 AND ($3 OR id=$4)
 ORDER BY seq,id FOR UPDATE`, envID, projectID, skip, itemID)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var all []waiverItem
	target := -1
	var scriptID, host string
	for rows.Next() {
		var it waiverItem
		var raw []byte
		var step, key string
		if err := rows.Scan(&it.id, &it.service, &it.action, &it.execStatus, &it.chkStatus, &it.reason, &it.waived, &it.attemptCount, &raw, &step, &key); err != nil {
			return nil, nil, err
		}
		if skip && json.Unmarshal(raw, &it.dependsOn) != nil {
			return nil, nil, planWriteError()
		}
		if it.id == itemID {
			target = len(all)
			scriptID, host = step, key
		}
		all = append(all, it)
	}
	if err := rows.Err(); err != nil {
		return nil, nil, err
	}
	if target < 0 {
		return nil, nil, sql.ErrNoRows
	}
	if scriptID != "" && !all[target].waived {
		if err := requireResolvedTransfers(ctx, tx, envID, projectID, scriptID, host); err != nil {
			return nil, nil, err
		}
	}
	return all, &all[target], nil
}

// Index each dependency once, including across repeated targets. Traverse
// reachable services once even if a legacy plan contains cycles. Report
// services in plan order, and update every instance needing a warning.
func markSkippedDependenciesTx(ctx context.Context, tx *sql.Tx, proj Project, items []waiverItem, source string) ([]string, error) {
	followers := make(map[string][]string)
	for _, it := range items {
		for _, dep := range it.dependsOn {
			followers[dep] = append(followers[dep], it.service)
		}
	}
	queue := []string{source}
	reachable := map[string]bool{source: true}
	for i := 0; i < len(queue); i++ {
		for _, next := range followers[queue[i]] {
			if !reachable[next] {
				reachable[next] = true
				queue = append(queue, next)
			}
		}
	}
	if len(queue) == 1 {
		return nil, nil
	}
	delete(reachable, source)
	warning := fmt.Sprintf("依赖的服务已跳过（%s）", source)
	var affected []string
	var ids, reasons pq.StringArray
	for _, it := range items {
		unseen, affectedService := reachable[it.service]
		if !affectedService {
			continue
		}
		if unseen {
			affected = append(affected, it.service)
			reachable[it.service] = false
		}
		reason := strings.TrimSpace(it.reason)
		if strings.Contains(reason, warning) {
			continue
		}
		if reason != "" {
			reason += "；"
		}
		ids = append(ids, it.id)
		reasons = append(reasons, reason+warning)
	}
	if len(ids) != 0 {
		if err := writePlanRows(ctx, tx, len(ids), `UPDATE delivery_v2_plan_items i SET reason=q.reason
 FROM unnest($3::text[],$4::text[]) AS q(id,reason)
 WHERE i.environment_id=$1 AND i.project_id=$2 AND i.id=q.id`, proj.EnvID, proj.ID, ids, reasons); err != nil {
			return nil, err
		}
	}
	return affected, nil
}

func (s *Service) SkipOrWaiveItem(ctx context.Context, envID, projectID, mode string, req ActionRequest, actorID, actorName, actorType string) (Project, error) {
	if mode != "skip" && mode != "waive" {
		return Project{}, httpx.Rejection("只能跳过或豁免计划项")
	}
	reason := reasonOrDefault(req.Reason)
	planItemID := strings.TrimSpace(req.PlanItemID)
	if planItemID == "" {
		return Project{}, httpx.Rejection("planItemId 不能为空")
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Project{}, err
	}
	defer tx.Rollback()

	proj, err := s.lockProjectRowTx(ctx, tx, envID, projectID)
	if err != nil {
		return Project{}, err
	}
	if err := req.checkProjectSnapshot(proj); err != nil {
		return Project{}, err
	}
	if err := ValidateProjectCommandState(mode, proj.Status, proj.PlanFrozen); err != nil {
		return Project{}, err
	}
	allItems, target, err := lockWaiverItemsTx(ctx, tx, envID, projectID, planItemID, mode == "skip" && proj.Scenario != ScenarioDialingTest)
	if err != nil {
		return Project{}, err
	}
	if err := req.checkItemAttempt(target.attemptCount); err != nil {
		return Project{}, err
	}
	if target.execStatus == execution.StatusRunning {
		return Project{}, &GateError{
			Status:  http.StatusConflict,
			Message: "该计划项正在执行中，不能跳过或豁免",
			Violations: []httpx.GateViolation{{
				Code:    "item_running",
				Message: "请等待执行结束或先停止执行后再操作",
			}},
		}
	}

	skipped := skipsCheck(target.action, target.execStatus, target.chkStatus, target.waived)
	waivable := canWaiveItem(target.action, target.execStatus, target.chkStatus, target.waived)
	alreadyWaived := target.waived && !skipped && !waivable
	if mode == "skip" && skipped || mode == "waive" && alreadyWaived {
		// A replay must not rewrite the original actor or reason.
		if err := tx.Rollback(); err != nil {
			return Project{}, err
		}
		return s.GetProject(ctx, envID, projectID)
	}

	var affectedDownstream []string
	if mode == "skip" {
		if target.waived {
			return Project{}, &GateError{Status: http.StatusConflict, Message: "该计划项已豁免，请刷新工程后核对"}
		}
		if !canSkipItem(target.action, target.execStatus, target.chkStatus, target.waived) {
			return Project{}, &GateError{
				Status:  http.StatusConflict,
				Message: fmt.Sprintf("只能跳过待调测项或待执行、失败、已取消的部署项（当前执行状态：%s，检查状态：%s）", target.execStatus, target.chkStatus),
				Violations: []httpx.GateViolation{{
					Code:    "skip_status_disallowed",
					Message: fmt.Sprintf("计划项 %s 当前状态为 %s，不允许跳过", target.service, target.execStatus),
				}},
			}
		}

		if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_plan_items
 SET execution_status='skipped', check_status='skipped', waived=true, waive_reason=$3, waived_by=$4, waived_at=now()
 WHERE id=$1 AND project_id=$2 AND environment_id=$5`, planItemID, projectID, reason, actorID, envID); err != nil {
			return Project{}, err
		}

		if target.action != ActionCheck {
			affectedDownstream, err = markSkippedDependenciesTx(ctx, tx, proj, allItems, target.service)
			if err != nil {
				return Project{}, err
			}
		}
	} else {
		// B21: waive is ONLY allowed when execution_status == 'failed' or check_status == 'failed'.
		if !waivable {
			return Project{}, &GateError{
				Status:  http.StatusConflict,
				Message: fmt.Sprintf("只能豁免执行失败或检查失败的计划项（当前执行状态：%s，检查状态：%s）", target.execStatus, target.chkStatus),
				Violations: []httpx.GateViolation{{
					Code:    "waive_status_disallowed",
					Message: "该计划项当前未处于失败状态，不能豁免",
				}},
			}
		}
		if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_plan_items
 SET waived=true, waive_reason=$3, waived_by=$4, waived_at=now(),
  check_status=CASE WHEN check_status='failed' THEN 'waived' ELSE check_status END
 WHERE id=$1 AND project_id=$2 AND environment_id=$5`, planItemID, projectID, reason, actorID, envID); err != nil {
			return Project{}, err
		}
	}
	if err := writePlanRows(ctx, tx, 1, `INSERT INTO delivery_v2_step_waivers(
 id, project_id, environment_id, step_key, plan_item_id, reason, actor_id, actor_name
) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`,
		store.UID(), projectID, envID, proj.CurrentStep, planItemID, reason, actorID, actorName,
	); err != nil {
		return Project{}, err
	}
	// A check waiver settles this check only. Advance together with the
	// final decision so detail, events and acceptance all see the same state.
	if mode == "waive" && target.chkStatus == "failed" && proj.Status == StatusVerifyFailed {
		items, err := loadPlanItemsWith(ctx, tx, envID, projectID)
		if err != nil {
			return Project{}, err
		}
		// Assess the proposed state. While the project still reports a
		// failed verification it must never expose the accept command.
		candidate := proj
		candidate.Status = StatusPendingAcceptance
		if computeProjectSummary(candidate, items).CanAccept {
			if err := lockTerminalProjectRuns(ctx, tx, proj, false); err != nil {
				return Project{}, err
			}
			if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_projects
 SET status=$3,current_step='accept',updated_at=now()
 WHERE environment_id=$1 AND id=$2 AND status=$4`, envID, projectID, StatusPendingAcceptance, proj.Status); err != nil {
				return Project{}, planWriteError()
			}
			proj.Status = StatusPendingAcceptance
		}
	}
	eventPayload := map[string]any{"planItemId": planItemID, "serviceName": target.service, "reason": reason}
	if len(affectedDownstream) > 0 {
		eventPayload["affectedDownstreamServices"] = affectedDownstream
	}
	label := "豁免"
	if mode == "skip" {
		label = "跳过"
	}
	if err := s.appendEventTx(ctx, tx, projectID, envID, "item."+mode, proj.CurrentStep, proj.Status,
		fmt.Sprintf("已%s计划项 %s，理由：%s", label, planItemID, reason), actorID, eventPayload); err != nil {
		return Project{}, err
	}
	if err := commitProjectAction(ctx, tx, envID, actorID, actorName, actorType, "delivery.item."+mode, planItemID, map[string]any{
		"projectId":                  projectID,
		"serviceName":                target.service,
		"reason":                     reason,
		"affectedDownstreamServices": affectedDownstream,
	}); err != nil {
		return Project{}, err
	}
	out, err := s.GetProject(ctx, envID, projectID)
	if err != nil {
		return Project{}, err
	}
	out.AffectedDownstreamServices = affectedDownstream
	return out, nil
}
