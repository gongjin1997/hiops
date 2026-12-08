package app

import (
	"context"
	"database/sql"
	"sort"
	"strings"

	"hiops/internal/delivery"
	"hiops/internal/deploy"
)

func (s *Server) validateQueuedEngineeringTemplate(ctx context.Context, project engineeringProjectTemplate, job engineeringTemplateWork) (portalInput, error) {
	var captured delivery.TemplateServiceSnapshot
	if job.snapshot != nil {
		var err error
		captured, err = s.capturedValidationInputs(ctx, job)
		if err != nil {
			return nil, err
		}
	}
	return s.validateEngineeringTemplate(ctx, project, job.row, captured)
}

// validateEngineeringTemplate performs platform-native template checks
// (required parameters, ${...} references, step field rules, and registered
// script prechecks). External IaC grammar checks are retired.
func (s *Server) validateEngineeringTemplate(ctx context.Context, _ engineeringProjectTemplate, row portalInput, captured delivery.TemplateServiceSnapshot) (portalInput, error) {
	app := s.legacyAppID()
	kind := strings.ToLower(portalText(row, "deployType"))
	if kind == "iac" {
		return nil, basicInvalid("已停用外部 IaC 模板校验，请使用平台原生模板")
	}
	if kind != "appdeploy" {
		return nil, basicInvalid("未知的模板部署类型")
	}
	if owner := portalText(row, "appid"); owner != "" && owner != app {
		return nil, basicInvalid("模板不属于当前应用")
	}
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	var legacyValues delivery.TemplateValues
	if captured == nil {
		legacyValues, e = delivery.ReadTemplateValues(ctx, tx, app, portalText(row, "mapping"), s.options.Delivery.CredentialKey)
		if e != nil {
			return nil, e
		}
	}
	return s.checkApplicationTemplate(ctx, tx, app, row, captured, legacyValues)
}

func (s *Server) checkApplicationTemplate(ctx context.Context, tx *sql.Tx, app string, row portalInput, captured delivery.TemplateServiceSnapshot, legacyValues delivery.TemplateValues) (portalInput, error) {
	group := strings.EqualFold(portalText(row, "templateType"), "groupModel")
	var scriptRules deploy.IACScriptRegistry
	if root := s.platformServer(); root != nil {
		scriptRules = root.options.IACScriptRules
	}
	report, found, err := deploy.ValidateEngineeringTemplateTx(ctx, tx, app, portalText(row, "id"), group, scriptRules)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, basicInvalid("当前环境没有所选模板或运行组成员")
	}
	normalize := strings.NewReplacer(".", "_", "-", "_")
	result := map[string]delivery.TemplateValue{}
	if captured == nil {
		for _, entry := range append(orderedValidationValues(legacyValues.Service), orderedValidationValues(legacyValues.Global)...) {
			result[normalize.Replace(entry.Name)] = entry.TemplateValue
		}
		return buildTemplateValidationResult(report, result), nil
	}
	current, err := delivery.ReadTemplateApplicationValues(ctx, tx, app, s.options.Delivery.CredentialKey)
	if err != nil {
		return nil, err
	}
	// Application-wide values are appended last. Open only captured values
	// that can actually supply a required parameter after normalization.
	for _, entry := range current {
		result[normalize.Replace(entry.Name)] = entry.TemplateValue
	}
	required := map[string]bool{}
	for _, name := range report.Parameters {
		if _, present := result[name]; !present {
			required[name] = true
		}
	}
	for i := len(captured) - 1; i >= 0; i-- {
		name := normalize.Replace(captured[i].Name)
		if !required[name] {
			continue
		}
		value, err := delivery.ResolveTemplateServiceParameters(captured[i:i+1], s.options.Delivery.CredentialKey)
		if err != nil {
			return nil, err
		}
		result[name] = value[0].TemplateValue
		delete(required, name)
	}
	return buildTemplateValidationResult(report, result), nil
}

func orderedValidationValues(values map[string]delivery.TemplateValue) []delivery.NamedTemplateValue {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]delivery.NamedTemplateValue, 0, len(keys))
	for _, key := range keys {
		out = append(out, delivery.NamedTemplateValue{Name: key, TemplateValue: values[key]})
	}
	return out
}

func buildTemplateValidationResult(report deploy.EngineeringTemplateReport, values map[string]delivery.TemplateValue) portalInput {
	missing := []string{}
	warn := map[string]string{}
	normal := map[string]string{}
	for _, key := range report.Parameters {
		item, ok := values[key]
		value := item.Value
		switch {
		case !ok:
			missing = append(missing, key)
		case strings.TrimSpace(value) == "" || strings.EqualFold(strings.TrimSpace(value), "null"):
			if item.Sensitive && value != "" {
				warn[key] = "******"
			} else {
				warn[key] = value
			}
		default:
			if item.Sensitive {
				normal[key] = "******"
			} else {
				normal[key] = value
			}
		}
	}
	details := portalInput{
		"missingList": missing,
		"warnMap":     warn,
		"normalMap":   normal,
	}
	if len(report.StepErrors) > 0 {
		details["stepErrors"] = report.StepErrors
	}
	if len(report.StepWarnings) > 0 {
		details["stepWarnings"] = report.StepWarnings
	}
	if len(report.ScriptPrechecks) > 0 {
		details["scriptPrecheck"] = report.ScriptPrechecks
	}
	state, message := "success", "模板校验成功"
	if len(missing) > 0 || len(report.StepErrors) > 0 {
		state, message = "fail", "校验失败，请查看校验结果明细信息"
	} else if len(warn) > 0 || len(report.StepWarnings) > 0 {
		state, message = "warn", "校验存在警告，请查看校验结果明细信息"
	}
	return portalInput{"status": state, "message": message, "result": details}
}
