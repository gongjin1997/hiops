package flow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/iam/perm"
	"net/http"
	"sort"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	nodepkg "hiops/internal/node"
	"hiops/internal/release"
	"hiops/internal/store"
)

// insertFlowRun requires the caller to hold the project's write lock and authorize
// the owner. The caller owns idempotency and commits the enclosing operation.
func insertFlowRun(ctx context.Context, tx *sql.Tx, p, owner, template string, revision int, key, fingerprint string, spec FlowTemplateSpec, executionSpec []byte, reason string) (string, error) {
	id := store.UID()
	var override any
	if len(executionSpec) > 0 {
		override = string(executionSpec)
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO flow_runs(environment_id,id,template,revision,owner_id,state,intent_key,fingerprint,execution_spec)
VALUES($1,$2,$3,$4,$5,'running',$6,$7,$8)`, p, id, template, revision, owner, key, fingerprint, override); err != nil {
		return "", err
	}
	for _, n := range spec.Steps {
		if _, err := tx.ExecContext(ctx, `INSERT INTO flow_steps(environment_id,run_id,key,kind,state)
VALUES($1,$2,$3,$4,'pending')`, p, id, n.Key, n.Kind); err != nil {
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

func bindScheduledTemplate(raw []byte, bindings map[string]FlowScheduleBinding) (FlowTemplateSpec, error) {
	spec, err := bindFlowTemplate(raw, bindings)
	// Schedules can only change the selected template, not its declared step kinds.
	for _, step := range spec.Steps {
		if step.Kind != "deploy" && step.Kind != "checkpoint" {
			return spec, scheduleFieldError("templateId", "定时任务只支持部署步骤和人工确认点")
		}
	}
	return spec, err
}

// Both manual runs and schedules bind a fresh copy of the selected revision.
// Callers normalize the request before computing the idempotency fingerprint.
func bindFlowTemplate(raw []byte, bindings map[string]FlowScheduleBinding) (FlowTemplateSpec, error) {
	var spec FlowTemplateSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return spec, err
	}
	used := map[string]bool{}
	for i := range spec.Steps {
		node := &spec.Steps[i]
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
	err := spec.normalize()
	return spec, err
}

func (s *Service) validateBoundTargets(ctx context.Context, tx *sql.Tx, project string, spec FlowTemplateSpec, templateField string) error {
	var fe httpx.FieldErrors
	for _, node := range spec.Steps {
		if node.Kind != "deploy" {
			continue
		}
		input := *node.Release
		var archived bool
		err := tx.QueryRowContext(ctx, `SELECT archived FROM env_apps WHERE environment_id=$1 AND slug=$2`, project, input.Application).Scan(&archived)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if archived {
			return httpx.ReleaseConflict("目标应用已归档")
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
							fe.Add(templateField, f.Message)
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
				if _, err := release.ReadReleaseTargets(ctx, tx, project, input.NodeIDs); err != nil {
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
	if err := release.AuthorizeChange(ctx, tx, schedule.ProjectID, schedule.OwnerID, perm.LevelOperate); err != nil {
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
	if err := s.validateBoundTargets(ctx, tx, schedule.ProjectID, spec, "templateId"); err != nil {
		return "", err
	}
	return insertFlowRun(ctx, tx, schedule.ProjectID, schedule.OwnerID, schedule.TemplateID, schedule.Revision,
		"schedule:"+occurrence, release.ReleaseHash(schedule.executionSpec), spec, schedule.executionSpec, "计划已固定模板修订及执行输入")
}
