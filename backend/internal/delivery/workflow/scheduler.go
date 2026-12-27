package workflow

import (
	"context"
	"time"

	"hiops/internal/scheduler"
)

// KindDeliverySync is the unified scheduler task kind that reconciles active delivery
// projects as a safety net alongside the execution kernel's OnTargetTerminal / OnRunTerminal
// transactional callbacks (B07 / B08).
const KindDeliverySync = "delivery.sync"

// RegisterScheduledTasks registers the 5-second delivery.sync safety-net poller on the
// unified database-backed scheduler runner (B07).
func (s *Service) RegisterScheduledTasks(r *scheduler.Runner) error {
	if r == nil || s == nil || s.DB == nil {
		return nil
	}
	return scheduler.RegisterEnvPoller(r, scheduler.EnvPollerConfig{
		Name:         KindDeliverySync,
		PollInterval: 5 * time.Second,
		Lease:        30 * time.Second,
		ListEnvs: func(ctx context.Context) []string {
			rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT environment_id FROM delivery_v2_projects
 WHERE status IN ('running','verifying') AND (execution_run_id <> '' OR coalesce(verify_run_id,'') <> '')
 ORDER BY environment_id LIMIT 128`)
			if err != nil {
				return nil
			}
			defer rows.Close()
			var envs []string
			for rows.Next() {
				var e string
				if err := rows.Scan(&e); err == nil && e != "" {
					envs = append(envs, e)
				}
			}
			if err := rows.Err(); err != nil {
				return nil
			}
			return envs
		},
		HasWork: func(ctx context.Context, envID string) bool {
			return scheduler.QueryExists(ctx, s.DB,
				`SELECT 1 FROM delivery_v2_projects WHERE environment_id=$1 AND status IN ('running','verifying') AND (execution_run_id <> '' OR coalesce(verify_run_id,'') <> '')`,
				envID)
		},
		Run: func(ctx context.Context, envID string) (bool, error) {
			return s.SyncActiveProjects(ctx, envID)
		},
	})
}

// SyncActiveProjects reconciles all running/verifying delivery projects in envID without
// blocking HTTP handlers. Returns true if at least one project was synced.
func (s *Service) SyncActiveProjects(ctx context.Context, envID string) (bool, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM delivery_v2_projects
 WHERE environment_id=$1 AND status IN ('running','verifying') AND (execution_run_id <> '' OR coalesce(verify_run_id,'') <> '')
 ORDER BY updated_at ASC LIMIT 64`, envID)
	if err != nil {
		return false, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil && id != "" {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return false, err
	}
	_ = rows.Close()

	var lastErr error
	for _, id := range ids {
		if err := s.SyncExecution(ctx, envID, id); err != nil {
			lastErr = err
		}
	}
	return len(ids) > 0, lastErr
}
