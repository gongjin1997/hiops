package execution

// Schema defines Migration v146 for the unified execution kernel (方案 6.7, P5-15).
// All tables use IF NOT EXISTS and idempotent index creation so fresh install,
// idempotent replay, and step upgrades from v145 all succeed cleanly.
const Schema = `
CREATE TABLE IF NOT EXISTS exec_runs (
  id text PRIMARY KEY,
  env_id text NOT NULL,
  kind text NOT NULL,
  name text NOT NULL DEFAULT '',
  service_name text NOT NULL DEFAULT '',
  source_ref text NOT NULL DEFAULT '',
  parent_run_id text NOT NULL DEFAULT '',
  actor text NOT NULL DEFAULT '',
  actor_type text NOT NULL DEFAULT 'user',
  status text NOT NULL DEFAULT 'pending'
    CHECK (status IN ('pending','running','succeeded','succeeded_with_warnings','failed','unconfirmed','manual_intervention','skipped','cancelled')),
  policy_json jsonb NOT NULL DEFAULT '{}'::jsonb,
  inputs_json jsonb NOT NULL DEFAULT '{}'::jsonb,
  summary_json jsonb NOT NULL DEFAULT '{}'::jsonb,
  error_message text NOT NULL DEFAULT '',
  error_count integer NOT NULL DEFAULT 0,
  manual_reason text NOT NULL DEFAULT '',
  idempotency_key text NOT NULL DEFAULT '',
  deadline timestamptz,
  due timestamptz NOT NULL DEFAULT now(),
  created_at timestamptz NOT NULL DEFAULT now(),
  started_at timestamptz,
  finished_at timestamptz,
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS exec_runs_env_status_due_idx
  ON exec_runs(env_id, status, due)
  WHERE status IN ('pending','running','unconfirmed');
CREATE INDEX IF NOT EXISTS exec_runs_env_created_idx
  ON exec_runs(env_id, created_at DESC, id DESC);
CREATE UNIQUE INDEX IF NOT EXISTS exec_runs_env_idem_uidx
  ON exec_runs(env_id, idempotency_key)
  WHERE idempotency_key <> '';
CREATE INDEX IF NOT EXISTS exec_runs_source_ref_idx
  ON exec_runs(env_id, source_ref)
  WHERE source_ref <> '';

CREATE TABLE IF NOT EXISTS exec_steps (
  id text PRIMARY KEY,
  run_id text NOT NULL REFERENCES exec_runs(id) ON DELETE CASCADE,
  step_key text NOT NULL,
  name text NOT NULL DEFAULT '',
  executor_type text NOT NULL,
  position integer NOT NULL DEFAULT 0,
  depends_on jsonb NOT NULL DEFAULT '[]'::jsonb,
  input_json jsonb NOT NULL DEFAULT '{}'::jsonb,
  policy_json jsonb NOT NULL DEFAULT '{}'::jsonb,
  status text NOT NULL DEFAULT 'pending'
    CHECK (status IN ('pending','running','succeeded','succeeded_with_warnings','failed','unconfirmed','manual_intervention','skipped','cancelled')),
  summary_json jsonb NOT NULL DEFAULT '{}'::jsonb,
  error_message text NOT NULL DEFAULT '',
  started_at timestamptz,
  finished_at timestamptz,
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE(run_id, step_key)
);
CREATE INDEX IF NOT EXISTS exec_steps_run_pos_idx ON exec_steps(run_id, position);

CREATE TABLE IF NOT EXISTS exec_targets (
  id text PRIMARY KEY,
  run_id text NOT NULL REFERENCES exec_runs(id) ON DELETE CASCADE,
  step_id text NOT NULL REFERENCES exec_steps(id) ON DELETE CASCADE,
  target_kind text NOT NULL DEFAULT 'external'
    CHECK (target_kind IN ('host','container','external')),
  target_key text NOT NULL,
  service_name text NOT NULL DEFAULT '',
  batch_index integer NOT NULL DEFAULT 0,
  ordinal integer NOT NULL DEFAULT 0,
  status text NOT NULL DEFAULT 'pending'
    CHECK (status IN ('pending','running','succeeded','succeeded_with_warnings','failed','unconfirmed','manual_intervention','skipped','cancelled')),
  attempt_count integer NOT NULL DEFAULT 0,
  max_attempts integer NOT NULL DEFAULT 1,
  external_ref text NOT NULL DEFAULT '',
  receipt_json jsonb NOT NULL DEFAULT '{}'::jsonb,
  output_json jsonb NOT NULL DEFAULT '{}'::jsonb,
  error_message text NOT NULL DEFAULT '',
  next_retry_at timestamptz,
  deadline timestamptz,
  started_at timestamptz,
  finished_at timestamptz,
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE(step_id, target_key)
);
CREATE INDEX IF NOT EXISTS exec_targets_run_step_idx ON exec_targets(run_id, step_id, batch_index, ordinal);

CREATE TABLE IF NOT EXISTS exec_attempts (
  id text PRIMARY KEY,
  run_id text NOT NULL REFERENCES exec_runs(id) ON DELETE CASCADE,
  step_id text NOT NULL REFERENCES exec_steps(id) ON DELETE CASCADE,
  target_id text NOT NULL REFERENCES exec_targets(id) ON DELETE CASCADE,
  attempt_no integer NOT NULL,
  idempotency_key text NOT NULL DEFAULT '',
  status text NOT NULL DEFAULT 'running'
    CHECK (status IN ('pending','running','succeeded','succeeded_with_warnings','failed','unconfirmed','manual_intervention','skipped','cancelled')),
  external_ref text NOT NULL DEFAULT '',
  message text NOT NULL DEFAULT '',
  output_json jsonb NOT NULL DEFAULT '{}'::jsonb,
  started_at timestamptz NOT NULL DEFAULT now(),
  finished_at timestamptz,
  UNIQUE(target_id, attempt_no)
);
CREATE INDEX IF NOT EXISTS exec_attempts_target_idx ON exec_attempts(target_id, attempt_no DESC);

CREATE TABLE IF NOT EXISTS exec_events (
  seq bigserial PRIMARY KEY,
  run_id text NOT NULL REFERENCES exec_runs(id) ON DELETE CASCADE,
  env_id text NOT NULL,
  step_id text NOT NULL DEFAULT '',
  target_id text NOT NULL DEFAULT '',
  event_type text NOT NULL,
  status text NOT NULL DEFAULT '',
  message text NOT NULL DEFAULT '',
  payload_json jsonb NOT NULL DEFAULT '{}'::jsonb,
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS exec_events_run_seq_idx ON exec_events(run_id, seq ASC);

-- Service-instance target lock table (方案 6.7 / P5-15):
-- Enforces mutual exclusion per (env_id, service_name, target_key) via PRIMARY KEY
-- inside the admission transaction, replacing template+host mutex and surviving
-- per-execution concurrent advancement without environment-wide write serialization.
CREATE TABLE IF NOT EXISTS exec_target_locks (
  env_id text NOT NULL,
  service_name text NOT NULL,
  target_key text NOT NULL,
  run_id text NOT NULL,
  owner_kind text NOT NULL DEFAULT 'kernel',
  acquired_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (env_id, service_name, target_key)
);
CREATE INDEX IF NOT EXISTS exec_target_locks_run_idx ON exec_target_locks(run_id);
`
