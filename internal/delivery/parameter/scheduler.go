package parameter

import (
	"context"
	"database/sql"
	"time"

	"hiops/internal/scheduler"
)

// KindDeliveryParamImport is the unified scheduler kind for parameter file imports.
const KindDeliveryParamImport = "delivery.param_import"

// ScheduledTasksDeps injects per-environment DB and execution callbacks for parameter import workers.
type ScheduledTasksDeps struct {
	ListEnvs       func(context.Context) []string
	OpenEnvDB      func(ctx context.Context, envID string) (*sql.DB, error)
	RunParamImport func(ctx context.Context, envID string) (bool, error)
}

// RegisterScheduledTasks registers delivery parameter import workers with the unified scheduler.
func RegisterScheduledTasks(r *scheduler.Runner, deps ScheduledTasksDeps) error {
	return scheduler.RegisterEnvPoller(r, scheduler.EnvPollerConfig{
		Name:         KindDeliveryParamImport,
		PollInterval: time.Second,
		Lease:        60 * time.Second,
		ListEnvs:     deps.ListEnvs,
		HasWork: func(ctx context.Context, envID string) bool {
			db, err := deps.OpenEnvDB(ctx, envID)
			if err != nil {
				return false
			}
			return scheduler.QueryExists(ctx, db, `SELECT 1 FROM delivery_parameter_import_works
WHERE is_head AND (lease IS NULL OR expires <= clock_timestamp())`)
		},
		Run: deps.RunParamImport,
	})
}
