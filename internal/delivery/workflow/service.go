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
	"path"
	"slices"
	"strings"
	"time"

	"hiops/internal/audit"
	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/environment"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/store"

	"github.com/lib/pq"
)

// CheckOutcome reports one executed service health check result.
type CheckOutcome struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Execution string `json:"execution"`
	Target    string `json:"target"`
	Passed    bool   `json:"passed"`
	LatencyMS int64  `json:"latencyMs"`
	Message   string `json:"message"`
}

// Options configures the Track-2 delivery workflow service.
type Options struct {
	DB               *sql.DB
	CredentialKey    string
	VersionService   *version.Service
	SiteService      *site.Service
	ExecutionService *execution.Service
	Routes           *httpx.RouteRegistry

	ProjectAuth func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool)
	ActorAuth   func(http.ResponseWriter, *http.Request) (httpx.Actor, bool)
	// VerifyProtectedTargets validates that every target host in the plan belongs
	// to this environment. Optional during bootstrap; enforced when set.
	VerifyProtectedTargets func(ctx context.Context, envID, projectID, planDigest string, hosts []string) error
	// BeforeStartCommitTx is an optional hook invoked inside the StartExecution transaction
	// right after CreateRunTx and before Commit (used by B06 transactional rollback tests).
	BeforeStartCommitTx func(ctx context.Context, tx *sql.Tx, projectID, runID string) error
}

// Service manages Track-2 backend-authoritative delivery projects and P5-18 acceptance reports.
type Service struct {
	Options
}

// NewService constructs a Track-2 delivery workflow service.
func NewService(opts Options) *Service {
	return &Service{Options: opts}
}

// GateError carries structured backend gate violations for imperative commands.
type GateError struct {
	Status     int
	Message    string
	Violations []httpx.GateViolation
}

func (e *GateError) Error() string { return e.Message }

// Keep the input messages distinct from database and provider errors.
type projectInputError string

func (e projectInputError) Error() string { return string(e) }

// CreateProject creates a new Track-2 delivery workflow project in draft state.
func (s *Service) CreateProject(ctx context.Context, envID string, req CreateProjectRequest, actorID, actorName, actorType string) (Project, error) {
	name := strings.TrimSpace(req.Name)
	if name == "" || len([]rune(name)) > 256 {
		return Project{}, projectInputError("工程名称不能为空且不超过 256 个字符")
	}
	if !ValidScenario(req.Scenario) {
		return Project{}, projectInputError("不支持的交付场景: " + req.Scenario)
	}
	normSel, err := ValidateSelectedServices(req.SelectedServices, false)
	if err != nil {
		return Project{}, err
	}
	product := strings.TrimSpace(req.Product)
	targetVerID := strings.TrimSpace(req.TargetVersionID)
	targetVer := ""
	var fe httpx.FieldErrors
	if targetVerID != "" && s.VersionService != nil {
		pv, err := s.VersionService.GetVersionForEnv(ctx, envID, targetVerID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				fe.Add("targetVersionId", "目标产品版本不存在")
			} else {
				return Project{}, fmt.Errorf("目标产品版本不存在: %w", err)
			}
		} else {
			if pv.DisabledAt != nil {
				fe.Add("targetVersionId", "目标产品版本 "+pv.Version+" 已停用，请选择其他版本，或先在版本库里恢复")
			}
			if product == "" {
				product = pv.Product
			}
			targetVer = pv.Version
		}
	}
	needsVersion := req.Scenario != ScenarioDialingTest && req.Scenario != ScenarioRollback
	if needsVersion && targetVerID == "" {
		fe.Add("targetVersionId", "该交付场景必须指定目标产品版本")
	} else if product == "" && !fe.Any() {
		fe.Add("product", "请填写产品标识或选择目标产品版本")
	}
	if fe.Any() {
		return Project{}, fe.Err()
	}

	selJSON, _ := json.Marshal(nonNilSlice(normSel))
	forceJSON, _ := json.Marshal(nonNilSlice(req.ForceReinstallServices))

	id := store.UID()
	now := time.Now().UTC()
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO delivery_v2_projects(
 id, env_id, name, product, scenario, target_version_id, target_version, status, current_step,
 selected_services, force_reinstall_services, description, created_by, created_at, updated_at
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,'scene_confirm',$9,$10,$11,$12,$13,$13)`,
		id, envID, name, product, req.Scenario, targetVerID, targetVer, StatusDraft,
		selJSON, forceJSON, strings.TrimSpace(req.Description), actorID, now,
	); err != nil {
		return Project{}, fmt.Errorf("创建交付工程失败（名称可能已存在）: %w", err)
	}
	s.appendEvent(ctx, id, envID, "project.created", "scene_confirm", StatusDraft,
		fmt.Sprintf("已创建 %s 交付工程 %s", scenarioLabel(req.Scenario), name), actorID, nil)
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "delivery.project.create", id, map[string]any{
		"name":            name,
		"product":         product,
		"scenario":        req.Scenario,
		"targetVersionId": targetVerID,
	})
	return s.GetProject(ctx, envID, id)
}

// UpdateProjectConfig updates the description and service selection of an editable project.
func (s *Service) UpdateProjectConfig(ctx context.Context, envID, projectID string, req UpdateProjectConfigRequest, actorID, actorName, actorType string) (Project, error) {
	proj, err := s.loadProjectRow(ctx, envID, projectID)
	if err != nil {
		return Project{}, err
	}
	if proj.PlanFrozen || proj.Status == StatusRunning || proj.Status == StatusAccepted || proj.Status == StatusAbandoned {
		return Project{}, &GateError{
			Status:  http.StatusConflict,
			Message: "计划已冻结或工程已进入执行/终态，不可再修改工程配置",
			Violations: []httpx.GateViolation{{
				Code:    "plan_frozen",
				Message: "启动执行后的计划不可修改，请先新建工程或回滚",
			}},
		}
	}
	if req.Description != nil {
		proj.Description = strings.TrimSpace(*req.Description)
	}
	if req.SelectedServices != nil {
		normSel, serr := ValidateSelectedServices(req.SelectedServices, true)
		if serr != nil {
			return Project{}, serr
		}
		proj.SelectedServices = normSel
	}
	if req.ForceReinstallServices != nil {
		proj.ForceReinstall = req.ForceReinstallServices
	}
	selJSON, _ := json.Marshal(nonNilSlice(proj.SelectedServices))
	forceJSON, _ := json.Marshal(nonNilSlice(proj.ForceReinstall))
	if _, err := s.DB.ExecContext(ctx, `UPDATE delivery_v2_projects
 SET description=$3, selected_services=$4, force_reinstall_services=$5, updated_at=now()
 WHERE env_id=$1 AND id=$2 AND plan_frozen=false`,
		envID, projectID, proj.Description, selJSON, forceJSON,
	); err != nil {
		return Project{}, err
	}
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "delivery.project.update", projectID, map[string]any{
		"selectedCount": len(proj.SelectedServices),
	})
	return s.GetProject(ctx, envID, projectID)
}

const projectDefaultLimit = 50

type projectFilter struct {
	env, subject, actor, search, scenario, status string
}
type projectCursor struct {
	ID    string    `json:"id"`
	At    time.Time `json:"at"`
	Scope string    `json:"scope"`
}
type projectPage struct {
	Items      []Project `json:"items"`
	NextCursor string    `json:"nextCursor,omitempty"`
}

// A continuation carries no authority. Bind it to this user's list, not
// to any of the ledger routes, and reapply all predicates on each page.
func (q projectFilter) cursor(id string, at time.Time) string {
	at = at.UTC()
	raw, _ := json.Marshal([]any{projectsPath, q.subject, q.actor, q.env, q.search, q.scenario, q.status, id, at})
	return httpx.EncodeCursor(projectCursor{ID: id, At: at, Scope: store.TokenDigest(string(raw))})
}

// ListProjectsForTest retains the first-page contract for existing Go callers.
func (s *Service) ListProjectsForTest(ctx context.Context, envID, query, scenario, status string, limit int) ([]Project, error) {
	q := projectFilter{env: envID, search: strings.TrimSpace(query), scenario: strings.TrimSpace(scenario), status: strings.TrimSpace(status)}
	page, err := s.listProjects(ctx, q, projectCursor{}, limit)
	return page.Items, err
}

func (s *Service) listProjects(ctx context.Context, q projectFilter, after projectCursor, limit int) (projectPage, error) {
	if limit <= 0 || limit > httpx.MaxPageSize {
		limit = projectDefaultLimit
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT `+projectColumns+`,
 coalesce((SELECT r.id FROM delivery_acceptance_reports r WHERE r.project_id=delivery_v2_projects.id AND r.env_id=delivery_v2_projects.env_id), '')
FROM delivery_v2_projects
WHERE env_id=$1
 AND ($2='' OR scenario=$2)
 AND ($3='' OR status=$3)
 AND ($4='' OR strpos(lower(id),lower($4))>0 OR strpos(lower(name),lower($4))>0
      OR strpos(lower(product),lower($4))>0 OR strpos(lower(target_version),lower($4))>0)
 AND ($5='' OR (created_at,id)<($6,$5))
ORDER BY created_at DESC,id DESC LIMIT $7`, q.env, q.scenario, q.status, q.search, after.ID, after.At, limit+1)
	if err != nil {
		return projectPage{}, err
	}
	defer rows.Close()
	page := projectPage{Items: make([]Project, 0, limit)}
	for rows.Next() {
		var repID string
		p, err := scanProjectRow(rows, &repID)
		if err != nil {
			return projectPage{}, err
		}
		p.AcceptanceReportID = repID
		if len(page.Items) == limit {
			last := page.Items[limit-1]
			page.NextCursor = q.cursor(last.ID, last.CreatedAt)
			continue
		}
		decorateProjectMeta(&p)
		page.Items = append(page.Items, p)
	}
	if err := rows.Err(); err != nil {
		return projectPage{}, err
	}
	return page, nil
}

// GetProject loads the full Track-2 project with synced execution state, evaluated backend
// step tree, plan items, summary, waivers, and allowed commands.
func (s *Service) GetProject(ctx context.Context, envID, projectID string) (Project, error) {
	proj, err := s.loadProjectRow(ctx, envID, projectID)
	if err != nil {
		return Project{}, err
	}
	if ((proj.Status == StatusRunning || proj.Status == StatusStopped) && proj.ExecutionRunID != "") || (proj.Status == StatusVerifying && proj.VerifyRunID != "") {
		_ = s.syncExecution(ctx, envID, projectID, false)
		if refreshed, rerr := s.loadProjectRow(ctx, envID, projectID); rerr == nil {
			proj = refreshed
		}
	}
	if err := loadProjectDetails(ctx, s.DB, &proj); err != nil {
		return Project{}, err
	}
	var violations []httpx.GateViolation
	var reasons []string
	paramsValid := true
	if proj.Status != StatusAccepted && proj.Status != StatusAbandoned {
		_, violations = s.projectPrechecks(ctx, proj, proj.PlanItems)
		for _, v := range violations {
			reasons = append(reasons, v.Message)
		}
		if proj.Scenario != ScenarioRollback && proj.Scenario != ScenarioDialingTest && s.SiteService != nil {
			sp, err := s.SiteService.GetSitePlan(ctx, envID, proj.Product, proj.TargetVersionID)
			paramsValid = err == nil && len(sp.ValidationErrors) == 0
		}
	}
	return projectView(EvalContext{
		Project: proj, ParamsValid: paramsValid, PrecheckOK: len(violations) == 0,
		PrecheckReason: strings.Join(reasons, "；"), StopReason: s.lastStopReason(ctx, envID, projectID, proj.Status),
	}, s.loadServiceSpecsForPlan(ctx, proj, proj.PlanItems, nil)), nil
}

