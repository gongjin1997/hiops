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
	ControlDB          *sql.DB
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
			Name:               KindFlowSchedule,
			PollInterval:       time.Second,
			Lease:              30 * time.Second,
			PerEnv:             1,
			Workers:            2,
			DefaultMaxAttempts: 5,
		},
		Produce: func(ctx context.Context, db *sql.DB) error {
			rows, err := db.QueryContext(ctx, `SELECT project_id, id FROM flow_schedules
WHERE state='active' AND next_run_at <= clock_timestamp()`+liveScheduleEnvironment+`
ORDER BY next_run_at ASC, project_id ASC, id ASC LIMIT 200`)
			if err != nil {
				return err
			}
			var due [][2]string
			for rows.Next() {
				var pair [2]string
				if err := rows.Scan(&pair[0], &pair[1]); err != nil {
					rows.Close()
					return err
				}
				due = append(due, pair)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
			for _, pair := range due {
				if _, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{
					Kind:      KindFlowSchedule,
					Env:       pair[0],
					DedupeKey: "sched:" + pair[1],
					Payload:   schedulePayload{ScheduleID: pair[1]},
				}); err != nil {
					return err
				}
			}
			return nil
		},
		Handle: func(ctx context.Context, task *scheduler.Task) error {
			var p schedulePayload
			if err := json.Unmarshal(task.Payload, &p); err != nil || p.ScheduleID == "" {
				return task.Fail(ctx, deps.ControlDB, errors.New("定时触发任务缺少计划编号"))
			}
			if err := deps.ExecuteDueSchedule(ctx, task.Env, p.ScheduleID, time.Time{}); err != nil {
				return err
			}
			return task.CompleteDB(ctx, deps.ControlDB)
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
			rows, err := db.QueryContext(ctx, `SELECT project_id, id FROM flow_runs
WHERE state IN ('running', 'cancelling') ORDER BY project_id, id LIMIT 200`)
			if err != nil {
				return err
			}
			var active [][2]string
			for rows.Next() {
				var pair [2]string
				if err := rows.Scan(&pair[0], &pair[1]); err != nil {
					rows.Close()
					return err
				}
				active = append(active, pair)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
			for _, pair := range active {
				if _, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{
					Kind:      KindFlowReconcile,
					Env:       pair[0],
					DedupeKey: "flow:" + pair[1],
					Payload:   flowRunPayload{RunID: pair[1]},
				}); err != nil {
					return err
				}
			}
			return nil
		},
		Handle: func(ctx context.Context, task *scheduler.Task) error {
			var p flowRunPayload
			if err := json.Unmarshal(task.Payload, &p); err != nil || p.RunID == "" {
				return task.Fail(ctx, deps.ControlDB, errors.New("编排推进任务缺少运行编号"))
			}
			if err := deps.AdvanceFlow(ctx, task.Env, p.RunID); err != nil {
				return err
			}
			if err := task.CompleteDB(ctx, deps.ControlDB); err != nil {
				return err
			}
			// R-15: a running flow is re-enqueued every second under one dedupe
			// key; keep only its latest finished row instead of ~86k rows a day.
			scheduler.PruneOlderDonePolls(ctx, deps.ControlDB, task)
			return nil
		},
	})
	return errors.Join(err1, err2)
}
