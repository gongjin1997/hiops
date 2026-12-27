-- 接口管理：上游、规则、限流计数和调用记录。

-- 上游服务。
CREATE TABLE gateway_upstreams (
 id text PRIMARY KEY,
 environment_id text NOT NULL DEFAULT '',
 alias text NOT NULL UNIQUE,
 name text NOT NULL DEFAULT '',
 base_url text NOT NULL,
 timeout_ms integer NOT NULL DEFAULT 15000 CHECK (timeout_ms BETWEEN 100 AND 300000),
 health_check_path text NOT NULL DEFAULT '',
 description text NOT NULL DEFAULT '',
 enabled boolean NOT NULL DEFAULT true,
 created_by text NOT NULL DEFAULT '',
 updated_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ON gateway_upstreams (enabled, alias);

-- 接口规则和路由规则。
CREATE TABLE gateway_rules (
 id text PRIMARY KEY,
 environment_id text NOT NULL DEFAULT '',
 rule_kind text NOT NULL DEFAULT 'api' CHECK (rule_kind IN ('api','router')),
 name text NOT NULL DEFAULT '',
 app_id text NOT NULL DEFAULT '',
 app_key text NOT NULL DEFAULT '',
 upstream_alias text NOT NULL DEFAULT '',
 router_id text NOT NULL DEFAULT '',
 router_url text NOT NULL DEFAULT '',
 url_type text NOT NULL DEFAULT '',
 domain_name text NOT NULL DEFAULT '',
 method text NOT NULL DEFAULT 'GET',
 target_url text NOT NULL DEFAULT '',
 fixed_path text NOT NULL DEFAULT '',
 query_keys jsonb NOT NULL DEFAULT '[]',
 strict_query_keys boolean NOT NULL DEFAULT false,
 uri_variables jsonb NOT NULL DEFAULT '{}',
 parameters jsonb NOT NULL DEFAULT '[]',
 description text NOT NULL DEFAULT '',
 is_limit boolean NOT NULL DEFAULT false,
 per_minute integer NOT NULL DEFAULT 0,
 per_hour integer NOT NULL DEFAULT 0,
 per_day integer NOT NULL DEFAULT 0,
 need_authorize boolean NOT NULL DEFAULT false,
 auth_app_ids jsonb NOT NULL DEFAULT '[]',
 enabled boolean NOT NULL DEFAULT true,
 is_default boolean NOT NULL DEFAULT false,
 revision integer NOT NULL DEFAULT 1,
 legacy_payload jsonb NOT NULL DEFAULT '{}',
 created_by text NOT NULL DEFAULT '',
 updated_by text NOT NULL DEFAULT '',
 created_date_text text,
 updated_date_text text,
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 tags text[] NOT NULL DEFAULT '{}'
);
CREATE UNIQUE INDEX ON gateway_rules (name) WHERE rule_kind = 'api' AND name <> '';
CREATE INDEX ON gateway_rules (app_key) WHERE app_key <> '';
CREATE UNIQUE INDEX ON gateway_rules (rule_kind) WHERE is_default = true;
CREATE INDEX ON gateway_rules (rule_kind, updated_date_text DESC NULLS LAST, id);
CREATE INDEX ON gateway_rules (router_id) WHERE router_id <> '';
CREATE UNIQUE INDEX ON gateway_rules (name) WHERE rule_kind = 'router' AND name <> '';

-- 限流计数。
CREATE TABLE gateway_rate_counters (
 rule_id text,
 caller_key text,
 unit text CHECK (unit IN ('MINUTES','HOURS','DAYS')),
 period bigint NOT NULL,
 hits integer NOT NULL,
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (rule_id, caller_key, unit)
);
CREATE INDEX ON gateway_rate_counters (updated_at);

-- 调用记录。
CREATE TABLE gateway_calls (
 id text PRIMARY KEY,
 environment_id text NOT NULL DEFAULT '',
 rule_id text NOT NULL DEFAULT '',
 rule_name text NOT NULL DEFAULT '',
 caller_type text NOT NULL DEFAULT 'user',
 caller_id text NOT NULL DEFAULT '',
 app_id text NOT NULL DEFAULT '',
 method text NOT NULL DEFAULT '',
 request_path text NOT NULL DEFAULT '',
 status integer CHECK (status IS NULL OR status BETWEEN 100 AND 599),
 upstream_status integer,
 elapsed_ms bigint,
 outcome text NOT NULL DEFAULT '',
 response_info text,
 limit_unit text,
 configured_limit bigint,
 observed_limit bigint,
 is_router boolean NOT NULL DEFAULT false,
 has_receipt boolean NOT NULL DEFAULT false,
 has_monitor boolean NOT NULL DEFAULT false,
 has_preview boolean NOT NULL DEFAULT false,
 monitor_day text,
 preview_date text,
 preview_payload jsonb,
 created_at timestamptz NOT NULL DEFAULT now(),
 ended_at timestamptz,
 CHECK (NOT has_receipt OR (ended_at IS NULL) = (status IS NULL)),
 CHECK ((limit_unit IS NULL AND configured_limit IS NULL AND observed_limit IS NULL) OR (limit_unit IN ('MINUTES','HOURS','DAYS') AND configured_limit IS NOT NULL AND observed_limit IS NOT NULL))
);
CREATE INDEX ON gateway_calls (caller_id, created_at DESC);
CREATE INDEX ON gateway_calls (rule_id, monitor_day DESC NULLS LAST, id) WHERE has_monitor;
CREATE INDEX ON gateway_calls (rule_id, preview_date DESC NULLS LAST, id) WHERE has_preview;
CREATE INDEX ON gateway_calls (created_at DESC, id DESC);
CREATE INDEX ON gateway_calls (rule_id, created_at DESC, id DESC);
