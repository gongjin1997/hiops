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
	var envIDs []string
	if pv.Scope == version.ScopeEnvLocal {
		if id := strings.TrimSpace(pv.EnvID); id != "" {
			envIDs = []string{id}
		}
	} else {
		rows, err := root.DB.QueryContext(ctx, `SELECT id FROM env_environments WHERE deleted_at IS NULL ORDER BY id`)
		if err != nil {
			slog.Warn("同步产品版本自带模板时读取环境列表失败", "versionId", pv.ID, "error", err)
			return err
		}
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
	}
	var errs []error
	for _, envID := range envIDs {
		if err := root.SyncVersionTemplatesForEnv(ctx, envID, pv, actorID); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// SyncVersionTemplatesForEnv idempotently materializes a single visible product version's
// bundled templates into one environment without overwriting existing user or synced templates.
func (s *Server) SyncVersionTemplatesForEnv(ctx context.Context, envID string, pv version.ProductVersion, actorID string) error {
	root := s.platformServer()
	envID = strings.TrimSpace(envID)
	if envID == "" || !hasBundledTemplates(pv) {
		return nil
	}
	if pv.Scope == version.ScopeEnvLocal && strings.TrimSpace(pv.EnvID) != envID {
		return nil
	}
	tx, err := root.DB.BeginTx(ctx, nil)
	if err != nil {
		slog.Warn("同步产品版本自带模板开启事务失败", "envId", envID, "versionId", pv.ID, "error", err)
		return err
	}
	if err := root.syncVersionTemplatesToEnvTx(ctx, tx, envID, pv, actorID); err != nil {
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

// SyncBundledVersionTemplates idempotently recovers missing bundled templates for one or all
// environments and one or all ready product versions without overwriting any existing template.
func (s *Server) SyncBundledVersionTemplates(ctx context.Context, envID, versionID, actorID string) error {
	root := s.platformServer()
	envID = strings.TrimSpace(envID)
	versionID = strings.TrimSpace(versionID)
	var envIDs []string
	if envID != "" {
		var exists bool
		if err := root.DB.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM env_environments WHERE id=$1 AND deleted_at IS NULL)`, envID).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return fmt.Errorf("目标环境 %s 不存在", envID)
		}
		envIDs = []string{envID}
	} else {
		rows, err := root.DB.QueryContext(ctx, `SELECT id FROM env_environments WHERE deleted_at IS NULL ORDER BY id`)
		if err != nil {
			return err
		}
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
	}

	var errs []error
	for _, targetEnv := range envIDs {
		tx, err := root.DB.BeginTx(ctx, nil)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if err := root.syncReadyVersionTemplatesToEnvTx(ctx, tx, targetEnv, versionID, actorID); err != nil {
			_ = tx.Rollback()
			errs = append(errs, err)
			continue
		}
		if err := tx.Commit(); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Server) backfillBundledVersionTemplatesTx(ctx context.Context, tx *sql.Tx) error {
	root := s.platformServer()
	var hasReady bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM delivery_product_versions WHERE status='ready')`).Scan(&hasReady); err != nil {
		return err
	}
	if !hasReady {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id FROM env_environments WHERE deleted_at IS NULL ORDER BY id`)
	if err != nil {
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
	for _, envID := range envIDs {
		if err := root.syncReadyVersionTemplatesToEnvTx(ctx, tx, envID, "", "system"); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) syncReadyVersionTemplatesToEnvTx(ctx context.Context, tx *sql.Tx, envID, versionID, actorID string) error {
	root := s.platformServer()
	query := `SELECT id, product, version, scope, env_id FROM delivery_product_versions WHERE status='ready' AND (scope=$1 OR env_id=$2)`
	args := []any{version.ScopePlatform, envID}
	if versionID != "" {
		query += ` AND id=$3`
		args = append(args, versionID)
	}
	query += ` ORDER BY created_at, id`
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	type verHeader struct{ id, product, ver, scope, envID string }
	var headers []verHeader
	for rows.Next() {
		var h verHeader
		if err := rows.Scan(&h.id, &h.product, &h.ver, &h.scope, &h.envID); err != nil {
			rows.Close()
			return err
		}
		headers = append(headers, h)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, h := range headers {
		pv, err := loadBundledVersionSnapshotTx(ctx, tx, h.id, h.product, h.ver, h.scope, h.envID)
		if err != nil {
			return err
		}
		if !hasBundledTemplates(pv) {
			continue
		}
		if err := root.syncVersionTemplatesToEnvTx(ctx, tx, envID, pv, actorID); err != nil {
			return err
		}
	}
	return nil
}

func loadBundledVersionSnapshotTx(ctx context.Context, tx *sql.Tx, versionID, product, ver, scope, envID string) (version.ProductVersion, error) {
	pv := version.ProductVersion{ID: versionID, Product: product, Version: ver, Scope: scope, EnvID: envID}
	srows, err := tx.QueryContext(ctx, `SELECT service_name, deploy_mode, template_ref, template_doc
FROM delivery_version_services WHERE version_id=$1 AND deploy_mode='template' AND template_ref<>'' ORDER BY position, service_name`, versionID)
	if err != nil {
		return pv, err
	}
	for srows.Next() {
		var svc version.ServiceSpec
		var raw []byte
		if err := srows.Scan(&svc.Name, &svc.DeployMode, &svc.TemplateRef, &raw); err != nil {
			srows.Close()
			return pv, err
		}
		svc.TemplateDoc = raw
		pv.Services = append(pv.Services, svc)
	}
	if err := srows.Close(); err != nil {
		return pv, err
	}
	if err := srows.Err(); err != nil {
		return pv, err
	}
	if len(pv.Services) == 0 {
		return pv, nil
	}
	prows, err := tx.QueryContext(ctx, `SELECT param_key, scope, service_name, param_type, required, default_value, sensitive, description
FROM delivery_version_params WHERE version_id=$1 ORDER BY scope, service_name, param_key`, versionID)
	if err != nil {
		return pv, err
	}
	for prows.Next() {
		var p version.ParamDefinition
		if err := prows.Scan(&p.Key, &p.Scope, &p.Service, &p.Type, &p.Required, &p.DefaultValue, &p.Sensitive, &p.Description); err != nil {
			prows.Close()
			return pv, err
		}
		pv.Parameters = append(pv.Parameters, p)
	}
	if err := prows.Close(); err != nil {
		return pv, err
	}
	return pv, prows.Err()
}

func hasBundledTemplates(pv version.ProductVersion) bool {
	for _, svc := range pv.Services {
		if svc.DeployMode == "template" && strings.TrimSpace(svc.TemplateRef) != "" && len(bytes.TrimSpace(svc.TemplateDoc)) > 2 {
			return true
		}
	}
	return false
}

func (s *Server) syncVersionTemplatesToEnvTx(ctx context.Context, tx *sql.Tx, envID string, pv version.ProductVersion, actorID string) error {
	root := s.platformServer()
	appID := envID
	if envID == root.LegacyProject() {
		appID = root.LegacyAppID()
	}
	now := time.Now().UTC().Format(time.RFC3339)
	return root.withEnvTablesTx(ctx, tx, envID, true, func() error {
		for _, svc := range pv.Services {
			if svc.DeployMode != "template" || strings.TrimSpace(svc.TemplateRef) == "" {
				continue
			}
			tplID, payload, ok := buildBundledTemplatePayload(pv, svc, appID, actorID, now)
			if !ok {
				continue
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO deploy_templates(family, id, payload)
SELECT 'dp_appmodel_t', $1, $2::jsonb
WHERE NOT EXISTS (
  SELECT 1 FROM deploy_template_versions WHERE id=$1
)
ON CONFLICT (family, id) DO NOTHING`, tplID, string(payload)); err != nil {
				return err
			}
		}
		return nil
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
					if p.Sensitive || strings.EqualFold(strings.TrimSpace(p.Type), "secret") || !version.ValidScriptParamKey(p.Key) {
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
