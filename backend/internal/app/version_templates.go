package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/lib/pq"
	"hiops/internal/delivery/version"
	"hiops/internal/store"
)

func bundledTemplateID(versionID, templateRef string) string {
	return "pv-" + store.TokenDigest(versionID + "\x00" + strings.TrimSpace(templateRef))[:24]
}

func (s *Server) syncVersionTemplatesOnImport(ctx context.Context, pv version.ProductVersion, actorID string) error {
	root := s.platformServer()
	if !hasBundledTemplates(pv) {
		return nil
	}
	if _, err := root.DB.ExecContext(ctx, `SELECT pg_advisory_xact_lock`+templateSyncBarrier); err != nil {
		return err
	}
	rows, err := root.DB.QueryContext(ctx, `SELECT id FROM env_environments WHERE deleted_at IS NULL ORDER BY id`)
	if err != nil {
		slog.Warn("同步产品版本自带模板时读取环境列表失败", "versionId", pv.ID, "error", err)
		return err
	}
	var envIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		envIDs = append(envIDs, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var errs []error
	for _, envID := range envIDs {
		if err := root.SyncVersionTemplatesForEnv(ctx, envID, pv, actorID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// SyncVersionTemplatesForEnv idempotently materializes a product version's
// bundled templates into one environment without overwriting existing user or synced templates.
func (s *Server) SyncVersionTemplatesForEnv(ctx context.Context, envID string, pv version.ProductVersion, actorID string) error {
	root := s.platformServer()
	envID = strings.TrimSpace(envID)
	if envID == "" || !hasBundledTemplates(pv) {
		return nil
	}
	tx, err := root.DB.BeginTx(ctx, nil)
	if err != nil {
		slog.Warn("同步产品版本自带模板开启事务失败", "envId", envID, "versionId", pv.ID, "error", err)
		return err
	}
	if err := root.syncVersionTemplatesToEnvTx(ctx, tx, envID, actorID, pv); err != nil {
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

func (s *Server) syncReadyVersionTemplatesToEnvTx(ctx context.Context, tx *sql.Tx, envID string) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock_shared`+templateSyncBarrier); err != nil {
		return err
	}
	// Load only versions with templates. Bound each read and write to a page
	// instead of buffering every product or issuing two queries per version.
	const limit = 32
	var after time.Time
	var id string
	for {
		rows, err := tx.QueryContext(ctx, `SELECT v.id,v.version,v.created_at,
   (SELECT jsonb_agg(jsonb_build_object('name',s.service_name,'deployMode',s.deploy_mode,
    'templateRef',s.template_ref,'templateDoc',s.template_doc) ORDER BY s.position,s.service_name) FROM delivery_version_services s
     WHERE s.version_id=v.id AND s.deploy_mode='template' AND s.template_ref<>'')
   FROM delivery_product_versions v
   WHERE v.status='ready' AND (v.created_at,v.id)>($1,$2)
    AND EXISTS(SELECT FROM delivery_version_services s WHERE s.version_id=v.id AND s.deploy_mode='template' AND s.template_ref<>'')
   ORDER BY v.created_at,v.id LIMIT $3`, after, id, limit)
		if err != nil {
			return err
		}
		var page []version.ProductVersion
		for rows.Next() {
			var pv version.ProductVersion
			var services []byte
			err = rows.Scan(&pv.ID, &pv.Version, &pv.CreatedAt, &services)
			if err == nil {
				err = json.Unmarshal(services, &pv.Services)
			}
			if err != nil {
				rows.Close()
				return err
			}
			page = append(page, pv)
			after, id = pv.CreatedAt, pv.ID
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(page) > 0 {
			if err := s.syncVersionTemplatesToEnvTx(ctx, tx, envID, "system", page...); err != nil {
				return err
			}
		}
		if len(page) < limit {
			return nil
		}
	}
}

func hasBundledTemplates(pv version.ProductVersion) bool {
	for _, svc := range pv.Services {
		if svc.DeployMode == "template" && strings.TrimSpace(svc.TemplateRef) != "" {
			return true
		}
	}
	return false
}

func (s *Server) syncVersionTemplatesToEnvTx(ctx context.Context, tx *sql.Tx, envID, actorID string, versions ...version.ProductVersion) error {
	root := s.platformServer()
	if actorID = strings.TrimSpace(actorID); actorID == "" {
		actorID = "system"
	}
	var ids, docs, sources, fallback []string
	for _, pv := range versions {
		for _, svc := range pv.Services {
			if svc.DeployMode != "template" || strings.TrimSpace(svc.TemplateRef) == "" {
				continue
			}
			ids = append(ids, bundledTemplateID(pv.ID, svc.TemplateRef))
			docs = append(docs, string(svc.TemplateDoc))
			sources = append(sources, pv.ID)
			fallback = append(fallback, pv.Version)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return root.withEnvTablesTx(ctx, tx, envID, true, func() error {
		_, err := tx.ExecContext(ctx, `WITH incoming AS (
 SELECT DISTINCT ON (id) id,doc,source,coalesce(nullif(doc->>'version',''),fallback) AS ver,pos
      FROM unnest($1::text[],$2::jsonb[],$3::text[],$4::text[]) WITH ORDINALITY AS item(id,doc,source,fallback,pos)
     ORDER BY id,pos
), added AS (
 INSERT INTO deploy_templates(id,current_version)
 SELECT id,ver FROM incoming ORDER BY pos
    ON CONFLICT (id) DO NOTHING RETURNING id
)
INSERT INTO deploy_template_versions(template_id,revision,version,name,description,source_version_id,parameters,steps,created_by,updated_by,created_at,updated_at)
 SELECT id,encode(sha256(convert_to(jsonb_build_array(id,ver,source,doc)::text,'UTF8')),'hex'),
 ver,doc->>'name',coalesce(doc->>'description',''),source,
 coalesce(nullif(doc->'parameters','null'::jsonb),'[]'::jsonb),doc->'steps',$5,$5,now(),now()
 FROM incoming JOIN added USING(id)`, pq.Array(ids), pq.Array(docs), pq.Array(sources), pq.Array(fallback), actorID)
		return err
	})
}