// Both the start response and a subsequent GET expose the same plan details.
// The caller chooses whether to read the admitted transaction or the latest state.
func loadProjectDetails(ctx context.Context, q queryRunner, proj *Project) error {
	items, err := loadPlanItemsWith(ctx, q, proj.EnvID, proj.ID)
	if err != nil {
		return err
	}
	if err := populatePlanItemAttempts(ctx, q, items); err != nil {
		return err
	}
	waivers, err := loadWaiversWith(ctx, q, proj.ID)
	if err != nil {
		return err
	}
	proj.PlanItems, proj.Waivers = items, waivers
	err = q.QueryRowContext(ctx, `SELECT id FROM delivery_acceptance_reports WHERE project_id=$1 AND env_id=$2`, proj.ID, proj.EnvID).Scan(&proj.AcceptanceReportID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	return err
}

func projectView(ec EvalContext, specs map[string]version.ServiceSpec) Project {
	decorateProjectMeta(&ec.Project)
	ec.PlanItems = ec.Project.PlanItems
	summary := computeProjectSummary(ec.Project, ec.PlanItems)
	ec.Summary = summary
	ec.Project.Summary = &summary
	proj := ec.Project
	proj.StepTree = EvaluateStepTree(ec)
	proj.AllowedActions = computeAllowedActions(proj, summary, ec.PrecheckOK && ec.ParamsValid)
	proj.SuggestedTimeoutSeconds = ComputeOverallTimeoutSeconds(proj.Scenario, proj.PlanItems, specs, 0)
	proj.RolloutPolicies = ComputeRolloutPolicies(proj.Scenario, proj.PlanItems, specs, ExecutionOverrides{})
	proj.SkippedRollbackDatabases, proj.Warnings, proj.ReinstallItems = SummarizePlanNotices(proj.Scenario, proj.PlanItems)
	return proj
}

// GeneratePlan computes and persists the deterministic delivery plan for a project.
func (s *Service) GeneratePlan(ctx context.Context, envID, projectID string, forceReinstall []string, actorID, actorName, actorType string) (DeliveryPlan, error) {
	proj, err := s.loadProjectRow(ctx, envID, projectID)
	if err != nil {
		return DeliveryPlan{}, err
	}
	if err := ValidateProjectCommandState("plan", proj.Status, proj.PlanFrozen); err != nil {
		return DeliveryPlan{}, err
	}
	before := proj
	old, err := loadPlanItemsWith(ctx, s.DB, envID, projectID)
	if err != nil {
		return DeliveryPlan{}, err
	}
	for _, it := range old {
		if it.ExecutionStatus == execution.StatusSucceeded || it.ExecutionStatus == execution.StatusSucceededWithWarnings {
			return DeliveryPlan{}, &GateError{Status: http.StatusConflict, Message: "已有成功记录，请使用重新规划保留历史"}
		}
	}
	if len(forceReinstall) > 0 {
		proj.ForceReinstall = forceReinstall
	}
	items, pv, err := s.buildPlanItems(ctx, proj)
	if err != nil {
		return DeliveryPlan{}, err
	}
	targetVerID := proj.TargetVersionID
	targetVer := proj.TargetVersion
	if targetVerID == "" && pv.ID != "" && proj.Scenario != ScenarioRollback && proj.Scenario != ScenarioDialingTest {
		targetVerID = pv.ID
		targetVer = pv.Version
	}
	digest := ComputePlanDigest(proj.Product, proj.Scenario, targetVerID, items)
	forceJSON, _ := json.Marshal(nonNilSlice(proj.ForceReinstall))

	tx, batch, err := s.beginPlanChange(ctx, before, old, "plan", actorID, actorName, actorType)
	if err != nil {
		return DeliveryPlan{}, err
	}
	defer tx.Rollback()
	if err := resolvePlanScripts(ctx, tx, batch, before, items, false, nil); err != nil {
		return DeliveryPlan{}, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM delivery_v2_plan_items WHERE project_id=$1 AND env_id=$2`, projectID, envID); err != nil {
		return DeliveryPlan{}, err
	}
	for _, it := range items {
		depsJSON, _ := json.Marshal(nonNilSlice(it.DependsOn))
		specJSON, _ := json.Marshal(nonNilMap(it.Spec))
		diffCatsJSON, _ := json.Marshal(nonNilSlice(it.DiffCategories))
		if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_v2_plan_items(
 id, project_id, env_id, seq, service_name, target_key, target_kind, action, reinstall, diff_categories,
 from_version, to_version, to_version_id, tier, depends_on, deploy_mode, template_ref, script_name,
 manifest_revision_id, render_digest, artifact_ref, artifact_digest, replicas, spec, execution_status, check_status, reason, template_version, plan_issue
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29)`,
			it.ID, projectID, envID, it.Seq, it.ServiceName, it.TargetKey, it.TargetKind, it.Action, it.Reinstall, diffCatsJSON,
			it.FromVersion, it.ToVersion, it.ToVersionID, it.Tier, depsJSON, it.DeployMode, it.TemplateRef, it.ScriptName,
			it.ManifestRevisionID, it.RenderDigest, it.ArtifactRef, it.ArtifactDigest, it.Replicas, specJSON, it.ExecutionStatus, it.CheckStatus, it.Reason, it.TemplateVersion, it.PlanIssue,
		); err != nil {
			return DeliveryPlan{}, err
		}
	}
	nextStep := "prepare"
	if proj.Scenario == ScenarioDialingTest {
		nextStep = "execute"
	}
	if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_projects
 SET status=$3, current_step=$4, target_version_id=$5, target_version=$6, plan_digest=$7,
  force_reinstall_services=$8, updated_at=now()
 WHERE env_id=$1 AND id=$2`,
		envID, projectID, StatusPlanned, nextStep, targetVerID, targetVer, digest, forceJSON,
	); err != nil {
		return DeliveryPlan{}, err
	}
	execCount, skipCount := countPlanActions(items)
	if err := s.appendEventTx(ctx, tx, projectID, envID, "plan.generated", "scene_confirm", StatusPlanned,
		fmt.Sprintf("已生成交付计划（待执行 %d 项，跳过 %d 项，摘要 %s）", execCount, skipCount, shortDigest(digest)), actorID,
		map[string]any{"planDigest": digest, "executable": execCount, "skipped": skipCount}); err != nil {
		return DeliveryPlan{}, planWriteError()
	}
	if err := recordPlanAudit(ctx, tx, envID, actorID, actorName, actorType, "delivery.plan.generate", projectID, map[string]any{
		"planDigest": digest,
		"scenario":   proj.Scenario,
		"executable": execCount,
		"skipped":    skipCount,
	}); err != nil {
		return DeliveryPlan{}, planWriteError()
	}
	if err := tx.Commit(); err != nil {
		return DeliveryPlan{}, planWriteError()
	}
	svcSpecs := s.loadServiceSpecsForPlan(ctx, proj, items, map[string]version.ProductVersion{pv.ID: pv})
	skippedDBs, planWarnings, reinstallItems := SummarizePlanNotices(proj.Scenario, items)
	return DeliveryPlan{
		ProjectID:                projectID,
		EnvID:                    envID,
		Product:                  proj.Product,
		Scenario:                 proj.Scenario,
		TargetVersionID:          targetVerID,
		TargetVersion:            targetVer,
		PlanDigest:               digest,
		Frozen:                   false,
		ExecutableCount:          execCount,
		SkippedCount:             skipCount,
		SuggestedTimeoutSeconds:  ComputeOverallTimeoutSeconds(proj.Scenario, items, svcSpecs, 0),
		RolloutPolicies:          ComputeRolloutPolicies(proj.Scenario, items, svcSpecs, ExecutionOverrides{}),
		SkippedRollbackDatabases: skippedDBs,
		ReinstallItems:           reinstallItems,
		Warnings:                 planWarnings,
		Items:                    items,
	}, nil
}

// GetPlan returns the persisted plan preview and canonical digest for a project.
func (s *Service) GetPlan(ctx context.Context, envID, projectID string) (DeliveryPlan, error) {
	proj, err := s.loadProjectRow(ctx, envID, projectID)
	if err != nil {
		return DeliveryPlan{}, err
	}
	items, err := loadPlanItemsWith(ctx, s.DB, envID, projectID)
	if err != nil {
		return DeliveryPlan{}, err
	}
	execCount, skipCount := countPlanActions(items)
	svcSpecs := s.loadServiceSpecsForPlan(ctx, proj, items, nil)
	skippedDBs, planWarnings, reinstallItems := SummarizePlanNotices(proj.Scenario, items)
	return DeliveryPlan{
		ProjectID:                projectID,
		EnvID:                    envID,
		Product:                  proj.Product,
		Scenario:                 proj.Scenario,
		TargetVersionID:          proj.TargetVersionID,
		TargetVersion:            proj.TargetVersion,
		PlanDigest:               proj.PlanDigest,
		Frozen:                   proj.PlanFrozen,
		ExecutableCount:          execCount,
		SkippedCount:             skipCount,
		SuggestedTimeoutSeconds:  ComputeOverallTimeoutSeconds(proj.Scenario, items, svcSpecs, 0),
		RolloutPolicies:          ComputeRolloutPolicies(proj.Scenario, items, svcSpecs, ExecutionOverrides{}),
		SkippedRollbackDatabases: skippedDBs,
		ReinstallItems:           reinstallItems,
		Warnings:                 planWarnings,
		Items:                    items,
	}, nil
}

// ReplanProject discards non-succeeded plan items while preserving already-succeeded items as
// historical evidence, regenerates remaining items from live inventory and site planning, and
// unfreezes the plan back to "planned" status under a FOR UPDATE row lock (任务书 Z5 第 2 条).
func (s *Service) ReplanProject(ctx context.Context, envID, projectID string, forceReinstall []string, actorID, actorName, actorType string) (DeliveryPlan, error) {
	preProj, err := s.loadProjectRow(ctx, envID, projectID)
	if err != nil {
		return DeliveryPlan{}, err
	}
	if err := ValidateProjectCommandState("replan", preProj.Status, preProj.PlanFrozen); err != nil {
		return DeliveryPlan{}, err
	}
	before := preProj
	existingItems, err := loadPlanItemsWith(ctx, s.DB, envID, projectID)
	if err != nil {
		return DeliveryPlan{}, err
	}
	if len(forceReinstall) > 0 {
		preProj.ForceReinstall = forceReinstall
	}
	freshItems, pv, err := s.buildPlanItems(ctx, preProj)
	if err != nil {
		return DeliveryPlan{}, err
	}
	targetVerID := preProj.TargetVersionID
	targetVer := preProj.TargetVersion
	if targetVerID == "" && pv.ID != "" && preProj.Scenario != ScenarioRollback && preProj.Scenario != ScenarioDialingTest {
		targetVerID = pv.ID
		targetVer = pv.Version
	}

	tx, batch, err := s.beginPlanChange(ctx, before, existingItems, "replan", actorID, actorName, actorType)
	if err != nil {
		return DeliveryPlan{}, err
	}
	defer tx.Rollback()
	// Preserve already-succeeded items as immutable history; discard pending/failed/unconfirmed items.
	var keptItems []PlanItem
	succeededKey := map[string]bool{}
	for _, it := range existingItems {
		if it.ExecutionStatus == execution.StatusSucceeded || it.ExecutionStatus == execution.StatusSucceededWithWarnings {
			keptItems = append(keptItems, it)
			succeededKey[it.ServiceName+"|"+it.TargetKey] = true
		}
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM delivery_v2_plan_items
 WHERE project_id=$1 AND env_id=$2 AND execution_status NOT IN ('succeeded','succeeded_with_warnings')`, projectID, envID); err != nil {
		return DeliveryPlan{}, err
	}

	// Keep original IDs, sequence numbers and execution receipts untouched.
	seq := 0
	for _, kept := range keptItems {
		seq = max(seq, kept.Seq)
	}
	allItems := keptItems
	for _, fresh := range freshItems {
		if succeededKey[fresh.ServiceName+"|"+fresh.TargetKey] {
			continue
		}
		seq++
		fresh.Seq = seq
		if fresh.ID == "" {
			fresh.ID = store.UID()
		}
		depsJSON, _ := json.Marshal(nonNilSlice(fresh.DependsOn))
		specJSON, _ := json.Marshal(nonNilMap(fresh.Spec))
		diffCatsJSON, _ := json.Marshal(nonNilSlice(fresh.DiffCategories))
		if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_v2_plan_items(
 id, project_id, env_id, seq, service_name, target_key, target_kind, action, reinstall, diff_categories,
 from_version, to_version, to_version_id, tier, depends_on, deploy_mode, template_ref, script_name,
 manifest_revision_id, render_digest, artifact_ref, artifact_digest, replicas, spec, execution_status, check_status, reason, template_version, plan_issue
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29)`,
			fresh.ID, projectID, envID, fresh.Seq, fresh.ServiceName, fresh.TargetKey, fresh.TargetKind, fresh.Action, fresh.Reinstall, diffCatsJSON,
			fresh.FromVersion, fresh.ToVersion, fresh.ToVersionID, fresh.Tier, depsJSON, fresh.DeployMode, fresh.TemplateRef, fresh.ScriptName,
			fresh.ManifestRevisionID, fresh.RenderDigest, fresh.ArtifactRef, fresh.ArtifactDigest, fresh.Replicas, specJSON, fresh.ExecutionStatus, fresh.CheckStatus, fresh.Reason, fresh.TemplateVersion, fresh.PlanIssue,
		); err != nil {
			return DeliveryPlan{}, err
		}
		allItems = append(allItems, fresh)
	}

	if err := resolvePlanScripts(ctx, tx, batch, before, allItems, false, nil); err != nil {
		return DeliveryPlan{}, err
	}
	digest := ComputePlanDigest(preProj.Product, preProj.Scenario, targetVerID, allItems)
	forceJSON, _ := json.Marshal(nonNilSlice(preProj.ForceReinstall))
	nextStep := "prepare"
	if preProj.Scenario == ScenarioDialingTest {
		nextStep = "execute"
	}
	if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_projects
 SET status=$3, plan_frozen=false, current_step=$4, target_version_id=$5, target_version=$6,
     plan_digest=$7, force_reinstall_services=$8, execution_run_id='', updated_at=now()
 WHERE env_id=$1 AND id=$2`,
		envID, projectID, StatusPlanned, nextStep, targetVerID, targetVer, digest, forceJSON,
	); err != nil {
		return DeliveryPlan{}, err
	}
	execCount, skipCount := countPlanActions(allItems)
	if err := s.appendEventTx(ctx, tx, projectID, envID, "plan.replanned", nextStep, StatusPlanned,
		fmt.Sprintf("已重新规划交付计划（保留已完成 %d 项，当前待执行 %d 项，摘要 %s）", len(keptItems), execCount, shortDigest(digest)), actorID,
		map[string]any{"planDigest": digest, "keptSucceeded": len(keptItems), "executable": execCount, "skipped": skipCount}); err != nil {
		return DeliveryPlan{}, planWriteError()
	}
	if err := recordPlanAudit(ctx, tx, envID, actorID, actorName, actorType, "delivery.plan.replan", projectID, map[string]any{
		"planDigest":    digest,
		"keptSucceeded": len(keptItems),
		"executable":    execCount,
		"skipped":       skipCount,
	}); err != nil {
		return DeliveryPlan{}, planWriteError()
	}
	if err := tx.Commit(); err != nil {
		return DeliveryPlan{}, planWriteError()
	}
	svcSpecs := s.loadServiceSpecsForPlan(ctx, preProj, allItems, map[string]version.ProductVersion{pv.ID: pv})
	skippedDBs, planWarnings, reinstallItems := SummarizePlanNotices(preProj.Scenario, allItems)
	return DeliveryPlan{
		ProjectID:                projectID,
		EnvID:                    envID,
		Product:                  preProj.Product,
		Scenario:                 preProj.Scenario,
		TargetVersionID:          targetVerID,
		TargetVersion:            targetVer,
		PlanDigest:               digest,
		Frozen:                   false,
		ExecutableCount:          execCount,
		SkippedCount:             skipCount,
		SuggestedTimeoutSeconds:  ComputeOverallTimeoutSeconds(preProj.Scenario, allItems, svcSpecs, 0),
		RolloutPolicies:          ComputeRolloutPolicies(preProj.Scenario, allItems, svcSpecs, ExecutionOverrides{}),
		SkippedRollbackDatabases: skippedDBs,
		ReinstallItems:           reinstallItems,
		Warnings:                 planWarnings,
		Items:                    allItems,
	}, nil
}

