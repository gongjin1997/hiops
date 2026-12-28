package ops

import (
	"context"
	"database/sql"
	"time"

	"hiops/internal/scheduler"
)

// KindExpireJobs ends node jobs whose node sent no result before the deadline.
const KindExpireJobs = "ops.expire"

// ScheduledTasksDeps gives the workers each environment's database.
type ScheduledTasksDeps struct {
	ListEnvs  func(context.Context) []string
	OpenEnvDB func(ctx context.Context, envID string) (*sql.DB, error)
}

// RegisterScheduledTasks registers the node job workers with the unified scheduler.
func RegisterScheduledTasks(r *scheduler.Runner, deps ScheduledTasksDeps) error {
	return scheduler.RegisterEnvPoller(r, scheduler.EnvPollerConfig{
		Name:         KindExpireJobs,
		PollInterval: 5 * time.Second,
		Lease:        60 * time.Second,
		ListEnvs:     deps.ListEnvs,
		HasWork: func(ctx context.Context, envID string) bool {
			db, err := deps.OpenEnvDB(ctx, envID)
			return err == nil && scheduler.QueryExists(ctx, db, `SELECT 1 FROM ops_basic_targets t JOIN ops_basic_jobs j ON j.job=t.job
 WHERE t.status IN ('queued','running') AND j.deadline<=clock_timestamp()`)
		},
		Run: func(ctx context.Context, envID string) (bool, error) {
			db, err := deps.OpenEnvDB(ctx, envID)
			if err != nil {
				return false, err
			}
			return ExpireBasicJob(ctx, db)
		},
	})
}
