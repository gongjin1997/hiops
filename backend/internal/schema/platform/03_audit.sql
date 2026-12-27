-- 审计日志。按月分区，写进去就不能改、不能删。

-- 平台级操作的审计。
CREATE TABLE audit_platform_logs (
 id bigserial,
 occurred_at timestamptz DEFAULT clock_timestamp(),
 actor_type text NOT NULL DEFAULT 'user' CHECK (actor_type IN ('user','service_account','system','node')),
 actor_id text NOT NULL DEFAULT '',
 actor_name text NOT NULL DEFAULT '',
 action text NOT NULL,
 resource_type text NOT NULL DEFAULT '',
 resource_id text NOT NULL DEFAULT '',
 outcome text NOT NULL DEFAULT 'success' CHECK (outcome IN ('success','failure','denied')),
 source_ip text NOT NULL DEFAULT '',
 request_id text NOT NULL DEFAULT '',
 detail jsonb NOT NULL DEFAULT '{}',
 signature text NOT NULL DEFAULT '',
 sign_algorithm text NOT NULL DEFAULT '',
 sign_key_id text NOT NULL DEFAULT '',
 PRIMARY KEY (id, occurred_at)
) PARTITION BY RANGE (occurred_at);
CREATE INDEX ON audit_platform_logs (action, occurred_at DESC);
CREATE INDEX ON audit_platform_logs (actor_id, occurred_at DESC);
CREATE INDEX ON audit_platform_logs (resource_type, resource_id, occurred_at DESC);
CREATE INDEX ON audit_platform_logs (occurred_at DESC, id DESC);

-- 环境内操作的审计。
CREATE TABLE audit_env_events (
 id bigserial,
 environment_id text NOT NULL,
 occurred_at timestamptz DEFAULT clock_timestamp(),
 actor_type text NOT NULL DEFAULT 'user' CHECK (actor_type IN ('user','service_account','system','node')),
 actor_id text NOT NULL DEFAULT '',
 actor_name text NOT NULL DEFAULT '',
 action text NOT NULL,
 resource_type text NOT NULL DEFAULT '',
 resource_id text NOT NULL DEFAULT '',
 outcome text NOT NULL DEFAULT 'success' CHECK (outcome IN ('success','failure','denied')),
 source_ip text NOT NULL DEFAULT '',
 request_id text NOT NULL DEFAULT '',
 detail jsonb NOT NULL DEFAULT '{}',
 signature text NOT NULL DEFAULT '',
 sign_algorithm text NOT NULL DEFAULT '',
 sign_key_id text NOT NULL DEFAULT '',
 PRIMARY KEY (id, occurred_at)
) PARTITION BY RANGE (occurred_at);
CREATE INDEX ON audit_env_events (environment_id, action, occurred_at DESC);
CREATE INDEX ON audit_env_events (environment_id, actor_id, occurred_at DESC);
CREATE INDEX ON audit_env_events (environment_id, resource_type, resource_id, occurred_at DESC);
CREATE INDEX ON audit_env_events (environment_id, occurred_at DESC, id DESC);

CREATE FUNCTION hiops_ensure_audit_month_partition(parent_table text, ts timestamp with time zone) RETURNS text LANGUAGE plpgsql AS $$
DECLARE
 m_start timestamptz;
 m_end timestamptz;
 part_name text;
BEGIN
 IF parent_table NOT IN ('audit_platform_logs', 'audit_env_events') THEN
  RAISE EXCEPTION 'unsupported audit table: %', parent_table;
 END IF;
 m_start := date_trunc('month', ts AT TIME ZONE 'UTC') AT TIME ZONE 'UTC';
 m_end := (date_trunc('month', ts AT TIME ZONE 'UTC') + interval '1 month') AT TIME ZONE 'UTC';
 part_name := parent_table || '_y' || to_char(ts AT TIME ZONE 'UTC', 'YYYY') || 'm' || to_char(ts AT TIME ZONE 'UTC', 'MM');
 IF to_regclass(format('%I', part_name)) IS NULL THEN
  PERFORM pg_advisory_xact_lock(hashtextextended('hiops:audit:part:' || part_name, 0));
  IF to_regclass(format('%I', part_name)) IS NULL THEN
   EXECUTE format(
    'CREATE TABLE %I PARTITION OF %I FOR VALUES FROM (%L) TO (%L)',
    part_name, parent_table, m_start, m_end
   );
  END IF;
 END IF;
 RETURN part_name;
END;
$$;

CREATE FUNCTION deny_frozen_overwrite() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 RAISE EXCEPTION '已固定的版本或决策记录不可覆盖' USING ERRCODE='23514', CONSTRAINT='hiops_immutable_revision';
END $$;
CREATE TRIGGER audit_platform_logs_frozen BEFORE DELETE OR UPDATE ON audit_platform_logs FOR EACH ROW EXECUTE FUNCTION deny_frozen_overwrite();
CREATE TRIGGER audit_env_events_frozen BEFORE DELETE OR UPDATE ON audit_env_events FOR EACH ROW EXECUTE FUNCTION deny_frozen_overwrite();
