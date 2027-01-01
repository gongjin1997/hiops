package ops

import (
	"context"
	"database/sql"
	"time"

	"hiops/internal/scheduler"
)

// KindExpireJobs ends node jobs whose node sent no result before the deadline.
const KindExpireJobs = "ops.expire"

// 轮询器用同一连接池，按环境领取过期作业。
type ScheduledTasksDeps struct {
	ListEnvs func(context.Context) []string
	DB       *sql.DB
}

// RegisterScheduledTasks registers the node job workers with the unified scheduler.
func RegisterScheduledTasks(r *scheduler.Runner, deps ScheduledTasksDeps) error {
	return scheduler.RegisterEnvPoller(r, scheduler.EnvPollerConfig{
		Name:         KindExpireJobs,
		PollInterval: 5 * time.Second,
		Lease:        60 * time.Second,
		ListEnvs:     deps.ListEnvs,
		HasWork: func(ctx context.Context, envID string) bool {
			return scheduler.QueryExists(ctx, deps.DB, `SELECT 1 FROM ops_jobs WHERE environment_id=$1 AND status='running' AND deadline<=statement_timestamp()`, envID)
		},
		Run: func(ctx context.Context, envID string) (bool, error) { return ExpireBasicJob(ctx, deps.DB, envID) },
	})
}
