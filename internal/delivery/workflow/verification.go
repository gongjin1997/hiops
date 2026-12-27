package workflow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/lib/pq"

	"hiops/internal/delivery/version"
	"hiops/internal/execution"
	"hiops/internal/httpx"
)

type verificationChanges struct {
	removed, unconfigured, running, previousCheckWaivers pq.StringArray
	expected                                             pq.Int64Array
}

// The project lock serializes verification with other commands and receipts.
// Each non-skipped item must be accounted for exactly once.
func (v verificationChanges) applyTx(ctx context.Context, tx *sql.Tx, envID, projectID string) error {
	n := len(v.removed) + len(v.unconfigured) + len(v.running)
	if n == 0 {
		return nil
	}
	// Retain the original evidence in delivery_v2_step_waivers. A new
	// check gets a new decision, without revoking an execution waiver.
	if len(v.previousCheckWaivers) > 0 {
		if err := writePlanRows(ctx, tx, len(v.previousCheckWaivers), `UPDATE delivery_v2_plan_items
 SET waived=false,waive_reason='',waived_by='',waived_at=NULL
 WHERE env_id=$1 AND project_id=$2 AND id=ANY($3::text[]) AND waived`, envID, projectID, v.previousCheckWaivers); err != nil {
			return err
		}
	}
	return writePlanRows(ctx, tx, n, `UPDATE delivery_v2_plan_items AS i
 SET check_status=q.state, check_details=q.details
 FROM (
   SELECT unnest($3::text[]) AS id, 'skipped' AS state, '{"message":"已下线实例无需健康检查"}'::jsonb AS details
   UNION ALL
   SELECT unnest($4::text[]), 'unconfigured', '{"message":"服务未配置检查项，按规则不判失败"}'::jsonb
   UNION ALL
   SELECT id, 'running', jsonb_build_object('totalChecks',expected,'checks','[]'::jsonb)
   FROM unnest($5::text[],$6::bigint[]) AS planned(id,expected)
 ) AS q
 WHERE i.env_id=$1 AND i.project_id=$2 AND i.id=q.id`, envID, projectID, v.removed, v.unconfigured, v.running, v.expected)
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

func (s ProjectSummary) verificationResult() (string, map[string]any) {
	message := fmt.Sprintf("服务调测完成：通过 %d，失败 %d，待调测 %d，跳过 %d，豁免 %d，待配置 %d",
		s.ChecksPassed, s.ChecksFailed, s.ChecksPending, s.ChecksSkipped, s.ChecksWaived, s.ChecksUnconfig)
	return message, map[string]any{
		"passed": s.ChecksPassed, "failed": s.ChecksFailed, "pending": s.ChecksPending,
		"skipped": s.ChecksSkipped, "waived": s.ChecksWaived, "unconfigured": s.ChecksUnconfig,
	}
}

// Read a bounded number of groups instead of loading full items and check
// details in a terminal callback. Use the same rules as project detail.
func verificationSummaryTx(ctx context.Context, tx *sql.Tx, envID, projectID string) (ProjectSummary, error) {
	rows, err := tx.QueryContext(ctx, `SELECT action,execution_status,check_status,waived,count(*)
 FROM delivery_v2_plan_items WHERE env_id=$1 AND project_id=$2
 GROUP BY action,execution_status,check_status,waived`, envID, projectID)
	if err != nil {
		return ProjectSummary{}, err
	}
	defer rows.Close()
	var sum ProjectSummary
	for rows.Next() {
		var action, status, check string
		var waived bool
		var n int
		if err := rows.Scan(&action, &status, &check, &waived, &n); err != nil {
			return ProjectSummary{}, err
		}
		sum.TotalItems += n
		sum.countChecks(action, status, check, waived, n)
	}
	return sum, rows.Err()
}

// A dialing test has a single execution step. Other scenarios place
// health checks on a child step below deployment and verification.
func (p *Project) verificationStep() string {
	if p.Scenario == ScenarioDialingTest {
		return "execute"
	}
	return "verify"
}

const missingVerificationSnapshot = "未找到执行时的参数快照，不能调测"

// VerifyProject executes configured service health checks asynchronously on the unified execution
// kernel (kind=delivery_verify), enforcing execution preconditions and per-check retry/startup policies (B17).
func (s *Service) VerifyProject(ctx context.Context, envID, projectID, actorID, actorName, actorType string) (Project, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Project{}, err
	}
	defer tx.Rollback()

	proj, err := s.lockProjectRowTx(ctx, tx, envID, projectID)
	if err != nil {
		return Project{}, err
	}
	if proj.Status == StatusAccepted || proj.Status == StatusAbandoned {
		return Project{}, &GateError{Status: http.StatusConflict, Message: "工程已结束，不可重新调测"}
	}
	if proj.Status == StatusRunning || proj.Status == StatusVerifying {
		return Project{}, &GateError{Status: http.StatusConflict, Message: "执行未完成或有失败项，先处理执行结果"}
	}
	// A new check replaces the active run binding. Retain the old one
	// while either run is still awaiting a terminal receipt.
	if err := lockTerminalProjectRuns(ctx, tx, proj, false); err != nil {
		return Project{}, err
	}
	items, err := loadPlanItemsWith(ctx, tx, envID, projectID)
	if err != nil {
		return Project{}, err
	}
	if missingExecutionSnapshot(proj, items) {
		return Project{}, paramsUnavailableError(sql.ErrNoRows)
	}
	return s.verifyProjectTx(ctx, tx, proj, items, actorID, actorName, actorType)
}

