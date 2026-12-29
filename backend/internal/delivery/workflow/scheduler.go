package workflow

import (
	"context"
	"database/sql"
	"time"

	"hiops/internal/scheduler"
	"hiops/internal/store"
)

// KindDeliverySync 在执行回调未完成时补查交付结果。
const KindDeliverySync = "delivery.sync"

const activeProjects = ` FROM delivery_v2_projects
 WHERE status IN ('running','verifying') AND (execution_run_id<>'' OR verify_run_id<>'')`

func (s *Service) RegisterScheduledTasks(r *scheduler.Runner) error {
	if r == nil || s == nil || s.DB == nil {
		return nil
	}
	return scheduler.RegisterEnvPoller(r, scheduler.EnvPollerConfig{
		Name:         KindDeliverySync,
		PollInterval: 5 * time.Second,
		Lease:        30 * time.Second,
		ReadyQuery:   "SELECT environment_id" + activeProjects,
		Run: func(ctx context.Context, envID string) (bool, error) {
			// 每个调度周期只扫描一遍，运行中不等于马上需要重跑。
			return false, s.SyncActiveProjects(ctx, envID)
		},
	})
}

// SyncActiveProjects 按编号翻页，遭遇行锁时留到下一轮，不挡住后续工程。
func (s *Service) SyncActiveProjects(ctx context.Context, envID string) error {
	const pageSize = 64
	var after string
	var lastErr error
	for {
		ids, err := store.Rows(ctx, s.DB, func(row *sql.Rows, id *string) error { return row.Scan(id) },
			"SELECT id"+activeProjects+` AND environment_id=$1 AND id>$2 ORDER BY id LIMIT $3`, envID, after, pageSize)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := s.syncExecution(ctx, envID, id, false); err != nil {
				lastErr = err
			}
		}
		if len(ids) < pageSize {
			return lastErr
		}
		after = ids[pageSize-1]
	}
}
