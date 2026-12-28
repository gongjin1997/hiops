package app

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"hiops/internal/delivery/version"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/deploy/contract"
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
		if err := root.syncReadyVersionTemplatesToEnvTx(ctx, tx, envID, "system"); err != nil {
			return err
		}
	}
	return nil
}

func (s *Server) syncReadyVersionTemplatesToEnvTx(ctx context.Context, tx *sql.Tx, envID, actorID string) error {
	root := s.platformServer()
	rows, err := tx.QueryContext(ctx, `SELECT id, product, version FROM delivery_product_versions
 WHERE status='ready' ORDER BY created_at, id`)
	if err != nil {
		return err
	}
	type verHeader struct{ id, product, ver string }
	var headers []verHeader
	for rows.Next() {
		var h verHeader
		if err := rows.Scan(&h.id, &h.product, &h.ver); err != nil {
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
		pv, err := loadBundledVersionSnapshotTx(ctx, tx, h.id, h.product, h.ver)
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

func loadBundledVersionSnapshotTx(ctx context.Context, tx *sql.Tx, versionID, product, ver string) (version.ProductVersion, error) {
	pv := version.ProductVersion{ID: versionID, Product: product, Version: ver}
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
	return slices.ContainsFunc(pv.Services, bundlesTemplate)
}

func bundlesTemplate(svc version.ServiceSpec) bool {
	return svc.DeployMode == "template" && strings.TrimSpace(svc.TemplateRef) != "" && len(bytes.TrimSpace(svc.TemplateDoc)) > 2
}

// syncVersionTemplatesToEnvTx adds the templates that the environment does not
// have yet. A template of a product version never changes afterwards.
func (s *Server) syncVersionTemplatesToEnvTx(ctx context.Context, tx *sql.Tx, envID string, pv version.ProductVersion, actorID string) error {
	return s.platformServer().withEnvTablesTx(ctx, tx, envID, true, func() error {
		for _, svc := range pv.Services {
			if !bundlesTemplate(svc) {
				continue
			}
			tpl, err := bundledTemplate(pv, svc)
			if err != nil {
				return err
			}
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM deploy_templates WHERE id=$1)`, tpl.ID).Scan(&exists); err != nil {
				return err
			}
			if exists {
				continue
			}
			if _, err := deployapi.SaveTemplate(ctx, tx, cmp.Or(strings.TrimSpace(actorID), "system"), tpl); err != nil {
				return err
			}
		}
		return nil
	})
}

// bundledTemplate turns the template file of a service, which has the format
// of an exported template, into the read-only template of an environment.
func bundledTemplate(pv version.ProductVersion, svc version.ServiceSpec) (deployapi.TemplateRecord, error) {
	var src deployapi.DeployTemplateImportPayload
	if err := json.Unmarshal(svc.TemplateDoc, &src); err != nil {
		return deployapi.TemplateRecord{}, fmt.Errorf("产品版本 %s@%s 的服务 %s 自带模板格式无效: %w", pv.Product, pv.Version, svc.Name, err)
	}
	tpl := deployapi.TemplateRecord{
		ID:              bundledTemplateID(pv.ID, svc.TemplateRef),
		Name:            cmp.Or(strings.TrimSpace(src.Name), pv.Product+"-"+svc.Name),
		Version:         cmp.Or(strings.TrimSpace(src.Version), pv.Version),
		Description:     cmp.Or(strings.TrimSpace(src.Description), fmt.Sprintf("产品版本 %s@%s 自带模板（服务 %s）", pv.Product, pv.Version, svc.Name)),
		SourceVersionID: pv.ID,
		Parameters:      append([]deployapi.TemplateParam{}, src.Parameters...),
		Steps:           src.Steps,
	}
	addParam := func(p deployapi.TemplateParam) {
		if !slices.ContainsFunc(tpl.Parameters, func(have deployapi.TemplateParam) bool { return have.Key == p.Key }) {
			tpl.Parameters = append(tpl.Parameters, p)
		}
	}
	for i := range tpl.Steps {
		st := &tpl.Steps[i]
		if st.Config == nil {
			st.Config = map[string]any{}
		}
		switch st.Type {
		case "sqlTool":
			if configText(st.Config["connectionRef"]) == "" {
				st.Config["connectionRef"] = "${DB_CONNECTION_REF}"
				addParam(deployapi.TemplateParam{Key: "DB_CONNECTION_REF", Type: contract.ParamTypeString, Required: true, Description: "本环境已登记数据库连接名称"})
			}
		case "script":
			if _, provided, _ := contract.FormatHostParamValue(st.Config["hosts"]); !provided {
				st.Config["hosts"] = "${TARGET_HOSTS}"
				addParam(deployapi.TemplateParam{Key: "TARGET_HOSTS", Type: contract.ParamTypeHost, Required: true, Description: "目标部署主机"})
			}
			bindScriptParams(st.Config, pv, svc.Name, addParam)
		}
	}
	return tpl, nil
}

// bindScriptParams declares the parameters of the product version that a
// script reads, and passes them to it. Sensitive ones are never copied.
func bindScriptParams(config map[string]any, pv version.ProductVersion, service string, declare func(deployapi.TemplateParam)) {
	text := configText(config["scriptContent"])
	if text == "" {
		return
	}
	kind := cmp.Or(configText(config["scriptType"]), "shell")
	// A parameter of the service replaces the one of the environment.
	visible := map[string]version.ParamDefinition{}
	var keys []string
	for _, scope := range []string{"environment", "service"} {
		for _, p := range pv.Parameters {
			if (p.Scope == "service") != (scope == "service") || scope == "service" && p.Service != service {
				continue
			}
			if _, seen := visible[p.Key]; !seen {
				keys = append(keys, p.Key)
			}
			visible[p.Key] = p
		}
	}
	params, _ := config["params"].(map[string]any)
	if params == nil {
		params = map[string]any{}
	}
	for _, key := range keys {
		p := visible[key]
		if p.Sensitive || p.Type == "secret" || !version.ValidScriptParamKey(key) || !version.ScriptReferencesParam(kind, text, key) {
			continue
		}
		declare(deployapi.TemplateParam{Key: key, Type: templateParamType(p.Type), Required: p.Required, DefaultValue: p.DefaultValue, Description: p.Description})
		if _, set := params[key]; !set {
			params[key] = "${" + key + "}"
		}
	}
	if len(params) > 0 {
		config["params"] = params
	}
}

func templateParamType(manifestType string) string {
	switch manifestType {
	case "bool":
		return contract.ParamTypeBool
	case "host_list":
		return contract.ParamTypeHost
	default:
		return contract.ParamTypeString
	}
}

func configText(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}
