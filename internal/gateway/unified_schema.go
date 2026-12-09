package gateway

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"hiops/internal/store"
)

// UnifiedGatewayPreControlSchema (Migration v118, PerEnvironment: false) moves the
// pre-consolidation control-plane gateway tables out of the way in the root schema
// before UnifiedGatewayEnvSchema creates the unified per-environment tables.
const UnifiedGatewayPreControlSchema = `
DO $$
BEGIN
 IF to_regclass('gateway_rules') IS NOT NULL AND NOT EXISTS (
  SELECT 1 FROM information_schema.columns
  WHERE table_schema = current_schema()
    AND table_name = 'gateway_rules'
    AND column_name = 'rule_kind'
 ) THEN
  DROP TABLE IF EXISTS _p410_old_gateway_calls, _p410_old_gateway_counts, _p410_old_gateway_defaults, _p410_old_gateway_rules;
  IF to_regclass('gateway_calls') IS NOT NULL THEN
   ALTER TABLE gateway_calls RENAME TO _p410_old_gateway_calls;
  END IF;
  IF to_regclass('gateway_counts') IS NOT NULL THEN
   ALTER TABLE gateway_counts RENAME TO _p410_old_gateway_counts;
  END IF;
  IF to_regclass('gateway_defaults') IS NOT NULL THEN
   ALTER TABLE gateway_defaults RENAME TO _p410_old_gateway_defaults;
  END IF;
  ALTER TABLE gateway_rules RENAME TO _p410_old_gateway_rules;
 END IF;
END $$;
`

// UnifiedGatewayTablesDDL defines the four target per-environment gateway tables
// specified in 迁移对照 4.1 / 4.3 and 方案 6.9:
//   - gateway_upstreams
//   - gateway_rules
//   - gateway_calls
//   - gateway_rate_counters
const UnifiedGatewayTablesDDL = `
CREATE TABLE IF NOT EXISTS gateway_upstreams (
 id text PRIMARY KEY,
 project_id text NOT NULL DEFAULT '',
 alias text NOT NULL,
 name text NOT NULL DEFAULT '',
 base_url text NOT NULL,
 timeout_ms integer NOT NULL DEFAULT 15000 CHECK (timeout_ms BETWEEN 100 AND 300000),
 health_check_path text NOT NULL DEFAULT '',
 description text NOT NULL DEFAULT '',
 enabled boolean NOT NULL DEFAULT true,
 created_by text NOT NULL DEFAULT '',
 updated_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE (alias)
);
CREATE INDEX IF NOT EXISTS gateway_upstreams_enabled_idx ON gateway_upstreams(enabled, alias);

CREATE TABLE IF NOT EXISTS gateway_rules (
 id text PRIMARY KEY,
 project_id text NOT NULL DEFAULT '',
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
 query_keys jsonb NOT NULL DEFAULT '[]'::jsonb,
 strict_query_keys boolean NOT NULL DEFAULT false,
 uri_variables jsonb NOT NULL DEFAULT '{}'::jsonb,
 parameters jsonb NOT NULL DEFAULT '[]'::jsonb,
 description text NOT NULL DEFAULT '',
 is_limit boolean NOT NULL DEFAULT false,
 per_minute integer NOT NULL DEFAULT 0,
 per_hour integer NOT NULL DEFAULT 0,
 per_day integer NOT NULL DEFAULT 0,
 need_authorize boolean NOT NULL DEFAULT false,
 auth_app_ids jsonb NOT NULL DEFAULT '[]'::jsonb,
 auth_service_accounts jsonb NOT NULL DEFAULT '[]'::jsonb,
 enabled boolean NOT NULL DEFAULT true,
 is_default boolean NOT NULL DEFAULT false,
 revision integer NOT NULL DEFAULT 1,
 legacy_payload jsonb NOT NULL DEFAULT '{}'::jsonb,
 created_by text NOT NULL DEFAULT '',
 updated_by text NOT NULL DEFAULT '',
 created_date_text text COLLATE "C",
 updated_date_text text COLLATE "C",
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS gateway_rules_kind_order_idx ON gateway_rules(rule_kind, updated_date_text DESC NULLS LAST, id);
CREATE INDEX IF NOT EXISTS gateway_rules_appkey_idx ON gateway_rules(app_key) WHERE app_key <> '';
CREATE INDEX IF NOT EXISTS gateway_rules_router_idx ON gateway_rules(router_id) WHERE router_id <> '';
CREATE UNIQUE INDEX IF NOT EXISTS gateway_rules_api_name_uidx ON gateway_rules(name) WHERE rule_kind = 'api' AND name <> '';
CREATE UNIQUE INDEX IF NOT EXISTS gateway_rules_router_name_uidx ON gateway_rules(name) WHERE rule_kind = 'router' AND name <> '';
CREATE UNIQUE INDEX IF NOT EXISTS gateway_rules_default_kind_uidx ON gateway_rules(rule_kind) WHERE is_default = true;

CREATE TABLE IF NOT EXISTS gateway_calls (
 id text PRIMARY KEY,
 project_id text NOT NULL DEFAULT '',
 rule_id text NOT NULL DEFAULT '',
 rule_name text NOT NULL DEFAULT '',
 caller_type text NOT NULL DEFAULT 'user',
 caller_id text NOT NULL DEFAULT '',
 app_id text NOT NULL DEFAULT '',
 method text NOT NULL DEFAULT '',
 request_path text NOT NULL DEFAULT '',
 status integer CHECK (status IS NULL OR (status BETWEEN 100 AND 599)),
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
 monitor_day text COLLATE "C",
 preview_date text COLLATE "C",
 preview_payload jsonb,
 created_at timestamptz NOT NULL DEFAULT now(),
 ended_at timestamptz,
 CHECK ((NOT has_receipt) OR ((ended_at IS NULL) = (status IS NULL))),
 CHECK ((limit_unit IS NULL AND configured_limit IS NULL AND observed_limit IS NULL)
     OR (limit_unit IN ('MINUTES','HOURS','DAYS') AND configured_limit IS NOT NULL AND observed_limit IS NOT NULL))
);
CREATE INDEX IF NOT EXISTS gateway_calls_recent_idx ON gateway_calls(created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS gateway_calls_rule_idx ON gateway_calls(rule_id, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS gateway_calls_monitor_idx ON gateway_calls(rule_id, monitor_day DESC NULLS LAST, id) WHERE has_monitor;
CREATE INDEX IF NOT EXISTS gateway_calls_preview_idx ON gateway_calls(rule_id, preview_date DESC NULLS LAST, id) WHERE has_preview;
CREATE INDEX IF NOT EXISTS gateway_calls_caller_idx ON gateway_calls(caller_id, created_at DESC);

CREATE TABLE IF NOT EXISTS gateway_rate_counters (
 rule_id text NOT NULL,
 caller_key text NOT NULL,
 unit text NOT NULL CHECK (unit IN ('MINUTES','HOURS','DAYS')),
 period bigint NOT NULL,
 hits integer NOT NULL,
 updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (rule_id, caller_key, unit)
);
CREATE INDEX IF NOT EXISTS gateway_rate_counters_updated_idx ON gateway_rate_counters(updated_at);
`

