package artifact

import (
	hiopsstore "hiops/internal/store"
)

// UnifiedArtifactRulesSchema creates the single shared artifact ruleset and rule tables
// (delivery_artifact_rulesets and delivery_artifact_rules, 方案 6.6 / 迁移对照 4.1 / ISS-09),
// merges existing delivery ("model") and ops ("foundation") rulesets with delivery winning
// on name/id conflict (方案 10.1), repoints ops_project_category_t to delivery_artifact_rulesets,
// and drops the legacy dual-family path rule tables.
var UnifiedArtifactRulesSchema = `
CREATE TABLE IF NOT EXISTS delivery_artifact_rulesets (
 id text PRIMARY KEY,
 name text NOT NULL UNIQUE,
 description text NOT NULL DEFAULT '',
 creator text NOT NULL DEFAULT '',
 updater text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE IF NOT EXISTS delivery_artifact_rules (
 id text PRIMARY KEY,
 ruleset_id text NOT NULL REFERENCES delivery_artifact_rulesets(id) ON DELETE CASCADE,
 name text NOT NULL,
 name_cn text NOT NULL DEFAULT '',
 storage_rule text NOT NULL DEFAULT '',
 registry_rule text NOT NULL DEFAULT '',
 variables jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(variables) = 'array'),
 creator text NOT NULL DEFAULT '',
 updater text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE (ruleset_id, name)
);
CREATE INDEX IF NOT EXISTS delivery_artifact_rules_time_idx
 ON delivery_artifact_rules(ruleset_id, updated_at, id);

DO $$
DECLARE
 c record;
BEGIN
 IF to_regclass('` + hiopsstore.BootstrapTablePrefix + `path_ruleset') IS NOT NULL THEN
  -- 1. Delivery ("model") rulesets win on id or name conflict (方案 10.1).
  INSERT INTO delivery_artifact_rulesets(id, name, description, creator, updater, created_at, updated_at)
  SELECT id, name, coalesce(description, ''), creator, updater, created_at, updated_at
  FROM ` + hiopsstore.BootstrapTablePrefix + `path_ruleset
  WHERE family = 'model'
  ORDER BY created_at, id
  ON CONFLICT DO NOTHING;

  -- 2. Non-delivery ("foundation") rulesets fill remaining unique entries.
  INSERT INTO delivery_artifact_rulesets(id, name, description, creator, updater, created_at, updated_at)
  SELECT id, name, coalesce(description, ''), creator, updater, created_at, updated_at
  FROM ` + hiopsstore.BootstrapTablePrefix + `path_ruleset
  WHERE family <> 'model'
  ORDER BY created_at, id
  ON CONFLICT DO NOTHING;

  IF to_regclass('` + hiopsstore.BootstrapTablePrefix + `path_rule') IS NOT NULL THEN
   -- 3. Delivery ("model") rules first.
   INSERT INTO delivery_artifact_rules(
    id, ruleset_id, name, name_cn, storage_rule, registry_rule, variables,
    creator, updater, created_at, updated_at
   )
   SELECT r.id, target_rs.id, r.name, coalesce(r.name_cn, ''), coalesce(r.` + hiopsstore.BootstrapStoreRule + `, ''),
          coalesce(r.` + hiopsstore.BootstrapRegistryRule + `, ''), r.variables,
          r.creator, r.updater, r.created_at, r.updated_at
   FROM ` + hiopsstore.BootstrapTablePrefix + `path_rule r
   JOIN ` + hiopsstore.BootstrapTablePrefix + `path_ruleset old_rs
     ON old_rs.family = r.family AND old_rs.id = r.ruleset_id
   JOIN delivery_artifact_rulesets target_rs
     ON target_rs.id = old_rs.id OR target_rs.name = old_rs.name
   WHERE r.family = 'model'
   ORDER BY r.created_at, r.id
   ON CONFLICT DO NOTHING;

   -- 4. Non-delivery ("foundation") rules second (delivery wins on (ruleset_id, name) or id conflict).
   INSERT INTO delivery_artifact_rules(
    id, ruleset_id, name, name_cn, storage_rule, registry_rule, variables,
    creator, updater, created_at, updated_at
   )
   SELECT r.id, target_rs.id, r.name, coalesce(r.name_cn, ''), coalesce(r.` + hiopsstore.BootstrapStoreRule + `, ''),
          coalesce(r.` + hiopsstore.BootstrapRegistryRule + `, ''), r.variables,
          r.creator, r.updater, r.created_at, r.updated_at
   FROM ` + hiopsstore.BootstrapTablePrefix + `path_rule r
   JOIN ` + hiopsstore.BootstrapTablePrefix + `path_ruleset old_rs
     ON old_rs.family = r.family AND old_rs.id = r.ruleset_id
   JOIN delivery_artifact_rulesets target_rs
     ON target_rs.id = old_rs.id OR target_rs.name = old_rs.name
   WHERE r.family <> 'model'
   ORDER BY r.created_at, r.id
   ON CONFLICT DO NOTHING;
  END IF;
 END IF;

 -- 5. Repoint ops_project_category_t from dual-family path_ruleset to delivery_artifact_rulesets.
 IF to_regclass('ops_project_category_t') IS NOT NULL THEN
  FOR c IN
   SELECT conname FROM pg_constraint
   WHERE conrelid = 'ops_project_category_t'::regclass
     AND contype = 'f'
     AND (
       (to_regclass('` + hiopsstore.BootstrapTablePrefix + `path_ruleset') IS NOT NULL
        AND confrelid = to_regclass('` + hiopsstore.BootstrapTablePrefix + `path_ruleset'))
       OR confrelid = to_regclass('delivery_artifact_rulesets')
     )
  LOOP
   EXECUTE format('ALTER TABLE ops_project_category_t DROP CONSTRAINT IF EXISTS %I', c.conname);
  END LOOP;

  IF to_regclass('` + hiopsstore.BootstrapTablePrefix + `path_ruleset') IS NOT NULL THEN
   UPDATE ops_project_category_t cat
   SET rulesetid = target_rs.id
   FROM ` + hiopsstore.BootstrapTablePrefix + `path_ruleset old_rs
   JOIN delivery_artifact_rulesets target_rs ON target_rs.name = old_rs.name
   WHERE cat.rulesetid = old_rs.id
     AND NOT EXISTS (SELECT 1 FROM delivery_artifact_rulesets cur WHERE cur.id = cat.rulesetid);
  END IF;

  ALTER TABLE ops_project_category_t DROP COLUMN IF EXISTS ruleset_family;
  ALTER TABLE ops_project_category_t
   ADD CONSTRAINT ops_project_category_ruleset_fk
   FOREIGN KEY (rulesetid) REFERENCES delivery_artifact_rulesets(id);
 END IF;

 DROP TABLE IF EXISTS ` + hiopsstore.BootstrapTablePrefix + `path_rule;
 DROP TABLE IF EXISTS ` + hiopsstore.BootstrapTablePrefix + `path_ruleset;
END $$;
`
