-- 服务检查、告警和指标。

-- 服务检查的定义。
CREATE TABLE observe_checks (
 id text PRIMARY KEY,
 environment_id text NOT NULL REFERENCES env_environments ON DELETE CASCADE,
 scope_type text NOT NULL CHECK (scope_type IN ('periodic','service','stack')),
 scope_id text NOT NULL DEFAULT '',
 stage text NOT NULL DEFAULT '',
 name text NOT NULL,
 check_type text NOT NULL CHECK (check_type IN ('http','tcp','process','script')),
 executor text NOT NULL CHECK (executor IN ('platform','node')),
 status text NOT NULL DEFAULT 'active' CHECK (status IN ('active','disabled','pending_config')),
 config jsonb NOT NULL DEFAULT '{}',
 startup_delay_seconds integer NOT NULL DEFAULT 0 CHECK (startup_delay_seconds >= 0),
 attempts integer NOT NULL DEFAULT 1 CHECK (attempts >= 1),
 interval_seconds integer NOT NULL DEFAULT 5 CHECK (interval_seconds >= 0),
 timeout_seconds integer NOT NULL DEFAULT 10 CHECK (timeout_seconds >= 1),
 pass_threshold_percent integer NOT NULL DEFAULT 100 CHECK (pass_threshold_percent BETWEEN 1 AND 100),
 period_seconds integer NOT NULL DEFAULT 0 CHECK (period_seconds >= 0),
 alert_after_failures integer NOT NULL DEFAULT 3 CHECK (alert_after_failures >= 1),
 consecutive_failures integer NOT NULL DEFAULT 0 CHECK (consecutive_failures >= 0),
 last_verdict text NOT NULL DEFAULT '',
 last_run_at timestamptz,
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX ON observe_checks (environment_id, id);
CREATE INDEX ON observe_checks (environment_id, status, period_seconds) WHERE scope_type = 'periodic' AND period_seconds > 0;
CREATE INDEX ON observe_checks (environment_id, scope_type, scope_id, stage);

-- 一次检查。
CREATE TABLE observe_check_runs (
 id text PRIMARY KEY,
 environment_id text NOT NULL REFERENCES env_environments ON DELETE CASCADE,
 check_id text,
 FOREIGN KEY (environment_id, check_id) REFERENCES observe_checks (environment_id, id) ON DELETE SET NULL (check_id),
 trigger_type text NOT NULL CHECK (trigger_type IN ('manual','periodic','stack')),
 trigger_ref text NOT NULL DEFAULT '',
 status text NOT NULL CHECK (status IN ('running','passed','failed','timeout','pending_config')),
 total_items integer NOT NULL DEFAULT 0,
 passed_items integer NOT NULL DEFAULT 0,
 pass_rate integer NOT NULL DEFAULT 0,
 summary text NOT NULL DEFAULT '',
 started_by text NOT NULL DEFAULT '',
 started_at timestamptz NOT NULL DEFAULT now(),
 finished_at timestamptz
);
CREATE INDEX ON observe_check_runs (check_id, started_at DESC) WHERE check_id IS NOT NULL;
CREATE INDEX ON observe_check_runs (finished_at, id) WHERE finished_at IS NOT NULL;
CREATE INDEX ON observe_check_runs (environment_id, started_at DESC, id DESC);
CREATE INDEX ON observe_check_runs (environment_id, trigger_type, trigger_ref) WHERE trigger_ref <> '';

-- 检查里每个目标的结果。
CREATE TABLE observe_check_results (
 id bigserial PRIMARY KEY,
 run_id text NOT NULL REFERENCES observe_check_runs ON DELETE CASCADE,
 check_id text NOT NULL DEFAULT '',
 check_name text NOT NULL DEFAULT '',
 check_type text NOT NULL DEFAULT '',
 executor text NOT NULL DEFAULT '',
 target_host text NOT NULL DEFAULT '',
 attempt integer NOT NULL DEFAULT 1,
 verdict text NOT NULL CHECK (verdict IN ('passed','failed','timeout','pending_config')),
 duration_ms bigint NOT NULL DEFAULT 0,
 status_code integer NOT NULL DEFAULT 0,
 message text NOT NULL DEFAULT '',
 detail jsonb NOT NULL DEFAULT '{}',
 checked_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON observe_check_results (run_id, id);

-- 告警。
CREATE TABLE observe_incidents (
 id bigserial PRIMARY KEY,
 environment_id text NOT NULL REFERENCES env_environments,
 kind text NOT NULL,
 source_id text NOT NULL,
 name text NOT NULL,
 state text NOT NULL DEFAULT 'open' CHECK (state IN ('open','acknowledged','closed','resolved')),
 first_seen timestamptz NOT NULL DEFAULT now(),
 last_seen timestamptz NOT NULL DEFAULT now(),
 source_resolved_at timestamptz,
 revision integer NOT NULL DEFAULT 1
);
CREATE UNIQUE INDEX ON observe_incidents (environment_id, kind, source_id) WHERE source_resolved_at IS NULL;
CREATE INDEX ON observe_incidents (environment_id, first_seen DESC, id DESC);

-- 告警的处理经过。
CREATE TABLE observe_incident_histories (
 incident bigint REFERENCES observe_incidents,
 revision integer,
 actor text NOT NULL,
 action text NOT NULL,
 reason text NOT NULL,
 at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (incident, revision)
);

-- 接口调用的分钟统计。
CREATE TABLE observe_api_minute_stats (
 environment_id text REFERENCES env_environments,
 minute timestamptz,
 route text,
 calls bigint NOT NULL,
 client_errors bigint NOT NULL,
 server_errors bigint NOT NULL,
 elapsed_us bigint NOT NULL,
 max_us bigint NOT NULL,
 PRIMARY KEY (environment_id, minute, route)
);
CREATE INDEX ON observe_api_minute_stats (minute);

-- 检查结果的分钟统计。
CREATE TABLE observe_check_minute_stats (
 environment_id text REFERENCES env_environments ON DELETE CASCADE,
 minute timestamptz,
 check_id text,
 check_name text NOT NULL DEFAULT '',
 runs bigint NOT NULL DEFAULT 0,
 passed bigint NOT NULL DEFAULT 0,
 failed bigint NOT NULL DEFAULT 0,
 timed_out bigint NOT NULL DEFAULT 0,
 total_duration_ms bigint NOT NULL DEFAULT 0,
 max_duration_ms bigint NOT NULL DEFAULT 0,
 PRIMARY KEY (environment_id, minute, check_id)
);
CREATE INDEX ON observe_check_minute_stats (minute);

-- 在线节点数的分钟统计。
CREATE TABLE observe_node_minute_stats (
 environment_id text REFERENCES env_environments ON DELETE CASCADE,
 minute timestamptz,
 online bigint NOT NULL,
 nodes bigint NOT NULL,
 PRIMARY KEY (environment_id, minute)
);
CREATE INDEX ON observe_node_minute_stats (minute);
