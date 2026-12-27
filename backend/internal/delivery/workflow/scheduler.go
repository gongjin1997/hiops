package workflow

import (
	"context"
	"time"

	"hiops/internal/scheduler"
)

// KindDeliverySync is the unified scheduler task kind that reconciles active delivery
// projects as a safety net alongside the execution kernel's OnTargetsTerminal / OnRunTerminal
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
		ReadyQuery: `SELECT environment_id FROM delivery_v2_projects
 WHERE status IN ('running','verifying') AND (execution_run_id <> '' OR coalesce(verify_run_id,'') <> '')`,
		Run: func(ctx context.Context, envID string) (bool, error) {
			// Active does not mean more work is immediately available. A
			// complete pass waits for the next tick, even if a run is long lived.
			_, err := s.SyncActiveProjects(ctx, envID)
			return false, err
		},
	})
}

// SyncActiveProjects scans the active projects once in stable ID order.
// Skip a project held by another writer until the next poll. Its presence
// must not hide later pages. The result reports whether any were found.
func (s *Service) SyncActiveProjects(ctx context.Context, envID string) (bool, error) {
	const pageSize = 64
	var cursor string
	var lastErr error
	for {
		ids, err := s.activeProjectPage(ctx, envID, cursor, pageSize)
		if err != nil {
			return cursor != "", err
		}
		for _, id := range ids {
			if err := ctx.Err(); err != nil {
				return cursor != "", err
			}
			if err := s.syncExecution(ctx, envID, id, false); err != nil {
				lastErr = err
			}
			cursor = id
		}
		if len(ids) < pageSize {
			return cursor != "", lastErr
		}
	}
}

func (s *Service) activeProjectPage(ctx context.Context, envID, after string, limit int) ([]string, error) {
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM delivery_v2_projects
 WHERE environment_id=$1 AND id>$2 AND status IN ('running','verifying')
 AND (execution_run_id <> '' OR coalesce(verify_run_id,'') <> '')
 ORDER BY id LIMIT $3`, envID, after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}
