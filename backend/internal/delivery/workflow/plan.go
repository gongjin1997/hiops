package workflow

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// The plan digest deliberately survives a replan with equivalent inputs.
// A confirmation must also distinguish replacement rows, waivers, and new
// attempts on a reused run. Exclude volatile durations and display metadata.
func executionRevision(p Project, items []PlanItem) string {
	h := sha256.New()
	out := json.NewEncoder(h)
	_ = out.Encode([]string{p.EnvID, p.ID, p.Product, p.Scenario, p.Status, p.CurrentStep, p.TargetVersionID,
		p.PlanDigest, p.ExecutionRunID, p.VerifyRunID, p.ParamSnapshotID})
	_ = out.Encode(p.PlanFrozen)
	type itemState struct {
		ID, Service, Target, Version, Action, Run, Step, Status, Check, Issue string
		Attempt                                                               int
		Waived                                                                bool
	}
	var state itemState
	for i := range items {
		it := &items[i]
		state = itemState{
			it.ID, it.ServiceName, it.TargetKey, it.ToVersionID, it.Action, it.ExecutionID, it.ExecutionStepID,
			it.ExecutionStatus, it.CheckStatus, it.PlanIssue, it.AttemptCount, it.Waived,
		}
		_ = out.Encode(&state)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (ov ExecutionOverrides) checkRevision(p Project, items []PlanItem) error {
	if ov.ExpectedExecutionRevision != "" && ov.ExpectedExecutionRevision != executionRevision(p, items) {
		return &GateError{Status: http.StatusConflict, Message: "计划或执行结果已更新，请重新核对本次范围后再确认"}
	}
	return nil
}

// GetPlan returns the persisted plan preview and canonical digest for a project.
func (s *Service) GetPlan(ctx context.Context, envID, projectID string) (DeliveryPlan, error) {
	p, items, err := s.planSnapshot(ctx, envID, projectID, "")
	if err != nil {
		return DeliveryPlan{}, err
	}
	return s.planView(ctx, p, items, nil), nil
}

// The digest, freeze flag and items must describe the same revision. Release
// the reader before looking up versions or taking any registry locks.
func (s *Service) planSnapshot(ctx context.Context, envID, projectID, command string) (Project, []PlanItem, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return Project{}, nil, err
	}
	defer tx.Rollback()
	p, err := readProjectRow(ctx, tx, envID, projectID)
	if err != nil {
		return Project{}, nil, err
	}
	if command != "" {
		if err := ValidateProjectCommandState(command, p.Status, p.PlanFrozen); err != nil {
			return Project{}, nil, err
		}
	}
	items, err := loadPlanItemsWith(ctx, tx, envID, projectID)
	if err != nil {
		return Project{}, nil, err
	}
	return p, items, tx.Commit()
}

// Decisions such as waiving or skipping an instance may narrow the work
// to submit. They do not change the frozen definition of the full plan.
func checkedPlanDigest(proj Project, items []PlanItem) (string, error) {
	liveDigest := ComputePlanDigest(proj.Product, proj.Scenario, proj.TargetVersionID, items)
	if proj.PlanFrozen && liveDigest != proj.PlanDigest {
		return "", &GateError{
			Status:  http.StatusConflict,
			Message: "交付计划内容与已冻结摘要不一致，拒绝执行",
			Violations: []httpx.GateViolation{{
				Code:    "plan_digest_mismatch",
				Message: "计划冻结后发生变更，请执行“重新规划”后再启动执行",
			}},
		}
	}
	return liveDigest, nil
}

// GeneratePlan replaces the draft before execution begins.
func (s *Service) GeneratePlan(ctx context.Context, envID, projectID string, req ActionRequest, actorID, actorName, actorType string) (DeliveryPlan, error) {
	return s.changePlan(ctx, envID, projectID, "plan", req, actorID, actorName, actorType)
}

// ReplanProject retains successful instances and their original receipts,
// then appends new work derived from live inventory and site planning.
func (s *Service) ReplanProject(ctx context.Context, envID, projectID string, req ActionRequest, actorID, actorName, actorType string) (DeliveryPlan, error) {
	return s.changePlan(ctx, envID, projectID, "replan", req, actorID, actorName, actorType)
}

func (s *Service) changePlan(ctx context.Context, envID, projectID, command string, req ActionRequest, actorID, actorName, actorType string) (DeliveryPlan, error) {
	before, old, err := s.planSnapshot(ctx, envID, projectID, command)
	if err != nil {
		return DeliveryPlan{}, err
	}
	if err := before.checkUpdatedAt(req.ExpectedProjectUpdatedAt); err != nil {
		return DeliveryPlan{}, err
	}
	if err := checkUnconfirmedItems(old); err != nil {
		return DeliveryPlan{}, err
	}
	var kept []PlanItem
	for _, it := range old {
		if it.ExecutionStatus == execution.StatusSucceeded || it.ExecutionStatus == execution.StatusSucceededWithWarnings {
			if command == "plan" {
				return DeliveryPlan{}, &GateError{Status: http.StatusConflict, Message: "已有成功记录，请使用重新规划保留历史"}
			}
			kept = append(kept, it)
		}
	}
	p := before
	if forceReinstall := req.ForceReinstall; forceReinstall != nil {
		p.ForceReinstall, err = reinstallSelection(forceReinstall, p.SelectedServices)
		if err != nil {
			return DeliveryPlan{}, err
		}
	}
	if s.VersionService == nil || s.SiteService == nil {
		return DeliveryPlan{}, errors.New("未挂载产品版本或现场服务")
	}

	live, bindings, err := s.SiteService.LoadPlanningTargets(ctx, p.EnvID, p.Product)
	if err != nil {
		return DeliveryPlan{}, err
	}
	items, versions, err := s.buildPlanItems(ctx, p, live, bindings)
	if err != nil {
		return DeliveryPlan{}, err
	}
	pv := versions[p.TargetVersionID]
	if len(kept) > 0 {
		items = retainPlanHistory(kept, items)
	}
	containers, err := s.planContainers(ctx, p, items[len(kept):], versions)
	if err != nil {
		return DeliveryPlan{}, err
	}
	p.PlanDigest = ComputePlanDigest(p.Product, p.Scenario, p.TargetVersionID, items)
	def, ok := GetScenarioDefinition(p.Scenario)
	if !ok {
		return DeliveryPlan{}, planWriteError()
	}
	p.CurrentStep = def.Steps[1].Key
	p.PlanFrozen = false
	// Keep the parameters of retained successes, never those of a discarded run.
	if len(kept) == 0 {
		p.ParamSnapshotID = ""
	}
	if p.plansTargets() {
		p.planningDigest = site.PlanningRevision(pv.Services, bindings, p.SelectedServices)
	}

	tx, batch, err := s.beginPlanChange(ctx, before, old, items, command, httpx.Actor{ID: actorID, Username: actorName, SubjectType: actorType})
	if err != nil {
		return DeliveryPlan{}, err
	}
	defer tx.Rollback()
	if err := lockTerminalProjectRuns(ctx, tx, before, false); err != nil {
		return DeliveryPlan{}, err
	}
	if p.plansTargets() {
		revision, err := s.SiteService.PlanningRevisionTx(ctx, tx, p.EnvID, pv, p.SelectedServices)
		if err != nil {
			return DeliveryPlan{}, err
		}
		if revision != p.planningDigest {
			return DeliveryPlan{}, planChanged()
		}
	}
	if err := containers.proposeTx(ctx, tx, p, actorID); err != nil {
		return DeliveryPlan{}, err
	}
	if err := resolvePlanScripts(ctx, tx, batch, before, items, false, nil); err != nil {
		return DeliveryPlan{}, err
	}
	if err := writePlanRows(ctx, tx, len(old)-len(kept), `DELETE FROM delivery_v2_plan_items
 WHERE project_id=$1 AND environment_id=$2 AND execution_status NOT IN ('succeeded','succeeded_with_warnings')`, projectID, envID); err != nil {
		return DeliveryPlan{}, planWriteError()
	}
	if err := insertPlanItems(ctx, tx, p, items[len(kept):]); err != nil {
		return DeliveryPlan{}, planWriteError()
	}
	if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_projects
 SET status=$3, plan_frozen=false, current_step=$4, target_version_id=$5, target_version=$6,
     plan_digest=$7, force_reinstall_services=$8, execution_run_id='', verify_run_id='', param_snapshot_id=$9,planning_digest=$10, updated_at=now()
 WHERE environment_id=$1 AND id=$2`, envID, projectID, StatusPlanned, p.CurrentStep, p.TargetVersionID, p.TargetVersion, p.PlanDigest, store.TextList(p.ForceReinstall), p.ParamSnapshotID, p.planningDigest); err != nil {
		return DeliveryPlan{}, planWriteError()
	}
	execCount, skipCount := countPlanActions(items)
	event, action := "plan.generated", "delivery.plan.generate"
	message := fmt.Sprintf("已生成交付计划（待执行 %d 项，跳过 %d 项，摘要 %s）", execCount, skipCount, shortDigest(p.PlanDigest))
	detail := map[string]any{"planDigest": p.PlanDigest, "executable": execCount, "skipped": skipCount}
	if command == "replan" {
		event, action = "plan.replanned", "delivery.plan.replan"
		message = fmt.Sprintf("已重新规划交付计划（保留已完成 %d 项，当前待执行 %d 项，摘要 %s）", len(kept), execCount, shortDigest(p.PlanDigest))
		detail["keptSucceeded"] = len(kept)
	}
	if err := s.appendEventTx(ctx, tx, projectID, envID, event, p.CurrentStep, StatusPlanned, message, actorID, detail); err != nil {
		return DeliveryPlan{}, planWriteError()
	}
	if command == "plan" {
		detail["scenario"] = p.Scenario
	}
	if err := recordPlanAudit(ctx, tx, envID, actorID, actorName, actorType, action, projectID, detail); err != nil {
		return DeliveryPlan{}, planWriteError()
	}
	if err := tx.Commit(); err != nil {
		return DeliveryPlan{}, planWriteError()
	}
	return s.planView(ctx, p, items, versions), nil
}

// Retain the original order and sequence of successful rows, including
// gaps. New work starts after the largest retained sequence.
func retainPlanHistory(kept, fresh []PlanItem) []PlanItem {
	done := make(map[instanceKey]bool, len(kept))
	seq := 0
	for _, it := range kept {
		done[instanceKey{it.ServiceName, it.TargetKey}] = true
		seq = max(seq, it.Seq)
	}
	for _, it := range fresh {
		if done[instanceKey{it.ServiceName, it.TargetKey}] {
			continue
		}
		seq++
		it.Seq = seq
		kept = append(kept, it)
	}
	return kept
}

func insertPlanItems(ctx context.Context, tx *sql.Tx, p Project, items []PlanItem) error {
	err := store.CopyRows(ctx, tx, "delivery_v2_plan_items", []string{
		"id", "project_id", "environment_id", "seq", "service_name", "target_key", "target_kind", "action", "reinstall", "diff_categories",
		"from_version", "to_version", "to_version_id", "tier", "depends_on", "template_ref", "template_digest", "script_name",
		"manifest_revision_id", "render_digest", "artifact_ref", "artifact_digest", "replicas", "spec", "execution_status",
		"check_status", "reason", "manual_rollback", "plan_warning", "template_version", "plan_issue", "rollback_timeout_seconds",
	}, items, func(_ int, it PlanItem) ([]any, error) {
		spec, err := json.Marshal(nonNilMap(it.Spec))
		return []any{
			it.ID, p.ID, p.EnvID, it.Seq, it.ServiceName, it.TargetKey, it.TargetKind, it.Action, it.Reinstall, store.TextList(it.DiffCategories),
			it.FromVersion, it.ToVersion, it.ToVersionID, it.Tier, store.TextList(it.DependsOn), it.TemplateRef, it.TemplateDigest, it.ScriptName,
			it.ManifestRevisionID, it.RenderDigest, it.ArtifactRef, it.ArtifactDigest, it.Replicas, string(spec), it.ExecutionStatus,
			it.CheckStatus, it.Reason, it.ManualRollback, it.Warning, it.TemplateVersion, it.PlanIssue, it.rollbackTimeoutSeconds,
		}, err
	})
	return planRowError(err)
}

func (s *Service) planView(ctx context.Context, p Project, items []PlanItem, cache map[string]version.ProductVersion) DeliveryPlan {
	execCount, skipCount := countPlanActions(items)
	svcSpecs := s.rolloutInputs(ctx, p, items, cache)
	skippedDBs, planWarnings, reinstallItems := SummarizePlanNotices(p.Scenario, items)
	timeout, policies := ComputeRollout(p.Scenario, items, svcSpecs, ExecutionOverrides{})
	if timeout == 0 {
		planWarnings = append(planWarnings, missingRollout)
	}
	return DeliveryPlan{
		ProjectID:                p.ID,
		EnvID:                    p.EnvID,
		Product:                  p.Product,
		Scenario:                 p.Scenario,
		TargetVersionID:          p.TargetVersionID,
		TargetVersion:            p.TargetVersion,
		PlanDigest:               p.PlanDigest,
		Frozen:                   p.PlanFrozen,
		ExecutableCount:          execCount,
		SkippedCount:             skipCount,
		SuggestedTimeoutSeconds:  timeout,
		RolloutPolicies:          policies,
		SkippedRollbackDatabases: skippedDBs,
		ReinstallItems:           reinstallItems,
		Warnings:                 planWarnings,
		Items:                    items,
	}
}
