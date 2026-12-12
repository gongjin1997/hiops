package parameter

// ParamHistoryAndOrphanCheckSchema defines Migration v159 (P5-24 G04 & K02):
//  1. Creates the unified delivery_param_history ledger recording every environment,
//     service, specification, and site-plan parameter mutation with sensitive values redacted.
//  2. Records any existing orphan global parameters (appid not matching any environment
//     or 'ALL') into upgrade_leftovers without deleting them (K02).
const ParamHistoryAndOrphanCheckSchema = `
CREATE TABLE IF NOT EXISTS delivery_param_history (
  id text PRIMARY KEY,
  env_id text NOT NULL,
  category text NOT NULL CHECK (category IN ('global','service','spec','site_plan')),
  scope text NOT NULL DEFAULT '',
  service_name text NOT NULL DEFAULT '',
  param_key text NOT NULL,
  action text NOT NULL CHECK (action IN ('create','update','delete','import')),
  old_value text NOT NULL DEFAULT '',
  new_value text NOT NULL DEFAULT '',
  sensitive boolean NOT NULL DEFAULT false,
  description text NOT NULL DEFAULT '',
  actor_id text NOT NULL DEFAULT '',
  actor_name text NOT NULL DEFAULT '',
  created_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS delivery_param_history_env_time_idx
  ON delivery_param_history(env_id, created_at DESC, id);

DO $$
BEGIN
  IF to_regclass('delivery_parameter_versions') IS NOT NULL
     AND to_regclass('upgrade_leftovers') IS NOT NULL
     AND to_regclass('env_environments') IS NOT NULL THEN
    INSERT INTO upgrade_leftovers(migration, category, environment_id, source, item_key, reason, payload)
    SELECT 159,
           'orphan_delivery_param',
           '',
           'delivery_parameter_versions',
           coalesce(p.appid, '') || '/' || p.key_name,
           '工程全局参数所属应用不在本实例环境列表中，请核对后清理或迁入对应环境',
           jsonb_build_object('id', p.id, 'appid', coalesce(p.appid, ''), 'keyName', p.key_name)
    FROM delivery_parameter_versions p
    WHERE p.parameter_type = 'global'
      AND p.version_tag = 'last'
      AND upper(coalesce(p.appid, '')) <> 'ALL'
      AND coalesce(p.appid, '') <> ''
      AND NOT EXISTS (SELECT 1 FROM env_environments e WHERE e.id = p.appid)
      AND NOT EXISTS (
        SELECT 1 FROM upgrade_leftovers u
        WHERE u.migration = 159
          AND u.category = 'orphan_delivery_param'
          AND u.item_key = coalesce(p.appid, '') || '/' || p.key_name
      );
  END IF;
END $$;
`
