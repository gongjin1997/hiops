package software

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"time"

	"hiops/internal/scheduler"
)

// KindStageCleanup is the unified scheduler kind for host-scoped download staging cleanup.
const KindStageCleanup = "software.stage_cleanup"

// RegisterScheduledTasks registers the host-local software download staging reaper task.
func RegisterScheduledTasks(r *scheduler.Runner, controlDB *sql.DB) error {
	hostName, _ := os.Hostname()
	if strings.TrimSpace(hostName) == "" {
		hostName = "local"
	}
	hostEnv := "host:" + hostName
	return r.Register(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:         KindStageCleanup,
			PollInterval: 15 * time.Minute,
			Lease:        60 * time.Second,
			PerEnv:       1,
			Workers:      1,
		},
		Produce: func(ctx context.Context, db *sql.DB) error {
			_, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{
				Kind:      KindStageCleanup,
				Env:       hostEnv,
				DedupeKey: "stage-cleanup:" + hostEnv,
			})
			return err
		},
		Handle: func(ctx context.Context, task *scheduler.Task) error {
			if task.Env != hostEnv {
				return task.CompleteDB(ctx, controlDB)
			}
			if _, err := SweepStageDir(ctx, StagingDirectory(), time.Now().Add(-Retention)); err != nil {
				return err
			}
			if err := task.CompleteDB(ctx, controlDB); err != nil {
				return err
			}
			scheduler.PruneOlderDonePolls(ctx, controlDB, task)
			return nil
		},
	})
}
