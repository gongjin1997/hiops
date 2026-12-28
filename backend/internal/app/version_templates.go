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
	if !hasBundledTemplates(pv) {
		return nil
	}
	envs, err := environmentIDs(ctx, s.DB)
	if err != nil {
		slog.Warn("同步产品版本自带模板时读取环境列表失败", "versionId", pv.ID, "error", err)
		return err
	}
	var errs []error
	for _, envID := range envs {
		errs = append(errs, s.SyncVersionTemplatesForEnv(ctx, envID, pv, actorID))
	}
	return errors.Join(errs...)
}

// SyncVersionTemplatesForEnv idempotently materializes a product version's
// bundled templates into one environment without overwriting existing user or synced templates.
func (s *Server) SyncVersionTemplatesForEnv(ctx context.Context, envID string, pv version.ProductVersion, actorID string) error {
	if !hasBundledTemplates(pv) {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err == nil {
		defer tx.Rollback()
		if err = syncVersionTemplatesTx(ctx, tx, envID, pv, actorID); err == nil {
			err = tx.Commit()
		}
	}
	if err != nil {
		slog.Warn("同步产品版本自带模板写入环境失败", "envId", envID, "versionId", pv.ID, "error", err)
	}
	return err
}

// syncReadyVersionTemplatesTx gives a new environment the templates of every
// product version.
func syncReadyVersionTemplatesTx(ctx context.Context, tx *sql.Tx, envID string) error {
	versions, err := store.Rows(ctx, tx, func(row *sql.Rows, v *version.ProductVersion) error {
		return row.Scan(&v.ID, &v.Product, &v.Version)
	}, `SELECT id,product,version FROM delivery_product_versions WHERE status='ready' ORDER BY created_at,id`)
	if err != nil {
		return err
	}
	for _, pv := range versions {
		if err := loadBundledTemplatesTx(ctx, tx, &pv); err != nil {
			return err
		}
		if !hasBundledTemplates(pv) {
			continue
		}
		if err := syncVersionTemplatesTx(ctx, tx, envID, pv, "system"); err != nil {
			return err
		}
	}
	return nil
}

// loadBundledTemplatesTx reads the services with a template and, when there are
// any, the parameters of a product version.
func loadBundledTemplatesTx(ctx context.Context, tx *sql.Tx, pv *version.ProductVersion) (err error) {
	pv.Services, err = store.Rows(ctx, tx, func(row *sql.Rows, svc *version.ServiceSpec) error {
		return row.Scan(&svc.Name, &svc.DeployMode, &svc.TemplateRef, (*[]byte)(&svc.TemplateDoc))
	}, `SELECT service_name,deploy_mode,template_ref,template_doc FROM delivery_version_services
 WHERE version_id=$1 AND deploy_mode='template' AND template_ref<>'' ORDER BY position,service_name`, pv.ID)
	if err != nil || len(pv.Services) == 0 {
		return err
	}
	pv.Parameters, err = store.Rows(ctx, tx, func(row *sql.Rows, p *version.ParamDefinition) error {
		return row.Scan(&p.Key, &p.Scope, &p.Service, &p.Type, &p.Required, &p.DefaultValue, &p.Sensitive, &p.Description)
	}, `SELECT param_key,scope,service_name,param_type,required,default_value,sensitive,description
 FROM delivery_version_params WHERE version_id=$1 ORDER BY scope,service_name,param_key`, pv.ID)
	return err
}

func hasBundledTemplates(pv version.ProductVersion) bool {
	return slices.ContainsFunc(pv.Services, bundlesTemplate)
}

func bundlesTemplate(svc version.ServiceSpec) bool {
	return svc.DeployMode == "template" && strings.TrimSpace(svc.TemplateRef) != "" && len(bytes.TrimSpace(svc.TemplateDoc)) > 2
}

// syncVersionTemplatesTx adds the templates that the environment does not
// have yet. A template of a product version never changes afterwards.
func syncVersionTemplatesTx(ctx context.Context, tx *sql.Tx, envID string, pv version.ProductVersion, actorID string) error {
	return store.InEnvironment(ctx, tx, envID, func() error {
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
