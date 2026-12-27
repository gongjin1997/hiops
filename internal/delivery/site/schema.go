package site

// Schema defines Migration v148 for environment-scoped Deployment Planning, Prechecks,
// Certificates, and the Live Inventory Ledger (方案 6.14, P5-17).
const Schema = `
CREATE TABLE IF NOT EXISTS delivery_site_service_bindings (
  id text PRIMARY KEY,
  env_id text NOT NULL,
  product text NOT NULL DEFAULT '',
  service_name text NOT NULL,
  target_environment text NOT NULL DEFAULT 'staging',
  hosts jsonb NOT NULL DEFAULT '[]'::jsonb,
  dynamic_group_id text NOT NULL DEFAULT '',
  replicas integer NOT NULL DEFAULT 1,
  spec jsonb NOT NULL DEFAULT '{}'::jsonb,
  port integer NOT NULL DEFAULT 0,
  work_path text NOT NULL DEFAULT '',
  updated_by text NOT NULL DEFAULT '',
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE(env_id, product, service_name)
);
CREATE INDEX IF NOT EXISTS delivery_site_bindings_env_idx
  ON delivery_site_service_bindings(env_id, product);

CREATE TABLE IF NOT EXISTS delivery_site_param_values (
  id text PRIMARY KEY,
  env_id text NOT NULL,
  product text NOT NULL DEFAULT '',
  scope text NOT NULL DEFAULT 'environment' CHECK (scope IN ('environment', 'service')),
  service_name text NOT NULL DEFAULT '',
  param_key text NOT NULL,
  value_text text NOT NULL DEFAULT '',
  sensitive boolean NOT NULL DEFAULT false,
  updated_by text NOT NULL DEFAULT '',
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE(env_id, product, scope, service_name, param_key)
);
CREATE INDEX IF NOT EXISTS delivery_site_params_env_idx
  ON delivery_site_param_values(env_id, product);

CREATE TABLE IF NOT EXISTS delivery_site_certificates (
  id text PRIMARY KEY,
  env_id text NOT NULL,
  name text NOT NULL,
  service_name text NOT NULL DEFAULT '',
  subject text NOT NULL DEFAULT '',
  expires_at timestamptz NOT NULL,
  updated_by text NOT NULL DEFAULT '',
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE(env_id, name)
);

CREATE TABLE IF NOT EXISTS delivery_precheck_runs (
  id text PRIMARY KEY,
  env_id text NOT NULL,
  product text NOT NULL DEFAULT '',
  version_id text NOT NULL DEFAULT '',
  status text NOT NULL DEFAULT 'failed' CHECK (status IN ('passed', 'failed', 'waived')),
  gate_satisfied boolean NOT NULL DEFAULT false,
  passed_count integer NOT NULL DEFAULT 0,
  warning_count integer NOT NULL DEFAULT 0,
  failed_count integer NOT NULL DEFAULT 0,
  waived_count integer NOT NULL DEFAULT 0,
  actor text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS delivery_precheck_runs_env_ver_idx
  ON delivery_precheck_runs(env_id, version_id, created_at DESC);

CREATE TABLE IF NOT EXISTS delivery_precheck_items (
  id text PRIMARY KEY,
  run_id text NOT NULL REFERENCES delivery_precheck_runs(id) ON DELETE CASCADE,
  category text NOT NULL,
  target_host text NOT NULL DEFAULT '',
  service_name text NOT NULL DEFAULT '',
  check_name text NOT NULL,
  status text NOT NULL CHECK (status IN ('passed', 'warning', 'failed', 'waived')),
  message text NOT NULL DEFAULT '',
  details jsonb NOT NULL DEFAULT '{}'::jsonb,
  waived_by text NOT NULL DEFAULT '',
  waive_reason text NOT NULL DEFAULT '',
  waived_at timestamptz,
  checked_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS delivery_precheck_items_run_idx
  ON delivery_precheck_items(run_id, category, target_host);

CREATE TABLE IF NOT EXISTS delivery_live_inventory (
  env_id text NOT NULL,
  service_name text NOT NULL,
  target_key text NOT NULL,
  target_kind text NOT NULL DEFAULT 'host' CHECK (target_kind IN ('host', 'container')),
  product text NOT NULL DEFAULT '',
  version text NOT NULL DEFAULT '',
  version_id text NOT NULL DEFAULT '',
  previous_version text NOT NULL DEFAULT '',
  previous_version_id text NOT NULL DEFAULT '',
  template_ref text NOT NULL DEFAULT '',
  template_version text NOT NULL DEFAULT '',
  artifact_digest text NOT NULL DEFAULT '',
  param_snapshot_digest text NOT NULL DEFAULT '',
  running_replicas integer NOT NULL DEFAULT 1,
  running_spec jsonb NOT NULL DEFAULT '{}'::jsonb,
  managed_files jsonb NOT NULL DEFAULT '{}'::jsonb,
  expected_process text NOT NULL DEFAULT '',
  last_execution_id text NOT NULL DEFAULT '',
  last_check_status text NOT NULL DEFAULT '',
  last_check_at timestamptz,
  source_status text NOT NULL DEFAULT 'verified' CHECK (source_status IN ('verified', 'inferred', 'reconciled')),
  confirmed_by text NOT NULL DEFAULT '',
  confirmed_at timestamptz,
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (env_id, service_name, target_key)
);
CREATE INDEX IF NOT EXISTS delivery_live_inventory_env_prod_idx
  ON delivery_live_inventory(env_id, product, service_name);
`

