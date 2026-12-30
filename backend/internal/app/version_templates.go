package app

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"

	"hiops/internal/delivery/version"
	"hiops/internal/store"
)

func (s *Server) syncVersionTemplatesOnImport(ctx context.Context, pv version.ProductVersion, actorID string) error {
	if !hasBundledTemplates(pv) {
		return nil
	}
	if _, err := s.DB.ExecContext(ctx, `SELECT pg_advisory_xact_lock`+templateSyncBarrier); err != nil {
		return err
	}
	ids, err := environmentIDs(ctx, s.DB)
	if err != nil {
		return err
	}
	var errs []error
	for _, envID := range ids {
		if err := s.SyncVersionTemplatesForEnv(ctx, envID, pv, actorID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// SyncVersionTemplatesForEnv idempotently materializes a product version's
// bundled templates into one environment without overwriting existing user or synced templates.
func (s *Server) SyncVersionTemplatesForEnv(ctx context.Context, envID string, pv version.ProductVersion, actorID string) error {
	envID = strings.TrimSpace(envID)
	if envID == "" || !hasBundledTemplates(pv) {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		slog.Warn("同步产品版本自带模板开启事务失败", "envId", envID, "versionId", pv.ID, "error", err)
		return err
	}
	if err := syncVersionTemplatesToEnvTx(ctx, tx, envID, actorID, &pv.ID); err != nil {
		_ = tx.Rollback()
		slog.Warn("同步产品版本自带模板写入环境失败", "envId", envID, "versionId", pv.ID, "error", err)
		return err
	}
	if err := tx.Commit(); err != nil {
		slog.Warn("同步产品版本自带模板提交失败", "envId", envID, "versionId", pv.ID, "error", err)
		return err
	}
	return nil
}

// Environment creators share this lock from initial read to commit. The ready
// version has already committed when its import hook passes the same lock.
// A separate statement then sees even an environment created concurrently.
const templateSyncBarrier = `(hashtextextended('hiops/bundled-templates',0))`

const readyTemplates = ` FROM delivery_product_versions v JOIN delivery_version_services s ON s.version_id=v.id
 WHERE v.status='ready' AND s.deploy_mode IN ('host','dual','database') AND s.template_ref<>''`

func syncReadyVersionTemplatesTx(ctx context.Context, tx *sql.Tx, envID string) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared`+templateSyncBarrier); err != nil {
		return err
	}
	// Take a fresh snapshot after the barrier. Empty installations need no schema switch.
	var found bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1"+readyTemplates+")").Scan(&found); err != nil || !found {
		return err
	}
	return syncVersionTemplatesToEnvTx(ctx, tx, envID, "system", nil)
}

func hasBundledTemplates(pv version.ProductVersion) bool {
	for _, svc := range pv.Services {
		if (svc.Supports("host") || svc.Supports("database")) && strings.TrimSpace(svc.TemplateRef) != "" {
			return true
		}
	}
	return false
}

// A new environment takes all ready versions. Retrying one import reads only
// that committed version. Template bodies never leave the database.
func syncVersionTemplatesToEnvTx(ctx context.Context, tx *sql.Tx, envID, actorID string, versionID *string) error {
	if actorID = strings.TrimSpace(actorID); actorID == "" {
		actorID = "system"
	}
	return store.InEnvironment(ctx, tx, envID, func() error {
		_, err := tx.ExecContext(ctx, `WITH incoming AS (
 SELECT 'pv-'||left(encode(sha256(convert_to(v.id,'UTF8') || '\x00'::bytea ||
      convert_to(s.template_ref,'UTF8')),'hex'),24) AS id,
   s.template_doc AS doc, v.id AS source, coalesce(nullif(s.template_doc->>'version',''),v.version) AS ver
`+readyTemplates+` AND ($1::text IS NULL OR v.id=$1)
), added AS (
 INSERT INTO deploy_templates(id,current_version)
 SELECT id,ver FROM incoming ORDER BY id
    ON CONFLICT (id) DO NOTHING RETURNING id
)
INSERT INTO deploy_template_versions(template_id,revision,version,name,description,source_version_id,parameters,steps,created_by,updated_by,created_at,updated_at)
 SELECT id,encode(sha256(convert_to(jsonb_build_array(id,ver,source,doc)::text,'UTF8')),'hex'),
 ver,doc->>'name',coalesce(doc->>'description',''),source,
 coalesce(nullif(doc->'parameters','null'::jsonb),'[]'::jsonb),doc->'steps',$2,$2,now(),now()
 FROM incoming JOIN added USING(id)`, versionID, actorID)
		return err
	})
}
