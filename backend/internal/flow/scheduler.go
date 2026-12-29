package flow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"hiops/internal/scheduler"
)

const (
	// KindFlowSchedule is the unified scheduler kind for due scheduled flow triggers.
	KindFlowSchedule = "flow.schedule"
	// KindFlowReconcile is the unified scheduler kind for advancing running flows.
	KindFlowReconcile = "flow.reconcile"
)

// ScheduledTasksDeps injects control-plane DB and flow service callbacks for flow workers.
type ScheduledTasksDeps struct {
	DB                 *sql.DB
	ExecuteDueSchedule func(ctx context.Context, project, id string, at time.Time) error
	AdvanceFlow        func(ctx context.Context, project, id string) error
}

// RegisterScheduledTasks registers workflow schedule trigger and reconciliation workers.
func RegisterScheduledTasks(r *scheduler.Runner, deps ScheduledTasksDeps) error {
	type schedulePayload struct {
		ScheduleID string `json:"scheduleId"`
	}
	err1 := r.Register(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:         KindFlowSchedule,
			PollInterval: time.Second,
			Lease:        30 * time.Second,
			PerEnv:       1,
			Workers:      2,
			MaxAttempts:  5,
		},
		Produce: func(ctx context.Context, db *sql.DB) error {
			return scheduler.EnqueueReady(ctx, db, KindFlowSchedule, `SELECT environment_id,'sched:'||id,jsonb_build_object('scheduleId',id),next_run_at
 FROM flow_schedules WHERE state='active' AND next_run_at<=statement_timestamp()`+liveScheduleEnvironment)
		},
		Handle: func(ctx context.Context, task *scheduler.Task) error {
			var p schedulePayload
			if err := json.Unmarshal(task.Payload, &p); err != nil || p.ScheduleID == "" {
				return task.Fail(ctx, deps.DB, errors.New("定时触发任务缺少计划编号"))
			}
			if err := deps.ExecuteDueSchedule(ctx, task.Env, p.ScheduleID, time.Time{}); err != nil {
				return err
			}
			return task.CompleteDB(ctx, deps.DB)
		},
	})

	type flowRunPayload struct {
		RunID string `json:"runId"`
	}
	err2 := r.Register(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:         KindFlowReconcile,
			PollInterval: time.Second,
			Lease:        30 * time.Second,
			PerEnv:       2,
			Workers:      2,
		},
		Produce: func(ctx context.Context, db *sql.DB) error {
			return scheduler.EnqueueReady(ctx, db, KindFlowReconcile, `SELECT environment_id,'flow:'||id,jsonb_build_object('runId',id),NULL::timestamptz
 FROM flow_runs WHERE state IN ('running','cancelling')`)
		},
		Handle: func(ctx context.Context, task *scheduler.Task) error {
			var p flowRunPayload
			if err := json.Unmarshal(task.Payload, &p); err != nil || p.RunID == "" {
				return task.Fail(ctx, deps.DB, errors.New("编排推进任务缺少运行编号"))
			}
			if err := deps.AdvanceFlow(ctx, task.Env, p.RunID); err != nil {
				return err
			}
			if err := task.CompleteDB(ctx, deps.DB); err != nil {
				return err
			}
			// R-15: a running flow is re-enqueued every second under one dedupe
			// key; keep only its latest finished row instead of ~86k rows a day.
			scheduler.PruneOlderDonePolls(ctx, deps.DB, task)
			return nil
		},
	})
	return errors.Join(err1, err2)
}
