package api

import (
	"context"
	"database/sql"
	"reflect"

	"hiops/internal/audit"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/foundation"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

// Review and dispatch resolve precisely the same pinned plan, host and
// repository references. The workflow owns the surrounding transaction.
func (s *Service) planResource(ctx context.Context, tx *sql.Tx, scope envScope, d foundation.FoundationDeclaration, claims foundation.ClaimSet) (stackPlan, foundation.FoundationTarget, error) {
	var plan stackPlan
	var target foundation.FoundationTarget
	for _, permission := range []string{perm.PermFlowWorkflowExecute, perm.PermDeployStackExecute, perm.PermDeployTemplateRead} {
		decision, err := iam.Evaluate(ctx, tx, iam.AuthzRequest{SubjectID: scope.actor.ID, EnvID: scope.env, Permission: permission, ScopeType: perm.ScopeEnvironment})
		if err != nil {
			return plan, target, err
		}
		if !decision.Allowed {
			return plan, target, &httpx.ReleaseError{Status: 403, Message: "请核对当前环境的编排执行、模板查看和部署执行权限"}
		}
	}
	if err := contract.LockModelWrites(ctx, tx, scope.env); err != nil {
		return plan, target, err
	}
	if err := store.LockScripts(ctx, tx, scope.env, true); err != nil {
		return plan, target, err
	}
	launch, target, err := d.Resolve(ctx, tx, scope.env, claims)
	if err != nil {
		return plan, target, err
	}
	plan, err = s.softwarePlan(ctx, tx, scope, target.PlanID, launch)
	return plan, target, err
}

func (s *Service) ReviewFoundation(ctx context.Context, tx *sql.Tx, env, actor string, d foundation.FoundationDeclaration, claims foundation.ClaimSet) (foundation.FoundationTarget, error) {
	_, target, err := s.planResource(ctx, tx, envScope{env: env, actor: httpx.Actor{ID: actor}}, d, claims)
	return target, err
}

func (s *Service) RunFoundation(ctx context.Context, tx *sql.Tx, env, actor, workflow, step string, d foundation.FoundationDeclaration, expected foundation.FoundationTarget) (string, error) {
	scope := envScope{env: env, actor: httpx.Actor{ID: actor, SubjectType: "user"}}
	plan, current, err := s.planResource(ctx, tx, scope, d, foundation.ClaimSet{})
	if err != nil {
		return "", err
	}
	if !reflect.DeepEqual(current, expected) {
		return "", httpx.ReleaseConflict("软件方案、节点、介质或实例已变化，请重新预演")
	}
	key := execution.DeploymentKey(actor, "workflow:"+workflow+":"+step)
	binding := plan.templateBinding()
	st, _, err := s.persistStack(ctx, tx, scope, plan, binding, key)
	if err != nil {
		return "", err
	}
	binding["workflowRunId"] = workflow
	binding["workflowStep"] = step
	err = audit.RecordEnv(ctx, exactWriter{tx}, scope.event("deploy.stack.create", st.ID, binding))
	return st.ID, err
}
