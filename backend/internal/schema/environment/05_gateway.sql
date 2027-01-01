-- 接口管理：上游、规则、限流计数和调用记录。

-- 上游服务。
CREATE TABLE gateway_upstreams (
 environment_id text NOT NULL REFERENCES env_environments,
 id text,
 alias text NOT NULL CHECK (alias ~ '^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$'),
 name text NOT NULL CHECK (length(name) > 0),
 base_url text NOT NULL,
 timeout_ms integer NOT NULL DEFAULT 15000 CHECK (timeout_ms BETWEEN 100 AND 300000),
 health_check_path text NOT NULL DEFAULT '',
 description text NOT NULL DEFAULT '',
 enabled boolean NOT NULL DEFAULT true,
 created_by text NOT NULL DEFAULT '',
 updated_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (environment_id, id),
 UNIQUE (environment_id, alias)
);

-- 接口规则和路由规则。
CREATE TABLE gateway_rules (
 environment_id text NOT NULL REFERENCES env_environments,
 id text,
 rule_kind text NOT NULL DEFAULT 'api' CHECK (rule_kind IN ('api','router')),
 name text NOT NULL DEFAULT '',
 app_id text NOT NULL DEFAULT '',
 app_key text NOT NULL DEFAULT '',
 upstream_alias text NOT NULL DEFAULT '',
 router_id text NOT NULL DEFAULT '',
 url_type text NOT NULL DEFAULT '',
 domain_name text NOT NULL DEFAULT '',
 CHECK (rule_kind <> 'router' OR (url_type IN ('https','http') AND domain_name <> '')),
 method text NOT NULL DEFAULT 'GET',
 fixed_path text NOT NULL DEFAULT '',
 query_keys text[] NOT NULL DEFAULT '{}' CHECK (cardinality(query_keys) <= 32),
 strict_query_keys boolean NOT NULL DEFAULT false,
 parameters jsonb NOT NULL DEFAULT '[]' CHECK(jsonb_typeof(parameters)='array' AND jsonb_array_length(parameters)<=128),
 description text NOT NULL DEFAULT '',
 is_limit boolean NOT NULL DEFAULT false,
 per_minute integer NOT NULL DEFAULT 0 CHECK (per_minute BETWEEN 0 AND 6000),
 per_hour integer NOT NULL DEFAULT 0 CHECK (per_hour BETWEEN 0 AND 360000),
 per_day integer NOT NULL DEFAULT 0 CHECK (per_day BETWEEN 0 AND 8640000),
 CHECK (NOT is_limit OR per_minute > 0),
 need_authorize boolean NOT NULL DEFAULT false,
 auth_app_ids text[] NOT NULL DEFAULT '{}' CHECK (cardinality(auth_app_ids) <= 200),
 enabled boolean NOT NULL DEFAULT true,
 is_default boolean NOT NULL DEFAULT false,
 revision integer NOT NULL DEFAULT 1,
 created_by text NOT NULL DEFAULT '',
 updated_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 tags text[] NOT NULL DEFAULT '{}',
 PRIMARY KEY (environment_id, id)
);
CREATE UNIQUE INDEX ON gateway_rules (environment_id, rule_kind, name) WHERE name <> '';
CREATE UNIQUE INDEX ON gateway_rules (environment_id, app_key) WHERE rule_kind='api' AND app_key <> '';
CREATE INDEX ON gateway_rules (environment_id, upstream_alias) WHERE rule_kind='api' AND upstream_alias <> '';
CREATE UNIQUE INDEX ON gateway_rules (environment_id, rule_kind) WHERE is_default = true;
CREATE INDEX ON gateway_rules (environment_id, router_id) WHERE router_id <> '';

-- 限流计数。
CREATE TABLE gateway_rate_counters (
 environment_id text NOT NULL REFERENCES env_environments,
 rule_id text,
 caller_key text,
 minute_hits integer NOT NULL CHECK (minute_hits > 0),
 hour_hits integer NOT NULL CHECK (hour_hits >= 0),
 day_hits integer NOT NULL CHECK (day_hits >= 0),
 updated_at timestamptz NOT NULL,
 PRIMARY KEY (environment_id, rule_id, caller_key)
);
CREATE INDEX ON gateway_rate_counters (environment_id, updated_at);

-- 调用记录。
CREATE TABLE gateway_calls (
 environment_id text NOT NULL REFERENCES env_environments,
 id text,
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
 created_at timestamptz NOT NULL DEFAULT statement_timestamp(),
 ended_at timestamptz,
 CHECK ((ended_at IS NULL) = (status IS NULL)),
 PRIMARY KEY (environment_id, id)
);
CREATE INDEX ON gateway_calls (environment_id, caller_id, created_at DESC);
CREATE INDEX ON gateway_calls (environment_id, created_at DESC, id DESC);
CREATE INDEX ON gateway_calls (environment_id, rule_id, created_at DESC, id DESC);
