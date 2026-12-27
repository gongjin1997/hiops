-- 后台任务和接口幂等。

-- 后台任务：按租约领取，结果和完成在同一个事务。
CREATE TABLE scheduler_tasks (
 id bigserial PRIMARY KEY,
 kind text NOT NULL,
 environment_id text NOT NULL DEFAULT '_platform',
 dedupe_key text,
 payload jsonb NOT NULL DEFAULT '{}',
 state text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued','running','done','failed','reconcile')),
 run_after timestamptz NOT NULL DEFAULT now(),
 lease_owner text,
 lease_until timestamptz,
 attempts integer NOT NULL DEFAULT 0,
 max_attempts integer NOT NULL DEFAULT 0,
 external_ref text,
 last_error text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 started_at timestamptz,
 finished_at timestamptz
);
CREATE UNIQUE INDEX ON scheduler_tasks (kind, environment_id, dedupe_key) WHERE dedupe_key IS NOT NULL AND state IN ('queued','running','reconcile');
CREATE INDEX ON scheduler_tasks (kind, run_after, id) WHERE state IN ('queued','running');
CREATE INDEX ON scheduler_tasks (kind, environment_id, lease_until) WHERE state = 'running';
CREATE INDEX ON scheduler_tasks (kind, updated_at DESC, id DESC);

-- 带幂等键的请求第一次的回应，重复提交时原样返回。
CREATE TABLE api_idempotency_keys (
 scope_key text,
 idem_key text,
 actor_id text NOT NULL DEFAULT '',
 method text NOT NULL,
 path text NOT NULL,
 request_sha256 text NOT NULL,
 status_code integer NOT NULL,
 content_type text NOT NULL DEFAULT 'application/json; charset=utf-8',
 response_body bytea NOT NULL DEFAULT '\x',
 created_at timestamptz NOT NULL DEFAULT now(),
 expires_at timestamptz NOT NULL,
 PRIMARY KEY (scope_key, idem_key)
);
CREATE INDEX ON api_idempotency_keys (expires_at);
