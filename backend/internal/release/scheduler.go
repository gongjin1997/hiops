package release

import (
	"context"
	"database/sql"
	"time"

	"hiops/internal/scheduler"
)

// KindReleaseSweep is the unified scheduler kind for release task lease sweeping.
const KindReleaseSweep = "release.sweep"

// ScheduledTasksDeps injects control-plane DB and release sweep callback.
type ScheduledTasksDeps struct {
	DB                  *sql.DB
	SweepReleaseProject func(ctx context.Context, project string) error
}

// RegisterScheduledTasks registers release lease-expiry sweep workers.
func RegisterScheduledTasks(r *scheduler.Runner, deps ScheduledTasksDeps) error {
	return r.Register(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:         KindReleaseSweep,
			PollInterval: 5 * time.Second,
			Lease:        30 * time.Second,
			PerEnv:       1,
			Workers:      2,
		},
		Produce: func(ctx context.Context, db *sql.DB) error {
			return scheduler.EnqueueReady(ctx, db, KindReleaseSweep, `SELECT DISTINCT r.environment_id,'release-sweep:'||r.environment_id,'{}'::jsonb,NULL::timestamptz
 FROM release_tasks t
 JOIN release_records r ON r.id=t.release_id
 JOIN node_agents n ON n.id=t.node_id
 WHERE (t.status='running' AND t.lease_until<=statement_timestamp())
    OR (t.status='queued' AND t.expires_at<=statement_timestamp() AND (NOT t.result_uncertain OR `+releaseNodeGone+`))`)
		},
		Handle: func(ctx context.Context, task *scheduler.Task) error {
			if err := deps.SweepReleaseProject(ctx, task.Env); err != nil {
				return err
			}
			if err := task.CompleteDB(ctx, deps.DB); err != nil {
				return err
			}
			scheduler.PruneOlderDonePolls(ctx, deps.DB, task)
			return nil
		},
	})
}
