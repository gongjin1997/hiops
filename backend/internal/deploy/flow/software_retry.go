package flow

import (
	"context"
	"database/sql"
	"errors"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/foundation"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

type stackRetry struct {
	step, stack, run string
	attempt          *execution.PreparedRetry
}

// Probe the exact failed jobs before taking the environment lock. A failure
// on the check step never authorizes another installation.
func (s *Service) prepareStacks(ctx context.Context, env, id string, actor httpx.Actor, in FlowRunActionRequest) (map[string]stackRetry, error) {
	rows, err := store.Rows(ctx, s.DB, func(r *sql.Rows, x *stackRetry) error { return r.Scan(&x.step, &x.stack, &x.run) }, `SELECT s.key,s.stack_id,b.execution_run_id
 FROM flow_steps s JOIN deploy_stacks b ON (b.environment_id,b.id)=(s.environment_id,s.stack_id)
 WHERE s.environment_id=$1 AND s.run_id=$2 AND s.kind='foundation' AND s.state IN ('failed','skipped') AND ($3='' OR s.key=$3)`, env, id, in.Key)
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	if s.Execution == nil {
		return nil, httpx.ReleaseConflict("基础软件执行服务不可用")
	}
	out := make(map[string]stackRetry, len(rows))
	for _, x := range rows {
		current, err := s.Execution.GetRunProgress(ctx, env, x.run)
		if err != nil {
			return nil, err
		}
		if current.Status != execution.StatusSucceeded {
			action := execution.ResolutionInput{ActorID: actor.ID, ActorName: actor.Username, ActorType: actor.SubjectType, Rationale: in.Reason, ConfirmEnvironment: in.ConfirmEnvironment,
				Origin: &execution.ActionOrigin{Action: "deploy.stack.retry", ResourceType: "deploy", ResourceID: x.stack, Detail: map[string]any{"workflowRunId": id, "workflowStep": x.step}}}
			x.attempt, err = s.Execution.PrepareRetry(ctx, current, action, nil)
			if err != nil {
				return nil, httpx.ReleaseConflict("请在部署记录核对上次执行结果，当前不能重试")
			}
		}
		out[x.step] = x
	}
	return out, nil
}

func (x stackRetry) apply(ctx context.Context, tx *sql.Tx, env, id, key, stack, actor string) error {
	if x.stack != stack || x.step != key || x.run == "" {
		return httpx.ReleaseConflict("部署状态有变化，请刷新后重试")
	}
	if err := contract.LockModelWrites(ctx, tx, env); err != nil {
		return err
	}
	if err := store.LockScripts(ctx, tx, env, true); err != nil {
		return err
	}
	for _, permission := range []string{perm.PermDeployStackExecute, perm.PermDeployTemplateRead} {
		access, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: actor, EnvID: env, Permission: permission, ScopeType: perm.ScopeEnvironment})
		if err != nil {
			return err
		}
		if !access.Allowed {
			return &httpx.ReleaseError{Status: 403, Message: "请核对基础软件部署权限"}
		}
	}
	var same bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM flow_steps s
 JOIN deploy_stacks b ON (b.environment_id,b.id)=(s.environment_id,s.stack_id)
 JOIN env_environments e ON e.id=s.environment_id
 WHERE s.environment_id=$1 AND s.run_id=$2 AND s.key=$3 AND s.stack_id=$4 AND b.execution_run_id=$5
 AND s.foundation_target->>'environmentName'=e.name AND s.foundation_target->>'environmentClass'=e.environment_class)`, env, id, key, stack, x.run).Scan(&same); err != nil {
		return err
	}
	if !same {
		return httpx.ReleaseConflict("环境或部署已变化，请重新预演")
	}
	if err := foundation.CheckRun(ctx, tx, env, x.run, ""); err != nil {
		return err
	}
	if x.attempt == nil {
		// A stack retried from the deployment details may have already finished.
		ok, err := confirmedInstance(ctx, tx, env, stack)
		if err != nil {
			return err
		}
		if !ok {
			return httpx.ReleaseConflict("原部署尚未通过检查，请核对后重试")
		}
		return nil
	}
	_, err := x.attempt.ApplyTx(ctx, tx)
	if errors.Is(err, execution.ErrRetryStateChanged) || errors.Is(err, execution.ErrTargetLocked) {
		return httpx.ReleaseConflict("部署或目标状态已变化，请核对后重试")
	}
	return err
}
