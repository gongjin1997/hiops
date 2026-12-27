package software

import (
	"hiops/internal/store"
)

// UnifiedArtifactSchema creates the single software_artifacts table (方案 6.6, 迁移对照 4.1/4.3),
// protects published release artifacts against modification/deletion, attaches manual upload cleanup,
// migrates ops_file_t, ops_soft_version_manager_t, ops_softversion_package_relations_t, and
// template attachment documents into software_artifacts, and drops the legacy software tables.
var UnifiedArtifactSchema = `
CREATE TABLE IF NOT EXISTS software_artifacts (
 id text PRIMARY KEY,
 project_id text NOT NULL DEFAULT '',
 app_id text NOT NULL DEFAULT '',
 artifact_type text NOT NULL DEFAULT 'repository'
  CHECK (artifact_type IN ('repository','manual_upload','kitting','release','template_attachment','software_version')),
 name text NOT NULL DEFAULT '',
 version text NOT NULL DEFAULT '',
 filename text NOT NULL DEFAULT '',
 digest text NOT NULL DEFAULT '',
 size_bytes bigint NOT NULL DEFAULT 0,
 storage_kind text NOT NULL DEFAULT 'object_store'
  CHECK (storage_kind IN ('object_store','local','inline','registry')),
 storage_location text NOT NULL DEFAULT '',
 source text NOT NULL DEFAULT '',
 file_type text NOT NULL DEFAULT '',
 release_notes text NOT NULL DEFAULT '',
 signature_url text NOT NULL DEFAULT '',
 s3_file_oid text NOT NULL DEFAULT '',
 body bytea,
 metadata jsonb NOT NULL DEFAULT '{}'::jsonb,
 created_by text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL DEFAULT now(),
 updated_by text NOT NULL DEFAULT '',
 updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS software_artifacts_project_type_idx
 ON software_artifacts(project_id, artifact_type, created_at DESC, id);
CREATE INDEX IF NOT EXISTS software_artifacts_app_location_idx
 ON software_artifacts(app_id, storage_location, created_at DESC);
CREATE INDEX IF NOT EXISTS software_artifacts_location_idx
 ON software_artifacts(storage_location, created_at DESC);
CREATE UNIQUE INDEX IF NOT EXISTS software_artifacts_release_unique_idx
 ON software_artifacts(project_id, name, version)
 WHERE artifact_type = 'release';

CREATE OR REPLACE FUNCTION deny_immutable_release_artifact() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF OLD.artifact_type = 'release' THEN
  RAISE EXCEPTION '已固定的版本或决策记录不可覆盖' USING ERRCODE='23514', CONSTRAINT='relay_immutable_revision';
 END IF;
 IF TG_OP = 'DELETE' THEN
  RETURN OLD;
 END IF;
 RETURN NEW;
END $$;
DROP TRIGGER IF EXISTS immutable_release_software_artifacts ON software_artifacts;
CREATE TRIGGER immutable_release_software_artifacts
 BEFORE UPDATE OR DELETE ON software_artifacts
 FOR EACH ROW EXECUTE FUNCTION deny_immutable_release_artifact();

CREATE OR REPLACE FUNCTION clean_manual_artifact_upload() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF OLD.source = 'ManualUpload' THEN
  IF to_regclass('` + store.BootstrapTablePrefix + `manual_upload') IS NOT NULL THEN
   EXECUTE 'DELETE FROM ` + store.BootstrapTablePrefix + `manual_upload WHERE record_id = $1' USING OLD.id;
  END IF;
  IF NOT EXISTS (
   SELECT 1 FROM software_artifacts
   WHERE artifact_type <> 'software_version' AND app_id = OLD.app_id AND storage_location = OLD.storage_location
  ) AND to_regclass('` + store.BootstrapTablePrefix + `transfer_file') IS NOT NULL THEN
   EXECUTE 'DELETE FROM ` + store.BootstrapTablePrefix + `transfer_file WHERE appid = $1 AND pathname = $2'
    USING OLD.app_id, '/' || OLD.storage_location;
  END IF;
 END IF;
 RETURN OLD;
END $$;
DROP TRIGGER IF EXISTS removed_manual_software_artifact ON software_artifacts;
CREATE TRIGGER removed_manual_software_artifact
 AFTER DELETE ON software_artifacts
 FOR EACH ROW EXECUTE FUNCTION clean_manual_artifact_upload();

DO $$
BEGIN
 -- 1. Migrate ops_file_t into software_artifacts.
 IF to_regclass('ops_file_t') IS NOT NULL THEN
  EXECUTE 'DROP TRIGGER IF EXISTS ` + store.BootstrapTablePrefix + `removed_manual_object ON ops_file_t';
  INSERT INTO software_artifacts(
   id, project_id, app_id, artifact_type, name, version, filename, digest, size_bytes,
   storage_kind, storage_location, source, file_type, release_notes, signature_url, s3_file_oid,
   metadata, created_by, created_at, updated_by, updated_at
  )
  SELECT
   id,
   coalesce(appid, ''),
   coalesce(appid, ''),
   CASE WHEN source = 'ManualUpload' THEN 'manual_upload' ELSE 'repository' END,
   coalesce(file_name, ''),
   coalesce(version, ''),
   coalesce(file_name, ''),
   coalesce(file_md5, ''),
   CASE WHEN coalesce(file_size, '') ~ '^[0-9]+$' THEN file_size::bigint ELSE 0 END,
   CASE WHEN lower(coalesce(source, '')) = 'local' THEN 'local' ELSE 'object_store' END,
   coalesce(file_url, ''),
   coalesce(source, ''),
   coalesce(type, ''),
   coalesce(body, ''),
   coalesce(signature_url, ''),
   coalesce(s3_file_oid, ''),
   CASE WHEN coalesce(file_size, '') <> '' AND file_size !~ '^[0-9]+$'
        THEN jsonb_build_object('rawSize', file_size)
        ELSE '{}'::jsonb END,
   coalesce(created_by, ''),
   coalesce(created_date, now()),
   coalesce(last_updated_by, ''),
   coalesce(last_updated_date, created_date, now())
  FROM ops_file_t
  ON CONFLICT (id) DO NOTHING;
 END IF;

 -- 2. Migrate ops_soft_version_manager_t (with package links) into software_artifacts.
 IF to_regclass('ops_soft_version_manager_t') IS NOT NULL THEN
  IF to_regclass('ops_softversion_package_relations_t') IS NOT NULL THEN
   INSERT INTO software_artifacts(
    id, project_id, app_id, artifact_type, name, version, filename,
    storage_kind, storage_location, source, file_type, release_notes,
    metadata, created_by, created_at, updated_by, updated_at
   )
   SELECT
    v.id,
    coalesce(v.project_id, v.appid, ''),
    coalesce(v.appid, ''),
    'software_version',
    coalesce(v.micro_service, v.file_name, ''),
    coalesce(v.version_no, ''),
    coalesce(v.file_name, ''),
    CASE WHEN lower(coalesce(v.source, '')) = 'local' THEN 'local' ELSE 'object_store' END,
    coalesce(v.file_url, ''),
    coalesce(v.source, ''),
    coalesce(v.version_type, ''),
    coalesce(v.change_content, ''),
    jsonb_strip_nulls(jsonb_build_object(
     'projectId', v.project_id,
     'projectName', v.project_name,
     'microService', v.micro_service,
     'fourType', v.four_type,
     'fourNumber', v.four_number,
     'tag', v.tag,
     'planImplementer', v.plan_implementer,
     'releaseTime', v.release_time::text,
     'linkedArtifactId', (SELECT r.file_id FROM ops_softversion_package_relations_t r WHERE r.external_id = v.id LIMIT 1)
    )),
    coalesce(v.created_by, ''),
    coalesce(v.created_date, now()),
    coalesce(v.last_updated_by, ''),
    coalesce(v.last_updated_date, v.created_date, now())
   FROM ops_soft_version_manager_t v
   ON CONFLICT (id) DO NOTHING;
  ELSE
   INSERT INTO software_artifacts(
    id, project_id, app_id, artifact_type, name, version, filename,
    storage_kind, storage_location, source, file_type, release_notes,
    metadata, created_by, created_at, updated_by, updated_at
   )
   SELECT
    v.id,
    coalesce(v.project_id, v.appid, ''),
    coalesce(v.appid, ''),
    'software_version',
    coalesce(v.micro_service, v.file_name, ''),
    coalesce(v.version_no, ''),
    coalesce(v.file_name, ''),
    CASE WHEN lower(coalesce(v.source, '')) = 'local' THEN 'local' ELSE 'object_store' END,
    coalesce(v.file_url, ''),
    coalesce(v.source, ''),
    coalesce(v.version_type, ''),
    coalesce(v.change_content, ''),
    jsonb_strip_nulls(jsonb_build_object(
     'projectId', v.project_id,
     'projectName', v.project_name,
     'microService', v.micro_service,
     'fourType', v.four_type,
     'fourNumber', v.four_number,
     'tag', v.tag,
     'planImplementer', v.plan_implementer,
     'releaseTime', v.release_time::text
    )),
    coalesce(v.created_by, ''),
    coalesce(v.created_date, now()),
    coalesce(v.last_updated_by, ''),
    coalesce(v.last_updated_date, v.created_date, now())
   FROM ops_soft_version_manager_t v
   ON CONFLICT (id) DO NOTHING;
  END IF;
 END IF;

 -- 3. Preserve any orphan package relations as externalRefs metadata on the referenced artifact.
 IF to_regclass('ops_softversion_package_relations_t') IS NOT NULL THEN
  UPDATE software_artifacts a
  SET metadata = jsonb_set(
   coalesce(a.metadata, '{}'::jsonb),
   '{externalRefs}',
   coalesce(a.metadata->'externalRefs', '[]'::jsonb) || sub.refs
  )
  FROM (
   SELECT r.file_id, jsonb_agg(r.external_id) AS refs
   FROM ops_softversion_package_relations_t r
   WHERE r.file_id IS NOT NULL
     AND NOT EXISTS (
      SELECT 1 FROM software_artifacts v
      WHERE v.artifact_type = 'software_version' AND v.id = r.external_id
     )
   GROUP BY r.file_id
  ) sub
  WHERE a.id = sub.file_id AND a.artifact_type <> 'release';
 END IF;

 -- 4. Migrate template attachment documents into software_artifacts.
 IF to_regclass('` + store.BootstrapTablePrefix + `deployment_doc') IS NOT NULL THEN
  INSERT INTO software_artifacts(
   id, project_id, app_id, artifact_type, name, filename, digest, size_bytes,
   storage_kind, storage_location, source, body, metadata, created_by, updated_by
  )
  SELECT
   d.id,
   coalesce(d.payload->>'appId', ''),
   coalesce(d.payload->>'appId', ''),
   'template_attachment',
   coalesce(d.payload->>'name', ''),
   coalesce(d.payload->>'name', ''),
   CASE WHEN coalesce(d.payload->>'content', '') <> ''
        THEN encode(sha256(decode(d.payload->>'content', 'base64')), 'hex')
        ELSE '' END,
   CASE WHEN coalesce(d.payload->>'content', '') <> ''
        THEN octet_length(decode(d.payload->>'content', 'base64'))
        ELSE 0 END,
   'inline',
   d.id,
   'TemplateAttachment',
   CASE WHEN coalesce(d.payload->>'content', '') <> ''
        THEN decode(d.payload->>'content', 'base64')
        ELSE NULL END,
   CASE WHEN coalesce(d.payload->>'filePath', '') <> ''
        THEN jsonb_build_object('filePath', d.payload->>'filePath')
        ELSE '{}'::jsonb END,
   'migration',
   'migration'
  FROM ` + store.BootstrapTablePrefix + `deployment_doc d
  WHERE d.family = 'appdeploy_attachment'
  ON CONFLICT (id) DO NOTHING;

  DELETE FROM ` + store.BootstrapTablePrefix + `deployment_doc WHERE family = 'appdeploy_attachment';
 END IF;

 DROP TABLE IF EXISTS ops_softversion_package_relations_t;
 DROP TABLE IF EXISTS ops_soft_version_manager_t;
 DROP TABLE IF EXISTS ops_file_t;
 DROP FUNCTION IF EXISTS ` + store.BootstrapTablePrefix + `clean_manual_upload();
END $$;
`

