package app

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"time"

	"github.com/lib/pq"
	"hiops/internal/agentproto"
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
		rows, err := tx.QueryContext(ctx, `SELECT v.id,v.product,v.version,v.created_at,
   (SELECT jsonb_agg(jsonb_build_object('name',s.service_name,'deployMode',s.deploy_mode,
    'templateRef',s.template_ref,'templateDoc',s.template_doc) ORDER BY s.position,s.service_name) FROM delivery_version_services s
     WHERE s.version_id=v.id AND s.deploy_mode='template' AND s.template_ref<>''),
   coalesce((SELECT jsonb_agg(jsonb_build_object('key',p.param_key,'scope',p.scope,'service',p.service_name,
    'type',p.param_type,'required',p.required,'defaultValue',p.default_value,'sensitive',p.sensitive,
    'description',p.description) ORDER BY p.scope,p.service_name,p.param_key)
    FROM delivery_version_params p WHERE p.version_id=v.id),'[]'::jsonb)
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
			var services, params []byte
			err = rows.Scan(&pv.ID, &pv.Product, &pv.Version, &pv.CreatedAt, &services, &params)
			if err == nil {
				err = json.Unmarshal(services, &pv.Services)
			}
			if err == nil {
				err = json.Unmarshal(params, &pv.Parameters)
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
		if svc.DeployMode == "template" && strings.TrimSpace(svc.TemplateRef) != "" && len(bytes.TrimSpace(svc.TemplateDoc)) > 2 {
			return true
		}
	}
	return false
}

func (s *Server) syncVersionTemplatesToEnvTx(ctx context.Context, tx *sql.Tx, envID, actorID string, versions ...version.ProductVersion) error {
	root := s.platformServer()
	appID := envID
	if envID == root.LegacyProject() {
		appID = root.LegacyAppID()
	}
	now := time.Now().UTC().Format(time.RFC3339)
	var ids, docs []string
	for _, pv := range versions {
		for _, svc := range pv.Services {
			if svc.DeployMode != "template" || strings.TrimSpace(svc.TemplateRef) == "" {
				continue
			}
			if key, payload, ok := buildBundledTemplatePayload(pv, svc, appID, actorID, now); ok {
				ids = append(ids, key)
				docs = append(docs, string(payload))
			}
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return root.withEnvTablesTx(ctx, tx, envID, true, func() error {
		_, err := tx.ExecContext(ctx, `INSERT INTO deploy_templates(family,id,payload)
   SELECT 'dp_appmodel_t',item.id,item.doc::jsonb
   FROM unnest($1::text[],$2::text[]) WITH ORDINALITY AS item(id,doc,pos)
   WHERE NOT EXISTS (SELECT FROM deploy_template_versions v WHERE v.id=item.id)
   ORDER BY item.pos ON CONFLICT (family,id) DO NOTHING`, pq.Array(ids), pq.Array(docs))
		return err
	})
}

func buildBundledTemplatePayload(pv version.ProductVersion, svc version.ServiceSpec, appID, actorID, now string) (string, []byte, bool) {
	rawDoc := bytes.TrimSpace(svc.TemplateDoc)
	if len(rawDoc) == 0 || string(rawDoc) == "{}" {
		return "", nil, false
	}
	var src map[string]any
	if err := json.Unmarshal(rawDoc, &src); err != nil || src == nil {
		return "", nil, false
	}
	rawSteps, _ := src["steps"].([]any)
	if len(rawSteps) == 0 {
		return "", nil, false
	}

	tplID := bundledTemplateID(pv.ID, svc.TemplateRef)
	doc := maps.Clone(src)
	amName := strings.TrimSpace(bundledString(doc["amName"], doc["name"]))
	if amName == "" {
		amName = pv.Product + "-" + svc.Name
	}
	amVersion := strings.TrimSpace(bundledString(doc["amVersion"], doc["version"]))
	if amVersion == "" {
		amVersion = pv.Version
	}
	desc := strings.TrimSpace(bundledString(doc["description"], doc["descInfo"]))
	if desc == "" {
		desc = fmt.Sprintf("产品版本 %s@%s 自带模板（服务 %s）", pv.Product, pv.Version, svc.Name)
	}
	creator := strings.TrimSpace(actorID)
	if creator == "" {
		creator = "system"
	}

	doc["amId"] = tplID
	doc["appId"] = appID
	doc["amName"] = amName
	doc["amVersion"] = amVersion
	doc["description"] = desc
	doc["readOnly"] = true
	doc["sourceVersionId"] = pv.ID
	doc["deployNum"] = "0"
	if strings.TrimSpace(bundledString(doc["createBy"])) == "" {
		doc["createBy"] = creator
	}
	if strings.TrimSpace(bundledString(doc["createDate"])) == "" {
		doc["createDate"] = now
	}
	doc["lastUpdateDate"] = now

	var params []map[string]any
	seenParam := map[string]bool{}
	addParam := func(p map[string]any) {
		key := strings.TrimSpace(bundledString(p["key"]))
		if key == "" || seenParam[key] {
			return
		}
		seenParam[key] = true
		params = append(params, p)
	}
	if existing, ok := doc["parameters"].([]any); ok {
		for _, item := range existing {
			if m, ok := item.(map[string]any); ok {
				addParam(maps.Clone(m))
			}
		}
	}

	// Build non-sensitive manifest parameters visible to this service (service overrides env).
	visibleByKey := map[string]version.ParamDefinition{}
	var visibleOrder []string
	for _, p := range pv.Parameters {
		if p.Scope == "service" {
			continue
		}
		if _, seen := visibleByKey[p.Key]; !seen {
			visibleOrder = append(visibleOrder, p.Key)
		}
		visibleByKey[p.Key] = p
	}
	for _, p := range pv.Parameters {
		if p.Scope != "service" || strings.TrimSpace(p.Service) != strings.TrimSpace(svc.Name) {
			continue
		}
		if _, seen := visibleByKey[p.Key]; !seen {
			visibleOrder = append(visibleOrder, p.Key)
		}
		visibleByKey[p.Key] = p
	}

	outSteps := make([]any, 0, len(rawSteps))
	for i, item := range rawSteps {
		m, ok := item.(map[string]any)
		if !ok || m == nil {
			outSteps = append(outSteps, item)
			continue
		}
		st := maps.Clone(m)
		if strings.TrimSpace(bundledString(st["key"])) == "" {
			st["key"] = fmt.Sprintf("step-%d", i+1)
		}
		stepType := strings.TrimSpace(bundledString(st["stepType"], st["type"]))
		cfg := st
		nested := false
		if _, flat := st["stepType"]; !flat {
			nested = true
			if sub, ok := st["config"].(map[string]any); ok {
				cfg = maps.Clone(sub)
			} else {
				cfg = map[string]any{}
			}
		}

		switch stepType {
		case "sqlTool":
			// Never persist legacy JDBC credentials or plaintext passwords in deploy_templates.
			delete(cfg, "connectionUrl")
			delete(cfg, "username")
			delete(cfg, "password")
			delete(cfg, "paramSnapshotId")
			if strings.TrimSpace(bundledString(cfg["connectionRef"])) == "" {
				cfg["connectionRef"] = "${DB_CONNECTION_REF}"
				addParam(map[string]any{
					"key":         "DB_CONNECTION_REF",
					"type":        "string",
					"required":    true,
					"description": "本环境已登记数据库连接名称",
				})
			}
		case "script":
			// Never fabricate execUser; admission resolves the environment's registered account or rejects.
			scriptText := bundledString(cfg["script"], cfg["scriptContent"])
			scriptType := strings.TrimSpace(bundledString(cfg["scriptType"]))
			if scriptType == "" {
				scriptType = "shell"
				cfg["scriptType"] = scriptType
			}
			if scriptText != "" && strings.TrimSpace(bundledString(cfg["scriptDigest"])) == "" {
				cfg["scriptDigest"] = agentproto.ScriptContentDigest(scriptText)
			}
			if !hasNonEmptyValue(cfg["hosts"]) && !hasNonEmptyValue(cfg["hostInfos"]) {
				cfg["hosts"] = "${TARGET_HOSTS}"
				addParam(map[string]any{
					"key":         "TARGET_HOSTS",
					"type":        "host",
					"required":    true,
					"description": "目标部署主机",
				})
			}
			if scriptText != "" {
				var stepParams map[string]any
				if existing, ok := cfg["params"].(map[string]any); ok {
					stepParams = maps.Clone(existing)
				}
				for _, key := range visibleOrder {
					p := visibleByKey[key]
					if p.IsSensitive() || !version.ValidScriptParamKey(p.Key) {
						continue
					}
					if !version.ScriptReferencesParam(scriptType, scriptText, p.Key) {
						continue
					}
					addParam(map[string]any{
						"key":          p.Key,
						"type":         bundledTemplateParamType(p.Type),
						"required":     p.Required,
						"defaultValue": p.DefaultValue,
						"description":  p.Description,
					})
					if stepParams == nil {
						stepParams = map[string]any{}
					}
					if _, exists := stepParams[p.Key]; !exists {
						stepParams[p.Key] = "${" + p.Key + "}"
					}
				}
				if len(stepParams) > 0 {
					cfg["params"] = stepParams
				}
			}
		}

		if nested {
			st["config"] = cfg
		}
		outSteps = append(outSteps, st)
	}

	doc["steps"] = outSteps
	if params == nil {
		params = []map[string]any{}
	}
	doc["parameters"] = params
	payload, err := json.Marshal(doc)
	if err != nil {
		return "", nil, false
	}
	return tplID, payload, true
}

func bundledTemplateParamType(manifestType string) string {
	switch strings.ToLower(strings.TrimSpace(manifestType)) {
	case "bool", "boolean":
		return "bool"
	case "host_list":
		return "host"
	default:
		return "string"
	}
}

func bundledString(values ...any) string {
	for _, v := range values {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}
	return ""
}

func hasNonEmptyValue(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(x) != ""
	case []any:
		return len(x) > 0
	default:
		return true
	}
}
