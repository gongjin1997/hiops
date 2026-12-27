package environment

import "hiops/internal/store"

// ConfigConvergenceControlSchema migrates any existing central parameter_sets/parameter_history and
// config_sets/config_versions/config_origins rows into the converged Config Center & Config Files tables,
// drops the redundant legacy tables, and splits projects.environment_settings JSON into explicit columns (方案 6.5).
const ConfigConvergenceControlSchema = `
DO $$
DECLARE
 c record;
BEGIN
 -- 1. Migrate existing config_sets / config_versions / config_origins into unified config_file / config_revision tables.
 IF to_regclass('` + store.BootstrapTablePrefix + `config_file') IS NOT NULL
    AND to_regclass('` + store.BootstrapTablePrefix + `config_revision') IS NOT NULL THEN
  IF to_regclass('config_sets') IS NOT NULL THEN
   INSERT INTO ` + store.BootstrapTablePrefix + `config_file(
    id, appid, project_id, group_name, environment, file_name, file_kind, description, current_version, created_by, updated_by
   )
   SELECT id, project_id, project_id, environment, environment, name, 'release', '', current_version, 'migration', 'migration'
   FROM config_sets
   ON CONFLICT (id) DO NOTHING;
  END IF;

  IF to_regclass('config_versions') IS NOT NULL THEN
   INSERT INTO ` + store.BootstrapTablePrefix + `config_file(
    id, appid, project_id, group_name, environment, file_name, file_kind, description, current_version, created_by, updated_by
   )
   SELECT DISTINCT ON (config_id) config_id, project_id, project_id, environment, environment, name, 'release', '', version, 'migration', 'migration'
   FROM config_versions
   ORDER BY config_id, version DESC
   ON CONFLICT (id) DO NOTHING;

   IF to_regclass('config_origins') IS NOT NULL THEN
    INSERT INTO ` + store.BootstrapTablePrefix + `config_revision(
     file_id, revision, version_id, contents, content_encoding, source_kind, source_ref, created_by
    )
    SELECT v.config_id, v.version, v.id, convert_to(v.content, 'UTF8'), 'utf8',
           coalesce(o.source_kind, ''), coalesce(o.source_ref, ''), 'migration'
    FROM config_versions v
    LEFT JOIN config_origins o ON o.version_id = v.id
    ON CONFLICT (file_id, revision) DO NOTHING;
   ELSE
    INSERT INTO ` + store.BootstrapTablePrefix + `config_revision(
     file_id, revision, version_id, contents, content_encoding, created_by
    )
    SELECT v.config_id, v.version, v.id, convert_to(v.content, 'UTF8'), 'utf8', 'migration'
    FROM config_versions v
    ON CONFLICT (file_id, revision) DO NOTHING;
   END IF;
  END IF;
 END IF;

 -- 2. Migrate existing parameter_sets / parameter_history into legacy_config_center_docs / config_item_histories.
 IF to_regclass('legacy_config_center_docs') IS NOT NULL AND to_regclass('parameter_sets') IS NOT NULL THEN
  INSERT INTO legacy_config_center_docs(kind, id, payload)
  SELECT 'ops_configlabel_t',
         'paramset:' || project_id || ':' || environment || ':' || tag,
         jsonb_build_object(
          'confId', 'paramset:' || project_id || ':' || environment || ':' || tag,
          'labelName', environment || '/' || tag,
          'attribute', 'parameter_set',
          'appId', project_id,
          'environment', environment,
          'tag', tag,
          'revision', revision,
          'body', body,
          'createdBy', 'migration',
          'lastUpdatedBy', 'migration'
         )
  FROM parameter_sets
  ON CONFLICT (kind, id) DO NOTHING;
 END IF;

 IF to_regclass('config_item_histories') IS NOT NULL AND to_regclass('parameter_history') IS NOT NULL THEN
  INSERT INTO config_item_histories(project_id, conf_id, environment, tag, revision, body, actor, created_at)
  SELECT project_id, 'paramset:' || project_id || ':' || environment || ':' || tag, environment, tag, revision, body, actor, at
  FROM parameter_history
  ON CONFLICT (project_id, conf_id, revision) DO NOTHING;
 END IF;

 -- 3. Drop foreign keys on relay_releases referencing config_versions before dropping redundant config tables.
 IF to_regclass('relay_releases') IS NOT NULL THEN
  FOR c IN
   SELECT conname FROM pg_constraint
   WHERE conrelid = 'relay_releases'::regclass
     AND contype = 'f'
     AND confrelid = to_regclass('config_versions')
  LOOP
   EXECUTE format('ALTER TABLE relay_releases DROP CONSTRAINT IF EXISTS %I', c.conname);
  END LOOP;
 END IF;

 DROP TABLE IF EXISTS config_origins;
 DROP TABLE IF EXISTS config_versions;
 DROP TABLE IF EXISTS config_sets;
 DROP TABLE IF EXISTS parameter_history;
 DROP TABLE IF EXISTS parameter_sets;
END $$;

-- 4. Split free-form projects.environment_settings JSON into explicit typed settings columns (方案 6.5).
ALTER TABLE projects
 ADD COLUMN IF NOT EXISTS default_target_protected boolean NOT NULL DEFAULT false,
 ADD COLUMN IF NOT EXISTS maintenance_readonly boolean NOT NULL DEFAULT false,
 ADD COLUMN IF NOT EXISTS change_approval_required boolean NOT NULL DEFAULT false;

DO $$
BEGIN
 IF EXISTS (
  SELECT 1 FROM information_schema.columns
  WHERE table_schema = current_schema() AND table_name = 'projects' AND column_name = 'environment_settings'
 ) THEN
  UPDATE projects
  SET maintenance_readonly = COALESCE((environment_settings->>'readOnlyWindow')::boolean, false)
  WHERE environment_settings ? 'readOnlyWindow' AND jsonb_typeof(environment_settings->'readOnlyWindow') = 'boolean';

  UPDATE projects
  SET change_approval_required = COALESCE((environment_settings->>'changeApprovalRequired')::boolean, false)
  WHERE environment_settings ? 'changeApprovalRequired' AND jsonb_typeof(environment_settings->'changeApprovalRequired') = 'boolean';
 END IF;

 UPDATE projects p
 SET default_target_protected = (p.environment_class = 'production') OR EXISTS(
  SELECT 1 FROM project_environments pe
  WHERE pe.project_id = p.id
    AND pe.slug = COALESCE(p.environment_default_target, 'production')
    AND pe.protected
 );

 ALTER TABLE projects DROP COLUMN IF EXISTS environment_settings;
END $$;
`