// UnifiedArtifactControlSchema migrates central release artifacts rows into each environment's
// software_artifacts table, removes relay_releases foreign keys referencing artifacts, and drops
// the redundant central artifacts table (方案 6.6 / 迁移对照 4.1).
var UnifiedArtifactControlSchema = `
DO $$
DECLARE
 rec record;
 c record;
 target_schema text;
BEGIN
 IF to_regclass('artifacts') IS NOT NULL THEN
  FOR rec IN SELECT DISTINCT project_id FROM artifacts LOOP
   target_schema := NULL;
   IF to_regclass('` + store.BootstrapTablePrefix + `environment_storage') IS NOT NULL THEN
    SELECT namespace INTO target_schema
    FROM ` + store.BootstrapTablePrefix + `environment_storage
    WHERE environment_id = rec.project_id;
   END IF;
   IF target_schema IS NULL OR to_regclass(format('%I.software_artifacts', target_schema)) IS NULL THEN
    target_schema := current_schema();
   END IF;
   IF to_regclass(format('%I.software_artifacts', target_schema)) IS NOT NULL THEN
    EXECUTE format(
     'INSERT INTO %I.software_artifacts(
       id, project_id, app_id, artifact_type, name, version, filename, digest, size_bytes,
       storage_kind, storage_location, source, body, created_by, updated_by
      )
      SELECT id, project_id, project_id, ''release'', name, version, filename, sha256,
             coalesce(octet_length(body), 0), ''inline'', ''inline://'' || id, ''Release'',
             body, ''migration'', ''migration''
      FROM artifacts
      WHERE project_id = $1
      ON CONFLICT (id) DO NOTHING',
     target_schema
    ) USING rec.project_id;
   END IF;
  END LOOP;
 END IF;

 IF to_regclass('relay_releases') IS NOT NULL AND to_regclass('artifacts') IS NOT NULL THEN
  FOR c IN
   SELECT conname FROM pg_constraint
   WHERE conrelid = 'relay_releases'::regclass
     AND contype = 'f'
     AND confrelid = to_regclass('artifacts')
  LOOP
   EXECUTE format('ALTER TABLE relay_releases DROP CONSTRAINT IF EXISTS %I', c.conname);
  END LOOP;
 END IF;

 DROP TABLE IF EXISTS artifacts;
END $$;
`