// StartExecution enforces ALL backend gates (row-locked state transition, precheck gate,
// host-in-environment check, B05 parameter snapshot), auto-registers version scripts into ops_scripts,
// atomically freezes plan_digest & plan_frozen=true, and creates the P5-15 Execution Kernel run
// inside the SAME transaction (B06 / Z5).
func (s *Service) StartExecution(ctx context.Context, envID, projectID, actorID, actorName, actorType string, opts ...ExecutionOverrides) (Project, error) {
	var ov ExecutionOverrides
	if len(opts) > 0 {
		ov = opts[0]
	}
	// Pre-load read-only context (immutable product versions & gate checks) outside FOR UPDATE tx
	// so concurrent callers never exhaust the connection pool while waiting on row locks.
	preProj, err := s.loadProjectRow(ctx, envID, projectID)
	if err != nil {
		return Project{}, err
	}
	if err := ValidateProjectCommandState("start", preProj.Status, preProj.PlanFrozen); err != nil {
		return Project{}, err
	}
	preItems, err := loadPlanItemsWith(ctx, s.DB, envID, projectID)
	if err != nil {
		return Project{}, err
	}
	if len(preItems) == 0 || preProj.PlanDigest == "" {
		return Project{}, &GateError{
			Status:  http.StatusUnprocessableEntity,
			Message: "请先生成交付计划后再启动执行",
			Violations: []httpx.GateViolation{{
				Code:    "plan_missing",
				Message: "尚未生成交付计划",
			}},
		}
	}

	approvedParams, precheckIssues := s.projectPrechecks(ctx, preProj, preItems)
	if len(precheckIssues) > 0 {
		return Project{}, &GateError{Status: http.StatusUnprocessableEntity, Message: "启动执行前门控校验未通过", Violations: precheckIssues}
	}

	if err := checkUnconfirmedItems(preItems); err != nil {
		return Project{}, err
	}
	if err := checkPlanIssues(preItems); err != nil {
		return Project{}, err
	}
	if pendingRemoval(preItems) {
		return Project{}, &GateError{Status: http.StatusConflict, Message: manualRemovalReason}
	}
	toStart := preItems
	if preProj.Scenario == ScenarioRollback {
		toStart = slices.DeleteFunc(slices.Clone(preItems), func(it PlanItem) bool { return !needsExecution(it) })
	}
	pvCache, err := s.loadPlanVersions(ctx, preProj, toStart)
	if err != nil {
		return Project{}, err
	}
	chains, err := s.prepareSources(ctx, preProj, toStart, pvCache)
	if err != nil {
		return Project{}, err
	}

	// Read-only backend gate enforcement for deploy / upgrade / scaleOut / rollback:
	if preProj.Scenario != ScenarioDialingTest {
		var violations []httpx.GateViolation
		if s.VerifyProtectedTargets != nil {
			hosts := extractPlanHosts(toStart)
			if verr := s.VerifyProtectedTargets(ctx, envID, projectID, preProj.PlanDigest, hosts); verr != nil {
				violations = append(violations, httpx.GateViolation{
					Code:    "protected_target_approval_required",
					Message: verr.Error(),
				})
			}
		}
		if len(violations) > 0 {
			return Project{}, &GateError{
				Status:     http.StatusUnprocessableEntity,
				Message:    "启动执行前门控校验未通过",
				Violations: violations,
			}
		}
	}

	// All preloaded inputs are compared again under the registry and project locks.
	tx, batch, err := s.beginPlanChange(ctx, preProj, preItems, "start", actorID, actorName, actorType)
	if err != nil {
		return Project{}, err
	}
	defer tx.Rollback()
	proj, items := preProj, preItems
	liveDigest := ComputePlanDigest(proj.Product, proj.Scenario, proj.TargetVersionID, items)
	if proj.PlanFrozen && liveDigest != proj.PlanDigest {
		return Project{}, &GateError{
			Status:  http.StatusConflict,
			Message: "交付计划内容与已冻结摘要不一致，拒绝执行",
			Violations: []httpx.GateViolation{{
				Code:    "plan_digest_mismatch",
				Message: "计划冻结后发生变更，请执行“重新规划”后再启动执行",
			}},
		}
	}
	proj.PlanDigest = liveDigest

	if proj.Scenario == ScenarioDialingTest {
		if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_projects SET plan_digest=$3, plan_frozen=true, current_step='execute', updated_at=now() WHERE env_id=$1 AND id=$2`, envID, projectID, liveDigest); err != nil {
			return Project{}, err
		}
		if err := tx.Commit(); err != nil {
			return Project{}, err
		}
		return s.VerifyProject(ctx, envID, projectID, actorID, actorName, actorType)
	}

	var execItems []PlanItem
	for _, it := range items {
		if !needsExecution(it) {
			continue
		}
		execItems = append(execItems, it)
	}

	snap, err := s.createParamSnapshotTx(ctx, tx, proj)
	if err != nil {
		return Project{}, err
	}
	proj.ParamSnapshotID = snap.ID

	if approvedParams != "" && approvedParams != snap.Digest {
		return Project{}, &GateError{Status: http.StatusUnprocessableEntity, Message: "启动执行前门控校验未通过",
			Violations: []httpx.GateViolation{changedParamsViolation()}}
	}

	// P5-20 #4 / B24: Re-verify every container plan item's active manifest revision & re-rendered digest
	// against the frozen plan before dispatching (rejects post-plan manifest edits or unhandled proposals).
	for _, it := range execItems {
		if it.TargetKind != "container" || it.Action == ActionRemove {
			continue
		}
		if strings.TrimSpace(it.ManifestRevisionID) == "" || strings.TrimSpace(it.RenderDigest) == "" {
			return Project{}, &GateError{
				Status:  http.StatusConflict,
				Message: fmt.Sprintf("容器服务 %s 的计划项缺少清单修订绑定，请重新生成计划", it.ServiceName),
				Violations: []httpx.GateViolation{{
					Gate:    "k8s_manifest",
					Code:    "K8S_MANIFEST_UNBOUND",
					Message: fmt.Sprintf("服务 %s 未绑定容器清单修订摘要", it.ServiceName),
					Target:  it.ServiceName,
				}},
			}
		}
		activeRev, hasActive, aerr := k8s.GetActiveRevision(ctx, s.DB, envID, it.ServiceName)
		if aerr != nil || !hasActive || activeRev.ID != it.ManifestRevisionID {
			return Project{}, &GateError{
				Status:  http.StatusConflict,
				Message: fmt.Sprintf("容器服务 %s 的生效清单修订在计划生成后已变更，请重新规划后再执行", it.ServiceName),
				Violations: []httpx.GateViolation{{
					Gate:    "k8s_manifest",
					Code:    "K8S_MANIFEST_REVISION_CHANGED",
					Message: "计划绑定的容器清单修订已不是当前生效修订",
					Target:  it.ServiceName,
				}},
			}
		}
		cluster, hasCluster, cerr := environment.ResolveK8sCluster(ctx, s.DB, s.CredentialKey, envID)
		if cerr != nil || !hasCluster {
			return Project{}, &GateError{
				Status:  http.StatusUnprocessableEntity,
				Message: "当前环境尚未配置已启用的 Kubernetes 集群集成（k8s_cluster）",
				Violations: []httpx.GateViolation{{
					Gate:    "k8s_cluster",
					Code:    "K8S_CLUSTER_UNCONFIGURED",
					Message: "当前环境尚未配置容器集群",
					Target:  it.ServiceName,
				}},
			}
		}
		verID := it.ToVersionID
		if verID == "" {
			verID = proj.TargetVersionID
		}
		pv := pvCache[verID]
		if pv.ID == "" && verID != "" && s.VersionService != nil {
			if loaded, lerr := s.VersionService.GetVersionForEnv(ctx, proj.EnvID, verID); lerr == nil {
				pv = loaded
				pvCache[verID] = loaded
			}
		}
		bundle, rerr := k8s.RenderManifests([]byte(activeRev.Content), k8s.RenderOptions{
			EnvID:            envID,
			ServiceName:      it.ServiceName,
			RevisionID:       activeRev.ID,
			Namespace:        cluster.Namespace,
			Replicas:         it.Replicas,
			Spec:             it.Spec,
			RegistryHost:     cluster.ImageRegistryHost,
			Params:           FlattenSnapshotParams(snap.Plain, it.ServiceName),
			VersionArtifacts: pv.Artifacts,
		})
		if rerr != nil || !strings.EqualFold(bundle.RenderDigest, it.RenderDigest) {
			return Project{}, &GateError{
				Status:  http.StatusConflict,
				Message: fmt.Sprintf("容器服务 %s 的容器清单重新渲染摘要与冻结计划不一致，请重新规划后再执行", it.ServiceName),
				Violations: []httpx.GateViolation{{
					Gate:    "k8s_manifest",
					Code:    "K8S_RENDER_DIGEST_MISMATCH",
					Message: "容器清单或参数在计划生成后已变更，拒绝执行",
					Target:  it.ServiceName,
				}},
			}
		}
	}

	if len(execItems) == 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_projects
 SET status=$3, plan_digest=$4, plan_frozen=true, param_snapshot_id=$5, current_step='verify', updated_at=now() WHERE env_id=$1 AND id=$2`,
			envID, projectID, StatusPendingAcceptance, liveDigest, snap.ID); err != nil {
			return Project{}, err
		}
		if err := tx.Commit(); err != nil {
			return Project{}, err
		}
		return s.GetProject(ctx, envID, projectID)
	}

	if err := resolvePlanScripts(ctx, tx, batch, proj, execItems, false, pvCache); err != nil {
		return Project{}, err
	}
	if err := lockPlanSourcesTx(ctx, tx, proj, execItems, chains); err != nil {
		return Project{}, err
	}
	var kernelItems []PlanItem
	var manualRemoveIDs []string
	for _, it := range execItems {
		if it.Action == ActionRemove && it.ScriptName == "" {
			manualRemoveIDs = append(manualRemoveIDs, it.ID)
		} else {
			kernelItems = append(kernelItems, it)
		}
	}
	if len(manualRemoveIDs) > 0 {
		if err := writePlanRows(ctx, tx, len(manualRemoveIDs), `UPDATE delivery_v2_plan_items
 SET execution_status=$4, reason=$5 WHERE env_id=$1 AND project_id=$2 AND id=ANY($3)`,
			envID, projectID, pq.Array(manualRemoveIDs), ExecStatusPendingManualConfirm,
			"版本未提供卸载脚本，请在主机手工处理后点击“确认已下线”"); err != nil {
			return Project{}, err
		}
	}

	var run execution.Run
	var overallTimeout int
	if len(kernelItems) == 0 && len(manualRemoveIDs) > 0 {
		if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_projects
 SET status=$3, plan_digest=$4, plan_frozen=true, current_step='deploy_run', param_snapshot_id=$5, updated_at=now()
 WHERE env_id=$1 AND id=$2`, proj.EnvID, proj.ID, StatusRunning, proj.PlanDigest, snap.ID); err != nil {
			return Project{}, err
		}
	} else {
		run, overallTimeout, err = s.dispatchKernelRunTx(ctx, tx, proj, kernelItems, pvCache, chains, snap.ID, actorID, ov)
		if err != nil {
			return Project{}, err
		}
		if s.BeforeStartCommitTx != nil {
			if hookErr := s.BeforeStartCommitTx(ctx, tx, proj.ID, run.ID); hookErr != nil {
				return Project{}, hookErr
			}
		}
	}
	// B07: StartExecution commits and returns HTTP 202 immediately without running AdvanceRun
	// synchronously inside the HTTP handler. Background execution.advance + delivery.sync drive
	// execution and progress events.
	startPayload := map[string]any{
		"itemCount":                len(execItems),
		"planDigest":               proj.PlanDigest,
		"paramSnapshotId":          snap.ID,
		"paramSnapshotDigest":      snap.Digest,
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
	if err := s.appendEventTx(ctx, tx, projectID, envID, "execution.started", "deploy_run", StatusRunning,
		fmt.Sprintf("已通过统一执行内核启动 %d 个服务实例的%s执行（参数快照 %s，整体超时 %d 秒）", len(execItems), scenarioLabel(proj.Scenario), shortDigest(snap.Digest), overallTimeout), actorID,
		startPayload); err != nil {
		return Project{}, planWriteError()
	}
	if err := recordPlanAudit(ctx, tx, envID, actorID, actorName, actorType, "delivery.project.start", projectID, map[string]any{
		"itemCount":             len(execItems),
		"planDigest":            proj.PlanDigest,
		"overallTimeoutSeconds": overallTimeout,
	}); err != nil {
		return Project{}, planWriteError()
	}
	// Return the state admitted by this transaction. A new GetProject here
	// would synchronously reconcile the run and repeat the prechecks, racing
	// the scheduler and potentially reporting failure after a successful commit.
	started, err := s.lockProjectRowTx(ctx, tx, envID, projectID)
	if err != nil {
		return Project{}, planWriteError()
	}
	if err := loadProjectDetails(ctx, tx, &started); err != nil {
		return Project{}, planWriteError()
	}
	if err := tx.Commit(); err != nil {
		return Project{}, planWriteError()
	}
	// The start gate already checked the plan and non-waivable parameters.
	// Later GETs evaluate the then-current inputs independently.
	specs := s.loadServiceSpecsForPlan(ctx, started, started.PlanItems, pvCache)
	return projectView(EvalContext{Project: started, ParamsValid: true, PrecheckOK: true}, specs), nil
}

func (s *Service) loadServiceSpecsForPlan(ctx context.Context, proj Project, items []PlanItem, pvCache map[string]version.ProductVersion) map[string]version.ServiceSpec {
	specs := map[string]version.ServiceSpec{}
	seenVer := map[string]bool{}
	loadVer := func(verID string) {
		if verID == "" || seenVer[verID] {
			return
		}
		seenVer[verID] = true
		var pv version.ProductVersion
		var ok bool
		if pvCache != nil {
			pv, ok = pvCache[verID]
		}
		if !ok && s.VersionService != nil {
			if loaded, err := s.VersionService.GetVersionForEnv(ctx, proj.EnvID, verID); err == nil {
				pv = loaded
				ok = true
			}
		}
		if ok {
			for _, sv := range pv.Services {
				if _, exists := specs[sv.Name]; !exists {
					specs[sv.Name] = sv
				}
			}
		}
	}
	for _, it := range items {
		loadVer(it.ToVersionID)
	}
	loadVer(proj.TargetVersionID)
	return specs
}

func (s *Service) dispatchKernelRunTx(ctx context.Context, tx *sql.Tx, proj Project, execItems []PlanItem, pvCache map[string]version.ProductVersion, chains map[string][]SQLRollbackStep, paramSnapshotID, actorID string, ov ExecutionOverrides) (execution.Run, int, error) {
	if s.ExecutionService == nil {
		return execution.Run{}, 0, errors.New("未挂载统一执行内核服务")
	}
	if pvCache == nil {
		pvCache = map[string]version.ProductVersion{}
	}
	getPV := func(verID string) (version.ProductVersion, error) {
		if verID == "" {
			verID = proj.TargetVersionID
		}
		if pv, ok := pvCache[verID]; ok {
			return pv, nil
		}
		pv, err := s.VersionService.GetVersionForEnv(ctx, proj.EnvID, verID)
		if err != nil {
			return version.ProductVersion{}, err
		}
		pvCache[verID] = pv
		return pv, nil
	}

	// B11: Group executable items sharing (serviceName, action, toVersionID) into ONE kernel step
	// so failurePolicy (batchSize / maxConcurrency / failureTolerancePercent) governs rolling batches!
	groups := GroupPlanItemsForExecution(execItems)
	// Decision D4 (P5-20): strict outer tier barriers (M1->M2->M3 forward, M3->M2->M1 rollback),
	// sequential M1/M2 fail-fast, parallel M3 with intra-tier dependency skipping only.
	d4StepDeps := BuildMergedStepDAGDeps(groups, proj.Scenario == ScenarioRollback)

	stageRoot := "/var/lib/hiops/stage"
	var envStageRoot string
	if tx.QueryRowContext(ctx, `SELECT coalesce(nullif(stage_root,''),'') FROM env_environments WHERE id=$1`, proj.EnvID).Scan(&envStageRoot) == nil && strings.TrimSpace(envStageRoot) != "" {
		stageRoot = strings.TrimRight(strings.TrimSpace(envStageRoot), "/")
	}

	ovBatch := 0
	if ov.BatchSize != nil && *ov.BatchSize > 0 {
		ovBatch = *ov.BatchSize
	}

	steps := make([]execution.StepSpec, 0, len(groups)*2)

	for _, g := range groups {
		first := g.Items[0]

		pv, err := getPV(g.ToVersionID)
		if err != nil {
			return execution.Run{}, 0, err
		}
		var svcSpec version.ServiceSpec
		for _, sv := range pv.Services {
			if sv.Name == g.ServiceName {
				svcSpec = sv
				break
			}
		}

		deps := d4StepDeps[g.StepKey]

		chain := chains[first.ID]
		stepType, inputObj, stepErr := buildStepSpecForItem(proj, first, pv, svcSpec, chain, paramSnapshotID)
		if stepErr != nil {
			return execution.Run{}, 0, &GateError{
				Status:  http.StatusUnprocessableEntity,
				Message: stepErr.Error(),
				Violations: []httpx.GateViolation{{
					Gate:    "deploy_mode",
					Code:    "DEPLOY_MODE_UNSUPPORTED",
					Message: stepErr.Error(),
					Target:  g.ServiceName,
				}},
			}
		}

		timeoutSec := svcSpec.DeployTimeoutSeconds
		if timeoutSec <= 0 {
			timeoutSec = 300
		}

		if len(chain) > 0 {
			timeoutSec = rollbackTimeout(chain)
		}

		// Collect all unique target hosts in deterministic plan order for merged host steps (B11).
		groupHosts := make([]string, 0, len(g.Items))
		seenHost := make(map[string]bool, len(g.Items))
		for _, it := range g.Items {
			if !seenHost[it.TargetKey] {
				seenHost[it.TargetKey] = true
				groupHosts = append(groupHosts, it.TargetKey)
			}
		}

		// B02 Step 2 + B11 #5: For host script steps, stage each service artifact across ALL hosts
		// in ONE merged parallel sendArtifact step (BatchSize=0), then run the merged rolling script step.
		stepDeps := deps
		if stepType == "script" {
			inputObj["hosts"] = groupHosts
			artifactDir := path.Join(stageRoot, proj.Product, pv.Version, g.ServiceName)
			inputObj["artifactDir"] = artifactDir

			artByID := make(map[string]version.ArtifactEntry, len(pv.Artifacts))
			for _, a := range pv.Artifacts {
				artByID[a.ID] = a
			}
			var artStepKeys []string
			for _, artRef := range svcSpec.ArtifactRefs {
				art, ok := artByID[artRef]
				if !ok || strings.TrimSpace(art.ID) == "" {
					continue
				}
				artStepKey := "artsvc:" + g.StepKey + ":" + art.ID
				filename := path.Base(strings.TrimSpace(art.Path))
				if filename == "" || filename == "." || filename == "/" {
					filename = strings.TrimSpace(art.Name)
				}
				artFields := map[string]any{
					"versionId":   pv.ID,
					"artifactId":  art.ID,
					"filename":    filename,
					"product":     proj.Product,
					"version":     pv.Version,
					"serviceName": g.ServiceName,
					"stageRoot":   stageRoot,
					"hosts":       groupHosts,
					"timeout":     timeoutSec,
				}
				if first.Action == ActionRemove {
					artFields["action"] = "uninstall"
				}
				artInput, _ := json.Marshal(artFields)
				artCancel := true
				steps = append(steps, execution.StepSpec{
					Key:          artStepKey,
					Name:         fmt.Sprintf("%s（%d 台）下发制品 %s", g.ServiceName, len(groupHosts), filename),
					ExecutorType: "sendArtifact",
					DependsOn:    deps,
					Input:        artInput,
					Policy: execution.StepPolicy{
						RetryCount:            svcSpec.FailurePolicy.RetryCount,
						RetryIntervalSeconds:  svcSpec.FailurePolicy.RetryIntervalSeconds,
						BatchSize:             0, // B11 #5: artifact staging runs in parallel across all hosts
						CancelOthersOnFailure: &artCancel,
						TimeoutSeconds:        timeoutSec + 60,
					},
				})
				artStepKeys = append(artStepKeys, artStepKey)
			}
			if len(artStepKeys) > 0 {
				stepDeps = artStepKeys
			}
		}

		rawInput, _ := json.Marshal(inputObj)
		stepTimeout := timeoutSec
		if stepType == "script" {
			stepTimeout = timeoutSec + 60
		}
		batchSize := EffectiveBatchSize(proj.Scenario, len(groupHosts), svcSpec.FailurePolicy.BatchSize, ovBatch)
		maxConc := svcSpec.FailurePolicy.MaxConcurrency
		if ov.MaxConcurrency != nil && *ov.MaxConcurrency > 0 {
			maxConc = *ov.MaxConcurrency
		}
		failTol := svcSpec.FailurePolicy.FailureTolerancePercent
		if ov.FailureTolerancePercent != nil && *ov.FailureTolerancePercent >= 0 {
			failTol = *ov.FailureTolerancePercent
		}
		// Within a single merged step, exceeding failure tolerance stops subsequent batches by default (B11).
		cancelOthers := true
		if svcSpec.FailurePolicy.CancelOthersOnFailure != nil {
			cancelOthers = *svcSpec.FailurePolicy.CancelOthersOnFailure
		}
		pol := execution.StepPolicy{
			RetryCount:              svcSpec.FailurePolicy.RetryCount,
			RetryIntervalSeconds:    svcSpec.FailurePolicy.RetryIntervalSeconds,
			OnFailure:               svcSpec.FailurePolicy.OnFailure,
			BatchSize:               batchSize,
			MaxConcurrency:          maxConc,
			FailureTolerancePercent: failTol,
			CancelOthersOnFailure:   &cancelOthers,
			TimeoutSeconds:          stepTimeout,
		}
		if len(chain) > 0 {
			pol.OnFailure = execution.OnFailureFail
			pol.FailureTolerancePercent = 0
		}
		stepTitle := fmt.Sprintf("%s [%s] (%s)", g.ServiceName, first.TargetKey, g.Action)
		if len(groupHosts) > 1 {
			stepTitle = fmt.Sprintf("%s（%d 台，%s）", g.ServiceName, len(groupHosts), g.Action)
		}
		steps = append(steps, execution.StepSpec{
			Key:          g.StepKey,
			Name:         stepTitle,
			ExecutorType: stepType,
			DependsOn:    stepDeps,
			Input:        rawInput,
			Policy:       pol,
		})
	}

	overallTimeout := ov.OverallTimeoutSeconds
	if overallTimeout <= 0 {
		svcSpecs := map[string]version.ServiceSpec{}
		for _, pv := range pvCache {
			for _, sv := range pv.Services {
				if _, exists := svcSpecs[sv.Name]; !exists {
					svcSpecs[sv.Name] = sv
				}
			}
		}
		overallTimeout = ComputeOverallTimeoutSeconds(proj.Scenario, execItems, svcSpecs, ovBatch)
	}
	run, err := s.ExecutionService.CreateRunTx(ctx, tx, execution.CreateRunRequest{
		EnvID:       proj.EnvID,
		Kind:        execution.KindDeliveryPlan,
		SourceRef:   proj.ID,
		Name:        fmt.Sprintf("%s (%s %s)", proj.Name, scenarioLabel(proj.Scenario), proj.TargetVersion),
		ServiceName: proj.Product,
		Actor:       actorID,
		Steps:       steps,
		Policy:      execution.RunPolicy{OverallTimeoutSeconds: overallTimeout},
	})
	if err != nil {
		return execution.Run{}, 0, err
	}

	// Bind execution run & step IDs onto project and ALL plan items in each merged group inside the SAME tx (B06 / B11).
	stepIDByKey := make(map[string]string, len(run.Steps))
	for _, st := range run.Steps {
		stepIDByKey[st.StepKey] = st.ID
	}
	itemIDs := make([]string, 0, len(execItems))
	stepIDs := make([]string, 0, len(execItems))
	for _, group := range groups {
		stepID := stepIDByKey[group.StepKey]
		if stepID == "" {
			return execution.Run{}, 0, planWriteError()
		}
		for _, item := range group.Items {
			itemIDs = append(itemIDs, item.ID)
			stepIDs = append(stepIDs, stepID)
		}
	}
	if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_projects
 SET status=$3, plan_digest=$4, plan_frozen=true, current_step='deploy_run', execution_run_id=$5, param_snapshot_id=$6, updated_at=now()
 WHERE env_id=$1 AND id=$2`, proj.EnvID, proj.ID, StatusRunning, proj.PlanDigest, run.ID, paramSnapshotID); err != nil {
		return execution.Run{}, 0, err
	}
	if err := writePlanRows(ctx, tx, len(execItems), `UPDATE delivery_v2_plan_items AS item
 SET execution_id=$3, execution_step_id=link.step_id, execution_status='pending',
     attempt_count=item.attempt_count+1, started_at=NULL, finished_at=NULL, last_error=''
 FROM unnest($4::text[], $5::text[]) AS link(item_id, step_id)
 WHERE item.env_id=$1 AND item.project_id=$2 AND item.id=link.item_id`,
		proj.EnvID, proj.ID, run.ID, pq.Array(itemIDs), pq.Array(stepIDs)); err != nil {
		return execution.Run{}, 0, err
	}
	return run, overallTimeout, nil
}

// Call only after locking and validating the owning project or item. A
// suppressed write must fail the transaction before the kernel publishes
// a receipt, inventory change or event for a state we did not persist.
func writePlanRows(ctx context.Context, tx *sql.Tx, expected int, query string, args ...any) error {
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	written, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if written != int64(expected) {
		return planWriteError()
	}
	return nil
}

func buildStepSpecForItem(proj Project, it PlanItem, pv version.ProductVersion, svcSpec version.ServiceSpec, chain []SQLRollbackStep, paramSnapshotID string) (string, map[string]any, error) {
	if it.TargetKind == "container" || svcSpec.DeployMode == "container" || svcSpec.ContainerManifest != "" {
		if strings.TrimSpace(it.ManifestRevisionID) == "" {
			return "", nil, fmt.Errorf("容器服务 %s 缺少已绑定的环境容器清单修订（manifestRevisionId）", it.ServiceName)
		}
		timeoutSec := svcSpec.DeployTimeoutSeconds
		if timeoutSec <= 0 {
			timeoutSec = 180
		}
		return "containerDeploy", map[string]any{
			"envId":                 proj.EnvID,
			"product":               proj.Product,
			"serviceName":           it.ServiceName,
			"versionId":             it.ToVersionID,
			"version":               it.ToVersion,
			"manifestRevisionId":    it.ManifestRevisionID,
			"expectedRenderDigest":  it.RenderDigest,
			"replicas":              it.Replicas,
			"spec":                  it.Spec,
			"rolloutTimeoutSeconds": timeoutSec,
			"paramSnapshotId":       paramSnapshotID,
			"managedByWorkflow":     true,
		}, nil
	}
	if it.TargetKind == "database" || svcSpec.SQLFile != "" {
		conn, _ := version.ResolveServiceConnection(pv, svcSpec)
		timeoutSec := svcSpec.DeployTimeoutSeconds
		if timeoutSec <= 0 {
			timeoutSec = 300
		}
		if it.Action == ActionRollback {
			if len(chain) == 0 {
				return "", nil, fmt.Errorf("服务 %s 缺少已校验的数据库回退链", it.ServiceName)
			}
			return "sqlTool", rollbackStepInput(proj, it, chain, paramSnapshotID), nil
		}
		sqlVer := svcSpec.SQLVersion
		if sqlVer == "" {
			sqlVer = it.ToVersion
		}
		return "sqlTool", map[string]any{
			"envId":                   proj.EnvID,
			"serviceName":             it.ServiceName,
			"versionId":               pv.ID,
			"sqlFile":                 svcSpec.SQLFile,
			"sqlVersion":              sqlVer,
			"timeoutSeconds":          timeoutSec,
			"paramSnapshotId":         paramSnapshotID,
			"connectionRef":           conn.RegisteredName(),
			"connectionUrlParam":      conn.URLParam,
			"connectionUserParam":     conn.UserParam,
			"connectionPasswordParam": conn.PasswordParam,
		}, nil
	}
	// B03: Select action-specific script from product version (install/upgrade/rollback/uninstall with fallback).
	matchedScript := version.SelectScriptForAction(pv.Scripts, it.ServiceName, it.Action)
	if matchedScript != nil {
		scriptAction := it.Action
		switch scriptAction {
		case ActionScaleOut:
			scriptAction = "install"
		case "remove":
			scriptAction = "uninstall"
		}
		timeoutSec := svcSpec.DeployTimeoutSeconds
		if timeoutSec <= 0 {
			timeoutSec = 300
		}
		return "script", map[string]any{
			"envId":           proj.EnvID,
			"serviceName":     it.ServiceName,
			"version":         it.ToVersion,
			"fromVersion":     it.FromVersion,
			"action":          scriptAction,
			"scriptName":      matchedScript.Name,
			"scriptType":      matchedScript.Type,
			"scriptDigest":    matchedScript.SHA256,
			"timeout":         timeoutSec,
			"hosts":           []string{it.TargetKey},
			"paramSnapshotId": paramSnapshotID,
		}, nil
	}
	return "", nil, fmt.Errorf("服务 %s 没有可执行的部署方式：版本里没有该服务的部署脚本、SQL 或容器清单", it.ServiceName)
}

