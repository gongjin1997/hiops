package ops

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"hiops/internal/scheduler"
)

const (
	// KindOpsSaltJob is the unified scheduler kind for basic ops Salt job polling.
	KindOpsSaltJob = "ops.salt_job"
	// KindOpsSaltOp is the unified scheduler kind for basic ops Salt operation polling.
	KindOpsSaltOp = "ops.salt_op"
)

// ScheduledTasksDeps injects per-environment DB and execution callbacks for basic ops Salt workers.
type ScheduledTasksDeps struct {
	ListEnvs   func(context.Context) []string
	OpenEnvDB  func(ctx context.Context, envID string) (*sql.DB, error)
	RunSaltJob func(ctx context.Context, envID string) (bool, error)
	RunSaltOp  func(ctx context.Context, envID string) (bool, error)
}

// RegisterScheduledTasks registers basic ops Salt background workers with the unified scheduler.
func RegisterScheduledTasks(r *scheduler.Runner, deps ScheduledTasksDeps) error {
	err1 := scheduler.RegisterEnvPoller(r, scheduler.EnvPollerConfig{
		Name:         KindOpsSaltJob,
		PollInterval: time.Second,
		Lease:        60 * time.Second,
		ListEnvs:     deps.ListEnvs,
		HasWork: func(ctx context.Context, envID string) bool {
			db, err := deps.OpenEnvDB(ctx, envID)
			if err != nil {
				return false
			}
			return scheduler.QueryExists(ctx, db, `SELECT 1 FROM node_basic_salt_targets WHERE phase <> 'finished'`)
		},
		Run: deps.RunSaltJob,
	})
	err2 := scheduler.RegisterEnvPoller(r, scheduler.EnvPollerConfig{
		Name:         KindOpsSaltOp,
		PollInterval: time.Second,
		Lease:        60 * time.Second,
		ListEnvs:     deps.ListEnvs,
		HasWork: func(ctx context.Context, envID string) bool {
			db, err := deps.OpenEnvDB(ctx, envID)
			if err != nil {
				return false
			}
			return scheduler.QueryExists(ctx, db, `SELECT 1 FROM node_basic_salt_ops WHERE phase <> 'finished'`)
		},
		Run: deps.RunSaltOp,
	})
	return errors.Join(err1, err2)
}
