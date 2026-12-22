package version

// Schema defines Migration v147 for the platform-level Product Version library (方案 5.8 & 6.14, P5-16).
// Immutable once imported; supports both platform-scoped Manifest v2 versions (Decision D2)
// and read-only env_local versions synthesized from Manifest v1 + delivery_services.
const Schema = `
CREATE TABLE IF NOT EXISTS delivery_product_versions (
  id text PRIMARY KEY,
  product text NOT NULL,
  name text NOT NULL DEFAULT '',
  version text NOT NULL,
  format_version integer NOT NULL DEFAULT 2 CHECK (format_version IN (1, 2)),
  scope text NOT NULL DEFAULT 'platform' CHECK (scope IN ('platform', 'env_local')),
  env_id text NOT NULL DEFAULT '',
  description text NOT NULL DEFAULT '',
  manifest_sha256 text NOT NULL,
  manifest_json jsonb NOT NULL DEFAULT '{}'::jsonb,
  upgrade_from jsonb NOT NULL DEFAULT '[]'::jsonb,
  signature text NOT NULL DEFAULT '',
  signature_alg text NOT NULL DEFAULT '',
  signed_verified boolean NOT NULL DEFAULT false,
  source_dir text NOT NULL DEFAULT '',
  created_by text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE(product, version, scope, env_id)
);
CREATE INDEX IF NOT EXISTS delivery_product_versions_prod_idx
  ON delivery_product_versions(product, created_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS delivery_product_versions_env_idx
  ON delivery_product_versions(env_id, created_at DESC) WHERE env_id <> '';

CREATE TABLE IF NOT EXISTS delivery_version_services (
  id text PRIMARY KEY,
  version_id text NOT NULL REFERENCES delivery_product_versions(id) ON DELETE CASCADE,
  service_name text NOT NULL,
  app text NOT NULL DEFAULT '',
  tier text NOT NULL DEFAULT 'M3' CHECK (tier IN ('M1', 'M2', 'M3')),
  depends_on jsonb NOT NULL DEFAULT '[]'::jsonb,
  deploy_mode text NOT NULL DEFAULT 'template' CHECK (deploy_mode IN ('template', 'release', 'container')),
  template_ref text NOT NULL DEFAULT '',
  template_doc jsonb NOT NULL DEFAULT '{}'::jsonb,
  artifact_refs jsonb NOT NULL DEFAULT '[]'::jsonb,
  default_replicas integer NOT NULL DEFAULT 1,
  default_spec jsonb NOT NULL DEFAULT '{}'::jsonb,
  deploy_timeout_seconds integer NOT NULL DEFAULT 600,
  failure_policy jsonb NOT NULL DEFAULT '{}'::jsonb,
  checks jsonb NOT NULL DEFAULT '[]'::jsonb,
  sql_file text NOT NULL DEFAULT '',
  sql_version text NOT NULL DEFAULT '',
  container_manifest text NOT NULL DEFAULT '',
  position integer NOT NULL DEFAULT 0,
  UNIQUE(version_id, service_name)
);
CREATE INDEX IF NOT EXISTS delivery_version_services_ver_idx
  ON delivery_version_services(version_id, position);

CREATE TABLE IF NOT EXISTS delivery_version_params (
  id text PRIMARY KEY,
  version_id text NOT NULL REFERENCES delivery_product_versions(id) ON DELETE CASCADE,
  param_key text NOT NULL,
  scope text NOT NULL DEFAULT 'environment' CHECK (scope IN ('environment', 'service')),
  service_name text NOT NULL DEFAULT '',
  param_type text NOT NULL DEFAULT 'string',
  required boolean NOT NULL DEFAULT false,
  default_value text NOT NULL DEFAULT '',
  sensitive boolean NOT NULL DEFAULT false,
  description text NOT NULL DEFAULT '',
  UNIQUE(version_id, scope, service_name, param_key)
);

CREATE TABLE IF NOT EXISTS delivery_version_scripts (
  id text PRIMARY KEY,
  version_id text NOT NULL REFERENCES delivery_product_versions(id) ON DELETE CASCADE,
  script_name text NOT NULL,
  service_name text NOT NULL DEFAULT '',
  script_type text NOT NULL DEFAULT 'shell',
  script_path text NOT NULL DEFAULT '',
  content text NOT NULL DEFAULT '',
  sha256 text NOT NULL,
  UNIQUE(version_id, script_name)
);

CREATE TABLE IF NOT EXISTS delivery_version_artifacts (
  id text PRIMARY KEY,
  version_id text NOT NULL REFERENCES delivery_product_versions(id) ON DELETE CASCADE,
  artifact_id text NOT NULL,
  artifact_type text NOT NULL DEFAULT 'file',
  name text NOT NULL DEFAULT '',
  service_name text NOT NULL DEFAULT '',
  artifact_version text NOT NULL DEFAULT '',
  rel_path text NOT NULL,
  pathname text NOT NULL DEFAULT '',
  tag_info text NOT NULL DEFAULT '',
  sha256 text NOT NULL,
  size_bytes bigint NOT NULL DEFAULT 0,
  storage_location text NOT NULL DEFAULT '',
  transferred boolean NOT NULL DEFAULT false,
  UNIQUE(version_id, artifact_id)
);

-- Tracks per-environment script approval decisions bound to a product version (问题 36).
CREATE TABLE IF NOT EXISTS delivery_version_script_approvals (
  env_id text NOT NULL,
  version_id text NOT NULL REFERENCES delivery_product_versions(id) ON DELETE CASCADE,
  script_name text NOT NULL,
  sha256 text NOT NULL,
  status text NOT NULL CHECK (status IN ('pending_approval', 'approved', 'rejected')),
  reused_existing boolean NOT NULL DEFAULT false,
  ops_script_id text NOT NULL DEFAULT '',
  approval_source text NOT NULL DEFAULT '',
  decided_by text NOT NULL DEFAULT '',
  comment text NOT NULL DEFAULT '',
  updated_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (env_id, version_id, script_name)
);
`

