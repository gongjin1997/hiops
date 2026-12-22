package software

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"hiops/internal/httpx"
	"hiops/internal/recordformat"
	"net/http"
	"strings"
	"time"

	"github.com/lib/pq"
	"hiops/internal/openapi"
	"hiops/internal/store"
)

func init() {
	schemas := map[string]any{}
	openapi.ReflectSchema(SoftwareArtifactCreateRequest{}, schemas)
	const base = "/environments/{project}/software-artifacts"
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "software_artifacts_v1",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"GET " + base:              {Tag: "ops", Summary: "查询软件仓库制品列表"},
			"GET " + base + "/{id}":    {Tag: "ops", Summary: "查询软件仓库制品详情"},
			"POST " + base:             {Tag: "ops", Summary: "登记软件仓库制品", RequestSchema: "SoftwareArtifactCreateRequest", SuccessStatus: "201"},
			"DELETE " + base + "/{id}": {Tag: "ops", Summary: "删除软件仓库制品"},
		},
	})
}

// SoftwareArtifactCreateRequest is the request payload for POST
// /environments/{project}/software-artifacts (P5-24 G01).
type SoftwareArtifactCreateRequest struct {
	ArtifactType    string         `json:"artifactType,omitempty" label:"制品类型" desc:"制品分类，留空默认为 repository（发布制品请通过 /artifacts 上传）" enum:"repository,manual_upload,kitting,template_attachment,software_version"`
	Name            string         `json:"name" label:"制品名称" desc:"软件制品名称" required:"true" minLength:"1"`
	Version         string         `json:"version,omitempty" label:"制品版本" desc:"软件制品版本号"`
	Filename        string         `json:"filename,omitempty" label:"文件名" desc:"制品文件名，留空默认使用制品名称"`
	Digest          string         `json:"digest,omitempty" label:"文件摘要" desc:"制品内容校验摘要"`
	SizeBytes       int64          `json:"sizeBytes,omitempty" label:"文件大小（字节）" desc:"制品字节大小" minimum:"0"`
	StorageKind     string         `json:"storageKind,omitempty" label:"存储方式" desc:"制品存储后端类型，留空按来源自动推导" enum:"object_store,local,inline,registry"`
	StorageLocation string         `json:"storageLocation" label:"存储位置" desc:"制品在存储后端中的路径或键" required:"true" minLength:"1"`
	Source          string         `json:"source,omitempty" label:"制品来源" desc:"制品来源标识，留空按存储方式自动填充"`
	FileType        string         `json:"fileType,omitempty" label:"文件分类" desc:"制品或版本文件分类"`
	ReleaseNotes    string         `json:"releaseNotes,omitempty" label:"版本说明" desc:"制品发布或变更说明"`
	AppID           string         `json:"appId,omitempty" label:"所属应用编号" desc:"可选应用编号，留空默认为当前环境"`
	Metadata        map[string]any `json:"metadata,omitempty" label:"扩展元数据" desc:"可选的键值扩展元数据"`
}

