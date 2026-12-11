package retention

import (
	"context"
	"database/sql"
	"time"

	"hiops/internal/scheduler"
)

// KindSystemMaintenance is the unified scheduler kind for platform maintenance and retention sweeps.
const KindSystemMaintenance = "system.maintenance"

// ScheduledTasksDeps injects control-plane DB and the maintenance sweep callback.
type ScheduledTasksDeps struct {
	ControlDB *sql.DB
	RunSweep  func(ctx context.Context) error
}

// RegisterScheduledTasks registers the platform maintenance and data retention sweep worker.
func RegisterScheduledTasks(r *scheduler.Runner, deps ScheduledTasksDeps) error {
	return r.Register(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:         KindSystemMaintenance,
			PollInterval: time.Minute,
			Lease:        120 * time.Second,
			PerEnv:       1,
			Workers:      1,
		},
		Produce: func(ctx context.Context, db *sql.DB) error {
			_, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{
				Kind:      KindSystemMaintenance,
				Env:       scheduler.PlatformEnv,
				DedupeKey: "maintenance-tick",
			})
			return err
		},
		Handle: func(ctx context.Context, task *scheduler.Task) error {
			if err := deps.RunSweep(ctx); err != nil {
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
