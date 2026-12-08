package flow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/release"
	"hiops/internal/store"
)

// insertFlowRun requires the caller to hold the project's write lock and authorize
// the owner. The caller owns idempotency and commits the enclosing operation.
func insertFlowRun(ctx context.Context, tx *sql.Tx, p, owner, template string, revision int, key, fingerprint string, spec flowSpec, changes map[string]string, executionSpec []byte, reason string) (string, error) {
	used := map[string]bool{}
	for _, n := range spec.Steps {
		if n.Kind != "change" {
			continue
		}
		id := changes[n.Key]
		if id == "" || used[id] {
			return "", httpx.ChangeBad("变更步骤须关联本环境中独立的有效变更单")
		}
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM change_plans
WHERE project_id=$1 AND id=$2 AND state NOT IN ('cancelled','failed','rejected'))`, p, id).Scan(&exists); err != nil {
			return "", err
		}
		if !exists {
			return "", httpx.ChangeBad("变更单无效")
		}
		used[id] = true
	}
	if len(used) != len(changes) {
		return "", httpx.ChangeBad("包含未声明的变更引用")
	}
	id := store.UID()
	var override any
	if len(executionSpec) > 0 {
		override = string(executionSpec)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO flow_runs(project_id,id,template,revision,owner_id,state,intent_key,fingerprint,execution_spec)
VALUES($1,$2,$3,$4,$5,'running',$6,$7,$8)`, p, id, template, revision, owner, key, fingerprint, override); err != nil {
		return "", err
	}
	for _, n := range spec.Steps {
		if _, err := tx.ExecContext(ctx, `INSERT INTO flow_steps(project_id,run_id,key,kind,state,change_id)
VALUES($1,$2,$3,$4,'pending',NULLIF($5,''))`, p, id, n.Key, n.Kind, changes[n.Key]); err != nil {
			return "", err
		}
	}
	if err := flowEvent(ctx, tx, p, id, "", "submit", owner, reason); err != nil {
		return "", err
	}
	if err := audit.Record(ctx, tx, p, owner, "workflow.run", id); err != nil {
		return "", err
	}
	return id, nil
}

type scheduleBinding struct {
	ArtifactID      *string  `json:"artifactId,omitempty"`
	ConfigVersionID *string  `json:"configVersionId,omitempty"`
	NodeIDs         []string `json:"nodeIds,omitempty"`
}

func bindScheduledTemplate(raw []byte, bindings map[string]scheduleBinding) (flowSpec, error) {
	var spec flowSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return spec, err
	}
	used := 0
	for i := range spec.Steps {
		node := &spec.Steps[i]
		if node.Kind != "deploy" && node.Kind != "checkpoint" {
			return spec, httpx.ChangeBad("计划只支持节点部署与人工检查点，变更工作流需要单独审批")
		}
		binding, exists := bindings[node.Key]
		if !exists || node.Kind != "deploy" || node.Release == nil {
			continue
		}
		used++
		if binding.ArtifactID != nil {
			node.Release.ArtifactID = *binding.ArtifactID
		}
		if binding.ConfigVersionID != nil {
			node.Release.ConfigVersionID = *binding.ConfigVersionID
		}
		if binding.NodeIDs != nil {
			node.Release.NodeIDs = append([]string{}, binding.NodeIDs...)
		}
	}
	if used != len(bindings) {
		return spec, httpx.ChangeBad("参数只能绑定到模板声明的部署步骤")
	}
	return spec, spec.normalize()
}

func (s *Service) validateScheduledTarget(ctx context.Context, tx *sql.Tx, project, actor string, spec flowSpec) error {
	for _, node := range spec.Steps {
		if node.Kind != "deploy" {
			continue
		}
		input := *node.Release
		protected, err := httpx.RequireEnvironment(ctx, tx, project, input.Environment)
		if err != nil {
			return err
		}
		if protected {
			return httpx.ChangeBad("目标环境受保护，应通过变更工作流执行")
		}
		if err := s.Releases.AllowDeploy(ctx, tx, project, input.Application, actor); err != nil {
			return err
		}
		var archived bool
		err = tx.QueryRowContext(ctx, `SELECT archived FROM project_apps WHERE project_id=$1 AND slug=$2`, project, input.Application).Scan(&archived)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if archived {
			return httpx.ReleaseConflict("计划的目标应用已归档")
		}
		if _, err := release.ReadReleasePayload(ctx, tx, project, input); err != nil {
			return err
		}
		if _, err := release.ReadReleaseTargets(ctx, tx, project, input.Environment, input.NodeIDs); err != nil {
			return err
		}
	}
	return nil
}

func checkScheduleOwner(ctx context.Context, tx *sql.Tx, schedule ScheduleRecord) error {
	if err := release.AuthorizeChange(ctx, tx, schedule.ProjectID, schedule.OwnerID, "operator"); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return &httpx.ReleaseError{Status: 403, Message: "计划所有人已不属于此环境"}
		}
		return err
	}
	return nil
}

func (s *Service) startScheduledTemplate(ctx context.Context, tx *sql.Tx, schedule ScheduleRecord, occurrence string) (string, error) {
	if err := checkScheduleOwner(ctx, tx, schedule); err != nil {
		return "", err
	}
	spec, err := bindScheduledTemplate(schedule.executionSpec, nil)
	if err != nil {
		return "", err
	}
	if err := s.validateScheduledTarget(ctx, tx, schedule.ProjectID, schedule.OwnerID, spec); err != nil {
		return "", err
	}
	return insertFlowRun(ctx, tx, schedule.ProjectID, schedule.OwnerID, schedule.TemplateID, schedule.Revision,
		"schedule:"+occurrence, release.ReleaseHash(schedule.executionSpec), spec, nil, schedule.executionSpec, "计划已固定模板修订及执行输入")
}