// SyncExecution reconciles the active kernel run's persisted state into delivery_v2_plan_items
// and delivery_v2_projects without synchronously advancing the execution kernel (B07 / B08).
// Locks delivery_v2_projects and delivery_v2_plan_items BEFORE reading the kernel run in the
// same transaction so stale pre-lock snapshots can never overwrite kernel terminal writes,
// retries, or stop transitions.
func (s *Service) SyncExecution(ctx context.Context, envID, projectID string) error {
	return s.syncExecution(ctx, envID, projectID, true)
}

// syncExecution with wait=false skips the sync when another writer holds the
// project row, so reading project details never queues behind a write (D-08).
// The background scheduler and the writer itself keep the project in step.
func (s *Service) syncExecution(ctx context.Context, envID, projectID string, wait bool) error {
	if s.ExecutionService == nil {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	lock := "FOR UPDATE"
	if !wait {
		lock = "FOR UPDATE SKIP LOCKED"
	}
	proj, err := scanProjectRow(tx.QueryRowContext(ctx, `SELECT `+projectColumns+`
FROM delivery_v2_projects WHERE env_id=$1 AND id=$2 `+lock, envID, projectID))
	if !wait && errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if proj.Status == StatusVerifying && proj.VerifyRunID != "" {
		return s.syncVerifyRunTx(ctx, tx, envID, proj)
	}
	if proj.ExecutionRunID == "" || proj.Status == StatusAccepted || proj.Status == StatusAbandoned {
		return nil
	}
	items, err := loadPlanItemsForUpdate(ctx, tx, envID, projectID)
	if err != nil {
		return err
	}
	run, err := s.ExecutionService.GetRunTx(ctx, tx, envID, proj.ExecutionRunID)
	if err != nil {
		return err
	}
	if run.Kind != execution.KindDeliveryPlan || (strings.TrimSpace(run.SourceRef) != "" && run.SourceRef != projectID) {
		return nil
	}

	stepByID := make(map[string]execution.Step, len(run.Steps))
	artStepsByItem := make(map[string][]execution.Step)
	artStepsBySvc := make(map[string][]execution.Step)
	for _, st := range run.Steps {
		stepByID[st.ID] = st
		if strings.HasPrefix(st.StepKey, "artsvc:") {
			svcName := parseMergedArtServiceName(st.StepKey)
			if svcName != "" {
				artStepsBySvc[svcName] = append(artStepsBySvc[svcName], st)
			}
		} else if strings.HasPrefix(st.StepKey, "art:") {
			rest := strings.TrimPrefix(st.StepKey, "art:")
			if idx := strings.IndexByte(rest, ':'); idx > 0 {
				itemID := rest[:idx]
				artStepsByItem[itemID] = append(artStepsByItem[itemID], st)
			}
		}
	}

	itemsChanged := false
	for _, it := range items {
		if it.ExecutionID != run.ID || it.ExecutionStepID == "" {
			continue
		}
		st, ok := stepByID[it.ExecutionStepID]
		if !ok {
			continue
		}
		// Terminal target transitions are written atomically inside OnTargetTerminal (ApplyTargetResultTx, B08).
		// SyncExecution reconciles each plan item from its OWN target (execution_step_id, target_key) (B11).
		if execution.IsTerminalStatus(it.ExecutionStatus) {
			continue
		}
		var matched *execution.Target
		for ti := range st.Targets {
			if st.Targets[ti].TargetKey == it.TargetKey {
				matched = &st.Targets[ti]
				break
			}
		}
		if matched == nil && len(st.Targets) == 1 {
			matched = &st.Targets[0]
		}
		effectiveStatus := st.Status
		var startedAt, finishedAt *time.Time = st.StartedAt, st.FinishedAt
		errMsg := st.ErrorMessage
		if matched != nil {
			effectiveStatus = matched.Status
			startedAt = matched.StartedAt
			finishedAt = matched.FinishedAt
			errMsg = matched.ErrorMessage
		}
		var durMS int64
		if startedAt != nil && finishedAt != nil {
			durMS = finishedAt.Sub(*startedAt).Milliseconds()
		}
		// Surface artifact staging progress/failure for this host from merged artsvc: or legacy art: steps.
		checkArtSteps := append([]execution.Step(nil), artStepsByItem[it.ID]...)
		checkArtSteps = append(checkArtSteps, artStepsBySvc[it.ServiceName]...)
		for _, ast := range checkArtSteps {
			var aTgt *execution.Target
			for ti := range ast.Targets {
				if ast.Targets[ti].TargetKey == it.TargetKey {
					aTgt = &ast.Targets[ti]
					break
				}
			}
			if aTgt == nil && strings.HasPrefix(ast.StepKey, "artsvc:") {
				continue
			}
			if aTgt == nil && len(ast.Targets) == 1 {
				aTgt = &ast.Targets[0]
			}
			aStatus := ast.Status
			aErr := ast.ErrorMessage
			if aTgt != nil {
				aStatus = aTgt.Status
				if aTgt.ErrorMessage != "" {
					aErr = aTgt.ErrorMessage
				}
			}
			if aStatus == execution.StatusFailed || aStatus == execution.StatusUnconfirmed {
				effectiveStatus = aStatus
				if aErr != "" {
					errMsg = aErr
				}
				break
			}
			if effectiveStatus == execution.StatusPending && aStatus == execution.StatusRunning {
				effectiveStatus = execution.StatusRunning
			}
		}
		if it.ExecutionStatus == execution.StatusRunning && effectiveStatus == execution.StatusPending {
			effectiveStatus = execution.StatusRunning
		}
		if effectiveStatus == it.ExecutionStatus && errMsg == it.LastError {
			continue
		}
		if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_plan_items
 SET execution_status=$2, last_error=$3, duration_ms=$4, started_at=coalesce($5,started_at), finished_at=$6
 WHERE id=$1 AND execution_id=$7
   AND execution_status NOT IN ('succeeded','succeeded_with_warnings','failed','skipped','cancelled')`,
			it.ID, effectiveStatus, errMsg, durMS, startedAt, finishedAt, run.ID); err != nil {
			return err
		}
		itemsChanged = true
		if (effectiveStatus == execution.StatusSucceeded || effectiveStatus == execution.StatusSucceededWithWarnings) && it.Action != ActionSkip && it.Action != ActionCheck {
			var targets []execution.Target
			if matched != nil {
				targets = []execution.Target{*matched}
			} else {
				targets = st.Targets
			}
			if err := s.recordPlanItemInventoryTx(ctx, tx, proj, run.ID, it, st, targets); err != nil {
				return err
			}
		}
	}

	// Derive project status purely from evidence (never direct client override!).
	if proj.Status == StatusRunning {
		nextStatus := proj.Status
		nextStep := proj.CurrentStep
		switch run.Status {
		case execution.StatusPending, execution.StatusRunning:
			nextStatus = StatusRunning
			nextStep = "deploy_run"
		case execution.StatusSucceeded, execution.StatusSucceededWithWarnings:
			var hasManualConfirm bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM delivery_v2_plan_items WHERE project_id=$1 AND execution_status=$2)`, projectID, ExecStatusPendingManualConfirm).Scan(&hasManualConfirm); err != nil {
				return err
			}
			if hasManualConfirm {
				nextStatus = StatusRunning
				nextStep = "deploy_run"
			} else {
				nextStatus = StatusPendingAcceptance
				nextStep = "verify"
			}
		case execution.StatusFailed, execution.StatusUnconfirmed, execution.StatusManualIntervention, execution.StatusCancelled:
			nextStatus = StatusFailed
			// The kernel deadline starts before SSA. A container receipt can
			// still be polling or rolling back when the run becomes unconfirmed.
			if k8s.HasPendingRollout(run) {
				nextStatus = StatusRunning
			}
			nextStep = "deploy_run"
		}
		// The clock on an idle project must reflect a real change, not a
		// dashboard refresh or the periodic safety-net poll.
		if !itemsChanged && nextStatus == proj.Status && nextStep == proj.CurrentStep {
			return tx.Commit()
		}
		if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_projects
 SET status=$3, current_step=$4, updated_at=now()
 WHERE env_id=$1 AND id=$2 AND status='running' AND execution_run_id=$5`,
			envID, projectID, nextStatus, nextStep, run.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ApplyTargetResultTx is invoked by the execution kernel's OnTargetTerminal callback inside
// the kernel's own commit transaction (B08). It atomically updates delivery_v2_plan_items
// and records delivery_live_inventory via SiteService.RecordExecutionSuccessTx in the SAME tx.
// Returning an error rolls back the entire kernel target transition cleanly.
func (s *Service) ApplyTargetResultTx(ctx context.Context, tx *sql.Tx, run execution.Run, step execution.Step, target execution.Target) error {
	if run.Kind == execution.KindDeliveryVerify {
		return s.applyVerifyTargetResultTx(ctx, tx, run, step, target)
	}
	if run.Kind != execution.KindDeliveryPlan {
		return nil
	}
	// Lock owning project row BEFORE plan items to keep a strict acyclic lock order
	// (delivery_v2_projects -> delivery_v2_plan_items -> delivery_live_inventory) with
	// SyncExecution, RetryFailed, and StopExecution, and reject callbacks from superseded runs.
	var lockedProj Project
	if projectID := strings.TrimSpace(run.SourceRef); projectID != "" && strings.TrimSpace(run.EnvID) != "" {
		var err error
		lockedProj, err = s.lockProjectRowTx(ctx, tx, run.EnvID, projectID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		if lockedProj.ExecutionRunID != run.ID || lockedProj.Status == StatusAccepted || lockedProj.Status == StatusAbandoned {
			return nil
		}
	}
	// Merged artifact staging step ("artsvc:svc:<service>:<action>:<verID>:<artifactID>") (B11 #5).
	if strings.HasPrefix(step.StepKey, "artsvc:") {
		svcName := parseMergedArtServiceName(step.StepKey)
		if svcName != "" && (target.Status == execution.StatusFailed || target.Status == execution.StatusUnconfirmed) {
			_, err := tx.ExecContext(ctx, `UPDATE delivery_v2_plan_items
 SET execution_status=$3, last_error=$4, finished_at=$5
 WHERE project_id=$1 AND execution_id=$7 AND service_name=$2 AND target_key=$6`,
				run.SourceRef, svcName, target.Status, target.ErrorMessage, target.FinishedAt, target.TargetKey, run.ID)
			return err
		}
		return nil
	}
	// Legacy per-item artifact staging step ("art:<planItemID>:<artifactID>"): surface artifact failure onto owning plan item.
	if strings.HasPrefix(step.StepKey, "art:") {
		rest := strings.TrimPrefix(step.StepKey, "art:")
		idx := strings.IndexByte(rest, ':')
		if idx <= 0 {
			return nil
		}
		itemID := rest[:idx]
		if target.Status == execution.StatusFailed || target.Status == execution.StatusUnconfirmed {
			_, err := tx.ExecContext(ctx, `UPDATE delivery_v2_plan_items
 SET execution_status=$2, last_error=$3, finished_at=$4
 WHERE id=$1 AND execution_id=$5`, itemID, target.Status, target.ErrorMessage, target.FinishedAt, run.ID)
			return err
		}
		return nil
	}

	// Match the owning plan item by (execution_step_id, target_key), falling back to single-target step binding.
	var it PlanItem
	var specRaw []byte
	row := tx.QueryRowContext(ctx, `SELECT id, project_id, env_id, service_name, target_key, target_kind, action,
 from_version, to_version, to_version_id, template_ref, coalesce(template_version,''), coalesce(render_digest,''), artifact_digest, replicas, spec, execution_status, last_error
FROM delivery_v2_plan_items
WHERE execution_step_id=$1 AND execution_id=$4 AND (target_key=$2 OR $3)
ORDER BY CASE WHEN target_key=$2 THEN 0 ELSE 1 END, seq ASC LIMIT 1 FOR UPDATE`,
		step.ID, target.TargetKey, len(step.Targets) <= 1, run.ID)
	if err := row.Scan(
		&it.ID, &it.ProjectID, &it.EnvID, &it.ServiceName, &it.TargetKey, &it.TargetKind, &it.Action,
		&it.FromVersion, &it.ToVersion, &it.ToVersionID, &it.TemplateRef, &it.TemplateVersion, &it.RenderDigest, &it.ArtifactDigest, &it.Replicas, &specRaw,
		&it.ExecutionStatus, &it.LastError,
	); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	_ = json.Unmarshal(specRaw, &it.Spec)

	// If an owning sendArtifact step already recorded failure, keep that failure message when script step is cancelled.
	if target.Status == execution.StatusCancelled && it.ExecutionStatus == execution.StatusFailed && strings.TrimSpace(it.LastError) != "" {
		return nil
	}

	var durMS int64
	if target.StartedAt != nil && target.FinishedAt != nil {
		durMS = target.FinishedAt.Sub(*target.StartedAt).Milliseconds()
	}
	var sqlSummary string
	if step.ExecutorType == "sqlTool" && execution.IsSuccessLikeStatus(target.Status) && len(target.Output) > 0 {
		var sqlOut struct {
			Summary    string `json:"summary"`
			DurationMS int64  `json:"durationMs"`
		}
		if json.Unmarshal(target.Output, &sqlOut) == nil {
			if strings.TrimSpace(sqlOut.Summary) != "" {
				sqlSummary = strings.TrimSpace(sqlOut.Summary)
			}
			if sqlOut.DurationMS > 0 {
				durMS = sqlOut.DurationMS
			}
		}
	}
	if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_plan_items
 SET execution_status=$2, last_error=$3, duration_ms=$4, started_at=coalesce($5,started_at), finished_at=$6,
     reason=coalesce(nullif($7,''),reason)
 WHERE id=$1 AND execution_id=$8 AND execution_step_id=$9`, it.ID, target.Status, target.ErrorMessage, durMS, target.StartedAt, target.FinishedAt, sqlSummary, run.ID, step.ID); err != nil {
		return err
	}

	if (target.Status == execution.StatusSucceeded || target.Status == execution.StatusSucceededWithWarnings) && it.Action != ActionSkip && it.Action != ActionCheck {
		proj := lockedProj
		if proj.ID == "" {
			if err := tx.QueryRowContext(ctx, `SELECT id, env_id, product, target_version_id, coalesce(param_snapshot_id,'')
FROM delivery_v2_projects WHERE id=$1`, it.ProjectID).Scan(
				&proj.ID, &proj.EnvID, &proj.Product, &proj.TargetVersionID, &proj.ParamSnapshotID,
			); err != nil {
				return err
			}
		}
		if err := s.recordPlanItemInventoryTx(ctx, tx, proj, run.ID, it, step, []execution.Target{target}); err != nil {
			return err
		}
	}
	return s.appendEventTx(ctx, tx, it.ProjectID, it.EnvID, "item.updated", "deploy_run", target.Status,
		fmt.Sprintf("%s [%s] 执行状态更新为 %s", it.ServiceName, it.TargetKey, target.Status), "",
		map[string]any{
			"planItemId":  it.ID,
			"serviceName": it.ServiceName,
			"targetKey":   it.TargetKey,
			"status":      target.Status,
			"error":       target.ErrorMessage,
		})
}

// ApplyRunTerminalTx atomically updates the owning delivery project's status when its
// kernel run reaches a terminal status (B08) and emits an SSE terminal event (B07).
func (s *Service) ApplyRunTerminalTx(ctx context.Context, tx *sql.Tx, run execution.Run) error {
	if run.Kind == execution.KindDeliveryVerify && strings.TrimSpace(run.SourceRef) != "" {
		return s.applyVerifyRunTerminalTx(ctx, tx, run)
	}
	if run.Kind != execution.KindDeliveryPlan || strings.TrimSpace(run.SourceRef) == "" {
		return nil
	}
	proj, err := s.lockProjectRowTx(ctx, tx, run.EnvID, run.SourceRef)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	// Stop still permits the individual cancellation receipts. Once the
	// project is stopped or has advanced to verification, a delayed run
	// callback no longer owns its status or its event stream. Failed runs
	// can still receive a definitive result after an unconfirmed receipt.
	if proj.ExecutionRunID != run.ID || (proj.Status != StatusRunning && proj.Status != StatusFailed) {
		return nil
	}
	var nextStatus, nextStep string
	switch run.Status {
	case execution.StatusSucceeded, execution.StatusSucceededWithWarnings:
		var hasManualConfirm bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM delivery_v2_plan_items WHERE project_id=$1 AND execution_status=$2)`, run.SourceRef, ExecStatusPendingManualConfirm).Scan(&hasManualConfirm); err != nil {
			return err
		}
		if hasManualConfirm {
			nextStatus = StatusRunning
			nextStep = "deploy_run"
		} else {
			nextStatus = StatusPendingAcceptance
			nextStep = "verify"
		}
	case execution.StatusFailed, execution.StatusUnconfirmed, execution.StatusManualIntervention, execution.StatusCancelled:
		nextStatus = StatusFailed
		nextStep = "deploy_run"
	default:
		return nil
	}
	if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_projects
 SET status=$3, current_step=$4, updated_at=now()
 WHERE env_id=$1 AND id=$2 AND execution_run_id=$5 AND status=$6`,
		run.EnvID, run.SourceRef, nextStatus, nextStep, run.ID, proj.Status); err != nil {
		return err
	}
	return s.appendEventTx(ctx, tx, run.SourceRef, run.EnvID, "execution.terminal", nextStep, nextStatus,
		fmt.Sprintf("交付执行已结束（内核状态 %s）", run.Status), "",
		map[string]any{"runId": run.ID, "runStatus": run.Status, "projectStatus": nextStatus})
}

func (s *Service) recordPlanItemInventoryTx(ctx context.Context, tx *sql.Tx, proj Project, runID string, it PlanItem, step execution.Step, targets []execution.Target) error {
	if s.SiteService == nil {
		return nil
	}
	if it.Action == ActionRemove {
		if err := lockSourceTx(ctx, tx, proj, it, it.ToVersionID, it.ArtifactDigest); err != nil {
			return err
		}
		return s.SiteService.DeleteLiveInventoryWithAuditTx(ctx, tx, proj.EnvID, it.ServiceName, it.TargetKey, runID, "卸载脚本执行成功并下线实例", "system")
	}
	var paramHash string
	if proj.ParamSnapshotID != "" {
		_ = tx.QueryRowContext(ctx, `SELECT coalesce(digest,'') FROM delivery_v2_param_snapshots WHERE id=$1`, proj.ParamSnapshotID).Scan(&paramHash)
	}
	runningReplicas := it.Replicas
	runningSpec := it.Spec
	artifactDigest := it.ArtifactDigest
	if isDatabaseRollback(it) {
		var input struct {
			RollbackChain []SQLRollbackStep `json:"rollbackChain"`
		}
		if err := json.Unmarshal(step.Input, &input); err != nil {
			return err
		}
		if len(input.RollbackChain) == 0 || rollbackDigest(input.RollbackChain) != it.ArtifactDigest {
			return staleSource(it, "无法确认数据库回退结果")
		}
		first := input.RollbackChain[0]
		if err := lockSourceTx(ctx, tx, proj, it, first.VersionID, first.ArtifactDigest); err != nil {
			return err
		}
		artifactDigest = input.RollbackChain[len(input.RollbackChain)-1].TargetArtifactDigest
	}
	if it.TargetKind == "container" {
		if strings.TrimSpace(it.RenderDigest) != "" {
			artifactDigest = it.RenderDigest
		}
		for _, t := range targets {
			if len(t.Output) == 0 {
				continue
			}
			var parsed struct {
				RenderDigest string `json:"renderDigest"`
				LiveWorkload *struct {
					ReadyReplicas int               `json:"readyReplicas"`
					RunningSpec   map[string]string `json:"runningSpec"`
				} `json:"liveWorkload"`
			}
			if json.Unmarshal(t.Output, &parsed) == nil {
				if strings.TrimSpace(parsed.RenderDigest) != "" {
					artifactDigest = strings.TrimSpace(parsed.RenderDigest)
				}
				if parsed.LiveWorkload != nil {
					if parsed.LiveWorkload.ReadyReplicas > 0 {
						runningReplicas = parsed.LiveWorkload.ReadyReplicas
					}
					if len(parsed.LiveWorkload.RunningSpec) > 0 {
						runningSpec = parsed.LiveWorkload.RunningSpec
					}
				}
			}
		}
	}
	return s.SiteService.RecordExecutionSuccessTx(ctx, tx, site.LiveInventoryEntry{
		EnvID:               proj.EnvID,
		ServiceName:         it.ServiceName,
		TargetKey:           it.TargetKey,
		TargetKind:          it.TargetKind,
		Product:             proj.Product,
		Version:             it.ToVersion,
		VersionID:           it.ToVersionID,
		TemplateRef:         it.TemplateRef,
		TemplateVersion:     it.TemplateVersion,
		ArtifactDigest:      artifactDigest,
		ParamSnapshotDigest: paramHash,
		RunningReplicas:     runningReplicas,
		RunningSpec:         runningSpec,
		LastExecutionID:     runID,
	})
}