// UnifiedGatewayEnvSchema (Migration v119, PerEnvironment: true) creates the four
// unified per-environment gateway tables, migrates all legacy runtime tables in the
// current schema into them, and drops the six legacy runtime tables.
const UnifiedGatewayEnvSchema = UnifiedGatewayTablesDDL + `
DO $$
DECLARE
 has_router_name boolean := false;
BEGIN
 IF to_regclass('legacy_limit_config') IS NOT NULL THEN
  INSERT INTO gateway_rules (
   id, project_id, rule_kind, name, app_id, app_key, upstream_alias, router_id, router_url,
   method, target_url, fixed_path, uri_variables, parameters, description,
   is_limit, per_minute, per_hour, per_day, need_authorize, auth_app_ids,
   enabled, is_default, revision, legacy_payload,
   created_by, updated_by, created_date_text, updated_date_text
  )
  SELECT
   id,
   coalesce(payload->>'appid', ''),
   'api',
   '',
   coalesce(payload->>'appid', ''),
   coalesce(payload->>'appKey', ''),
   CASE
    WHEN coalesce(payload->>'url', '') ~ '^svc://[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}(/.*)?$'
    THEN split_part(substr(payload->>'url', 7), '/', 1)
    ELSE ''
   END,
   coalesce(payload->>'routerId', ''),
   coalesce(payload->>'routerUrl', ''),
   upper(coalesce(payload->>'method', '')),
   coalesce(payload->>'url', ''),
   CASE
    WHEN coalesce(payload->>'url', '') ~ '^svc://[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}/'
    THEN substr(substr(payload->>'url', 7), length(split_part(substr(payload->>'url', 7), '/', 1)) + 1)
    WHEN coalesce(payload->>'url', '') ~ '^svc://[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$'
    THEN '/'
    ELSE ''
   END,
   CASE WHEN jsonb_typeof(payload->'uriVariables') = 'object' THEN payload->'uriVariables' ELSE '{}'::jsonb END,
   CASE WHEN jsonb_typeof(payload->'parameters') = 'array' THEN payload->'parameters' ELSE '[]'::jsonb END,
   coalesce(payload->>'desc', ''),
   coalesce((payload->>'isLimit')::boolean, false),
   CASE WHEN coalesce(payload->'limit'->>'MINUTES', '') ~ '^[0-9]+$' THEN (payload->'limit'->>'MINUTES')::integer ELSE 0 END,
   CASE WHEN coalesce(payload->'limit'->>'HOURS', '') ~ '^[0-9]+$' THEN (payload->'limit'->>'HOURS')::integer ELSE 0 END,
   CASE WHEN coalesce(payload->'limit'->>'DAYS', '') ~ '^[0-9]+$' THEN (payload->'limit'->>'DAYS')::integer ELSE 0 END,
   coalesce((payload->>'needAuthorize')::boolean, false),
   CASE WHEN jsonb_typeof(payload->'authAppids') = 'array' THEN payload->'authAppids' ELSE '[]'::jsonb END,
   true,
   false,
   1,
   payload,
   coalesce(payload->>'createBy', ''),
   coalesce(payload->>'lastUpdateBy', payload->>'createBy', ''),
   create_date,
   last_update_date
  FROM legacy_limit_config
  ON CONFLICT (id) DO UPDATE SET
   app_id = CASE WHEN EXCLUDED.app_id <> '' THEN EXCLUDED.app_id ELSE gateway_rules.app_id END,
   app_key = CASE WHEN EXCLUDED.app_key <> '' THEN EXCLUDED.app_key ELSE gateway_rules.app_key END,
   router_id = CASE WHEN EXCLUDED.router_id <> '' THEN EXCLUDED.router_id ELSE gateway_rules.router_id END,
   router_url = CASE WHEN EXCLUDED.router_url <> '' THEN EXCLUDED.router_url ELSE gateway_rules.router_url END,
   uri_variables = CASE WHEN EXCLUDED.uri_variables <> '{}'::jsonb THEN EXCLUDED.uri_variables ELSE gateway_rules.uri_variables END,
   parameters = CASE WHEN EXCLUDED.parameters <> '[]'::jsonb THEN EXCLUDED.parameters ELSE gateway_rules.parameters END,
   description = CASE WHEN gateway_rules.description = '' THEN EXCLUDED.description ELSE gateway_rules.description END,
   need_authorize = gateway_rules.need_authorize OR EXCLUDED.need_authorize,
   auth_app_ids = CASE WHEN EXCLUDED.auth_app_ids <> '[]'::jsonb THEN EXCLUDED.auth_app_ids ELSE gateway_rules.auth_app_ids END,
   legacy_payload = EXCLUDED.legacy_payload,
   created_by = CASE WHEN gateway_rules.created_by = '' THEN EXCLUDED.created_by ELSE gateway_rules.created_by END,
   updated_by = CASE WHEN gateway_rules.updated_by = '' THEN EXCLUDED.updated_by ELSE gateway_rules.updated_by END,
   created_date_text = COALESCE(gateway_rules.created_date_text, EXCLUDED.created_date_text),
   updated_date_text = COALESCE(gateway_rules.updated_date_text, EXCLUDED.updated_date_text);
 END IF;

 IF to_regclass('legacy_runtime_router') IS NOT NULL THEN
  SELECT EXISTS (
   SELECT 1 FROM information_schema.columns
   WHERE table_schema = current_schema()
     AND table_name = 'legacy_runtime_router'
     AND column_name = 'name'
  ) INTO has_router_name;
  IF has_router_name THEN
   INSERT INTO gateway_rules (id, rule_kind, name, url_type, domain_name, is_default, enabled)
   SELECT id, 'router', coalesce(name, ''), coalesce(url_type, ''), coalesce(domain_name, ''), coalesce(is_default, false), true
   FROM legacy_runtime_router
   ON CONFLICT (id) DO NOTHING;
  ELSE
   INSERT INTO gateway_rules (id, rule_kind, name, url_type, domain_name, is_default, enabled)
   SELECT id, 'router', '', coalesce(url_type, ''), coalesce(domain_name, ''), coalesce(is_default, false), true
   FROM legacy_runtime_router
   ON CONFLICT (id) DO NOTHING;
  END IF;
 END IF;

 IF to_regclass('legacy_runtime_request_info') IS NOT NULL THEN
  INSERT INTO gateway_calls (
   id, rule_id, app_id, caller_id, method, status, outcome,
   limit_unit, configured_limit, observed_limit,
   has_receipt, created_at, ended_at
  )
  SELECT
   id,
   coalesce(api_id, ''),
   coalesce(app_id, ''),
   coalesce(app_id, ''),
   coalesce(method, ''),
   http_status,
   CASE
    WHEN http_status IS NULL THEN ''
    WHEN http_status < 400 THEN 'success'
    ELSE 'fail'
   END,
   limit_unit,
   configured_limit,
   observed_limit,
   true,
   created_at,
   completed_at
  FROM legacy_runtime_request_info
  ON CONFLICT (id) DO UPDATE SET
   rule_id = CASE WHEN gateway_calls.rule_id = '' THEN EXCLUDED.rule_id ELSE gateway_calls.rule_id END,
   app_id = CASE WHEN gateway_calls.app_id = '' THEN EXCLUDED.app_id ELSE gateway_calls.app_id END,
   method = CASE WHEN gateway_calls.method = '' THEN EXCLUDED.method ELSE gateway_calls.method END,
   status = COALESCE(gateway_calls.status, EXCLUDED.status),
   ended_at = COALESCE(gateway_calls.ended_at, EXCLUDED.ended_at),
   limit_unit = COALESCE(gateway_calls.limit_unit, EXCLUDED.limit_unit),
   configured_limit = COALESCE(gateway_calls.configured_limit, EXCLUDED.configured_limit),
   observed_limit = COALESCE(gateway_calls.observed_limit, EXCLUDED.observed_limit),
   has_receipt = true;
 END IF;

 IF to_regclass('legacy_request_monitor') IS NOT NULL THEN
  INSERT INTO gateway_calls (
   id, rule_id, outcome, response_info, has_monitor, monitor_day
  )
  SELECT
   id,
   coalesce(api_id, ''),
   coalesce(status, ''),
   response_info,
   true,
   create_date
  FROM legacy_request_monitor
  ON CONFLICT (id) DO UPDATE SET
   rule_id = CASE WHEN gateway_calls.rule_id = '' THEN EXCLUDED.rule_id ELSE gateway_calls.rule_id END,
   outcome = CASE WHEN EXCLUDED.outcome <> '' THEN EXCLUDED.outcome ELSE gateway_calls.outcome END,
   response_info = COALESCE(EXCLUDED.response_info, gateway_calls.response_info),
   has_monitor = true,
   monitor_day = EXCLUDED.monitor_day;
 END IF;

 IF to_regclass('legacy_request_data') IS NOT NULL THEN
  INSERT INTO gateway_calls (
   id, rule_id, method, request_path, elapsed_ms, outcome, response_info,
   is_router, has_preview, preview_date, preview_payload
  )
  SELECT
   id,
   coalesce(api_id, payload->>'apiId', ''),
   coalesce(payload->>'method', ''),
   coalesce(payload->>'url', ''),
   CASE WHEN coalesce(payload->>'responseTime', '') ~ '^[0-9]+$' THEN (payload->>'responseTime')::bigint ELSE NULL END,
   coalesce(payload->>'status', ''),
   payload->>'info',
   coalesce((payload->>'isRouter')::boolean, false),
   true,
   create_date,
   payload
  FROM legacy_request_data
  ON CONFLICT (id) DO UPDATE SET
   rule_id = CASE WHEN gateway_calls.rule_id = '' THEN EXCLUDED.rule_id ELSE gateway_calls.rule_id END,
   method = CASE WHEN gateway_calls.method = '' THEN EXCLUDED.method ELSE gateway_calls.method END,
   request_path = CASE WHEN gateway_calls.request_path = '' THEN EXCLUDED.request_path ELSE gateway_calls.request_path END,
   elapsed_ms = COALESCE(gateway_calls.elapsed_ms, EXCLUDED.elapsed_ms),
   is_router = gateway_calls.is_router OR EXCLUDED.is_router,
   has_preview = true,
   preview_date = EXCLUDED.preview_date,
   preview_payload = EXCLUDED.preview_payload;
 END IF;

 IF to_regclass('legacy_runtime_rate') IS NOT NULL THEN
  INSERT INTO gateway_rate_counters (rule_id, caller_key, unit, period, hits)
  SELECT api_id, app_id, unit, period, hits
  FROM legacy_runtime_rate
  ON CONFLICT (rule_id, caller_key, unit) DO UPDATE SET
   hits = CASE
    WHEN EXCLUDED.period > gateway_rate_counters.period THEN EXCLUDED.hits
    WHEN EXCLUDED.period = gateway_rate_counters.period THEN GREATEST(gateway_rate_counters.hits, EXCLUDED.hits)
    ELSE gateway_rate_counters.hits
   END,
   period = GREATEST(gateway_rate_counters.period, EXCLUDED.period),
   updated_at = now();
 END IF;

 DROP TABLE IF EXISTS legacy_runtime_request_info;
 DROP TABLE IF EXISTS legacy_runtime_rate;
 DROP TABLE IF EXISTS legacy_request_monitor;
 DROP TABLE IF EXISTS legacy_request_data;
 DROP TABLE IF EXISTS legacy_limit_config;
 DROP TABLE IF EXISTS legacy_runtime_router;
END $$;
`

