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
	ControlDB           *sql.DB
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
			rows, err := db.QueryContext(ctx, `SELECT DISTINCT r.project_id
FROM release_tasks t
JOIN release_records r ON r.id=t.release_id
JOIN node_agents n ON n.id=t.node_id
WHERE (t.status='running' AND t.lease_until <= clock_timestamp())
   OR (t.status='queued' AND ((t.expires_at <= clock_timestamp() AND (NOT t.result_uncertain OR `+releaseNodeGone+`)) OR n.environment <> r.environment))
ORDER BY r.project_id LIMIT 100`)
			if err != nil {
				return err
			}
			var projects []string
			for rows.Next() {
				var p string
				if err := rows.Scan(&p); err != nil {
					rows.Close()
					return err
				}
				projects = append(projects, p)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
			for _, p := range projects {
				if _, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{
					Kind:      KindReleaseSweep,
					Env:       p,
					DedupeKey: "release-sweep:" + p,
				}); err != nil {
					return err
				}
			}
			return nil
		},
		Handle: func(ctx context.Context, task *scheduler.Task) error {
			if err := deps.SweepReleaseProject(ctx, task.Env); err != nil {
				return err
			}
			if err := task.CompleteDB(ctx, deps.ControlDB); err != nil {
				return err
			}
			scheduler.PruneOlderDonePolls(ctx, deps.ControlDB, task)
			return nil
		},
	})
}