type verifyStepInputMeta struct {
	ServiceName string            `json:"serviceName"`
	Check       version.CheckSpec `json:"check"`
	CheckIndex  int               `json:"checkIndex"`
	TotalChecks int               `json:"totalChecks"`
}

func (s *Service) applyVerifyTargetResultTx(ctx context.Context, tx *sql.Tx, run execution.Run, step execution.Step, target execution.Target) error {
	projectID := strings.TrimSpace(run.SourceRef)
	if projectID == "" {
		return nil
	}
	if strings.TrimSpace(run.EnvID) != "" {
		proj, err := s.lockProjectRowTx(ctx, tx, run.EnvID, projectID)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		if proj.VerifyRunID != run.ID || proj.Status == StatusAccepted || proj.Status == StatusAbandoned {
			return nil
		}
	}
	var meta verifyStepInputMeta
	_ = json.Unmarshal(step.Input, &meta)
	svcName := strings.TrimSpace(meta.ServiceName)
	if svcName == "" {
		svcName = strings.TrimSpace(target.ServiceName)
	}
	if svcName == "" {
		return nil
	}
	if meta.TotalChecks <= 0 {
		meta.TotalChecks = 1
	}

	var itemID string
	var existingRaw []byte
	if err := tx.QueryRowContext(ctx, `SELECT id, coalesce(check_details,'{}'::jsonb)
FROM delivery_v2_plan_items
WHERE project_id=$1 AND service_name=$2 AND target_key=$3
ORDER BY seq ASC LIMIT 1 FOR UPDATE`, projectID, svcName, target.TargetKey).Scan(&itemID, &existingRaw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}

	var out CheckOutcome
	if len(target.Output) > 0 {
		_ = json.Unmarshal(target.Output, &out)
	}
	if strings.TrimSpace(out.Name) == "" {
		out.Name = meta.Check.Name
	}
	if strings.TrimSpace(out.Kind) == "" {
		out.Kind = meta.Check.Kind
	}
	if strings.TrimSpace(out.Execution) == "" {
		out.Execution = meta.Check.Execution
	}
	if strings.TrimSpace(out.Target) == "" {
		out.Target = meta.Check.Target
	}
	out.Passed = execution.IsSuccessLikeStatus(target.Status)
	if strings.TrimSpace(out.Message) == "" {
		if strings.TrimSpace(target.ErrorMessage) != "" {
			out.Message = target.ErrorMessage
		} else if out.Passed {
			out.Message = "服务检查通过"
		} else {
			out.Message = "服务检查失败"
		}
	}
	if out.LatencyMS == 0 && target.StartedAt != nil && target.FinishedAt != nil {
		out.LatencyMS = target.FinishedAt.Sub(*target.StartedAt).Milliseconds()
	}

	var stored struct {
		Checks    []CheckOutcome `json:"checks"`
		CheckedAt time.Time      `json:"checkedAt"`
	}
	_ = json.Unmarshal(existingRaw, &stored)
	replaced := false
	for i := range stored.Checks {
		if stored.Checks[i].Name == out.Name && stored.Checks[i].Kind == out.Kind {
			stored.Checks[i] = out
			replaced = true
			break
		}
	}
	if !replaced {
		stored.Checks = append(stored.Checks, out)
	}
	stored.CheckedAt = time.Now().UTC()

	anyFailed := false
	for _, c := range stored.Checks {
		if !c.Passed {
			anyFailed = true
			break
		}
	}
	checkStatus := "running"
	if anyFailed {
		checkStatus = "failed"
	} else if len(stored.Checks) >= meta.TotalChecks {
		checkStatus = "passed"
	}
	rawDetails, _ := json.Marshal(stored)
	if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_plan_items SET check_status=$2, check_details=$3 WHERE id=$1`, itemID, checkStatus, rawDetails); err != nil {
		return err
	}
	if checkStatus == "passed" || checkStatus == "failed" {
		if _, err := tx.ExecContext(ctx, `UPDATE delivery_live_inventory
 SET last_check_status=$3, last_check_at=now(), updated_at=now()
 WHERE env_id=$1 AND service_name=$2 AND target_key=$4`, run.EnvID, svcName, checkStatus, target.TargetKey); err != nil {
			return err
		}
	}
	return s.appendEventTx(ctx, tx, projectID, run.EnvID, "item.updated", "verify", checkStatus,
		fmt.Sprintf("%s [%s] 检查 %s：%s", svcName, target.TargetKey, out.Name, out.Message), "",
		map[string]any{
			"planItemId":  itemID,
			"serviceName": svcName,
			"targetKey":   target.TargetKey,
			"checkStatus": checkStatus,
			"checkName":   out.Name,
			"message":     out.Message,
		})
}

func (s *Service) applyVerifyRunTerminalTx(ctx context.Context, tx *sql.Tx, run execution.Run) error {
	projectID := strings.TrimSpace(run.SourceRef)
	if projectID == "" {
		return nil
	}
	proj, err := s.lockProjectRowTx(ctx, tx, run.EnvID, projectID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if proj.VerifyRunID != run.ID || (proj.Status != StatusVerifying && proj.Status != StatusVerifyFailed) {
		return nil
	}
	var failedChecks, passedChecks, unconfigChecks int
	rows, err := tx.QueryContext(ctx, `SELECT check_status, waived, action FROM delivery_v2_plan_items WHERE project_id=$1`, projectID)
	if err != nil {
		return err
	}
	for rows.Next() {
		var cs, act string
		var waived bool
		if err := rows.Scan(&cs, &waived, &act); err != nil {
			rows.Close()
			return err
		}
		if act == ActionSkip {
			continue
		}
		switch cs {
		case "passed", "waived":
			passedChecks++
		case "unconfigured":
			unconfigChecks++
		case "failed":
			if !waived {
				failedChecks++
			} else {
				passedChecks++
			}
		default:
			if !execution.IsSuccessLikeStatus(run.Status) {
				failedChecks++
			}
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	nextStatus := StatusPendingAcceptance
	nextStep := "accept"
	if failedChecks > 0 || !execution.IsSuccessLikeStatus(run.Status) {
		nextStatus = StatusVerifyFailed
		nextStep = "verify"
	}
	if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_projects
 SET status=$3, current_step=$4, updated_at=now()
 WHERE env_id=$1 AND id=$2 AND verify_run_id=$5 AND status=$6`,
		run.EnvID, projectID, nextStatus, nextStep, run.ID, proj.Status); err != nil {
		return err
	}
	return s.appendEventTx(ctx, tx, projectID, run.EnvID, "verify.completed", nextStep, nextStatus,
		fmt.Sprintf("服务调测完成：通过 %d，失败 %d，待配置 %d", passedChecks, failedChecks, unconfigChecks), "",
		map[string]any{
			"runId":         run.ID,
			"runStatus":     run.Status,
			"projectStatus": nextStatus,
			"passed":        passedChecks,
			"failed":        failedChecks,
			"unconfigured":  unconfigChecks,
		})
}

func (s *Service) syncVerifyRunTx(ctx context.Context, tx *sql.Tx, envID string, proj Project) error {
	if s.ExecutionService == nil || proj.VerifyRunID == "" {
		return nil
	}
	run, err := s.ExecutionService.GetRunTx(ctx, tx, envID, proj.VerifyRunID)
	if err != nil {
		return err
	}
	if !execution.IsTerminalStatus(run.Status) && run.Status != execution.StatusManualIntervention {
		return nil
	}
	for _, st := range run.Steps {
		for _, tgt := range st.Targets {
			if execution.IsTerminalStatus(tgt.Status) {
				if err := s.applyVerifyTargetResultTx(ctx, tx, run, st, tgt); err != nil {
					return err
				}
			}
		}
	}
	if err := s.applyVerifyRunTerminalTx(ctx, tx, run); err != nil {
		return err
	}
	return tx.Commit()
}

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
	items, err := loadPlanItemsWith(ctx, tx, envID, projectID)
	if err != nil {
		return Project{}, err
	}
	if len(items) == 0 {
		return Project{}, &GateError{Status: http.StatusConflict, Message: "尚未生成交付计划，无法执行验证"}
	}

	// B17 #1: Precondition — execution must have ended AND every executable item must be succeeded or waived!
	if proj.Scenario != ScenarioDialingTest {
		for _, it := range items {
			if it.Action == ActionSkip {
				continue
			}
			if it.Waived {
				continue
			}
			if it.ExecutionStatus != execution.StatusSucceeded && it.ExecutionStatus != execution.StatusSucceededWithWarnings {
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
		snap, serr := s.createParamSnapshotTx(ctx, tx, proj)
		if serr != nil {
			return Project{}, serr
		}
		snapshotID = snap.ID
		if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_projects SET param_snapshot_id=$3 WHERE env_id=$1 AND id=$2`, envID, projectID, snapshotID); err != nil {
			return Project{}, err
		}
	} else if err := s.validateFrozenParams(ctx, tx, proj); err != nil {
		return Project{}, err
	}

	pvCache := map[string]version.ProductVersion{}
	getPV := func(verID string) (version.ProductVersion, bool) {
		if verID == "" {
			verID = proj.TargetVersionID
		}
		if verID == "" || s.VersionService == nil {
			return version.ProductVersion{}, false
		}
		if pv, ok := pvCache[verID]; ok {
			return pv, true
		}
		if pv, gerr := s.VersionService.GetVersion(ctx, verID); gerr == nil {
			pvCache[verID] = pv
			return pv, true
		}
		return version.ProductVersion{}, false
	}

	// Group active items by service in deterministic plan order.
	type svcVerifyGroup struct {
		serviceName string
		versionID   string
		versionStr  string
		replicas    int
		items       []PlanItem
		targets     []string
	}
	var groups []*svcVerifyGroup
	groupIdx := map[string]*svcVerifyGroup{}
	for _, it := range items {
		if it.Action == ActionSkip {
			continue
		}
		if it.Action == ActionRemove {
			if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_plan_items SET check_status='passed', check_details='{"message":"已下线实例无需健康检查"}'::jsonb WHERE id=$1`, it.ID); err != nil {
				return Project{}, err
			}
			continue
		}
		g, ok := groupIdx[it.ServiceName]
		if !ok {
			g = &svcVerifyGroup{
				serviceName: it.ServiceName,
				versionID:   it.ToVersionID,
				versionStr:  it.ToVersion,
				replicas:    it.Replicas,
			}
			groupIdx[it.ServiceName] = g
			groups = append(groups, g)
		}
		g.items = append(g.items, it)
		if !slices.Contains(g.targets, it.TargetKey) {
			g.targets = append(g.targets, it.TargetKey)
		}
	}

	cancelFalse := false
	var verifySteps []execution.StepSpec
	unconfigCount := 0
	for _, g := range groups {
		var sv version.ServiceSpec
		var pv version.ProductVersion
		if loadedPV, ok := getPV(g.versionID); ok {
			pv = loadedPV
			for _, cand := range pv.Services {
				if cand.Name == g.serviceName {
					sv = cand
					break
				}
			}
		}
		if len(sv.Checks) == 0 {
			for _, it := range g.items {
				unconfigCount++
				if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_plan_items SET check_status='unconfigured', check_details='{"message":"服务未配置检查项，按规则不判失败"}'::jsonb WHERE id=$1`, it.ID); err != nil {
					return Project{}, err
				}
			}
			continue
		}

		for _, it := range g.items {
			if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_plan_items SET check_status='running', check_details='{"checks":[]}'::jsonb WHERE id=$1`, it.ID); err != nil {
				return Project{}, err
			}
		}

		conn, declaredConn := version.ResolveServiceConnection(pv, sv)
		for ckIdx, ck := range sv.Checks {
			stepKey := "verify:" + g.serviceName
			if len(sv.Checks) > 1 {
				stepKey = fmt.Sprintf("verify:%s:%d", g.serviceName, ckIdx)
			}
			inputObj := map[string]any{
				"envId":            envID,
				"projectId":        projectID,
				"serviceName":      g.serviceName,
				"versionId":        pv.ID,
				"version":          g.versionStr,
				"paramSnapshotId":  snapshotID,
				"targets":          g.targets,
				"check":            ck,
				"checkIndex":       ckIdx,
				"totalChecks":      len(sv.Checks),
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
				Name:         fmt.Sprintf("验证 %s · %s", g.serviceName, ck.Name),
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

	// If no services had configured checks, complete immediately.
	if len(verifySteps) == 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_projects SET status=$3, current_step='accept', updated_at=now() WHERE env_id=$1 AND id=$2`,
			envID, projectID, StatusPendingAcceptance); err != nil {
			return Project{}, err
		}
		if err := s.appendEventTx(ctx, tx, projectID, envID, "verify.completed", "accept", StatusPendingAcceptance,
			fmt.Sprintf("服务调测完成：待配置 %d（无可执行的检查项）", unconfigCount), actorID,
			map[string]any{"passed": 0, "failed": 0, "unconfigured": unconfigCount}); err != nil {
			return Project{}, err
		}
		if err := tx.Commit(); err != nil {
			return Project{}, err
		}
		s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "delivery.project.verify", projectID, map[string]any{
			"passed": 0, "failed": 0, "unconfigured": unconfigCount,
		})
		return s.GetProject(ctx, envID, projectID)
	}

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
	if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_projects
 SET status=$3, current_step='verify', verify_run_id=$4, updated_at=now()
 WHERE env_id=$1 AND id=$2`,
		envID, projectID, StatusVerifying, run.ID); err != nil {
		return Project{}, err
	}
	if err := s.appendEventTx(ctx, tx, projectID, envID, "verify.started", "verify", StatusVerifying,
		fmt.Sprintf("已启动内核异步服务验证（%d 个检查步骤）", len(verifySteps)), actorID,
		map[string]any{"verifyRunId": run.ID, "stepCount": len(verifySteps)}); err != nil {
		return Project{}, err
	}
	if err := tx.Commit(); err != nil {
		return Project{}, err
	}
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "delivery.project.verify", projectID, map[string]any{
		"verifyRunId": run.ID,
		"stepCount":   len(verifySteps),
	})
	return s.GetProject(ctx, envID, projectID)
}

