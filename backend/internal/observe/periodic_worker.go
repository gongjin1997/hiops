package observe

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"hiops/internal/scheduler"
)

// KindPeriodicCheck is the unified scheduler kind for periodic service checks (方案 5.1, P4-16).
const KindPeriodicCheck = "observe.periodic_check"

type periodicCheckPayload struct {
	CheckID string `json:"checkId"`
}

// ProduceDuePeriodicChecks 把到期检查一次入队，首次运行的检查排在最前。
func ProduceDuePeriodicChecks(ctx context.Context, db *sql.DB) error {
	return scheduler.EnqueueReady(ctx, db, KindPeriodicCheck, `SELECT environment_id,'check:'||id,jsonb_build_object('checkId',id),last_run_at
 FROM observe_checks
 WHERE scope_type='periodic' AND status='active' AND period_seconds>0
   AND (last_run_at IS NULL OR last_run_at + make_interval(secs => period_seconds)<=statement_timestamp())`)
}

// ExecutePeriodicCheckTask executes one claimed periodic service check task.
// Platform checks commit run results, metrics, atomic failure counts, incidents,
// and task completion in the same transaction; node checks execute via NodeCheckRunner.
func (s *Service) ExecutePeriodicCheckTask(ctx context.Context, task *scheduler.Task) error {
	var payload periodicCheckPayload
	if err := json.Unmarshal(task.Payload, &payload); err != nil || strings.TrimSpace(payload.CheckID) == "" {
		return task.Fail(ctx, s.DB, errors.New("周期检查任务缺少检查编号"))
	}
	def, err := s.GetCheck(ctx, task.Env, payload.CheckID)
	if errors.Is(err, sql.ErrNoRows) {
		return task.CompleteDB(ctx, s.DB)
	}
	if err != nil {
		return err
	}
	if def.ScopeType != ScopePeriodic || def.Status != CheckStatusActive || def.PeriodSeconds <= 0 {
		return task.CompleteDB(ctx, s.DB)
	}

	if def.Executor == ExecutorNode {
		if s.NodeCheckRunner == nil {
			return task.Fail(ctx, s.DB, errors.New("节点侧检查执行器未启用"))
		}
		if _, err := s.NodeCheckRunner(ctx, task.Env, "scheduler", def, def.Config.TargetHosts, TriggerPeriodic, "periodic"); err != nil {
			return err
		}
		return task.CompleteDB(ctx, s.DB)
	}

	started := s.runner().now()
	eval, results := s.runner().Execute(ctx, def)
	finished := s.runner().now()
	if ctx.Err() != nil {
		return ctx.Err()
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	_, err = RecordCheckRunTx(ctx, tx, CheckRun{
		EnvID:       task.Env,
		CheckID:     def.ID,
		TriggerType: TriggerPeriodic,
		TriggerRef:  "periodic",
		Status:      eval.Verdict,
		TotalItems:  eval.TotalItems,
		PassedItems: eval.PassedItems,
		PassRate:    eval.PassRate,
		Summary:     eval.Summary,
		StartedBy:   "scheduler",
		StartedAt:   started,
		FinishedAt:  &finished,
		Results:     results,
	}, []CheckDefinition{def})
	if err != nil {
		return err
	}
	if err := task.Complete(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}
