-- 执行内核：运行、步骤、目标和尝试。

-- 一次运行。
CREATE TABLE exec_runs (
 id text PRIMARY KEY,
 environment_id text NOT NULL REFERENCES env_environments,
 kind text NOT NULL,
 name text NOT NULL DEFAULT '',
 service_name text NOT NULL DEFAULT '',
 source_ref text NOT NULL DEFAULT '',
 parent_run_id text NOT NULL DEFAULT '',
 actor text NOT NULL DEFAULT '',
 actor_type text NOT NULL DEFAULT 'user',
 status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','running','succeeded','succeeded_with_warnings','failed','unconfirmed','manual_intervention','skipped','cancelled')),
 policy_json jsonb NOT NULL DEFAULT '{}',
 inputs_json jsonb NOT NULL DEFAULT '{}',
 database_revisions jsonb NOT NULL DEFAULT '{}',
 summary_json jsonb NOT NULL DEFAULT '{}',
 error_message text NOT NULL DEFAULT '',
 error_count integer NOT NULL DEFAULT 0,
 manual_reason text NOT NULL DEFAULT '',
 idempotency_key text NOT NULL DEFAULT '',
 deadline timestamptz,
 due timestamptz NOT NULL DEFAULT now(),
 created_at timestamptz NOT NULL DEFAULT now(),
 started_at timestamptz,
 finished_at timestamptz,
 updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE (environment_id, id)
);
CREATE INDEX ON exec_runs (environment_id, created_at DESC, id DESC);
CREATE INDEX ON exec_runs (environment_id, started_at DESC) WHERE kind='template' AND started_at IS NOT NULL;
CREATE UNIQUE INDEX ON exec_runs (environment_id, idempotency_key) WHERE idempotency_key <> '';
CREATE INDEX ON exec_runs (environment_id, status, due) WHERE status IN ('pending','running','unconfirmed');
CREATE INDEX ON exec_runs (environment_id, source_ref) WHERE source_ref <> '';

-- 运行里的步骤，前置关系在 depends_on。
CREATE TABLE exec_steps (
 id text PRIMARY KEY,
 run_id text NOT NULL REFERENCES exec_runs ON DELETE CASCADE,
 step_key text NOT NULL,
 name text NOT NULL DEFAULT '',
 executor_type text NOT NULL,
 position integer NOT NULL DEFAULT 0,
 depends_on jsonb NOT NULL DEFAULT '[]',
 input_json jsonb NOT NULL DEFAULT '{}',
 policy_json jsonb NOT NULL DEFAULT '{}',
 status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','running','succeeded','succeeded_with_warnings','failed','unconfirmed','manual_intervention','skipped','cancelled')),
 summary_json jsonb NOT NULL DEFAULT '{}',
 error_message text NOT NULL DEFAULT '',
 started_at timestamptz,
 finished_at timestamptz,
 updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE (run_id, step_key)
);
CREATE INDEX ON exec_steps (run_id, "position");

-- 步骤里的每个目标。
CREATE TABLE exec_targets (
 id text PRIMARY KEY,
 run_id text NOT NULL REFERENCES exec_runs ON DELETE CASCADE,
 step_id text NOT NULL REFERENCES exec_steps ON DELETE CASCADE,
 target_kind text NOT NULL DEFAULT 'external' CHECK (target_kind IN ('host','container','database','external')),
 target_key text NOT NULL,
 service_name text NOT NULL DEFAULT '',
 batch_index integer NOT NULL DEFAULT 0,
 ordinal integer NOT NULL DEFAULT 0,
 status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','running','succeeded','succeeded_with_warnings','failed','unconfirmed','manual_intervention','skipped','cancelled')),
 attempt_count integer NOT NULL DEFAULT 0,
 max_attempts integer NOT NULL DEFAULT 1,
 external_ref text NOT NULL DEFAULT '',
 receipt_json jsonb NOT NULL DEFAULT '{}',
 output_json jsonb NOT NULL DEFAULT '{}',
 error_message text NOT NULL DEFAULT '',
 next_retry_at timestamptz,
 deadline timestamptz,
 started_at timestamptz,
 finished_at timestamptz,
 updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE (step_id, target_key)
);
CREATE INDEX ON exec_targets (run_id, step_id, batch_index, ordinal);

-- 目标的每次尝试。
CREATE TABLE exec_attempts (
 id text PRIMARY KEY,
 run_id text NOT NULL REFERENCES exec_runs ON DELETE CASCADE,
 step_id text NOT NULL REFERENCES exec_steps ON DELETE CASCADE,
 target_id text NOT NULL REFERENCES exec_targets ON DELETE CASCADE,
 attempt_no integer NOT NULL,
 idempotency_key text NOT NULL DEFAULT '',
 status text NOT NULL DEFAULT 'running' CHECK (status IN ('pending','running','succeeded','succeeded_with_warnings','failed','unconfirmed','manual_intervention','skipped','cancelled')),
 external_ref text NOT NULL DEFAULT '',
 message text NOT NULL DEFAULT '',
 output_json jsonb NOT NULL DEFAULT '{}',
 started_at timestamptz NOT NULL DEFAULT now(),
 finished_at timestamptz,
 UNIQUE (target_id, attempt_no)
);
CREATE INDEX ON exec_attempts (target_id, attempt_no DESC);

-- 运行过程的事件，页面按编号接着读。
CREATE TABLE exec_events (
 seq bigserial PRIMARY KEY,
 run_id text NOT NULL,
 environment_id text NOT NULL,
 FOREIGN KEY (environment_id, run_id) REFERENCES exec_runs (environment_id, id) ON DELETE CASCADE,
 step_id text NOT NULL DEFAULT '',
 target_id text NOT NULL DEFAULT '',
 event_type text NOT NULL,
 status text NOT NULL DEFAULT '',
 message text NOT NULL DEFAULT '',
 payload_json jsonb NOT NULL DEFAULT '{}',
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON exec_events (run_id, seq);

-- 正在被某次运行占用的目标。
CREATE TABLE exec_target_locks (
 environment_id text,
 service_name text,
 target_key text,
 run_id text NOT NULL,
 -- 受理在同一事务先锁定目标再写运行，提交时再核对所属环境。
 FOREIGN KEY (environment_id, run_id) REFERENCES exec_runs (environment_id, id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED,
 acquired_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (environment_id, service_name, target_key)
);
CREATE INDEX ON exec_target_locks (run_id);