// RetryFailed re-dispatches ONLY failed/cancelled items (NEVER unconfirmed items!),
// preferring ExecutionService.RetryRun on the original kernel run to preserve attempt history,
// and falling back to a new kernel run when latest params or overrides are requested (B05/B06/B19).
func (s *Service) RetryFailed(ctx context.Context, envID, projectID string, useLatestParams bool, actorID, actorName, actorType string, opts ...ExecutionOverrides) (Project, error) {
	var ov ExecutionOverrides
	if len(opts) > 0 {
		ov = opts[0]
	}
	preProj, err := s.loadProjectRow(ctx, envID, projectID)
	if err != nil {
		return Project{}, err
	}
	if preProj.ExecutionRunID != "" {
		if err := s.SyncExecution(ctx, envID, projectID); err != nil {
			return Project{}, retryUncertain(preProj.ExecutionRunID)
		}
		preProj, err = s.loadProjectRow(ctx, envID, projectID)
		if err != nil {
			return Project{}, err
		}
	}
	preItems, err := loadPlanItemsWith(ctx, s.DB, envID, projectID)
	if err != nil {
		return Project{}, err
	}
	// B19 #1: Block retry with HTTP 409 listing ALL unconfirmed items before attempting any re-dispatch.
	if err := checkUnconfirmedItems(preItems); err != nil {
		return Project{}, err
	}
	if err := ValidateProjectCommandState("retry", preProj.Status, preProj.PlanFrozen); err != nil {
		return Project{}, err
	}

	// Check if we can reuse the original kernel run via ExecutionService.RetryRun (B19 #3).
	hasOverrides := ov.OverallTimeoutSeconds != 0 || ov.BatchSize != nil || ov.MaxConcurrency != nil || ov.FailureTolerancePercent != nil
	canReuseRun := !useLatestParams && !hasOverrides && preProj.ExecutionRunID != "" && s.ExecutionService != nil
	var preToRetry []PlanItem
	for _, it := range preItems {
		if it.Action == ActionSkip || it.Action == ActionCheck || it.Waived {
			continue
		}
		if it.ExecutionStatus == execution.StatusFailed || it.ExecutionStatus == execution.StatusCancelled || it.ExecutionStatus == "pending" {
			preToRetry = append(preToRetry, it)
			if it.ExecutionID != preProj.ExecutionRunID {
				canReuseRun = false
			}
		}
	}
	if len(preToRetry) == 0 {
		return Project{}, &GateError{Status: http.StatusUnprocessableEntity, Message: "当前没有可重试的失败或已取消计划项"}
	}
	// D-06: a retry dispatches to hosts again, so it passes the same precheck
	// gate as a start, scoped to the items being retried; waivers still apply.
	// It runs after the parameter checks, just before anything is dispatched.
	precheckGate := func(newDigest string) error {
		approved, violations := s.projectPrechecks(ctx, preProj, preToRetry)
		if len(violations) == 0 && newDigest != "" && approved != "" && newDigest != approved {
			violations = append(violations, changedParamsViolation())
		}
		if len(violations) > 0 {
			return &GateError{Status: http.StatusUnprocessableEntity, Message: "重试前门控校验未通过", Violations: violations}
		}
		return nil
	}

	pvCache, err := s.loadPlanVersions(ctx, preProj, preToRetry)
	if err != nil {
		return Project{}, err
	}
	chains, err := s.prepareSources(ctx, preProj, preToRetry, pvCache)
	if err != nil {
		return Project{}, err
	}
	// The original run lives in a separate kernel transaction. Keep the
	// registration and project locks through its decision, but never register
	// on its behalf or turn an ambiguous result into a new execution.
	tx, batch, err := s.beginPlanChange(ctx, preProj, preItems, "retry", actorID, actorName, actorType)
	if err != nil {
		return Project{}, err
	}
	defer tx.Rollback()
	proj, toRetry := preProj, preToRetry
	if err := lockPlanSourcesTx(ctx, tx, proj, toRetry, chains); err != nil {
		return Project{}, err
	}
	if err := resolvePlanScripts(ctx, tx, batch, proj, toRetry, canReuseRun, pvCache); err != nil {
		return Project{}, err
	}
	if proj.ExecutionRunID != "" {
		var kind, source, status string
		if err := tx.QueryRowContext(ctx, `SELECT kind,source_ref,status FROM exec_runs WHERE env_id=$1 AND id=$2`, envID, proj.ExecutionRunID).Scan(&kind, &source, &status); err != nil ||
			kind != execution.KindDeliveryPlan || source != projectID || !execution.IsTerminalStatus(status) {
			return Project{}, retryUncertain(proj.ExecutionRunID)
		}
	}
	if canReuseRun {
		if err := checkOriginalScripts(ctx, tx, proj, toRetry, pvCache); err != nil {
			return Project{}, err
		}
		if err := s.validateFrozenParams(ctx, tx, proj); err != nil {
			return Project{}, err
		}
		if err := precheckGate(""); err != nil {
			return Project{}, err
		}
		// RetryRun checks the live external target state and commits on its
		// own connection. Bound waits even on a saturated connection pool.
		retryCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		run, err := s.ExecutionService.RetryRun(retryCtx, envID, proj.ExecutionRunID, execution.ResolutionInput{
			ActorID: actorID, ActorName: actorName, ActorType: actorType,
		})
		if err != nil || run.ID != proj.ExecutionRunID {
			return Project{}, retryUncertain(proj.ExecutionRunID)
		}
		// The kernel already committed the retry on its own connection.
		// If any local binding is missing, never claim success or start over.
		if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_projects
 SET status=$3,current_step='deploy_run',updated_at=now()
 WHERE env_id=$1 AND id=$2 AND execution_run_id=$4`, envID, projectID, StatusRunning, run.ID); err != nil {
			return Project{}, retryUncertain(run.ID)
		}
		itemIDs := make([]string, len(toRetry))
		for i, it := range toRetry {
			itemIDs[i] = it.ID
		}
		if err := writePlanRows(ctx, tx, len(itemIDs), `UPDATE delivery_v2_plan_items
 SET execution_status='pending',attempt_count=attempt_count+1,started_at=NULL,finished_at=NULL,last_error=''
 WHERE env_id=$1 AND project_id=$2 AND execution_id=$3 AND id=ANY($4)`,
			envID, projectID, run.ID, pq.Array(itemIDs)); err != nil {
			return Project{}, retryUncertain(run.ID)
		}
		detail := map[string]any{"retryCount": len(toRetry), "reusedRun": true, "runId": run.ID}
		if err := s.appendEventTx(ctx, tx, projectID, envID, "execution.retried", "deploy_run", StatusRunning,
			fmt.Sprintf("已在原内核执行 %s 上重试 %d 个失败/已取消项", run.ID, len(toRetry)), actorID, detail); err != nil {
			return Project{}, retryUncertain(run.ID)
		}
		if err := recordPlanAudit(ctx, tx, envID, actorID, actorName, actorType, "delivery.project.retry", projectID, detail); err != nil {
			return Project{}, retryUncertain(run.ID)
		}
		if err := tx.Commit(); err != nil {
			return Project{}, retryUncertain(run.ID)
		}
		return s.GetProject(ctx, envID, projectID)
	}
	snapID := proj.ParamSnapshotID
	var oldSnapID, oldDigest, newDigest string
	if useLatestParams || snapID == "" {
		oldSnapID = proj.ParamSnapshotID
		if oldSnapID != "" {
			_ = tx.QueryRowContext(ctx, `SELECT digest FROM delivery_v2_param_snapshots WHERE id=$1`, oldSnapID).Scan(&oldDigest)
		}
		snap, serr := s.createParamSnapshotTx(ctx, tx, proj)
		if serr != nil {
			return Project{}, serr
		}
		snapID = snap.ID
		newDigest = snap.Digest
		proj.ParamSnapshotID = snapID
	} else if err := s.validateFrozenParams(ctx, tx, proj); err != nil {
		return Project{}, err
	}
	if err := precheckGate(newDigest); err != nil {
		return Project{}, err
	}

	_, overallTimeout, err := s.dispatchKernelRunTx(ctx, tx, proj, toRetry, pvCache, chains, snapID, actorID, ov)
	if err != nil {
		return Project{}, err
	}
	if useLatestParams && newDigest != "" {
		if err := s.appendEventTx(ctx, tx, projectID, envID, "params.snapshot_refreshed", "deploy_run", StatusRunning,
			fmt.Sprintf("重试已切换为最新参数快照（旧摘要 %s → 新摘要 %s）", shortDigest(oldDigest), shortDigest(newDigest)), actorID,
			map[string]any{
				"oldSnapshotId": oldSnapID,
				"oldDigest":     oldDigest,
				"newSnapshotId": snapID,
				"newDigest":     newDigest,
			}); err != nil {
			return Project{}, planWriteError()
		}
	}
	if err := s.appendEventTx(ctx, tx, projectID, envID, "execution.retried", "deploy_run", StatusRunning,
		fmt.Sprintf("已对 %d 个失败/未完成项发起重试（整体超时 %d 秒）", len(toRetry), overallTimeout), actorID, map[string]any{
			"retryCount":            len(toRetry),
			"useLatestParams":       useLatestParams,
			"paramSnapshotId":       snapID,
			"overallTimeoutSeconds": overallTimeout,
		}); err != nil {
		return Project{}, planWriteError()
	}
	if err := recordPlanAudit(ctx, tx, envID, actorID, actorName, actorType, "delivery.project.retry", projectID, map[string]any{
		"retryCount":      len(toRetry),
		"useLatestParams": useLatestParams,
		"paramSnapshotId": snapID,
	}); err != nil {
		return Project{}, planWriteError()
	}
	if err := tx.Commit(); err != nil {
		return Project{}, planWriteError()
	}
	return s.GetProject(ctx, envID, projectID)
}

func retryUncertain(runID string) error {
	return &GateError{Status: http.StatusConflict, Message: "原执行重试未能确认，请按原运行编号核对", Violations: []httpx.GateViolation{{Gate: "execution", Code: "retry_requires_reconciliation", Target: runID, Message: "请核对原执行状态，未另建执行"}}}
}

func checkUnconfirmedItems(items []PlanItem) error {
	var labels []string
	var violations []httpx.GateViolation
	for _, it := range items {
		if it.Action == ActionSkip || it.Action == ActionCheck || it.Waived {
			continue
		}
		if it.ExecutionStatus == execution.StatusUnconfirmed || it.ExecutionStatus == execution.StatusManualIntervention {
			lbl := fmt.Sprintf("%s [%s]", it.ServiceName, it.TargetKey)
			labels = append(labels, lbl)
			violations = append(violations, httpx.GateViolation{
				Code:    "unconfirmed_item",
				Message: lbl + " 处于待核对状态",
			})
		}
	}
	if len(labels) == 0 {
		return nil
	}
	return &GateError{
		Status:     http.StatusConflict,
		Message:    fmt.Sprintf("存在待核对项（%s），先对待核对项做核对、确认成功或放弃", strings.Join(labels, "、")),
		Violations: violations,
	}
}

// ResolvePlanItem invokes one of the three audited execution-kernel resolution actions
// (reconcile / confirm-succeeded / abandon-item) on a single plan item (B19).
func (s *Service) ResolvePlanItem(ctx context.Context, envID, projectID, mode, planItemID, reason, actorID, actorName, actorType string) (Project, error) {
	reason = strings.TrimSpace(reason)
	planItemID = strings.TrimSpace(planItemID)
	if planItemID == "" {
		return Project{}, &GateError{Status: http.StatusUnprocessableEntity, Message: "必须指定要处理的计划项（planItemId）"}
	}
	reason = reasonOrDefault(reason)
	if s.ExecutionService == nil {
		return Project{}, httpx.Rejection("未挂载统一执行内核")
	}

	proj, err := s.loadProjectRow(ctx, envID, projectID)
	if err != nil {
		return Project{}, err
	}
	if proj.Status == StatusAccepted || proj.Status == StatusAbandoned {
		return Project{}, &GateError{Status: http.StatusConflict, Message: "工程已结束，不能处理待核对项"}
	}

	var execID, stepID, svcName, targetKey, execStatus string
	if err := s.DB.QueryRowContext(ctx, `SELECT coalesce(execution_id,''), coalesce(execution_step_id,''), service_name, target_key, execution_status
FROM delivery_v2_plan_items WHERE id=$1 AND project_id=$2`, planItemID, projectID).Scan(&execID, &stepID, &svcName, &targetKey, &execStatus); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Project{}, &GateError{Status: http.StatusNotFound, Message: "计划项不存在"}
		}
		return Project{}, err
	}
	if execID == "" {
		execID = proj.ExecutionRunID
	}
	if execID == "" || stepID == "" {
		return Project{}, &GateError{Status: http.StatusConflict, Message: "该计划项尚未关联内核执行记录，无法核对或人工处理"}
	}

	var targetID string
	if err := s.DB.QueryRowContext(ctx, `SELECT id FROM exec_targets
WHERE run_id=$1 AND step_id=$2 AND (target_key=$3 OR (SELECT count(*) FROM exec_targets WHERE step_id=$2)=1)
ORDER BY CASE WHEN target_key=$3 THEN 0 ELSE 1 END LIMIT 1`, execID, stepID, targetKey).Scan(&targetID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Project{}, &GateError{Status: http.StatusNotFound, Message: "未找到对应的内核执行目标"}
		}
		return Project{}, err
	}

	in := execution.ResolutionInput{
		TargetID:  targetID,
		StepID:    stepID,
		Rationale: reason,
		ActorID:   actorID,
		ActorName: actorName,
		ActorType: actorType,
	}
	var actionLabel, evName, auditAction string
	switch mode {
	case "reconcile":
		actionLabel, evName, auditAction = "核对", "item.reconciled", "delivery.item.reconcile"
		_, err = s.ExecutionService.ReconcileTarget(ctx, envID, execID, in)
	case "confirm-succeeded":
		actionLabel, evName, auditAction = "确认成功", "item.confirm_succeeded", "delivery.item.confirm_succeeded"
		_, err = s.ExecutionService.ConfirmSucceeded(ctx, envID, execID, in)
	case "abandon-item":
		actionLabel, evName, auditAction = "放弃处理", "item.abandoned", "delivery.item.abandon"
		_, err = s.ExecutionService.AbandonTarget(ctx, envID, execID, in)
	default:
		return Project{}, &GateError{Status: http.StatusBadRequest, Message: "不支持的处理动作：" + mode}
	}
	if err != nil {
		return Project{}, &GateError{Status: http.StatusConflict, Message: err.Error()}
	}

	_ = s.SyncExecution(ctx, envID, projectID)

	// Recompute project status if it was stopped/failed and all executable items are now resolved/succeeded.
	items, lerr := loadPlanItemsWith(ctx, s.DB, envID, projectID)
	current, cerr := s.loadProjectRow(ctx, envID, projectID)
	if lerr == nil && cerr == nil {
		proj = current
		sum := computeProjectSummary(proj, items)
		if sum.RunningItems == 0 && sum.UnconfirmedItems == 0 && sum.FailedItems == 0 &&
			sum.ExecutableItems > 0 && sum.SucceededItems+sum.WaivedItems >= sum.ExecutableItems &&
			proj.Status != StatusAccepted && proj.Status != StatusAbandoned {
			// D-10: compare-and-set on the status this request read, so a stop,
			// cancel or accept that landed meanwhile is never overwritten.
			_, _ = s.DB.ExecContext(ctx, `UPDATE delivery_v2_projects SET status=$3, current_step='verify', updated_at=now()
 WHERE env_id=$1 AND id=$2 AND status=$4`,
				envID, projectID, StatusPendingAcceptance, current.Status)
		}
	}

	s.appendEvent(ctx, projectID, envID, evName, "deploy_run", proj.Status,
		fmt.Sprintf("已对 %s [%s] 执行%s，理由：%s", svcName, targetKey, actionLabel, reason), actorID, map[string]any{
			"planItemId":  planItemID,
			"serviceName": svcName,
			"targetKey":   targetKey,
			"targetId":    targetID,
			"mode":        mode,
			"reason":      reason,
		})
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, auditAction, planItemID, map[string]any{
		"projectId":   projectID,
		"serviceName": svcName,
		"targetKey":   targetKey,
		"targetId":    targetID,
		"reason":      reason,
	})
	return s.GetProject(ctx, envID, projectID)
}

func populatePlanItemAttempts(ctx context.Context, q queryRunner, items []PlanItem) error {
	stepSet := make(map[string]bool)
	var stepIDs []string
	for _, it := range items {
		if it.ExecutionStepID != "" && !stepSet[it.ExecutionStepID] {
			stepSet[it.ExecutionStepID] = true
			stepIDs = append(stepIDs, it.ExecutionStepID)
		}
	}
	if len(stepIDs) == 0 {
		return nil
	}
	// Count targets before joining attempts. A rolling step can have just one
	// attempted host and many unstarted ones. Only a genuinely single-target
	// step (e.g. a database operation) may use a different plan target key.
	rows, err := q.QueryContext(ctx, `WITH targets AS (
 SELECT id, run_id, step_id, target_key, count(*) OVER (PARTITION BY step_id) = 1 AS single_target
 FROM exec_targets WHERE step_id = ANY($1)
)
SELECT t.run_id, t.step_id, t.target_key, t.single_target, a.attempt_no, a.status,
       a.external_ref, a.message, a.started_at, a.finished_at
FROM targets t JOIN exec_attempts a ON a.target_id=t.id AND a.step_id=t.step_id AND a.run_id=t.run_id
ORDER BY a.attempt_no, a.started_at`, pq.Array(stepIDs))
	if err != nil {
		return err
	}
	defer rows.Close()
	type owner struct{ run, step, target string }
	attempts := make(map[owner][]PlanItemAttempt)
	singleTarget := make(map[string]string)
	for rows.Next() {
		var key owner
		var single bool
		var att PlanItemAttempt
		if err := rows.Scan(&key.run, &key.step, &key.target, &single, &att.AttemptNo, &att.Status, &att.ExternalRef, &att.Message, &att.StartedAt, &att.FinishedAt); err != nil {
			return err
		}
		if single {
			singleTarget[key.step] = key.target
		}
		attempts[key] = append(attempts[key], att)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range items {
		it := &items[i]
		target, ok := singleTarget[it.ExecutionStepID]
		if !ok {
			target = it.TargetKey
		}
		it.Attempts = attempts[owner{it.ExecutionID, it.ExecutionStepID, target}]
	}
	return nil
}

func (s *Service) SkipOrWaiveItem(ctx context.Context, envID, projectID, mode, planItemID, stepKey, reason, actorID, actorName, actorType string) (Project, error) {
	reason = reasonOrDefault(reason)
	if strings.TrimSpace(planItemID) == "" {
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
	if err := ValidateProjectCommandState(mode, proj.Status, proj.PlanFrozen); err != nil {
		return Project{}, err
	}
	if mode == "skip" && (proj.Status == StatusRunning || proj.Status == StatusVerifying) {
		return Project{}, &GateError{
			Status:  http.StatusConflict,
			Message: "工程正在执行或验证中，不能跳过计划项",
			Violations: []httpx.GateViolation{{
				Code:    "project_running",
				Message: "请等待执行结束或先停止执行后再跳过",
			}},
		}
	}

	// B21: Lock project plan items in deterministic seq order so we can validate item state
	// and mark downstream dependent items atomically in the same transaction.
	type lockedPlanItem struct {
		id         string
		service    string
		action     string
		execStatus string
		chkStatus  string
		dependsOn  []string
		reason     string
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, service_name, action, execution_status, check_status,
 coalesce(depends_on,'[]'::jsonb), coalesce(reason,'')
FROM delivery_v2_plan_items WHERE project_id=$1 ORDER BY seq ASC FOR UPDATE`, projectID)
	if err != nil {
		return Project{}, err
	}
	var allItems []lockedPlanItem
	var target *lockedPlanItem
	for rows.Next() {
		var it lockedPlanItem
		var depRaw []byte
		if err := rows.Scan(&it.id, &it.service, &it.action, &it.execStatus, &it.chkStatus, &depRaw, &it.reason); err != nil {
			rows.Close()
			return Project{}, err
		}
		_ = json.Unmarshal(depRaw, &it.dependsOn)
		allItems = append(allItems, it)
		if it.id == planItemID {
			target = &allItems[len(allItems)-1]
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return Project{}, err
	}
	rows.Close()
	if target == nil {
		return Project{}, sql.ErrNoRows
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

	var affectedDownstream []string
	if mode == "skip" {
		if target.action == ActionSkip || target.execStatus == execution.StatusSkipped {
			// Already skipped: a repeated click or retried request gets the same result.
			if err := tx.Rollback(); err != nil {
				return Project{}, err
			}
			return s.GetProject(ctx, envID, projectID)
		}
		switch target.execStatus {
		case execution.StatusPending, execution.StatusFailed, execution.StatusCancelled, "canceled":
			// allowed by B21
		default:
			return Project{}, &GateError{
				Status:  http.StatusConflict,
				Message: fmt.Sprintf("只能跳过待执行、失败或已取消的计划项（当前状态：%s）", target.execStatus),
				Violations: []httpx.GateViolation{{
					Code:    "skip_status_disallowed",
					Message: fmt.Sprintf("计划项 %s 当前状态为 %s，不允许跳过", target.service, target.execStatus),
				}},
			}
		}

		if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_plan_items
 SET execution_status='skipped', check_status='waived', waived=true, waive_reason=$3, waived_by=$4, waived_at=now()
 WHERE id=$1 AND project_id=$2`, planItemID, projectID, reason, actorID); err != nil {
			return Project{}, err
		}

		// Find direct and transitive downstream services depending on target.service.
		skippedSet := map[string]bool{target.service: true}
		changed := true
		for changed {
			changed = false
			for _, it := range allItems {
				if skippedSet[it.service] {
					continue
				}
				for _, dep := range it.dependsOn {
					if skippedSet[dep] {
						skippedSet[it.service] = true
						changed = true
						break
					}
				}
			}
		}
		delete(skippedSet, target.service)

		warningText := fmt.Sprintf("依赖的服务已跳过（%s）", target.service)
		seenDownstream := map[string]bool{}
		for _, it := range allItems {
			if !skippedSet[it.service] {
				continue
			}
			if !seenDownstream[it.service] {
				seenDownstream[it.service] = true
				affectedDownstream = append(affectedDownstream, it.service)
			}
			newReason := strings.TrimSpace(it.reason)
			if !strings.Contains(newReason, warningText) {
				if newReason == "" {
					newReason = warningText
				} else {
					newReason = newReason + "；" + warningText
				}
				if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_plan_items SET reason=$2 WHERE id=$1 AND project_id=$3`, it.id, newReason, projectID); err != nil {
					return Project{}, err
				}
			}
		}
	} else {
		// B21: waive is ONLY allowed when execution_status == 'failed' or check_status == 'failed'.
		if target.execStatus != execution.StatusFailed && target.chkStatus != "failed" {
			return Project{}, &GateError{
				Status:  http.StatusConflict,
				Message: fmt.Sprintf("只能豁免执行失败或检查失败的计划项（当前执行状态：%s，检查状态：%s）", target.execStatus, target.chkStatus),
				Violations: []httpx.GateViolation{{
					Code:    "waive_status_disallowed",
					Message: "该计划项当前未处于失败状态，不能豁免",
				}},
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_plan_items
 SET waived=true, waive_reason=$3, waived_by=$4, waived_at=now(),
  check_status=CASE WHEN check_status='failed' THEN 'waived' ELSE check_status END
 WHERE id=$1 AND project_id=$2`, planItemID, projectID, reason, actorID); err != nil {
			return Project{}, err
		}
	}
	if stepKey == "" {
		stepKey = proj.CurrentStep
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_v2_step_waivers(
 id, project_id, env_id, step_key, plan_item_id, reason, actor_id, actor_name
) VALUES($1,$2,$3,$4,$5,$6,$7,$8)`,
		store.UID(), projectID, envID, stepKey, planItemID, reason, actorID, actorName,
	); err != nil {
		return Project{}, err
	}
	if err := tx.Commit(); err != nil {
		return Project{}, err
	}
	eventPayload := map[string]any{"planItemId": planItemID, "serviceName": target.service, "reason": reason}
	if len(affectedDownstream) > 0 {
		eventPayload["affectedDownstreamServices"] = affectedDownstream
	}
	s.appendEvent(ctx, projectID, envID, "item."+mode, stepKey, proj.Status,
		fmt.Sprintf("已%s计划项 %s，理由：%s", mode, planItemID, reason), actorID,
		eventPayload)
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "delivery.item."+mode, planItemID, map[string]any{
		"projectId":                  projectID,
		"serviceName":                target.service,
		"reason":                     reason,
		"affectedDownstreamServices": affectedDownstream,
	})
	out, err := s.GetProject(ctx, envID, projectID)
	if err != nil {
		return Project{}, err
	}
	out.AffectedDownstreamServices = affectedDownstream
	return out, nil
}

