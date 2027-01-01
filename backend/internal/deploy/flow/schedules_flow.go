package flow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"hiops/internal/audit"
	"hiops/internal/deploy/release"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"

	"github.com/lib/pq"
)

// insertFlowRun requires the caller to hold the project's write lock and authorize
// the owner. The caller owns idempotency and commits the enclosing operation.
func insertFlowRun(ctx context.Context, tx *sql.Tx, p, owner, template string, revision int, key, fingerprint string, spec FlowTemplateSpec, bindings map[string]FlowStepBinding, review WorkflowPreview, executionSpec []byte, reason string) (string, error) {
	id := store.UID()
	var override any
	if len(executionSpec) > 0 {
		override = string(executionSpec)
	}
	if err := store.RequireOne(tx.ExecContext(ctx, `INSERT INTO flow_runs(environment_id,id,template,revision,owner_id,state,intent_key,fingerprint,execution_spec)
VALUES($1,$2,$3,$4,$5,'running',$6,$7,$8)`, p, id, template, revision, owner, key, fingerprint, override)); err != nil {
		return "", err
	}
	if err := store.CopyRows(ctx, tx, "flow_steps", []string{"environment_id", "run_id", "key", "kind", "state", "delivery_project_id", "foundation_target"}, spec.Steps, func(_ int, n FlowStepSpec) ([]any, error) {
		var target any
		if t, ok := review.Targets[n.Key]; ok {
			b, err := json.Marshal(t)
			if err != nil {
				return nil, err
			}
			target = string(b)
		}
		return []any{p, id, n.Key, n.Kind, "pending", bindings[n.Key].DeliveryProjectID, target}, nil
	}); err != nil {
		return "", err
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

// 模板按步骤序号定位错误。手动运行和定时任务按覆盖参数的步骤标识定位。
func (s *Service) validateDeploySteps(ctx context.Context, tx *sql.Tx, project string, spec FlowTemplateSpec, bound bool) error {
	var apps []string
	for _, step := range spec.Steps {
		if step.Release != nil {
			apps = append(apps, step.Release.Application)
		}
	}
	if len(apps) == 0 {
		return nil
	}
	var archived bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM env_apps WHERE environment_id=$1 AND archived AND slug=ANY($2))`, project, pq.Array(apps)).Scan(&archived); err != nil {
		return err
	}
	if archived {
		return httpx.ReleaseConflict("目标应用已归档")
	}
	var fields httpx.FieldErrors
	for i, step := range spec.Steps {
		if step.Release == nil {
			continue
		}
		prefix := "bindings." + step.Key + "."
		if !bound {
			prefix = fmt.Sprintf("spec.steps[%d].release.", i)
		}
		_, _, err := release.ResolveRelease(ctx, tx, project, *step.Release, s.credentialKey())
		if err = fields.CollectRelease(prefix, err); err != nil {
			return err
		}
	}
	return fields.ReleaseError()
}

func checkScheduleOwner(ctx context.Context, tx *sql.Tx, schedule ScheduleRecord) error {
	if err := httpx.AuthorizeChange(ctx, tx, schedule.ProjectID, schedule.OwnerID, perm.LevelOperate); err != nil {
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
	if err := s.validateDeploySteps(ctx, tx, schedule.ProjectID, spec, true); err != nil {
		return "", err
	}
	return insertFlowRun(ctx, tx, schedule.ProjectID, schedule.OwnerID, schedule.TemplateID, schedule.Revision,
		"schedule:"+occurrence, store.SHA256Hex(schedule.executionSpec), spec, nil, WorkflowPreview{}, schedule.executionSpec, "计划已固定模板修订及执行输入")
}
