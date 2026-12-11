package kitting

import (
	"context"
	"database/sql"
	"time"

	"hiops/internal/scheduler"
)

// KindDeliveryPackage is the unified scheduler kind for delivery package kitting work.
const KindDeliveryPackage = "delivery.package"

// ScheduledTasksDeps injects per-environment DB and execution callbacks for kitting workers.
type ScheduledTasksDeps struct {
	ListEnvs   func(context.Context) []string
	OpenEnvDB  func(ctx context.Context, envID string) (*sql.DB, error)
	RunPackage func(ctx context.Context, envID string) (bool, error)
}

// RegisterScheduledTasks registers kitting background workers with the unified scheduler.
func RegisterScheduledTasks(r *scheduler.Runner, deps ScheduledTasksDeps) error {
	return scheduler.RegisterEnvPoller(r, scheduler.EnvPollerConfig{
		Name:         KindDeliveryPackage,
		PollInterval: time.Second,
		Lease:        120 * time.Second,
		ListEnvs:     deps.ListEnvs,
		HasWork: func(ctx context.Context, envID string) bool {
			db, err := deps.OpenEnvDB(ctx, envID)
			if err != nil {
				return false
			}
			return scheduler.QueryExists(ctx, db, `SELECT 1 FROM delivery_package_works`)
		},
		Run: deps.RunPackage,
	})
}