// ConfirmItemRemoved completes a manual scale-in removal item (pending_manual_confirm),
// archives the removed instance into delivery_live_inventory_events (source_kind='delivery_remove'),
// deletes it from delivery_live_inventory, and advances the project if all items are finished (B13).
func (s *Service) ConfirmItemRemoved(ctx context.Context, envID, projectID, planItemID, reason, actorID, actorName, actorType string) (Project, error) {
	reason = reasonOrDefault(reason)
	if strings.TrimSpace(planItemID) == "" {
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
	if proj.Status == StatusAccepted || proj.Status == StatusAbandoned {
		return Project{}, &GateError{Status: http.StatusConflict, Message: "工程已结束，不能确认下线"}
	}

	var it PlanItem
	if err := tx.QueryRowContext(ctx, `SELECT service_name, target_key, action, execution_status,
 from_version, to_version, to_version_id, artifact_digest, script_name
 FROM delivery_v2_plan_items WHERE id=$1 AND project_id=$2 FOR UPDATE`, planItemID, projectID).Scan(
		&it.ServiceName, &it.TargetKey, &it.Action, &it.ExecutionStatus,
		&it.FromVersion, &it.ToVersion, &it.ToVersionID, &it.ArtifactDigest, &it.ScriptName,
	); err != nil {
		return Project{}, err
	}
	if it.Action == ActionRemove && it.ScriptName == "" && it.ExecutionStatus == execution.StatusSucceeded {
		// Already confirmed: a repeated click or retried request gets the same result.
		if err := tx.Rollback(); err != nil {
			return Project{}, err
		}
		return s.GetProject(ctx, envID, projectID)
	}
	if it.Action != ActionRemove || it.ExecutionStatus != ExecStatusPendingManualConfirm || it.ScriptName != "" {
		return Project{}, &GateError{Status: http.StatusConflict, Message: "只有处于“待人工确认”状态的下线计划项才能确认已下线"}
	}
	if err := lockSourceTx(ctx, tx, proj, it, it.ToVersionID, it.ArtifactDigest); err != nil {
		return Project{}, err
	}
	svcName, targetKey := it.ServiceName, it.TargetKey
	if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_plan_items
 SET execution_status='succeeded', check_status='passed', reason='已人工确认下线', waive_reason=$3, waived_by=$4, waived_at=now(), finished_at=now()
 WHERE id=$1 AND project_id=$2`, planItemID, projectID, reason, actorID); err != nil {
		return Project{}, err
	}
	who := strings.TrimSpace(actorName)
	if who == "" {
		who = actorID
	}
	if s.SiteService == nil {
		return Project{}, httpx.Rejection("未挂载现场服务，无法归档下线记录")
	}
	if err := s.SiteService.DeleteLiveInventoryWithAuditTx(ctx, tx, envID, svcName, targetKey, proj.ExecutionRunID, "人工确认已下线："+reason, who); err != nil {
		return Project{}, err
	}

	var unfinished int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM delivery_v2_plan_items
 WHERE project_id=$1 AND action NOT IN ('skip','check') AND waived=false
   AND execution_status NOT IN ('succeeded','succeeded_with_warnings','skipped')`, projectID).Scan(&unfinished); err != nil {
		return Project{}, err
	}
	if unfinished == 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_projects SET status=$3, current_step='verify', updated_at=now()
 WHERE env_id=$1 AND id=$2 AND status NOT IN ('accepted','abandoned')`, envID, projectID, StatusPendingAcceptance); err != nil {
			return Project{}, err
		}
	}
	if err := s.appendEventTx(ctx, tx, projectID, envID, "item.removed_confirmed", "deploy_run", "succeeded",
		fmt.Sprintf("已人工确认下线 %s [%s]，理由：%s", svcName, targetKey, reason), actorID,
		map[string]any{"planItemId": planItemID, "serviceName": svcName, "targetKey": targetKey, "reason": reason}); err != nil {
		return Project{}, err
	}
	if err := tx.Commit(); err != nil {
		return Project{}, err
	}
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "delivery.item.confirm_removed", planItemID, map[string]any{
		"projectId":   projectID,
		"serviceName": svcName,
		"targetKey":   targetKey,
		"reason":      reason,
	})
	return s.GetProject(ctx, envID, projectID)
}

// StopExecution cancels the active execution/verify kernel run (with B20 semantics)
// under a FOR UPDATE project row lock and marks the project stopped while keeping it
// available for retry, replan, or abandon (B18).
func (s *Service) StopExecution(ctx context.Context, envID, projectID, reason, actorID, actorName, actorType string) (Project, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Project{}, err
	}
	defer tx.Rollback()

	proj, err := s.lockProjectRowTx(ctx, tx, envID, projectID)
	if err != nil {
		return Project{}, err
	}
	if err := ValidateProjectCommandState("stop", proj.Status, proj.PlanFrozen); err != nil {
		return Project{}, err
	}
	runID := proj.ExecutionRunID
	if proj.Status == StatusVerifying && proj.VerifyRunID != "" {
		runID = proj.VerifyRunID
	}
	if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_projects SET status=$3, updated_at=now() WHERE env_id=$1 AND id=$2`,
		envID, projectID, StatusStopped); err != nil {
		return Project{}, err
	}
	if err := tx.Commit(); err != nil {
		return Project{}, err
	}
	stopReason := strings.TrimSpace(reason)
	if stopReason == "" {
		stopReason = "操作员停止执行"
	}
	if runID != "" && s.ExecutionService != nil {
		_, cerr := s.ExecutionService.CancelRun(ctx, envID, runID, execution.ResolutionInput{
			ActorID:   actorID,
			ActorName: actorName,
			ActorType: actorType,
			Rationale: stopReason,
		})
		// D-15: a run that already finished or no longer exists needs no cancel.
		// Any other failure means the kernel may still be running, so the project
		// goes back to its previous status and the operator is told.
		if cerr != nil && !errors.Is(cerr, execution.ErrTerminalCancel) && !errors.Is(cerr, sql.ErrNoRows) {
			// The restore must land even when the request context has ended.
			ctx := context.WithoutCancel(ctx)
			if _, rerr := s.DB.ExecContext(ctx, `UPDATE delivery_v2_projects SET status=$3, updated_at=now() WHERE env_id=$1 AND id=$2 AND status=$4`,
				envID, projectID, proj.Status, StatusStopped); rerr != nil {
				return Project{}, rerr
			}
			s.appendEvent(ctx, projectID, envID, "project.stop_failed", proj.CurrentStep, proj.Status,
				"停止请求没有送达执行内核，工程保持原状态", actorID, map[string]any{"runId": runID, "reason": stopReason})
			return Project{}, &GateError{
				Status:  http.StatusConflict,
				Message: "停止请求没有送达执行内核，执行可能仍在进行，工程保持原状态，请稍后重试",
				Violations: []httpx.GateViolation{{
					Code:    "stop_not_delivered",
					Message: "执行内核没有接受取消请求",
				}},
			}
		}
	}
	_ = s.SyncExecution(ctx, envID, projectID)
	s.appendEvent(ctx, projectID, envID, "project.stopped", proj.CurrentStep, StatusStopped,
		"已请求停止执行："+stopReason, actorID, map[string]any{"runId": runID, "reason": stopReason})
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "delivery.project.stop", projectID, map[string]any{
		"runId":  runID,
		"reason": stopReason,
	})
	return s.GetProject(ctx, envID, projectID)
}

// lastStopReason reads the reason of the latest stop, only while the project is stopped.
func (s *Service) lastStopReason(ctx context.Context, envID, projectID, status string) string {
	if status != StatusStopped {
		return ""
	}
	var reason sql.NullString
	if err := s.DB.QueryRowContext(ctx, `SELECT payload->>'reason' FROM delivery_v2_events
 WHERE env_id=$1 AND project_id=$2 AND event_type='project.stopped' ORDER BY seq DESC LIMIT 1`, envID, projectID).Scan(&reason); err != nil {
		return ""
	}
	return reason.String
}

