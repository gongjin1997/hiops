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

// ProduceDuePeriodicChecks scans active periodic service checks whose period has
// elapsed and enqueues one deduplicated scheduler task per due check.
func ProduceDuePeriodicChecks(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `SELECT environment_id, id
FROM observe_checks
WHERE scope_type = 'periodic'
  AND status = 'active'
  AND period_seconds > 0
  AND (last_run_at IS NULL OR last_run_at + make_interval(secs => period_seconds) <= clock_timestamp())
ORDER BY last_run_at ASC NULLS FIRST, id ASC
LIMIT 200`)
	if err != nil {
		return err
	}
	type dueRow struct {
		project string
		checkID string
	}
	var due []dueRow
	for rows.Next() {
		var r dueRow
		if err := rows.Scan(&r.project, &r.checkID); err != nil {
			rows.Close()
			return err
		}
		due = append(due, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	for _, r := range due {
		if _, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{
			Kind:      KindPeriodicCheck,
			Env:       r.project,
			DedupeKey: "check:" + r.checkID,
			Payload:   periodicCheckPayload{CheckID: r.checkID},
		}); err != nil {
			return err
		}
	}
	return nil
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
		ProjectID:   task.Env,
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
