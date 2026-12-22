package flow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/audit"
	"hiops/internal/httpx"
	nodepkg "hiops/internal/node"
	"hiops/internal/release"
	"hiops/internal/store"
	"net/http"
	"sort"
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
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM release_change_plans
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
	if err := audit.RecordEnv(ctx, tx, audit.Event{
		ProjectID:    p,
		ActorID:      owner,
		Action:       "workflow.run",
		ResourceType: audit.InferResourceType("workflow.run"),
		ResourceID:   id,
		Outcome:      "success",
		Detail:       map[string]any{"template": template, "revision": revision, "name": spec.Name},
	}); err != nil {
		return "", err
	}
	return id, nil
}

// FlowScheduleBinding overrides fixed deploy step parameters for a scheduled workflow run (G01).
type FlowScheduleBinding struct {
	ArtifactID      *string  `json:"artifactId,omitempty" label:"覆盖制品编号" minLength:"1" maxLength:"128"`
	ConfigVersionID *string  `json:"configVersionId,omitempty" label:"覆盖配置版本编号" minLength:"1" maxLength:"128"`
	NodeIDs         []string `json:"nodeIds,omitempty" label:"覆盖目标节点编号列表" desc:"最多绑定 1000 个节点"`
}

type scheduleBinding = FlowScheduleBinding

func bindScheduledTemplate(raw []byte, bindings map[string]scheduleBinding) (flowSpec, error) {
	var spec flowSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return spec, err
	}
	used := map[string]bool{}
	for i := range spec.Steps {
		node := &spec.Steps[i]
		if node.Kind != "deploy" && node.Kind != "checkpoint" {
			return spec, scheduleFieldError("templateId", "计划只支持节点部署与人工检查点，变更工作流需要单独审批")
		}
		binding, exists := bindings[node.Key]
		if !exists || node.Kind != "deploy" || node.Release == nil {
			continue
		}
		used[node.Key] = true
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
	if len(used) != len(bindings) {
		var fe httpx.FieldErrors
		keys := make([]string, 0, len(bindings))
		for k := range bindings {
			if !used[k] {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			if release.ApplicationSlug.MatchString(k) {
				fe.Add("bindings."+k, "参数只能绑定到模板声明的部署步骤")
			} else {
				fe.Add("bindings", "参数只能绑定到模板声明的部署步骤")
			}
		}
		return spec, scheduleFieldsError(fe)
	}
	return spec, spec.normalize()
}

func (s *Service) validateScheduledTarget(ctx context.Context, tx *sql.Tx, project, actor string, spec flowSpec) error {
	var fe httpx.FieldErrors
	for _, node := range spec.Steps {
		if node.Kind != "deploy" {
			continue
		}
		input := *node.Release
		var archived bool
		err := tx.QueryRowContext(ctx, `SELECT archived FROM env_apps WHERE project_id=$1 AND slug=$2`, project, input.Application).Scan(&archived)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if archived {
			return httpx.ReleaseConflict("计划的目标应用已归档")
		}
		prefix := "bindings." + node.Key + "."
		hasEnvErr := false
		if _, err := release.ReadReleasePayloadWithKey(ctx, tx, project, input, s.credentialKey()); err != nil {
			var re *httpx.ReleaseError
			if errors.As(err, &re) && re.Status == http.StatusUnprocessableEntity && re.Details != nil {
				if list, ok := re.Details["fields"].([]httpx.FieldError); ok && len(list) > 0 {
					for _, f := range list {
						if f.Field == "environment" {
							hasEnvErr = true
							fe.Add("templateId", f.Message)
						} else {
							fe.Add(prefix+f.Field, f.Message)
						}
					}
				} else {
					return err
				}
			} else {
				return err
			}
		}
		if !hasEnvErr {
			hostErrRecorded := false
			if err := nodepkg.RequireHostsInEnvironment(ctx, tx, project, input.NodeIDs); err != nil {
				var re *httpx.ReleaseError
				if errors.As(err, &re) && re.Status == http.StatusUnprocessableEntity {
					fe.Add(prefix+"nodeIds", re.Message)
					hostErrRecorded = true
				} else {
					return err
				}
			}
			if !hostErrRecorded {
				if _, err := release.ReadReleaseTargets(ctx, tx, project, input.Environment, input.NodeIDs); err != nil {
					var re *httpx.ReleaseError
					if errors.As(err, &re) && re.Status == http.StatusUnprocessableEntity {
						fe.Add(prefix+"nodeIds", re.Message)
					} else {
						return err
					}
				}
			}
		}
	}
	if fe.Any() {
		return scheduleFieldsError(fe)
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
