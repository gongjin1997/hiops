package flow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/foundation"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/store"
)

type foundationStatus struct {
	stack, run, status string
	target             []byte
}

// A stack can finish with a manual confirmation. Only a signed check
// receipt on its bound node qualifies an instance as a prerequisite.
func (v foundationStatus) result(ctx context.Context, tx *sql.Tx, env string, cancelling bool) (state, reason string, err error) {
	switch v.status {
	case execution.StatusPending, execution.StatusRunning:
		return "running", "等待节点执行", nil
	case execution.StatusUnconfirmed, execution.StatusManualIntervention:
		return "running", "请在部署记录中核对执行结果", nil
	case execution.StatusCancelled:
		if cancelling {
			return "skipped", "编排已取消，部署已停止", nil
		}
	case execution.StatusSucceeded:
		ok, err := confirmedInstance(ctx, tx, env, v.stack)
		if err != nil {
			return "", "", err
		}
		if ok {
			return "succeeded", "节点检查通过，实例可采用", nil
		}
		return "failed", "实例已变化或没有有效检查回执，请核对部署记录", nil
	}
	return "failed", "基础软件执行未成功，请核对部署记录", nil
}

// A conflict in one branch must not leave a stack behind or roll back
// another branch. Infrastructure errors still abort the whole transaction.
func (s *Service) startResource(ctx context.Context, tx *sql.Tx, env, actor, workflow string, n FlowStepSpec, v foundationStatus) (string, string, error) {
	if s.Foundations == nil || s.Execution == nil || n.Foundation == nil {
		return "failed", "基础软件执行服务不可用", nil
	}
	var expected foundation.FoundationTarget
	if err := json.Unmarshal(v.target, &expected); err != nil {
		return "", "", err
	}
	if _, err := tx.ExecContext(ctx, "SAVEPOINT workflow_resource"); err != nil {
		return "", "", err
	}
	err := httpx.AuthorizeChange(ctx, tx, env, actor, perm.LevelOperate)
	var stack string
	if err == nil {
		stack, err = s.Foundations.RunFoundation(ctx, tx, env, actor, workflow, n.Key, *n.Foundation, expected)
	}
	if err != nil {
		var business *httpx.ReleaseError
		if errors.Is(err, sql.ErrNoRows) {
			business = &httpx.ReleaseError{Status: 409, Message: "原执行权限或目标已失效，请重新核对"}
		}
		if business == nil && (!errors.As(err, &business) || business.Status >= 500) {
			return "", "", err
		}
		if _, err = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT workflow_resource"); err != nil {
			return "", "", err
		}
		_, err = tx.ExecContext(ctx, "RELEASE SAVEPOINT workflow_resource")
		return "failed", business.Message, err
	}
	if err = store.RequireOne(tx.ExecContext(ctx, `UPDATE flow_steps SET stack_id=$4
 WHERE environment_id=$1 AND run_id=$2 AND key=$3 AND kind='foundation' AND state='pending' AND stack_id IS NULL`, env, workflow, n.Key, stack)); err != nil {
		return "", "", err
	}
	_, err = tx.ExecContext(ctx, "RELEASE SAVEPOINT workflow_resource")
	return "running", "基础软件已提交部署", err
}

// Signal only after the workflow transaction has released its project locks.
// If a worker stops between commit and cancellation, the next tick retries.
func (s *Service) stopResources(ctx context.Context, env, workflow string, states map[string]flowStatus) error {
	var actor string
	for _, v := range states {
		if v.state != "running" || v.software.run == "" || v.software.stack == "" {
			continue
		}
		if v.software.status != execution.StatusRunning && v.software.status != execution.StatusPending {
			continue
		}
		if actor == "" {
			if err := s.DB.QueryRowContext(ctx, `SELECT actor FROM flow_events WHERE environment_id=$1 AND run_id=$2 AND action='cancel' ORDER BY seq DESC LIMIT 1`, env, workflow).Scan(&actor); err != nil {
				return err
			}
		}
		in := execution.ResolutionInput{ActorID: actor, ActorType: "user", Rationale: "编排已取消", Origin: &execution.ActionOrigin{Action: "deploy.stack.cancel", ResourceType: "deploy", ResourceID: v.software.stack}}
		if _, err := s.Execution.CancelRun(ctx, env, v.software.run, in); err != nil && !errors.Is(err, execution.ErrTerminalCancel) {
			return err
		}
	}
	return nil
}

// A checkpoint, a slow sibling or a manual retry can separate a previously
// successful check from its consumer. Lock and re-read those instances in the
// same transaction that admits the new work. Ignore unrelated branches.
type prerequisites struct {
	nodes   map[string]FlowStepSpec
	checked map[string]bool
}

func dependencies(spec FlowTemplateSpec) prerequisites {
	d := prerequisites{nodes: make(map[string]FlowStepSpec, len(spec.Steps)), checked: map[string]bool{}}
	for _, n := range spec.Steps {
		d.nodes[n.Key] = n
	}
	return d
}

func (d prerequisites) verify(ctx context.Context, tx *sql.Tx, env, workflow, key string) (string, error) {
	for _, k := range d.nodes[key].After {
		if d.checked[k] {
			continue
		}
		if reason, err := d.verify(ctx, tx, env, workflow, k); reason != "" || err != nil {
			return reason, err
		}
		if d.nodes[k].Kind == "foundation" {
			if err := contract.LockModelWrites(ctx, tx, env); err != nil {
				return "", err
			}
			var stack string
			if err := tx.QueryRowContext(ctx, `SELECT coalesce(stack_id,'') FROM flow_steps
 WHERE environment_id=$1 AND run_id=$2 AND key=$3 AND kind='foundation' AND state='succeeded'`, env, workflow, k).Scan(&stack); err != nil {
				return "", err
			}
			ok, err := confirmedInstance(ctx, tx, env, stack)
			if err != nil {
				return "", err
			}
			if !ok {
				return "前置步骤 " + k + " 的实例或检查记录已变化，请重新预演", nil
			}
		}
		d.checked[k] = true
	}
	return "", nil
}

func confirmedInstance(ctx context.Context, tx *sql.Tx, env, stack string) (bool, error) {
	if stack == "" {
		return false, nil
	}
	instances, err := foundation.Instances(ctx, tx, env, stack)
	return len(instances) == 1 && instances[0].CheckedAt != "", err
}
