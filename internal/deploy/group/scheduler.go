package group

import (
	"context"
	"database/sql"
	"time"

	"hiops/internal/deploy/contract"
	"hiops/internal/scheduler"
)

// KindDeployReconcile is the unified scheduler kind for application deployment reconciliation.
const KindDeployReconcile = "deploy.reconcile"

// ScheduledTasksDeps injects per-environment DB and reconcile callbacks for deploy workers.
type ScheduledTasksDeps struct {
	ListEnvs     func(context.Context) []string
	OpenEnvDB    func(ctx context.Context, envID string) (*sql.DB, error)
	RunReconcile func(ctx context.Context, envID string) (bool, error)
}

// RegisterScheduledTasks registers deployment reconciliation workers with the unified scheduler.
func RegisterScheduledTasks(r *scheduler.Runner, deps ScheduledTasksDeps) error {
	return scheduler.RegisterEnvPoller(r, scheduler.EnvPollerConfig{
		Name:         KindDeployReconcile,
		PollInterval: 2 * time.Second,
		Lease:        60 * time.Second,
		ListEnvs:     deps.ListEnvs,
		HasWork: func(ctx context.Context, envID string) bool {
			db, err := deps.OpenEnvDB(ctx, envID)
			if err != nil {
				return false
			}
			return scheduler.QueryExists(ctx, db, `SELECT 1 WHERE
 EXISTS(SELECT 1 FROM deploy_stacks WHERE family=$1 AND coalesce(payload->>'manualIntervention','')<>'true' AND lower(coalesce(payload->>'status', payload->>'state', '')) IN ('create','running','stop','dispatching','unconfirmed'))
 OR EXISTS(SELECT 1 FROM deploy_run_group_stacks WHERE coalesce(payload->>'manualIntervention','')<>'true' AND lower(coalesce(payload->>'status', payload->>'state', '')) IN ('create','running','stop','dispatching','unconfirmed'))
 OR EXISTS(SELECT 1 FROM deploy_stack_logs WHERE family=$2 AND coalesce(payload->>'manualIntervention','')<>'true' AND lower(coalesce(payload->>'status', payload->>'state', '')) IN ('create','running','stop','dispatching','unconfirmed'))
 OR EXISTS(SELECT 1 FROM deploy_stack_config_works WHERE lower(coalesce(payload->>'status', payload->>'state', '')) IN ('create','running','stop','dispatching','unconfirmed'))`,
				contract.ModelJobFamily, contract.StackLogFamily)
		},
		Run: deps.RunReconcile,
	})
}