// AdvanceNextStep advances currentStep ONLY when the current step's backend gate is satisfied.
func (s *Service) AdvanceNextStep(ctx context.Context, envID, projectID, actorID string) (Project, error) {
	proj, err := s.GetProject(ctx, envID, projectID)
	if err != nil {
		return Project{}, err
	}
	if proj.ReadOnly {
		return Project{}, &GateError{Status: http.StatusConflict, Message: "工程已只读结束，不可推进步骤"}
	}
	order := []string{"scene_confirm", "prepare", "execute", "accept"}
	if proj.Scenario == ScenarioDialingTest {
		order = []string{"scene_confirm", "execute", "accept"}
	}
	cur := proj.CurrentStep
	if cur == "deploy_run" || cur == "verify" {
		cur = "execute"
	}
	// Find current step node gate status.
	for _, n := range proj.StepTree {
		if n.Key == cur && !n.GateSatisfied {
			return Project{}, &GateError{
				Status:  http.StatusUnprocessableEntity,
				Message: "当前步骤门控未满足，不能进入下一步",
				Violations: []httpx.GateViolation{{
					Code:    "step_gate_blocked",
					Message: n.GateReason,
				}},
			}
		}
	}
	next := cur
	for i, k := range order {
		if k == cur && i+1 < len(order) {
			next = order[i+1]
			break
		}
	}
	// D-10: compare-and-set on the step that was read, so two concurrent
	// "next" requests cannot each move the project one step further.
	res, err := s.DB.ExecContext(ctx, `UPDATE delivery_v2_projects SET current_step=$3, updated_at=now()
 WHERE env_id=$1 AND id=$2 AND current_step=$4 AND status NOT IN ('accepted','abandoned')`, envID, projectID, next, proj.CurrentStep)
	if err != nil {
		return Project{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Project{}, &GateError{Status: http.StatusConflict, Message: "工程步骤已被其他操作改变，请刷新后再试"}
	}
	s.appendEvent(ctx, projectID, envID, "step.advanced", next, proj.Status, "已进入步骤："+next, actorID, nil)
	return s.GetProject(ctx, envID, projectID)
}

// CancelProject abandons a Track-2 project under FOR UPDATE lock, ALWAYS rejecting
// when any execution or verification run is still in-flight (B18: must stop first).
func (s *Service) CancelProject(ctx context.Context, envID, projectID, reason, actorID, actorName, actorType string) (Project, error) {
	if strings.TrimSpace(reason) == "" {
		reason = "操作员放弃工程"
	}
	_ = s.SyncExecution(ctx, envID, projectID)

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Project{}, err
	}
	defer tx.Rollback()

	proj, err := s.lockProjectRowTx(ctx, tx, envID, projectID)
	if err != nil {
		return Project{}, err
	}
	if proj.Status == StatusRunning || proj.Status == StatusVerifying {
		return Project{}, &GateError{
			Status:  http.StatusConflict,
			Message: "工程存在在途执行，请先停止执行",
			Violations: []httpx.GateViolation{{
				Code:    "execution_in_flight",
				Message: "请先停止执行并等待节点确认后再放弃工程",
			}},
		}
	}
	if err := ValidateProjectCommandState("cancel", proj.Status, proj.PlanFrozen); err != nil {
		return Project{}, err
	}
	for _, runID := range []string{proj.ExecutionRunID, proj.VerifyRunID} {
		if runID == "" {
			continue
		}
		var runStatus string
		if qerr := tx.QueryRowContext(ctx, `SELECT status FROM exec_runs WHERE id=$1`, runID).Scan(&runStatus); qerr == nil && !execution.IsTerminalStatus(runStatus) {
			return Project{}, &GateError{
				Status:  http.StatusConflict,
				Message: "工程存在在途执行，请先停止执行",
				Violations: []httpx.GateViolation{{
					Code:    "execution_in_flight",
					Message: "执行 " + runID + " 尚未结束（状态：" + runStatus + "），请先停止执行或处理待核对项",
				}},
			}
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE delivery_v2_projects SET status=$3, finished_at=now(), updated_at=now() WHERE env_id=$1 AND id=$2`,
		envID, projectID, StatusAbandoned); err != nil {
		return Project{}, err
	}
	if err := tx.Commit(); err != nil {
		return Project{}, err
	}
	s.appendEvent(ctx, projectID, envID, "project.abandoned", proj.CurrentStep, StatusAbandoned,
		"已放弃交付工程："+strings.TrimSpace(reason), actorID, nil)
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "delivery.project.abandon", projectID, map[string]any{
		"reason": strings.TrimSpace(reason),
	})
	return s.GetProject(ctx, envID, projectID)
}

// AcceptProject verifies ALL evidence gates under a FOR UPDATE project row lock and atomically seals
// the project as accepted while generating a single immutable AcceptanceReport snapshot (P5-03 / P5-18 / B06).
func (s *Service) AcceptProject(ctx context.Context, envID, projectID, actorID, actorName, actorType string) (AcceptanceReport, error) {
	_ = s.SyncExecution(ctx, envID, projectID)
	preProj, err := s.loadProjectRow(ctx, envID, projectID)
	if err != nil {
		return AcceptanceReport{}, err
	}
	if preProj.Status == StatusAccepted {
		return s.GetAcceptanceReport(ctx, envID, projectID)
	}
	if err := ValidateProjectCommandState("accept", preProj.Status, preProj.PlanFrozen); err != nil {
		return AcceptanceReport{}, err
	}

	// Pre-load immutable product version artifacts and fallback redacted params outside FOR UPDATE tx.
	var manifestDigest string
	var artifacts []ReportArtifact
	if preProj.Scenario != ScenarioRollback && s.VersionService != nil && preProj.TargetVersionID != "" {
		if pv, gerr := s.VersionService.GetVersion(ctx, preProj.TargetVersionID); gerr == nil {
			manifestDigest = pv.ManifestSHA256
			for _, a := range pv.Artifacts {
				artifacts = append(artifacts, ReportArtifact{
					ServiceName: a.ServiceName,
					Name:        a.Name,
					Version:     a.Version,
					SHA256:      a.ChecksumSHA256,
					Size:        a.Size,
				})
			}
		}
	}
	var fallbackRedacted []RedactedParamEntry
	if preProj.Scenario != ScenarioRollback && preProj.ParamSnapshotID == "" && s.SiteService != nil {
		if sp, perr := s.SiteService.GetSitePlan(ctx, envID, preProj.Product, preProj.TargetVersionID); perr == nil {
			for _, p := range sp.Parameters {
				val := p.Value
				if p.Sensitive {
					val = "已设置"
				}
				fallbackRedacted = append(fallbackRedacted, RedactedParamEntry{
					Scope:       p.Scope,
					ServiceName: p.Service,
					Key:         p.Key,
					Value:       val,
					Sensitive:   p.Sensitive,
				})
			}
		}
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return AcceptanceReport{}, err
	}
	defer tx.Rollback()

	proj, err := s.lockProjectRowTx(ctx, tx, envID, projectID)
	if err != nil {
		return AcceptanceReport{}, err
	}
	if proj.Status == StatusAccepted {
		_ = tx.Rollback()
		return s.GetAcceptanceReport(ctx, envID, projectID)
	}
	if err := ValidateProjectCommandState("accept", proj.Status, proj.PlanFrozen); err != nil {
		return AcceptanceReport{}, err
	}
	if proj.Scenario != preProj.Scenario || proj.Product != preProj.Product || proj.PlanDigest != preProj.PlanDigest ||
		proj.TargetVersionID != preProj.TargetVersionID || proj.ParamSnapshotID != preProj.ParamSnapshotID {
		return AcceptanceReport{}, &GateError{Status: http.StatusConflict, Message: "验收期间工程计划已变更，请重新核对"}
	}
	decorateProjectMeta(&proj)

	// Reject if kernel execution is still running (Issue 39c).
	if proj.ExecutionRunID != "" {
		var runStatus string
		if qerr := tx.QueryRowContext(ctx, `SELECT status FROM exec_runs WHERE id=$1 AND env_id=$2 AND source_ref=$3`, proj.ExecutionRunID, envID, projectID).Scan(&runStatus); qerr != nil && proj.Scenario == ScenarioRollback {
			return AcceptanceReport{}, rollbackEvidenceError()
		} else if qerr == nil && !execution.IsTerminalStatus(runStatus) {
			return AcceptanceReport{}, &GateError{
				Status:  http.StatusConflict,
				Message: "工程仍有在途执行尚未结束，不能验收",
				Violations: []httpx.GateViolation{{
					Code:    "execution_in_flight",
					Message: "请等待执行 " + proj.ExecutionRunID + " 完成后再验收",
				}},
			}
		}
	}

	items, err := loadPlanItemsWith(ctx, tx, envID, projectID)
	if err != nil {
		return AcceptanceReport{}, err
	}
	waivers, err := loadWaiversWith(ctx, tx, projectID)
	if err != nil {
		return AcceptanceReport{}, err
	}
	summary := computeProjectSummary(proj, items)
	if !summary.CanAccept {
		blocker := "计划项或服务检查尚未全部通过"
		if summary.AcceptBlocker != "" {
			blocker = summary.AcceptBlocker
		}
		return AcceptanceReport{}, &GateError{
			Status:  http.StatusUnprocessableEntity,
			Message: "验收门控未通过：" + blocker,
			Violations: []httpx.GateViolation{{
				Code:    "acceptance_gate_failed",
				Message: blocker,
			}},
		}
	}

	redactedParams := fallbackRedacted
	if proj.Scenario == ScenarioRollback && proj.ParamSnapshotID == "" {
		return AcceptanceReport{}, rollbackEvidenceError()
	}
	if proj.ParamSnapshotID != "" {
		var redRaw []byte
		var fromSnap []RedactedParamEntry
		qerr := tx.QueryRowContext(ctx, `SELECT redacted_json FROM delivery_v2_param_snapshots WHERE id=$1 AND project_id=$2 FOR SHARE`, proj.ParamSnapshotID, projectID).Scan(&redRaw)
		if qerr == nil && json.Unmarshal(redRaw, &fromSnap) == nil {
			for i, param := range fromSnap {
				if param.Sensitive {
					fromSnap[i].Value = "已设置"
				}
			}
			redactedParams = fromSnap
		} else if proj.Scenario == ScenarioRollback {
			return AcceptanceReport{}, rollbackEvidenceError()
		}
	}

	acceptedAt := time.Now().UTC()
	snapshot := AcceptanceSnapshot{
		ProjectID:      proj.ID,
		ProjectName:    proj.Name,
		EnvID:          envID,
		Product:        proj.Product,
		Scenario:       proj.Scenario,
		ScenarioLabel:  proj.ScenarioLabel,
		VersionID:      proj.TargetVersionID,
		Version:        proj.TargetVersion,
		ManifestDigest: manifestDigest,
		PlanDigest:     proj.PlanDigest,
		Items:          items,
		Waivers:        waivers,
		RedactedParams: redactedParams,
		Artifacts:      artifacts,
		Executor:       proj.CreatedBy,
		AcceptedBy:     actorID,
		AcceptedAt:     acceptedAt,
	}
	if proj.Scenario == ScenarioRollback {
		if err := sealRollbackVersions(ctx, tx, proj, &snapshot); err != nil {
			return AcceptanceReport{}, err
		}
	}
	snapBytes, err := json.Marshal(snapshot)
	if err != nil {
		return AcceptanceReport{}, err
	}
	sum := sha256.Sum256(snapBytes)
	reportDigest := hex.EncodeToString(sum[:])
	reportID := store.UID()

	res, err := tx.ExecContext(ctx, `UPDATE delivery_v2_projects
 SET status=$3, current_step='accept', finished_at=$4, updated_at=$4
 WHERE env_id=$1 AND id=$2 AND status <> 'accepted'`, envID, proj.ID, StatusAccepted, acceptedAt)
	if err != nil {
		return AcceptanceReport{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		_ = tx.Rollback()
		return s.GetAcceptanceReport(ctx, envID, projectID)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO delivery_acceptance_reports(
 id, project_id, env_id, product, scenario, version_id, version,
 manifest_digest, plan_digest, report_digest, snapshot_json,
 executor, approver, accepted_by, accepted_at
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15)`,
		reportID, proj.ID, envID, proj.Product, proj.Scenario, snapshot.VersionID, snapshot.Version,
		snapshot.ManifestDigest, proj.PlanDigest, reportDigest, snapBytes,
		proj.CreatedBy, "", actorID, acceptedAt,
	); err != nil {
		return AcceptanceReport{}, err
	}
	if err := tx.Commit(); err != nil {
		return AcceptanceReport{}, err
	}

	s.appendEvent(ctx, proj.ID, envID, "project.accepted", "accept", StatusAccepted,
		fmt.Sprintf("交付工程已验收并固化不可变报告（摘要 %s）", shortDigest(reportDigest)), actorID,
		map[string]any{"reportId": reportID, "reportDigest": reportDigest})
	s.recordEnvAudit(ctx, envID, actorID, actorName, actorType, "delivery.project.accept", proj.ID, map[string]any{
		"reportId":     reportID,
		"reportDigest": reportDigest,
		"planDigest":   proj.PlanDigest,
	})
	return s.GetAcceptanceReport(ctx, envID, proj.ID)
}

// ListEventsAfter loads append-only project events after afterSeq for SSE resume.
func (s *Service) ListEventsAfter(ctx context.Context, envID, projectID string, afterSeq int64, limit int) ([]ProjectEvent, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT seq, project_id, env_id, event_type, step_key, status, message, payload, actor_id, created_at
FROM delivery_v2_events WHERE env_id=$1 AND project_id=$2 AND seq>$3 ORDER BY seq ASC LIMIT $4`,
		envID, projectID, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ProjectEvent, 0)
	for rows.Next() {
		var ev ProjectEvent
		if err := rows.Scan(&ev.Seq, &ev.ProjectID, &ev.EnvID, &ev.EventType, &ev.StepKey, &ev.Status, &ev.Message, &ev.Payload, &ev.ActorID, &ev.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func computeProjectSummary(proj Project, items []PlanItem) ProjectSummary {
	sum := ProjectSummary{TotalItems: len(items)}
	for _, it := range items {
		if it.Action == ActionSkip {
			sum.SkippedItems++
			continue
		}
		if it.Action != ActionCheck {
			sum.ExecutableItems++
			if it.Waived {
				sum.WaivedItems++
			} else {
				switch it.ExecutionStatus {
				case execution.StatusSucceeded, execution.StatusSucceededWithWarnings:
					sum.SucceededItems++
				case execution.StatusRunning:
					sum.RunningItems++
				case execution.StatusUnconfirmed, execution.StatusManualIntervention:
					sum.UnconfirmedItems++
				case execution.StatusFailed, execution.StatusCancelled:
					sum.FailedItems++
				}
			}
		}
		switch it.CheckStatus {
		case "passed", "waived":
			sum.ChecksPassed++
		case "unconfigured":
			sum.ChecksUnconfig++
		case "failed":
			if it.Waived {
				sum.ChecksPassed++
			} else {
				sum.ChecksFailed++
			}
		default:
			sum.ChecksPending++
		}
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
	case sum.UnconfirmedItems > 0:
		sum.AcceptBlocker = withDetail(fmt.Sprintf("存在 %d 项待核对/需人工处理服务", sum.UnconfirmedItems), firstExecFailure(items))
	case sum.FailedItems > 0:
		sum.AcceptBlocker = withDetail(fmt.Sprintf("存在 %d 项执行失败服务，请重试或带理由豁免", sum.FailedItems), firstExecFailure(items))
	case pendingRemoval(items):
		sum.AcceptBlocker = manualRemovalReason
	case sum.ExecutableItems > 0 && sum.SucceededItems+sum.WaivedItems < sum.ExecutableItems:
		sum.AcceptBlocker = "存在尚未执行的服务计划项"
	case sum.ChecksFailed > 0:
		sum.AcceptBlocker = withDetail(fmt.Sprintf("存在 %d 项服务健康检查未通过，请修复重测或带理由豁免", sum.ChecksFailed), firstCheckFailure(items))
	case sum.ChecksPending > 0:
		sum.AcceptBlocker = fmt.Sprintf("仍有 %d 项服务尚未执行健康检查（请先运行调测）", sum.ChecksPending)
	default:
		sum.CanAccept = true
	}
	return sum
}

func computeAllowedActions(proj Project, sum ProjectSummary, precheckOK bool) []string {
	if proj.Status == StatusAccepted || proj.Status == StatusAbandoned {
		return []string{}
	}
	var actions []string
	if !proj.PlanFrozen {
		actions = append(actions, "plan")
	}
	if proj.PlanDigest != "" && (proj.Status == StatusPlanned || proj.Status == StatusFailed || proj.Status == StatusStopped) {
		actions = append(actions, "replan")
	}
	if proj.PlanDigest != "" && precheckOK && commandAllowedStatuses["start"][proj.Status] && sum.UnconfirmedItems == 0 && !pendingRemoval(proj.PlanItems) {
		actions = append(actions, "start")
	}
	if proj.PlanDigest != "" && commandAllowedStatuses["verify"][proj.Status] && sum.SucceededItems+sum.WaivedItems >= sum.ExecutableItems {
		actions = append(actions, "verify")
	}
	if proj.Status == StatusRunning || proj.Status == StatusVerifying {
		actions = append(actions, "stop")
	}
	if commandAllowedStatuses["retry"][proj.Status] && sum.UnconfirmedItems == 0 && (sum.FailedItems > 0 || proj.Status == StatusStopped && !pendingRemoval(proj.PlanItems)) {
		actions = append(actions, "retry")
	}
	if sum.FailedItems > 0 && commandAllowedStatuses["skip"][proj.Status] {
		actions = append(actions, "skip")
	}
	if (sum.FailedItems > 0 || sum.ChecksFailed > 0) && commandAllowedStatuses["waive"][proj.Status] {
		actions = append(actions, "waive")
	}
	if sum.CanAccept && commandAllowedStatuses["accept"][proj.Status] {
		actions = append(actions, "accept")
	}
	actions = append(actions, "next")
	if proj.Status != StatusRunning && proj.Status != StatusVerifying {
		actions = append(actions, "cancel")
	}
	return actions
}

// Keep all three project queries in the same order as scanProjectRow.
const projectColumns = `id, env_id, name, product, scenario, target_version_id, target_version,
 status, current_step, selected_services, force_reinstall_services,
 plan_digest, plan_frozen, precheck_run_id, execution_run_id, coalesce(verify_run_id,''), param_snapshot_id,
 description, created_by, created_at, updated_at, finished_at`

func (s *Service) lockProjectRowTx(ctx context.Context, tx *sql.Tx, envID, projectID string) (Project, error) {
	row := tx.QueryRowContext(ctx, `SELECT `+projectColumns+`
FROM delivery_v2_projects WHERE env_id=$1 AND id=$2 FOR UPDATE`, envID, projectID)
	return scanProjectRow(row)
}

func (s *Service) loadProjectRow(ctx context.Context, envID, projectID string) (Project, error) {
	row := s.DB.QueryRowContext(ctx, `SELECT `+projectColumns+`
FROM delivery_v2_projects WHERE env_id=$1 AND id=$2`, envID, projectID)
	return scanProjectRow(row)
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanProjectRow(r rowScanner, extra ...any) (Project, error) {
	var p Project
	var selRaw, forceRaw []byte
	var finAt sql.NullTime
	dest := []any{
		&p.ID, &p.EnvID, &p.Name, &p.Product, &p.Scenario, &p.TargetVersionID, &p.TargetVersion,
		&p.Status, &p.CurrentStep, &selRaw, &forceRaw,
		&p.PlanDigest, &p.PlanFrozen,
		&p.PrecheckRunID, &p.ExecutionRunID, &p.VerifyRunID, &p.ParamSnapshotID, &p.Description, &p.CreatedBy, &p.CreatedAt, &p.UpdatedAt, &finAt,
	}
	dest = append(dest, extra...)
	if err := r.Scan(dest...); err != nil {
		return Project{}, err
	}
	_ = json.Unmarshal(selRaw, &p.SelectedServices)
	_ = json.Unmarshal(forceRaw, &p.ForceReinstall)
	if finAt.Valid {
		t := finAt.Time
		p.FinishedAt = &t
	}
	return p, nil
}

func decorateProjectMeta(p *Project) {
	if def, ok := GetScenarioDefinition(p.Scenario); ok {
		p.ScenarioLabel = def.Label
		p.StageCount = def.StageCount
	}
	p.ReadOnly = p.Status == StatusAccepted || p.Status == StatusAbandoned
}

type queryRunner interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func loadPlanItemsWith(ctx context.Context, q queryRunner, envID, projectID string) ([]PlanItem, error) {
	return queryPlanItems(ctx, q, envID, projectID, "")
}
func loadPlanItemsForUpdate(ctx context.Context, tx *sql.Tx, envID, projectID string) ([]PlanItem, error) {
	return queryPlanItems(ctx, tx, envID, projectID, " FOR UPDATE")
}
func queryPlanItems(ctx context.Context, q queryRunner, envID, projectID, lock string) ([]PlanItem, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, project_id, env_id, seq, service_name, target_key, target_kind, action, coalesce(reinstall,false), coalesce(diff_categories,'[]'::jsonb),
 from_version, to_version, to_version_id, tier, depends_on, deploy_mode, template_ref, template_version, coalesce(script_name,''),
 coalesce(manifest_revision_id,''), coalesce(render_digest,''), artifact_ref, artifact_digest,
 replicas, spec, execution_status, check_status, check_details, execution_id, execution_step_id, attempt_count,
 waived, waive_reason, waived_by, waived_at, last_error, duration_ms, reason, started_at, finished_at, plan_issue
FROM delivery_v2_plan_items WHERE env_id=$1 AND project_id=$2 ORDER BY seq ASC, id ASC`+lock, envID, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]PlanItem, 0)
	for rows.Next() {
		var it PlanItem
		var diffCatsRaw, depsRaw, specRaw []byte
		var wAt, sAt, fAt sql.NullTime
		if err := rows.Scan(
			&it.ID, &it.ProjectID, &it.EnvID, &it.Seq, &it.ServiceName, &it.TargetKey, &it.TargetKind, &it.Action, &it.Reinstall, &diffCatsRaw,
			&it.FromVersion, &it.ToVersion, &it.ToVersionID, &it.Tier, &depsRaw, &it.DeployMode, &it.TemplateRef, &it.TemplateVersion, &it.ScriptName,
			&it.ManifestRevisionID, &it.RenderDigest, &it.ArtifactRef, &it.ArtifactDigest, &it.Replicas, &specRaw, &it.ExecutionStatus, &it.CheckStatus,
			&it.CheckDetails, &it.ExecutionID, &it.ExecutionStepID, &it.AttemptCount,
			&it.Waived, &it.WaiveReason, &it.WaivedBy, &wAt, &it.LastError, &it.DurationMS, &it.Reason, &sAt, &fAt, &it.PlanIssue,
		); err != nil {
			return nil, err
		}
		_ = json.Unmarshal(diffCatsRaw, &it.DiffCategories)
		_ = json.Unmarshal(depsRaw, &it.DependsOn)
		_ = json.Unmarshal(specRaw, &it.Spec)
		if wAt.Valid {
			t := wAt.Time
			it.WaivedAt = &t
		}
		if sAt.Valid {
			t := sAt.Time
			it.StartedAt = &t
		}
		if fAt.Valid {
			t := fAt.Time
			it.FinishedAt = &t
		}
		out = append(out, it)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func loadWaiversWith(ctx context.Context, q queryRunner, projectID string) ([]StepWaiver, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, project_id, env_id, step_key, plan_item_id, reason, actor_id, actor_name, created_at
FROM delivery_v2_step_waivers WHERE project_id=$1 ORDER BY created_at ASC`, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]StepWaiver, 0)
	for rows.Next() {
		var w StepWaiver
		if err := rows.Scan(&w.ID, &w.ProjectID, &w.EnvID, &w.StepKey, &w.PlanItemID, &w.Reason, &w.ActorID, &w.ActorName, &w.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Service) appendEvent(ctx context.Context, projectID, envID, eventType, stepKey, status, message, actorID string, payload any) {
	raw := []byte("{}")
	if payload != nil {
		if b, err := json.Marshal(payload); err == nil {
			raw = b
		}
	}
	_, _ = s.DB.ExecContext(ctx, `INSERT INTO delivery_v2_events(project_id, env_id, event_type, step_key, status, message, payload, actor_id)
VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, projectID, envID, eventType, stepKey, status, message, raw, actorID)
}

func (s *Service) appendEventTx(ctx context.Context, tx *sql.Tx, projectID, envID, eventType, stepKey, status, message, actorID string, payload any) error {
	raw := []byte("{}")
	if payload != nil {
		var err error
		raw, err = json.Marshal(payload)
		if err != nil {
			return err
		}
	}
	return writePlanRows(ctx, tx, 1, `INSERT INTO delivery_v2_events(project_id, env_id, event_type, step_key, status, message, payload, actor_id)
VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, projectID, envID, eventType, stepKey, status, message, raw, actorID)
}

func (s *Service) recordEnvAudit(ctx context.Context, envID, actorID, actorName, actorType, action, resourceID string, detail map[string]any) {
	if s.DB == nil {
		return
	}
	_ = recordPlanAudit(ctx, s.DB, envID, actorID, actorName, actorType, action, resourceID, detail)
}
func planWriteError() error {
	return &GateError{Status: http.StatusInternalServerError, Message: "交付工程状态未能确认，请重新读取工程记录"}
}
func recordPlanAudit(ctx context.Context, db audit.DBExec, envID, actorID, actorName, actorType, action, resourceID string, detail map[string]any) error {
	if actorType == "" || actorType == store.SubjectTypePersonalToken {
		if actorType == store.SubjectTypePersonalToken {
			if detail == nil {
				detail = map[string]any{}
			}
			detail["authSubjectType"] = store.SubjectTypePersonalToken
		}
		actorType = "user"
	}
	return audit.RecordEnv(ctx, db, audit.Event{
		ProjectID:    envID,
		ActorType:    actorType,
		ActorID:      actorID,
		ActorName:    actorName,
		Action:       action,
		ResourceType: "delivery_project",
		ResourceID:   resourceID,
		Outcome:      "success",
		Detail:       detail,
	})
}

func scenarioLabel(code string) string {
	if def, ok := GetScenarioDefinition(code); ok {
		return def.Label
	}
	return code
}

func shortDigest(d string) string {
	if len(d) > 12 {
		return d[:12]
	}
	return d
}

// parseMergedArtServiceName extracts serviceName from "artsvc:svc:<service>:<action>:<verID>:<artID>".
func parseMergedArtServiceName(stepKey string) string {
	if !strings.HasPrefix(stepKey, "artsvc:svc:") {
		return ""
	}
	rest := strings.TrimPrefix(stepKey, "artsvc:svc:")
	idx := strings.IndexByte(rest, ':')
	if idx <= 0 {
		return ""
	}
	return rest[:idx]
}

func countPlanActions(items []PlanItem) (execCount, skipCount int) {
	for _, it := range items {
		if it.Action == ActionSkip {
			skipCount++
		} else {
			execCount++
		}
	}
	return execCount, skipCount
}

func extractPlanHosts(items []PlanItem) []string {
	seen := map[string]bool{}
	var out []string
	for _, it := range items {
		if it.TargetKind == "host" && it.Action != ActionSkip && !seen[it.TargetKey] {
			seen[it.TargetKey] = true
			out = append(out, it.TargetKey)
		}
	}
	return out
}

func nonNilSlice(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilMap(m map[string]string) map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}

func isUniqueViolation(err error) bool {
	var pqErr *pq.Error
	return errors.As(err, &pqErr) && pqErr.Code == "23505"
}

// defaultActionReason is recorded when an operator skips, waives or resolves a plan item
// without writing a reason. The reason is helpful context, not a gate on the action.
const defaultActionReason = "未填写理由"

func reasonOrDefault(reason string) string {
	if reason = strings.TrimSpace(reason); reason != "" {
		return reason
	}
	return defaultActionReason
}

// checkPlanIssues refuses to start while a plan row that cannot be executed is
// neither fixed by replanning nor skipped (D-11).
func checkPlanIssues(items []PlanItem) error {
	var violations []httpx.GateViolation
	var msgs []string
	for _, it := range items {
		if it.PlanIssue == "" || it.ExecutionStatus == execution.StatusSkipped || it.Action == ActionSkip || it.Waived {
			continue
		}
		violations = append(violations, httpx.GateViolation{Gate: "plan_item", Code: "PLAN_ITEM_ISSUE", Message: it.PlanIssue, Target: it.ServiceName})
		msgs = append(msgs, it.PlanIssue)
	}
	if len(violations) == 0 {
		return nil
	}
	return &GateError{
		Status:     http.StatusUnprocessableEntity,
		Message:    "以下计划项不能执行，请修好后重新规划，或跳过这些计划项：" + strings.Join(msgs, "；"),
		Violations: violations,
	}
}