// The caller has locked the project and checked earlier runs. Both a
// direct verification and a check-only start commit here, exactly once.
func (s *Service) verifyProjectTx(ctx context.Context, tx *sql.Tx, proj Project, items []PlanItem, actorID, actorName, actorType string) (Project, error) {
	envID, projectID := proj.EnvID, proj.ID
	if len(items) == 0 {
		return Project{}, &GateError{Status: http.StatusConflict, Message: "尚未生成交付计划，无法执行验证"}
	}

	// B17 #1: Precondition — execution must have ended AND every executable item must be succeeded or waived!
	if proj.Scenario != ScenarioDialingTest {
		for _, it := range items {
			if it.Action == ActionSkip || it.Action == ActionCheck || it.executionWaived() {
				continue
			}
			if !execution.IsSuccessLikeStatus(it.ExecutionStatus) {
				return Project{}, &GateError{
					Status:  http.StatusConflict,
					Message: "执行未完成或有失败项，先处理执行结果",
					Violations: []httpx.GateViolation{{
						Gate:    "verify_precondition",
						Code:    "EXECUTION_NOT_READY",
						Message: fmt.Sprintf("服务 %s（%s）执行状态为 %s，未成功且未豁免", it.ServiceName, it.TargetKey, it.ExecutionStatus),
						Target:  it.TargetKey,
					}},
				}
			}
		}
	}

	// B17 #8: Reuse frozen B05 parameter snapshot (or capture one for dialingTest) so secrets never enter exec_steps.
	snapshotID := strings.TrimSpace(proj.ParamSnapshotID)
	if snapshotID == "" {
		snap, serr := s.createParamSnapshotTx(ctx, tx, proj, items)
		if serr != nil {
			return Project{}, serr
		}
		snapshotID = snap.ID
	} else if _, err := s.readFrozenParamsTx(ctx, tx, proj); err != nil {
		return Project{}, err
	}

	// Two targets of one service can be running different versions during
	// a rolling upgrade. Only identical check inputs can share a step.
	type groupKey struct {
		version.CheckRef
		replicas int
	}
	type verifyGroup struct {
		groupKey
		itemIDs, targets []string
	}
	skipped := 0
	var writes verificationChanges
	var groups []*verifyGroup
	var refs []version.CheckRef
	seen := make(map[version.CheckRef]bool)
	groupIdx := make(map[groupKey]*verifyGroup)
	groupCount := make(map[string]int)
	for i := range items {
		it := &items[i]
		if skipsCheck(it.Action, it.ExecutionStatus, it.CheckStatus, it.Waived) {
			skipped++
			continue
		}
		if it.Waived && (it.Action == ActionCheck || execution.IsSuccessLikeStatus(it.ExecutionStatus)) {
			writes.previousCheckWaivers = append(writes.previousCheckWaivers, it.ID)
		}
		if it.Action == ActionRemove {
			writes.removed = append(writes.removed, it.ID)
			continue
		}
		ref := version.CheckRef{VersionID: it.ToVersionID, Version: it.ToVersion, ServiceName: it.ServiceName}
		if ref.VersionID == "" && ref.Version == "" {
			ref.VersionID, ref.Version = proj.TargetVersionID, proj.TargetVersion
		}
		// A historical versionless check can still be marked unconfigured.
		// If a version is referenced, losing it cannot waive the check.
		if ref.VersionID == "" && ref.Version == "" {
			writes.unconfigured = append(writes.unconfigured, it.ID)
			continue
		}
		key := groupKey{ref, it.Replicas}
		g := groupIdx[key]
		if g == nil {
			g = &verifyGroup{groupKey: key}
			groupIdx[key] = g
			groups = append(groups, g)
			groupCount[it.ServiceName]++
			if !seen[ref] {
				seen[ref] = true
				refs = append(refs, ref)
			}
		}
		// The plan has a unique (project, service, target) constraint.
		g.itemIDs = append(g.itemIDs, it.ID)
		g.targets = append(g.targets, it.TargetKey)
	}

	defs, err := version.LockVerificationChecks(ctx, tx, proj.Product, refs)
	if errors.Is(err, version.ErrCheckSource) {
		return Project{}, &GateError{Status: http.StatusUnprocessableEntity, Message: "计划引用的版本或服务检查配置无法确认，请核对后再调测"}
	}
	if err != nil {
		return Project{}, planWriteError()
	}

	cancelFalse := false
	var verifySteps []execution.StepSpec
	for groupIndex, g := range groups {
		def := defs[g.CheckRef]
		if len(def.Checks) == 0 {
			writes.unconfigured = append(writes.unconfigured, g.itemIDs...)
			continue
		}
		writes.running = append(writes.running, g.itemIDs...)
		for range g.itemIDs {
			writes.expected = append(writes.expected, int64(len(def.Checks)))
		}

		conn, declaredConn := def.Connection, def.Declared
		for ckIdx, ck := range def.Checks {
			stepKey := "verify:" + g.ServiceName
			if groupCount[g.ServiceName] > 1 {
				stepKey = fmt.Sprintf("verify-group:%d:%d", groupIndex, ckIdx)
			} else if len(def.Checks) > 1 {
				stepKey = fmt.Sprintf("verify:%s:%d", g.ServiceName, ckIdx)
			}
			inputObj := map[string]any{
				"envId":            envID,
				"projectId":        projectID,
				"serviceName":      g.ServiceName,
				"versionId":        def.VersionID,
				"version":          def.Version,
				"paramSnapshotId":  snapshotID,
				"targets":          g.targets,
				"check":            ck,
				"checkIndex":       ckIdx,
				"totalChecks":      len(def.Checks),
				"expectedReplicas": g.replicas,
			}
			if declaredConn {
				inputObj["connectionRef"] = conn.RegisteredName()
				inputObj["connectionUrlParam"] = conn.URLParam
				inputObj["connectionUserParam"] = conn.UserParam
				inputObj["connectionPasswordParam"] = conn.PasswordParam
			}
			rawIn, _ := json.Marshal(inputObj)
			stepTimeout := ck.TimeoutSeconds + 30
			if stepTimeout < 30 {
				stepTimeout = 30
			}
			verifySteps = append(verifySteps, execution.StepSpec{
				Key:          stepKey,
				Name:         fmt.Sprintf("验证 %s · %s", g.ServiceName, ck.Name),
				ExecutorType: "serviceCheck",
				Input:        rawIn,
				Policy: execution.StepPolicy{
					RetryCount:              ck.Retries,
					RetryIntervalSeconds:    ck.IntervalSeconds,
					StartAfterSeconds:       ck.StartupWaitSec,
					TimeoutSeconds:          stepTimeout,
					OnFailure:               execution.OnFailureContinue,
					FailureTolerancePercent: 100,
					CancelOthersOnFailure:   &cancelFalse,
				},
			})
		}
	}

	if err := writes.applyTx(ctx, tx, envID, projectID); err != nil {
		return Project{}, planWriteError()
	}
	runID, status, next := "", StatusPendingAcceptance, "accept"
	event := "verify.completed"
	message, detail := ProjectSummary{
		ChecksSkipped:  skipped + len(writes.removed),
		ChecksUnconfig: len(writes.unconfigured),
	}.verificationResult()
	if len(verifySteps) > 0 {
		if s.ExecutionService == nil {
			return Project{}, httpx.Rejection("未挂载统一执行内核，无法执行异步服务验证")
		}
		run, err := s.ExecutionService.CreateRunTx(ctx, tx, execution.CreateRunRequest{
			EnvID:       envID,
			Kind:        execution.KindDeliveryVerify,
			Name:        fmt.Sprintf("服务验证 · %s", proj.Name),
			ServiceName: proj.Product,
			SourceRef:   projectID,
			Actor:       actorID,
			ActorType:   actorType,
			Steps:       verifySteps,
			Policy: execution.RunPolicy{
				OverallTimeoutSeconds: 1800,
			},
		})
		if err != nil {
			return Project{}, fmt.Errorf("创建验证内核执行失败: %w", err)
		}
		runID, status, next = run.ID, StatusVerifying, proj.verificationStep()
		event = "verify.started"
		message = fmt.Sprintf("已启动内核异步服务验证（%d 个检查步骤）", len(verifySteps))
		detail = map[string]any{"verifyRunId": run.ID, "stepCount": len(verifySteps)}
	}

	// Bind the snapshot and run together. A synchronous verification has
	// no active run, even when the project has been checked before.
	if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_projects
 SET status=$3, current_step=$4, verify_run_id=$5, param_snapshot_id=$6, plan_digest=$7, plan_frozen=$8, updated_at=now()
 WHERE env_id=$1 AND id=$2`, envID, projectID, status, next, runID, snapshotID, proj.PlanDigest, proj.PlanFrozen); err != nil {
		return Project{}, planWriteError()
	}
	if err := s.appendEventTx(ctx, tx, projectID, envID, event, next, status, message, actorID, detail); err != nil {
		return Project{}, planWriteError()
	}
	if err := recordPlanAudit(ctx, tx, envID, actorID, actorName, actorType, "delivery.project.verify", projectID, detail); err != nil {
		return Project{}, planWriteError()
	}
	admitted, err := commitProjectSnapshot(ctx, tx, envID, projectID)
	if err != nil {
		return Project{}, err
	}
	return projectView(s.projectEvaluation(ctx, admitted, ""), s.rolloutInputs(ctx, admitted, admitted.PlanItems, nil)), nil
}