// UnifiedGatewayPostControlSchema (Migration v120, PerEnvironment: false) migrates
// any pre-existing control-plane gateway_rules / gateway_defaults / gateway_counts /
// gateway_calls rows into each environment's unified per-environment tables and drops
// the temporary staging tables.
var UnifiedGatewayPostControlSchema = `
DO $$
DECLARE
 rec record;
 target_schema text;
 prev_path text;
BEGIN
 prev_path := current_setting('search_path');

 IF to_regclass('_p410_old_gateway_rules') IS NOT NULL THEN
  FOR rec IN
   SELECT DISTINCT project_id FROM _p410_old_gateway_rules
   UNION
   SELECT DISTINCT project_id FROM _p410_old_gateway_calls WHERE to_regclass('_p410_old_gateway_calls') IS NOT NULL
   UNION
   SELECT DISTINCT project_id FROM _p410_old_gateway_counts WHERE to_regclass('_p410_old_gateway_counts') IS NOT NULL
  LOOP
   target_schema := NULL;
   IF to_regclass('` + store.LegacyTablePrefix + `environment_storage') IS NOT NULL THEN
    SELECT namespace INTO target_schema
    FROM ` + store.LegacyTablePrefix + `environment_storage
    WHERE environment_id = rec.project_id;
   END IF;
   IF target_schema IS NULL OR to_regnamespace(target_schema) IS NULL THEN
    target_schema := current_schema();
   END IF;

   IF to_regclass(format('%I.gateway_rules', target_schema)) IS NULL THEN
    PERFORM set_config('search_path', format('%I', target_schema), true);
    EXECUTE $ddl$` + UnifiedGatewayTablesDDL + `$ddl$;
    PERFORM set_config('search_path', prev_path, true);
   END IF;

   EXECUTE format($sql$
    INSERT INTO %I.gateway_rules (
     id, project_id, rule_kind, name, app_id, upstream_alias, method, target_url, fixed_path,
     query_keys, strict_query_keys, description, is_limit, per_minute, enabled, is_default,
     revision, legacy_payload
    )
    SELECT
     r.id,
     r.project_id,
     'api',
     r.name,
     r.project_id,
     r.service,
     r.method,
     'svc://' || r.service || r.fixed_path,
     r.fixed_path,
     r.query_keys,
     true,
     r.name,
     true,
     r.per_minute,
     r.enabled,
     EXISTS (
      SELECT 1 FROM _p410_old_gateway_defaults d
      WHERE d.project_id = r.project_id AND d.rule_id = r.id
     ),
     r.revision,
     jsonb_build_object(
      'id', r.id,
      'appid', r.project_id,
      'url', r.fixed_path,
      'method', r.method,
      'desc', r.name,
      'isLimit', true,
      'limit', jsonb_build_object('MINUTES', r.per_minute)
     )
    FROM _p410_old_gateway_rules r
    WHERE r.project_id = $1
    ON CONFLICT (id) DO UPDATE SET
     project_id = EXCLUDED.project_id,
     name = EXCLUDED.name,
     upstream_alias = EXCLUDED.upstream_alias,
     method = EXCLUDED.method,
     target_url = CASE
      WHEN gateway_rules.target_url = '' OR gateway_rules.target_url LIKE '/%%'
      THEN EXCLUDED.target_url
      ELSE gateway_rules.target_url
     END,
     fixed_path = EXCLUDED.fixed_path,
     query_keys = EXCLUDED.query_keys,
     strict_query_keys = true,
     description = CASE WHEN gateway_rules.description = '' THEN EXCLUDED.description ELSE gateway_rules.description END,
     is_limit = true,
     per_minute = EXCLUDED.per_minute,
     enabled = EXCLUDED.enabled,
     is_default = EXCLUDED.is_default,
     revision = EXCLUDED.revision
   $sql$, target_schema) USING rec.project_id;

   IF to_regclass('_p410_old_gateway_calls') IS NOT NULL THEN
    EXECUTE format($sql$
     INSERT INTO %I.gateway_calls (
      id, project_id, rule_id, rule_name, caller_type, caller_id, app_id,
      method, request_path, status, upstream_status, elapsed_ms, outcome,
      has_receipt, created_at, ended_at
     )
     SELECT
      c.id,
      c.project_id,
      c.rule_id,
      coalesce(r.name, ''),
      'user',
      c.principal,
      c.project_id,
      coalesce(r.method, ''),
      coalesce(r.fixed_path, ''),
      CASE WHEN c.status BETWEEN 100 AND 599 THEN c.status WHEN c.ended_at IS NOT NULL THEN 500 ELSE NULL END,
      c.upstream_status,
      c.elapsed_ms,
      CASE
       WHEN c.status BETWEEN 200 AND 399 THEN 'success'
       WHEN c.status IS NOT NULL OR c.ended_at IS NOT NULL THEN 'fail'
       ELSE ''
      END,
      true,
      c.created_at,
      CASE WHEN c.status BETWEEN 100 AND 599 THEN coalesce(c.ended_at, c.created_at) ELSE c.ended_at END
     FROM _p410_old_gateway_calls c
     LEFT JOIN _p410_old_gateway_rules r ON (r.project_id, r.id) = (c.project_id, c.rule_id)
     WHERE c.project_id = $1
     ON CONFLICT (id) DO UPDATE SET
      project_id = EXCLUDED.project_id,
      rule_id = CASE WHEN gateway_calls.rule_id = '' THEN EXCLUDED.rule_id ELSE gateway_calls.rule_id END,
      rule_name = CASE WHEN gateway_calls.rule_name = '' THEN EXCLUDED.rule_name ELSE gateway_calls.rule_name END,
      caller_id = CASE WHEN gateway_calls.caller_id = '' THEN EXCLUDED.caller_id ELSE gateway_calls.caller_id END,
      status = COALESCE(gateway_calls.status, EXCLUDED.status),
      upstream_status = COALESCE(gateway_calls.upstream_status, EXCLUDED.upstream_status),
      elapsed_ms = COALESCE(gateway_calls.elapsed_ms, EXCLUDED.elapsed_ms),
      created_at = LEAST(gateway_calls.created_at, EXCLUDED.created_at),
      ended_at = COALESCE(gateway_calls.ended_at, EXCLUDED.ended_at),
      has_receipt = true
    $sql$, target_schema) USING rec.project_id;
   END IF;

   IF to_regclass('_p410_old_gateway_counts') IS NOT NULL THEN
    EXECUTE format($sql$
     INSERT INTO %I.gateway_rate_counters (rule_id, caller_key, unit, period, hits)
     SELECT DISTINCT ON (rule_id, principal)
      rule_id,
      principal,
      'MINUTES',
      floor(extract(epoch from minute) / 60)::bigint,
      n
     FROM _p410_old_gateway_counts
     WHERE project_id = $1
     ORDER BY rule_id, principal, minute DESC
     ON CONFLICT (rule_id, caller_key, unit) DO UPDATE SET
      hits = CASE
       WHEN EXCLUDED.period > gateway_rate_counters.period THEN EXCLUDED.hits
       WHEN EXCLUDED.period = gateway_rate_counters.period THEN GREATEST(gateway_rate_counters.hits, EXCLUDED.hits)
       ELSE gateway_rate_counters.hits
      END,
      period = GREATEST(gateway_rate_counters.period, EXCLUDED.period),
      updated_at = now()
    $sql$, target_schema) USING rec.project_id;
   END IF;
  END LOOP;
 END IF;

 DROP TABLE IF EXISTS _p410_old_gateway_calls;
 DROP TABLE IF EXISTS _p410_old_gateway_counts;
 DROP TABLE IF EXISTS _p410_old_gateway_defaults;
 DROP TABLE IF EXISTS _p410_old_gateway_rules;
END $$;
`

