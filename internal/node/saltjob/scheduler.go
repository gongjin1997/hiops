package saltjob

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"hiops/internal/scheduler"
)

const (
	// KindSaltFileJob is the unified scheduler kind for managed Salt file jobs.
	KindSaltFileJob = "salt.file_job"
	// KindSaltOriginalOp is the unified scheduler kind for original Salt operation jobs.
	KindSaltOriginalOp = "salt.original_op"
)

// ScheduledTasksDeps injects per-environment DB and handler callbacks for Salt background workers.
type ScheduledTasksDeps struct {
	ListEnvs      func(context.Context) []string
	OpenEnvDB     func(ctx context.Context, envID string) (*sql.DB, error)
	RunFileJob    func(ctx context.Context, envID string) (bool, error)
	RunOriginalOp func(ctx context.Context, envID string) (bool, error)
	RunRemoteCopy func(ctx context.Context, task *scheduler.Task) error
}

// RegisterScheduledTasks registers Salt file, operation, and cross-master copy workers.
func RegisterScheduledTasks(r *scheduler.Runner, deps ScheduledTasksDeps) error {
	err1 := scheduler.RegisterEnvPoller(r, scheduler.EnvPollerConfig{
		Name:         KindSaltFileJob,
		PollInterval: time.Second,
		Lease:        60 * time.Second,
		ListEnvs:     deps.ListEnvs,
		HasWork: func(ctx context.Context, envID string) bool {
			db, err := deps.OpenEnvDB(ctx, envID)
			if err != nil {
				return false
			}
			return scheduler.QueryExists(ctx, db, `SELECT 1 FROM node_salt_file_targets
WHERE state IN ('ready','submitting','accepted','checking') AND next_attempt <= clock_timestamp()`)
		},
		Run: deps.RunFileJob,
	})
	err2 := scheduler.RegisterEnvPoller(r, scheduler.EnvPollerConfig{
		Name:         KindSaltOriginalOp,
		PollInterval: time.Second,
		Lease:        60 * time.Second,
		ListEnvs:     deps.ListEnvs,
		HasWork: func(ctx context.Context, envID string) bool {
			db, err := deps.OpenEnvDB(ctx, envID)
			if err != nil {
				return false
			}
			return scheduler.QueryExists(ctx, db, `SELECT 1 FROM node_salt_op_targets
WHERE state IN ('ready','submitting','accepted') AND next_attempt <= clock_timestamp()`)
		},
		Run: deps.RunOriginalOp,
	})
	err3 := r.Register(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:               KindSaltRemoteCopy,
			PollInterval:       500 * time.Millisecond,
			Lease:              120 * time.Second,
			PerEnv:             4,
			Workers:            2,
			DefaultMaxAttempts: 5,
		},
		Handle: deps.RunRemoteCopy,
	})
	return errors.Join(err1, err2, err3)
}
