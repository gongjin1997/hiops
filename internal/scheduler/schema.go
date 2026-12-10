// Package scheduler implements the unified database-backed background task scheduler
// specified in 方案 3.8 and P4-16.
//
// Each background task class registers a name, poll interval, per-environment
// concurrency limit, and lease duration. Workers claim due tasks atomically with
// FOR UPDATE SKIP LOCKED and a monotonically increasing attempt fencing token,
// renew leases while running, commit business results and task completion in the
// same transaction, and park uncertain external requests in the "reconcile"
// ("待核对") state rather than sending them twice.
package scheduler

// PlatformEnv is the logical environment label used for platform-scoped tasks
// that do not belong to a single business environment.
const PlatformEnv = "_platform"

const (
	StateQueued    = "queued"
	StateRunning   = "running"
	StateDone      = "done"
	StateFailed    = "failed"
	StateReconcile = "reconcile"
)

// Schema defines the control-plane scheduler_tasks table and indexes (Migration v129).
const Schema = `
CREATE TABLE IF NOT EXISTS scheduler_tasks (
 id bigserial PRIMARY KEY,
 kind text NOT NULL,
 env text NOT NULL DEFAULT '_platform',
 dedupe_key text,
 payload jsonb NOT NULL DEFAULT '{}'::jsonb,
 state text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued', 'running', 'done', 'failed', 'reconcile')),
 run_after timestamptz NOT NULL DEFAULT now(),
 lease_owner text,
 lease_until timestamptz,
 attempts int NOT NULL DEFAULT 0,
 max_attempts int NOT NULL DEFAULT 0,
 external_ref text,
 last_error text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 started_at timestamptz,
 finished_at timestamptz
);
CREATE INDEX IF NOT EXISTS scheduler_tasks_due
 ON scheduler_tasks (kind, run_after, id)
 WHERE state IN ('queued', 'running');
CREATE INDEX IF NOT EXISTS scheduler_tasks_env_running
 ON scheduler_tasks (kind, env, lease_until)
 WHERE state = 'running';
CREATE UNIQUE INDEX IF NOT EXISTS scheduler_tasks_dedupe_active
 ON scheduler_tasks (kind, env, dedupe_key)
 WHERE dedupe_key IS NOT NULL AND state IN ('queued', 'running', 'reconcile');
CREATE INDEX IF NOT EXISTS scheduler_tasks_recent
 ON scheduler_tasks (kind, updated_at DESC, id DESC);
`