// GatewayMigrationReport summarizes idempotent legacy gateway consolidation (方案 6.9 / 10.1).
type GatewayMigrationReport struct {
	RulesMigrated   int64 `json:"rulesMigrated"`
	RoutersMigrated int64 `json:"routersMigrated"`
	CallsMigrated   int64 `json:"callsMigrated"`
	RatesMigrated   int64 `json:"ratesMigrated"`
}

// MigrateLegacyGatewayTx idempotently migrates any remaining legacy runtime tables
// (legacy_limit_config, legacy_runtime_router, legacy_request_data, legacy_request_monitor,
// legacy_runtime_request_info, legacy_runtime_rate) in the current schema into the four
// unified tables (gateway_upstreams, gateway_rules, gateway_calls, gateway_rate_counters).
func MigrateLegacyGatewayTx(ctx context.Context, tx *sql.Tx, projectID string) (GatewayMigrationReport, error) {
	var report GatewayMigrationReport
	if _, err := tx.ExecContext(ctx, UnifiedGatewayTablesDDL); err != nil {
		return report, err
	}
	var hasLimit, hasRouter, hasInfo, hasMonitor, hasData, hasRate bool
	if err := tx.QueryRowContext(ctx, `SELECT
  to_regclass('legacy_limit_config') IS NOT NULL,
  to_regclass('legacy_runtime_router') IS NOT NULL,
  to_regclass('legacy_runtime_request_info') IS NOT NULL,
  to_regclass('legacy_request_monitor') IS NOT NULL,
  to_regclass('legacy_request_data') IS NOT NULL,
  to_regclass('legacy_runtime_rate') IS NOT NULL`).
		Scan(&hasLimit, &hasRouter, &hasInfo, &hasMonitor, &hasData, &hasRate); err != nil {
		return report, err
	}
	if hasLimit {
		res, err := tx.ExecContext(ctx, `
INSERT INTO gateway_rules (
 id, project_id, rule_kind, name, app_id, app_key, upstream_alias, router_id, router_url,
 method, target_url, fixed_path, uri_variables, parameters, description,
 is_limit, per_minute, per_hour, per_day, need_authorize, auth_app_ids,
 enabled, is_default, revision, legacy_payload,
 created_by, updated_by, created_date_text, updated_date_text
)
SELECT
 id,
 COALESCE(NULLIF($1, ''), coalesce(payload->>'appid', '')),
 'api',
 '',
 coalesce(payload->>'appid', ''),
 coalesce(payload->>'appKey', ''),
 CASE
  WHEN coalesce(payload->>'url', '') ~ '^svc://[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}(/.*)?$'
  THEN split_part(substr(payload->>'url', 7), '/', 1)
  ELSE ''
 END,
 coalesce(payload->>'routerId', ''),
 coalesce(payload->>'routerUrl', ''),
 upper(coalesce(payload->>'method', '')),
 coalesce(payload->>'url', ''),
 CASE
  WHEN coalesce(payload->>'url', '') ~ '^svc://[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}/'
  THEN substr(substr(payload->>'url', 7), length(split_part(substr(payload->>'url', 7), '/', 1)) + 1)
  WHEN coalesce(payload->>'url', '') ~ '^svc://[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$'
  THEN '/'
  ELSE ''
 END,
 CASE WHEN jsonb_typeof(payload->'uriVariables') = 'object' THEN payload->'uriVariables' ELSE '{}'::jsonb END,
 CASE WHEN jsonb_typeof(payload->'parameters') = 'array' THEN payload->'parameters' ELSE '[]'::jsonb END,
 coalesce(payload->>'desc', ''),
 coalesce((payload->>'isLimit')::boolean, false),
 CASE WHEN coalesce(payload->'limit'->>'MINUTES', '') ~ '^[0-9]+$' THEN (payload->'limit'->>'MINUTES')::integer ELSE 0 END,
 CASE WHEN coalesce(payload->'limit'->>'HOURS', '') ~ '^[0-9]+$' THEN (payload->'limit'->>'HOURS')::integer ELSE 0 END,
 CASE WHEN coalesce(payload->'limit'->>'DAYS', '') ~ '^[0-9]+$' THEN (payload->'limit'->>'DAYS')::integer ELSE 0 END,
 coalesce((payload->>'needAuthorize')::boolean, false),
 CASE WHEN jsonb_typeof(payload->'authAppids') = 'array' THEN payload->'authAppids' ELSE '[]'::jsonb END,
 true,
 false,
 1,
 payload,
 coalesce(payload->>'createBy', ''),
 coalesce(payload->>'lastUpdateBy', payload->>'createBy', ''),
 create_date,
 last_update_date
FROM legacy_limit_config
ON CONFLICT (id) DO NOTHING`, strings.TrimSpace(projectID))
		if err != nil {
			return report, fmt.Errorf("migrate legacy_limit_config: %w", err)
		}
		report.RulesMigrated, _ = res.RowsAffected()
	}
	if hasRouter {
		var hasName bool
		_ = tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM information_schema.columns WHERE table_schema = current_schema() AND table_name = 'legacy_runtime_router' AND column_name = 'name')`).Scan(&hasName)
		q := `INSERT INTO gateway_rules (id, project_id, rule_kind, name, url_type, domain_name, is_default, enabled)
SELECT id, $1, 'router', '', coalesce(url_type,''), coalesce(domain_name,''), coalesce(is_default,false), true FROM legacy_runtime_router ON CONFLICT (id) DO NOTHING`
		if hasName {
			q = `INSERT INTO gateway_rules (id, project_id, rule_kind, name, url_type, domain_name, is_default, enabled)
SELECT id, $1, 'router', coalesce(name,''), coalesce(url_type,''), coalesce(domain_name,''), coalesce(is_default,false), true FROM legacy_runtime_router ON CONFLICT (id) DO NOTHING`
		}
		res, err := tx.ExecContext(ctx, q, strings.TrimSpace(projectID))
		if err != nil {
			return report, fmt.Errorf("migrate legacy_runtime_router: %w", err)
		}
		report.RoutersMigrated, _ = res.RowsAffected()
	}
	if hasInfo {
		res, err := tx.ExecContext(ctx, `
INSERT INTO gateway_calls (
 id, project_id, rule_id, app_id, caller_id, method, status, outcome,
 limit_unit, configured_limit, observed_limit, has_receipt, created_at, ended_at
)
SELECT
 id, $1, coalesce(api_id,''), coalesce(app_id,''), coalesce(app_id,''), coalesce(method,''),
 http_status,
 CASE WHEN http_status IS NULL THEN '' WHEN http_status < 400 THEN 'success' ELSE 'fail' END,
 limit_unit, configured_limit, observed_limit, true, created_at, completed_at
FROM legacy_runtime_request_info
ON CONFLICT (id) DO NOTHING`, strings.TrimSpace(projectID))
		if err != nil {
			return report, fmt.Errorf("migrate legacy_runtime_request_info: %w", err)
		}
		n, _ := res.RowsAffected()
		report.CallsMigrated += n
	}
	if hasMonitor {
		res, err := tx.ExecContext(ctx, `
INSERT INTO gateway_calls (id, project_id, rule_id, outcome, response_info, has_monitor, monitor_day)
SELECT id, $1, coalesce(api_id,''), coalesce(status,''), response_info, true, create_date
FROM legacy_request_monitor
ON CONFLICT (id) DO UPDATE SET
 has_monitor = true,
 monitor_day = EXCLUDED.monitor_day,
 outcome = CASE WHEN EXCLUDED.outcome <> '' THEN EXCLUDED.outcome ELSE gateway_calls.outcome END,
 response_info = COALESCE(EXCLUDED.response_info, gateway_calls.response_info)`, strings.TrimSpace(projectID))
		if err != nil {
			return report, fmt.Errorf("migrate legacy_request_monitor: %w", err)
		}
		n, _ := res.RowsAffected()
		report.CallsMigrated += n
	}
	if hasData {
		res, err := tx.ExecContext(ctx, `
INSERT INTO gateway_calls (
 id, project_id, rule_id, method, request_path, elapsed_ms, outcome, response_info,
 is_router, has_preview, preview_date, preview_payload
)
SELECT
 id, $1, coalesce(api_id, payload->>'apiId', ''), coalesce(payload->>'method',''), coalesce(payload->>'url',''),
 CASE WHEN coalesce(payload->>'responseTime','') ~ '^[0-9]+$' THEN (payload->>'responseTime')::bigint ELSE NULL END,
 coalesce(payload->>'status',''), payload->>'info', coalesce((payload->>'isRouter')::boolean, false),
 true, create_date, payload
FROM legacy_request_data
ON CONFLICT (id) DO UPDATE SET
 has_preview = true,
 preview_date = EXCLUDED.preview_date,
 preview_payload = EXCLUDED.preview_payload`, strings.TrimSpace(projectID))
		if err != nil {
			return report, fmt.Errorf("migrate legacy_request_data: %w", err)
		}
		n, _ := res.RowsAffected()
		report.CallsMigrated += n
	}
	if hasRate {
		res, err := tx.ExecContext(ctx, `
INSERT INTO gateway_rate_counters (rule_id, caller_key, unit, period, hits)
SELECT api_id, app_id, unit, period, hits FROM legacy_runtime_rate
ON CONFLICT (rule_id, caller_key, unit) DO NOTHING`)
		if err != nil {
			return report, fmt.Errorf("migrate legacy_runtime_rate: %w", err)
		}
		report.RatesMigrated, _ = res.RowsAffected()
	}
	return report, nil
}