// ExternalEventsSchema defines Migration v163 for tracking non-delivery changes
// (releases, deploy stacks, ops jobs, stack ops) on hosts present in delivery_live_inventory (B09).
const ExternalEventsSchema = `
CREATE TABLE IF NOT EXISTS delivery_live_inventory_events (
  id text PRIMARY KEY,
  env_id text NOT NULL,
  target_key text NOT NULL,
  source_kind text NOT NULL CHECK (source_kind IN ('release', 'deploy_stack', 'ops_job', 'stack_ops')),
  run_id text NOT NULL DEFAULT '',
  summary text NOT NULL DEFAULT '',
  actor text NOT NULL DEFAULT '',
  at timestamptz NOT NULL DEFAULT now(),
  acknowledged_by text NOT NULL DEFAULT '',
  acknowledged_at timestamptz
);
CREATE INDEX IF NOT EXISTS delivery_live_inventory_events_unack_idx
  ON delivery_live_inventory_events(env_id, target_key, at DESC)
  WHERE acknowledged_at IS NULL;
`

// PrecheckInputAndConnectionsSchema (Migration v168, B15) adds input_digest onto
// delivery_precheck_runs for staleness binding and adds manifest-declared connections
// onto delivery_product_versions and connection_name onto delivery_version_services.
const PrecheckInputAndConnectionsSchema = `
ALTER TABLE delivery_precheck_runs
  ADD COLUMN IF NOT EXISTS input_digest text NOT NULL DEFAULT '';

ALTER TABLE delivery_product_versions
  ADD COLUMN IF NOT EXISTS connections jsonb NOT NULL DEFAULT '[]'::jsonb;

ALTER TABLE delivery_version_services
  ADD COLUMN IF NOT EXISTS connection_name text NOT NULL DEFAULT '';
`

// InferredCleanupSchema defines Migration v189: drop unconfirmed inferred
// inventory rows written before inference knew the product and the host
// (they carried no product or the placeholder host "inferred-host", so no
// page or plan could use them). Running the inference again rebuilds them.
const InferredCleanupSchema = `
DELETE FROM delivery_live_inventory
 WHERE source_status='inferred' AND (product='' OR target_key='inferred-host');
`

// PrecheckScopeSchema defines Migration v191: a precheck can cover only the
// services one delivery project deploys (D-05). Existing runs keep an empty
// scope, which means the whole version.
const PrecheckScopeSchema = `
ALTER TABLE delivery_precheck_runs ADD COLUMN IF NOT EXISTS project_id text NOT NULL DEFAULT '';
ALTER TABLE delivery_precheck_runs ADD COLUMN IF NOT EXISTS services jsonb NOT NULL DEFAULT '[]'::jsonb;
`

// InventoryTargetIndex supports host membership checks without the service
// name, which separates environment and target in the inventory primary key.
const InventoryTargetIndex = `
CREATE INDEX IF NOT EXISTS delivery_live_inventory_target_idx
 ON delivery_live_inventory(env_id, target_key);
`
