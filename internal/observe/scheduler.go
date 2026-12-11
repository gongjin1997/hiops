package observe

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"hiops/internal/scheduler"
)

// KindObserveIncidents is the unified scheduler kind for periodic incident sweeps.
const KindObserveIncidents = "observe.incidents"

// ScheduledTasksDeps injects control-plane DB and execution callbacks for observability workers.
type ScheduledTasksDeps struct {
	ControlDB            *sql.DB
	ExecutePeriodicCheck func(ctx context.Context, task *scheduler.Task) error
	SweepIncidents       func(ctx context.Context) error
}

// RegisterScheduledTasks registers periodic service-check and incident-sweep workers.
func RegisterScheduledTasks(r *scheduler.Runner, deps ScheduledTasksDeps) error {
	err1 := r.Register(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:               KindPeriodicCheck,
			PollInterval:       5 * time.Second,
			Lease:              120 * time.Second,
			PerEnv:             4,
			Workers:            4,
			DefaultMaxAttempts: 5,
		},
		Produce: ProduceDuePeriodicChecks,
		Handle:  deps.ExecutePeriodicCheck,
	})
	err2 := r.Register(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:         KindObserveIncidents,
			PollInterval: 45 * time.Second,
			Lease:        60 * time.Second,
			PerEnv:       1,
			Workers:      1,
		},
		Produce: func(ctx context.Context, db *sql.DB) error {
			_, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{
				Kind:      KindObserveIncidents,
				Env:       scheduler.PlatformEnv,
				DedupeKey: "incidents-sweep",
			})
			return err
		},
		Handle: func(ctx context.Context, task *scheduler.Task) error {
			if err := deps.SweepIncidents(ctx); err != nil {
				return err
			}
			if err := task.CompleteDB(ctx, deps.ControlDB); err != nil {
				return err
			}
			scheduler.PruneOlderDonePolls(ctx, deps.ControlDB, task)
			return nil
		},
	})
	return errors.Join(err1, err2)
}