// DeployModeNoneSchema (Migration v153, B02 第 1 步) extends delivery_version_services.deploy_mode
// to allow explicit 'none' declarations for registration-only services that require no deployment.
const DeployModeNoneSchema = `
DO $$
DECLARE
  con_name text;
BEGIN
  FOR con_name IN
    SELECT c.conname
    FROM pg_constraint c
    WHERE c.conrelid = 'delivery_version_services'::regclass
      AND c.contype = 'c'
      AND pg_get_constraintdef(c.oid) ILIKE '%deploy_mode%'
  LOOP
    EXECUTE format('ALTER TABLE delivery_version_services DROP CONSTRAINT IF EXISTS %I', con_name);
  END LOOP;
  ALTER TABLE delivery_version_services
    ADD CONSTRAINT delivery_version_services_deploy_mode_chk
    CHECK (deploy_mode IN ('template', 'release', 'container', 'none'));
END $$;
`

// ScriptParamsSchema (Migration v155, B01) stores optional manifest-declared parameter keys
// per version script so platform registration computes accurate Agent param_rules.
const ScriptParamsSchema = `
ALTER TABLE delivery_version_scripts
  ADD COLUMN IF NOT EXISTS params jsonb NOT NULL DEFAULT '[]'::jsonb;
`

// ScriptActionSchema (Migration v162, B03) adds explicit action classification
// (install/upgrade/rollback/uninstall) to delivery_version_scripts and records
// the selected script_name on delivery_v2_plan_items for plan preview visibility.
const ScriptActionSchema = `
ALTER TABLE delivery_version_scripts
  ADD COLUMN IF NOT EXISTS action text NOT NULL DEFAULT 'install'
  CHECK (action IN ('install','upgrade','rollback','uninstall'));

ALTER TABLE delivery_v2_plan_items
  ADD COLUMN IF NOT EXISTS script_name text NOT NULL DEFAULT '';
`

// SQLRollbackSchema (Migration v164, B12) adds optional sql_rollback_file declaration
// for database services so rollbacks execute an explicit rollback SQL script instead of
// falsely idempotent-skipping the old forward SQL.
const SQLRollbackSchema = `
ALTER TABLE delivery_version_services
  ADD COLUMN IF NOT EXISTS sql_rollback_file text NOT NULL DEFAULT '';
`

// TwoPhaseAndFilesSchema (Migration v166, B16) adds two-phase import status onto
// delivery_product_versions and creates delivery_version_files storing verified SQL,
// rollback SQL, and container manifests inside the version library database.
const TwoPhaseAndFilesSchema = `
ALTER TABLE delivery_product_versions
  ADD COLUMN IF NOT EXISTS status text NOT NULL DEFAULT 'ready'
  CHECK (status IN ('importing', 'ready'));

CREATE TABLE IF NOT EXISTS delivery_version_files (
  id text PRIMARY KEY,
  version_id text NOT NULL REFERENCES delivery_product_versions(id) ON DELETE CASCADE,
  service_name text NOT NULL,
  kind text NOT NULL CHECK (kind IN ('sql', 'sql_rollback', 'container_manifest')),
  rel_path text NOT NULL,
  sha256 text NOT NULL,
  content text NOT NULL,
  UNIQUE(version_id, service_name, kind)
);
CREATE INDEX IF NOT EXISTS delivery_version_files_ver_idx
  ON delivery_version_files(version_id, service_name);
`

// VersionDisableSchema lets an administrator take an old version out of the
// picker for new delivery projects. Existing projects keep their version.
const VersionDisableSchema = `
ALTER TABLE delivery_product_versions ADD COLUMN IF NOT EXISTS disabled_at timestamptz;
ALTER TABLE delivery_product_versions ADD COLUMN IF NOT EXISTS disabled_by text NOT NULL DEFAULT '';
`