const (
	ArtifactTypeRepository         = "repository"
	ArtifactTypeManualUpload       = "manual_upload"
	ArtifactTypeKitting            = "kitting"
	ArtifactTypeRelease            = "release"
	ArtifactTypeTemplateAttachment = "template_attachment"
	ArtifactTypeSoftwareVersion    = "software_version"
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

// ArtifactMigrationReport summarizes idempotent legacy artifact consolidation.
type ArtifactMigrationReport struct {
	FilesMigrated       int64 `json:"filesMigrated"`
	VersionsMigrated    int64 `json:"versionsMigrated"`
	ReleasesMigrated    int64 `json:"releasesMigrated"`
	AttachmentsMigrated int64 `json:"attachmentsMigrated"`
}

// MigrateLegacyArtifactsTx idempotently migrates any legacy rows from ops_file_t,
// ops_soft_version_manager_t, ops_softversion_package_relations_t, artifacts, and
// template attachment documents into software_artifacts (方案 6.6 / 10.1).
func MigrateLegacyArtifactsTx(ctx context.Context, tx *sql.Tx, projectID string) (ArtifactMigrationReport, error) {
	var report ArtifactMigrationReport
	var hasFile, hasVer, hasRel, hasArt, hasDoc bool
	if err := tx.QueryRowContext(ctx, `SELECT
 to_regclass('ops_file_t') IS NOT NULL,
 to_regclass('ops_soft_version_manager_t') IS NOT NULL,
 to_regclass('ops_softversion_package_relations_t') IS NOT NULL,
 to_regclass('artifacts') IS NOT NULL,
 to_regclass('`+store.BootstrapTablePrefix+`deployment_doc') IS NOT NULL`).
		Scan(&hasFile, &hasVer, &hasRel, &hasArt, &hasDoc); err != nil {
		return report, err
	}

	if hasFile {
		res, err := tx.ExecContext(ctx, `INSERT INTO software_artifacts(
 id, project_id, app_id, artifact_type, name, version, filename, digest, size_bytes,
 storage_kind, storage_location, source, file_type, release_notes, signature_url, s3_file_oid,
 created_by, created_at, updated_by, updated_at
)
SELECT
 id,
 coalesce(nullif($1,''), coalesce(appid,'')),
 coalesce(appid,''),
 CASE WHEN source='ManualUpload' THEN 'manual_upload' ELSE 'repository' END,
 coalesce(file_name,''),
 coalesce(version,''),
 coalesce(file_name,''),
 coalesce(file_md5,''),
 CASE WHEN coalesce(file_size,'') ~ '^[0-9]+$' THEN file_size::bigint ELSE 0 END,
 CASE WHEN lower(coalesce(source,''))='local' THEN 'local' ELSE 'object_store' END,
 coalesce(file_url,''),
 coalesce(source,''),
 coalesce(type,''),
 coalesce(body,''),
 coalesce(signature_url,''),
 coalesce(s3_file_oid,''),
 coalesce(created_by,''),
 coalesce(created_date, now()),
 coalesce(last_updated_by,''),
 coalesce(last_updated_date, created_date, now())
FROM ops_file_t
ON CONFLICT (id) DO NOTHING`, projectID)
		if err != nil {
			return report, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			report.FilesMigrated += n
		}
	}

	if hasVer {
		linkExpr := "NULL"
		if hasRel {
			linkExpr = "(SELECT r.file_id FROM ops_softversion_package_relations_t r WHERE r.external_id = v.id LIMIT 1)"
		}
		res, err := tx.ExecContext(ctx, `INSERT INTO software_artifacts(
 id, project_id, app_id, artifact_type, name, version, filename,
 storage_kind, storage_location, source, file_type, release_notes,
 metadata, created_by, created_at, updated_by, updated_at
)
SELECT
 v.id,
 coalesce(v.project_id, nullif($1,''), v.appid, ''),
 coalesce(v.appid,''),
 'software_version',
 coalesce(v.micro_service, v.file_name, ''),
 coalesce(v.version_no, ''),
 coalesce(v.file_name, ''),
 CASE WHEN lower(coalesce(v.source,''))='local' THEN 'local' ELSE 'object_store' END,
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
  'linkedArtifactId', `+linkExpr+`
 )),
 coalesce(v.created_by,''),
 coalesce(v.created_date, now()),
 coalesce(v.last_updated_by,''),
 coalesce(v.last_updated_date, v.created_date, now())
FROM ops_soft_version_manager_t v
ON CONFLICT (id) DO NOTHING`, projectID)
		if err != nil {
			return report, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			report.VersionsMigrated += n
		}
	}

	if hasArt {
		res, err := tx.ExecContext(ctx, `INSERT INTO software_artifacts(
 id, project_id, app_id, artifact_type, name, version, filename, digest, size_bytes,
 storage_kind, storage_location, source, body, created_by, updated_by
)
SELECT
 id, project_id, project_id, 'release', name, version, filename, sha256,
 coalesce(octet_length(body), 0), 'inline', 'inline://' || id, 'Release',
 body, 'migration', 'migration'
FROM artifacts
WHERE $1 = '' OR project_id = $1
ON CONFLICT (id) DO NOTHING`, projectID)
		if err != nil {
			return report, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			report.ReleasesMigrated += n
		}
	}

	if hasDoc {
		res, err := tx.ExecContext(ctx, `INSERT INTO software_artifacts(
 id, project_id, app_id, artifact_type, name, filename, digest, size_bytes,
 storage_kind, storage_location, source, body, metadata, created_by, updated_by
)
SELECT
 d.id,
 coalesce(nullif($1,''), d.payload->>'appId', ''),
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
FROM `+store.BootstrapTablePrefix+`deployment_doc d
WHERE d.family = 'appdeploy_attachment'
ON CONFLICT (id) DO NOTHING`, projectID)
		if err != nil {
			return report, err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			report.AttachmentsMigrated += n
		}
	}
	return report, nil
}

// UnifiedArtifactRecord is the API representation of one entry in software_artifacts.
type UnifiedArtifactRecord struct {
	ID              string          `json:"id"`
	ProjectID       string          `json:"projectId"`
	AppID           string          `json:"appId"`
	ArtifactType    string          `json:"artifactType"`
	Name            string          `json:"name"`
	Version         string          `json:"version"`
	Filename        string          `json:"filename"`
	Digest          string          `json:"digest"`
	SizeBytes       int64           `json:"sizeBytes"`
	StorageKind     string          `json:"storageKind"`
	StorageLocation string          `json:"storageLocation"`
	Source          string          `json:"source"`
	FileType        string          `json:"fileType,omitempty"`
	ReleaseNotes    string          `json:"releaseNotes,omitempty"`
	Metadata        json.RawMessage `json:"metadata,omitempty"`
	CreatedBy       string          `json:"createdBy"`
	CreatedAt       time.Time       `json:"createdAt"`
	UpdatedBy       string          `json:"updatedBy"`
	UpdatedAt       time.Time       `json:"updatedAt"`
}

// UnifiedArtifactService serves /api/v1/environments/{project}/software-artifacts*.
type UnifiedArtifactService struct {
	ControlDB   *sql.DB
	EnvDB       func(ctx context.Context, project string) (*sql.DB, func(), error)
	ProjectAuth func(http.ResponseWriter, *http.Request, string) (string, bool)
}

func writeUnifiedJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeUnifiedError(w http.ResponseWriter, status int, msg string) {
	writeUnifiedJSON(w, status, map[string]string{"error": msg})
}

func (s UnifiedArtifactService) openEnv(w http.ResponseWriter, r *http.Request, project string) (*sql.DB, func(), bool) {
	if s.EnvDB == nil {
		return s.ControlDB, func() {}, true
	}
	db, cleanup, err := s.EnvDB(r.Context(), project)
	if err != nil {
		writeUnifiedError(w, http.StatusNotFound, "环境不存在或不可访问")
		return nil, nil, false
	}
	return db, cleanup, true
}

func (s UnifiedArtifactService) List(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	db, cleanup, ok := s.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()

	q := r.URL.Query()
	artifactType := strings.TrimSpace(q.Get("artifactType"))
	if artifactType == "" {
		artifactType = strings.TrimSpace(q.Get("type"))
	}
	source := strings.TrimSpace(q.Get("source"))
	if strings.EqualFold(source, httpx.LegacyExternalArtifactSource) || strings.EqualFold(source, recordformat.V1().Reference.ArtifactSource) {
		writeUnifiedError(w, http.StatusBadRequest, "已移除外部制品库来源，仅支持对象存储、本地存储、手工上传、齐套导入、发布制品与模板附件")
		return
	}
	name := strings.TrimSpace(q.Get("name"))
	version := strings.TrimSpace(q.Get("version"))
	keyword := strings.TrimSpace(q.Get("q"))

	where := "WHERE 1=1"
	var args []any
	if artifactType != "" {
		args = append(args, artifactType)
		where += fmt.Sprintf(" AND artifact_type=$%d", len(args))
	}
	if source != "" {
		args = append(args, source)
		where += fmt.Sprintf(" AND source=$%d", len(args))
	}
	if name != "" {
		args = append(args, name)
		where += fmt.Sprintf(" AND name=$%d", len(args))
	}
	if version != "" {
		args = append(args, version)
		where += fmt.Sprintf(" AND version=$%d", len(args))
	}
	if keyword != "" {
		args = append(args, "%"+keyword+"%")
		where += fmt.Sprintf(" AND (name ILIKE $%d OR filename ILIKE $%d OR version ILIKE $%d OR storage_location ILIKE $%d)", len(args), len(args), len(args), len(args))
	}

	rows, err := db.QueryContext(r.Context(), `SELECT
 id, project_id, app_id, artifact_type, name, version, filename, digest, size_bytes,
 storage_kind, storage_location, source, file_type, release_notes, metadata,
 created_by, created_at, updated_by, updated_at
 FROM software_artifacts `+where+` ORDER BY created_at DESC, id`, args...)
	if err != nil {
		writeUnifiedError(w, http.StatusInternalServerError, "查询软件制品失败")
		return
	}
	defer rows.Close()
	items := make([]UnifiedArtifactRecord, 0)
	for rows.Next() {
		var it UnifiedArtifactRecord
		if err := rows.Scan(
			&it.ID, &it.ProjectID, &it.AppID, &it.ArtifactType, &it.Name, &it.Version, &it.Filename,
			&it.Digest, &it.SizeBytes, &it.StorageKind, &it.StorageLocation, &it.Source,
			&it.FileType, &it.ReleaseNotes, &it.Metadata, &it.CreatedBy, &it.CreatedAt, &it.UpdatedBy, &it.UpdatedAt,
		); err != nil {
			writeUnifiedError(w, http.StatusInternalServerError, "读取软件制品失败")
			return
		}
		items = append(items, it)
	}
	if err := rows.Err(); err != nil {
		writeUnifiedError(w, http.StatusInternalServerError, "读取软件制品失败")
		return
	}
	writeUnifiedJSON(w, http.StatusOK, map[string]any{"items": items, "total": len(items)})
}

func (s UnifiedArtifactService) Get(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ProjectAuth(w, r, "viewer"); !ok {
		return
	}
	project := r.PathValue("project")
	id := strings.TrimSpace(r.PathValue("id"))
	db, cleanup, ok := s.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()

	var it UnifiedArtifactRecord
	err := db.QueryRowContext(r.Context(), `SELECT
 id, project_id, app_id, artifact_type, name, version, filename, digest, size_bytes,
 storage_kind, storage_location, source, file_type, release_notes, metadata,
 created_by, created_at, updated_by, updated_at
 FROM software_artifacts WHERE id=$1`, id).Scan(
		&it.ID, &it.ProjectID, &it.AppID, &it.ArtifactType, &it.Name, &it.Version, &it.Filename,
		&it.Digest, &it.SizeBytes, &it.StorageKind, &it.StorageLocation, &it.Source,
		&it.FileType, &it.ReleaseNotes, &it.Metadata, &it.CreatedBy, &it.CreatedAt, &it.UpdatedBy, &it.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		writeUnifiedError(w, http.StatusNotFound, "制品不存在")
		return
	}
	if err != nil {
		writeUnifiedError(w, http.StatusInternalServerError, "读取制品失败")
		return
	}
	writeUnifiedJSON(w, http.StatusOK, it)
}

func (s UnifiedArtifactService) Create(w http.ResponseWriter, r *http.Request) {
	actorID, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	var in SoftwareArtifactCreateRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	if err := dec.Decode(&in); err != nil {
		writeUnifiedError(w, http.StatusBadRequest, "请求内容须为 JSON")
		return
	}
	in.Name = strings.TrimSpace(in.Name)
	in.Version = strings.TrimSpace(in.Version)
	in.Filename = strings.TrimSpace(in.Filename)
	in.StorageLocation = strings.TrimSpace(in.StorageLocation)
	in.Source = strings.TrimSpace(in.Source)
	if in.Name == "" || in.StorageLocation == "" {
		writeUnifiedError(w, http.StatusBadRequest, "制品名称与存储位置不能为空")
		return
	}
	if in.Filename == "" {
		in.Filename = in.Name
	}
	if strings.EqualFold(in.Source, httpx.LegacyExternalArtifactSource) || strings.EqualFold(in.Source, recordformat.V1().Reference.ArtifactSource) {
		writeUnifiedError(w, http.StatusBadRequest, "已移除外部制品库来源，仅支持对象存储、本地存储或手工上传")
		return
	}
	if in.ArtifactType == "" {
		in.ArtifactType = ArtifactTypeRepository
	}
	switch in.ArtifactType {
	case ArtifactTypeRepository, ArtifactTypeManualUpload, ArtifactTypeKitting, ArtifactTypeTemplateAttachment, ArtifactTypeSoftwareVersion:
	default:
		writeUnifiedError(w, http.StatusBadRequest, "制品类型无效（发布制品请通过 /artifacts 上传）")
		return
	}
	if in.StorageKind == "" {
		if strings.EqualFold(in.Source, "local") {
			in.StorageKind = "local"
		} else {
			in.StorageKind = "object_store"
		}
	}
	switch in.StorageKind {
	case "object_store", "local", "inline", "registry":
	default:
		writeUnifiedError(w, http.StatusBadRequest, "存储方式无效")
		return
	}
	if in.Source == "" {
		switch in.StorageKind {
		case "local":
			in.Source = "Local"
		case "registry":
			in.Source = "KittingImport"
		default:
			in.Source = "S3File"
		}
	}
	project := r.PathValue("project")
	if in.AppID == "" {
		in.AppID = project
	}
	metaRaw := []byte("{}")
	if len(in.Metadata) > 0 {
		var err error
		metaRaw, err = json.Marshal(in.Metadata)
		if err != nil {
			writeUnifiedError(w, http.StatusBadRequest, "元数据格式无效")
			return
		}
	}

	db, cleanup, ok := s.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()

	id := store.UID()
	var it UnifiedArtifactRecord
	err := db.QueryRowContext(r.Context(), `INSERT INTO software_artifacts(
 id, project_id, app_id, artifact_type, name, version, filename, digest, size_bytes,
 storage_kind, storage_location, source, file_type, release_notes, metadata, created_by, updated_by
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$16)
RETURNING id, project_id, app_id, artifact_type, name, version, filename, digest, size_bytes,
 storage_kind, storage_location, source, file_type, release_notes, metadata,
 created_by, created_at, updated_by, updated_at`,
		id, project, in.AppID, in.ArtifactType, in.Name, in.Version, in.Filename, in.Digest, in.SizeBytes,
		in.StorageKind, in.StorageLocation, in.Source, in.FileType, in.ReleaseNotes, string(metaRaw), actorID).Scan(
		&it.ID, &it.ProjectID, &it.AppID, &it.ArtifactType, &it.Name, &it.Version, &it.Filename,
		&it.Digest, &it.SizeBytes, &it.StorageKind, &it.StorageLocation, &it.Source,
		&it.FileType, &it.ReleaseNotes, &it.Metadata, &it.CreatedBy, &it.CreatedAt, &it.UpdatedBy, &it.UpdatedAt,
	)
	if err != nil {
		var pqErr *pq.Error
		if errors.As(err, &pqErr) && pqErr.Code == "23505" {
			writeUnifiedError(w, http.StatusConflict, "同名同版本制品已存在")
			return
		}
		writeUnifiedError(w, http.StatusInternalServerError, "保存软件制品失败")
		return
	}
	if s.ControlDB != nil {
		_ = recordSoftwareAudit(r.Context(), s.ControlDB, project, actorID, "software.artifact.create", "software.artifact", it.ID, "", map[string]any{
			"artifactType": it.ArtifactType,
			"name":         it.Name,
			"version":      it.Version,
		})
	}
	writeUnifiedJSON(w, http.StatusCreated, it)
}

func (s UnifiedArtifactService) Delete(w http.ResponseWriter, r *http.Request) {
	actorID, ok := s.ProjectAuth(w, r, "operator")
	if !ok {
		return
	}
	project := r.PathValue("project")
	id := strings.TrimSpace(r.PathValue("id"))
	db, cleanup, ok := s.openEnv(w, r, project)
	if !ok {
		return
	}
	defer cleanup()

	var artifactType string
	var referenced bool
	err := db.QueryRowContext(r.Context(), `SELECT artifact_type,
 EXISTS(SELECT 1 FROM software_artifacts v WHERE v.artifact_type='software_version' AND v.metadata->>'linkedArtifactId'=software_artifacts.id)
  OR jsonb_array_length(coalesce(metadata->'externalRefs','[]'::jsonb))>0
 FROM software_artifacts WHERE id=$1`, id).Scan(&artifactType, &referenced)
	if errors.Is(err, sql.ErrNoRows) {
		writeUnifiedError(w, http.StatusNotFound, "制品不存在")
		return
	}
	if err != nil {
		writeUnifiedError(w, http.StatusInternalServerError, "查询制品失败")
		return
	}
	if artifactType == ArtifactTypeRelease {
		writeUnifiedError(w, http.StatusConflict, "已发布的制品不可删除")
		return
	}
	if referenced {
		writeUnifiedError(w, http.StatusConflict, "该制品已被版本记录引用，无法删除")
		return
	}
	if _, err := db.ExecContext(r.Context(), `DELETE FROM software_artifacts WHERE id=$1`, id); err != nil {
		writeUnifiedError(w, http.StatusInternalServerError, "删除制品失败")
		return
	}
	if s.ControlDB != nil {
		_ = recordSoftwareAudit(r.Context(), s.ControlDB, project, actorID, "software.artifact.delete", "software.artifact", id, "", nil)
	}
	writeUnifiedJSON(w, http.StatusOK, map[string]any{"deleted": true, "id": id})
}
