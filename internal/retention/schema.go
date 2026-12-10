// Package retention implements configurable data retention policies and
// non-blocking partitioned / batched purges with platform audit trails
// specified in 方案 3.6 and P4-17.
package retention

import "hiops/internal/store"

// EnvRetentionIndexesSchema adds per-environment indexes needed for batched
// non-blocking retention purges without full-table scans (Migration v130, PerEnvironment: true).
const EnvRetentionIndexesSchema = `
CREATE INDEX IF NOT EXISTS ops_job_log_created_idx ON ops_job_log_t (created_date, id);
CREATE INDEX IF NOT EXISTS ops_task_log_created_idx ON ops_task_log_t (created_date, id);
CREATE INDEX IF NOT EXISTS foundation_notify_created_idx ON foundation_notify_message (COALESCE(created_date, created_time), id);
`

// ControlRetentionIndexesSchema adds control-plane indexes needed for batched
// non-blocking retention purges (Migration v131, PerEnvironment: false).
const ControlRetentionIndexesSchema = `
CREATE INDEX IF NOT EXISTS observe_check_runs_finished_idx
 ON observe_check_runs (finished_at, id) WHERE finished_at IS NOT NULL;
CREATE INDEX IF NOT EXISTS approval_webhook_deliveries_retention_idx
 ON approval_webhook_deliveries (updated_at, id) WHERE status IN ('delivered', 'failed', 'reconcile');
CREATE INDEX IF NOT EXISTS approval_notifications_retention_idx
 ON approval_notifications (created_at, id);
`

// ManualUploadTable returns the current manual upload session table name.
func ManualUploadTable() string {
	return store.LegacyTablePrefix + "manual_upload"
}
