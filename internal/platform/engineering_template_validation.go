package platform

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strings"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacydelivery"
)

var engineeringExpression = regexp.MustCompile(`\$\{([^}]+)\}`)

func (s *Server) validateQueuedEngineeringTemplate(ctx context.Context, project engineeringProjectTemplate, job engineeringTemplateWork) (portalInput, error) {
	var captured legacydelivery.TemplateServiceSnapshot
	if job.snapshot != nil {
		var err error
		captured, err = s.capturedValidationInputs(ctx, job)
		if err != nil {
			return nil, err
		}
	}
	return s.validateEngineeringTemplate(ctx, project, job.row, captured)
}

// A nil snapshot denotes an already accepted pre-migration task. Its original
// submit-time values cannot be recovered, so keep its previous binding rules.
func (s *Server) validateEngineeringTemplate(ctx context.Context, project engineeringProjectTemplate, row portalInput, captured legacydelivery.TemplateServiceSnapshot) (portalInput, error) {
	app := s.legacyAppID()
	kind := strings.ToLower(portalText(row, "deployType"))
	if kind != "appdeploy" && kind != "iac" {
		return nil, basicInvalid("未知的模板部署类型")
	}
	if owner := portalText(row, "appid"); kind == "appdeploy" && owner != "" && owner != app {
		return nil, basicInvalid("模板不属于当前应用")
	}
	tx, e := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if e != nil {
		return nil, e
	}
	defer tx.Rollback()
	var legacyValues legacydelivery.TemplateValues
	if captured == nil {
		legacyValues, e = legacydelivery.ReadTemplateValues(ctx, tx, app, portalText(row, "mapping"), s.options.Delivery.CredentialKey)
		if e != nil {
			return nil, e
		}
	}
	if kind == "appdeploy" {
		return s.checkApplicationTemplate(ctx, tx, app, row, captured, legacyValues)
	}
	var projectType string
	if e = tx.QueryRowContext(ctx, "SELECT coalesce(type,'') FROM legacy_deploy_project WHERE id=$1", project.id).Scan(&projectType); e != nil {
		return nil, e
	}
	id := strings.TrimSpace(portalText(row, "id"))
	version := strings.TrimSpace(portalText(row, "version"))
	if id == "" || version == "" || len(id) > 512 || len(version) > 512 {
		return nil, basicInvalid("IaC 模板编号或版本无效")
	}
	document, e := readNativeIaCTemplate(ctx, tx, app, id, version)
	native := e == nil
	if e != nil && !errors.Is(e, sql.ErrNoRows) {
		return nil, e
	}
	if e = tx.Commit(); e != nil {
		return nil, e
	}
	if !native {
		if s.options.IaCProvider == nil {
			return nil, basicInvalid("当前环境没有所选 IaC 模板版本")
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, iacReadPrefix+"/template/detail", nil)
		if err != nil {
			return nil, err
		}
		document, e = s.readProviderIaCTemplate(request, id, version)
		if e != nil {
			return nil, e
		}
	}
	overrides := legacyValues.Service
	if captured != nil {
		values, err := legacydelivery.ResolveTemplateServiceParameters(captured, s.options.Delivery.CredentialKey)
		if err != nil {
			return nil, err
		}
		overrides = make(map[string]legacydelivery.TemplateValue, len(values))
		for _, entry := range values {
			overrides[entry.Name] = entry.TemplateValue
		}
	}
	var grammar portalInput
	if native && projectType != "deploy" {
		grammar = nativeTemplateGrammar(document, false)
		if grammar["success"] != true {
			return templateGrammarFailure(grammar), nil
		}
	}
	inputs, data, e := applyTemplateOverrides(document, native, overrides)
	if e != nil {
		return nil, e
	}
	raw, e := json.Marshal(document)
	if e != nil {
		return nil, e
	}
	var expected []string
	keys := map[string]bool{}
	for _, ref := range engineeringExpression.FindAllStringSubmatch(string(raw), -1) {
		if !strings.Contains(ref[1], "::") && !keys[ref[1]] {
			keys[ref[1]] = true
			expected = append(expected, ref[1])
		}
	}
	sort.Strings(expected)
	resolved := legacyValues.Global
	if captured != nil {
		// The selected template (including a remote revision) must be read
		// before taking the current global values. Never hold a DB transaction
		// while waiting for the provider.
		current, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return nil, err
		}
		resolved, err = legacydelivery.ReadTemplateGlobalValues(ctx, current, app, s.options.Delivery.CredentialKey)
		_ = current.Rollback()
		if err != nil {
			return nil, err
		}
	}
	for _, declaration := range []portalInput{inputs, data} {
		for key := range declaration {
			item := mapField(declaration, key)
			if item == nil {
				return nil, basicInvalid("模板 spec.data 参数条目须为对象")
			}
			sensitive := item["sensitive"] == true || item["noEcho"] == true || overrides[key].Sensitive
			if declarationName := mapField(inputs, key); declarationName != nil {
				sensitive = sensitive || declarationName["sensitive"] == true || declarationName["noEcho"] == true
			}
			resolved[key] = legacydelivery.TemplateValue{Value: engineeringTemplateValue(item["value"]), Sensitive: sensitive}
		}
	}
	result := templateParameterResult(expected, resolved, true)
	details := portalInput{"parameterCheckResult": result["result"]}
	if projectType != "deploy" {
		if native {
			grammar = nativeTemplateGrammar(document, true)
		} else {
			reply, e := s.options.IaCProvider.Do(ctx, "POST", "/rest/v1/stack/grammarcheck", nil, document)
			if e != nil {
				return nil, e
			}
			// Preserve the decision while omitting all provider-echoed values.
			grammar = portalInput{"success": engineeringProviderGrammarSuccess(reply["success"])}
		}
		details["grammarCheckResult"] = grammar
		if grammar["success"] != true {
			result["status"] = "fail"
			result["message"] = "校验失败，请查看校验结果明细信息"
		}
	}
	result["result"] = details
	return result, nil
}

func (s *Server) checkApplicationTemplate(ctx context.Context, tx *sql.Tx, app string, row portalInput, captured legacydelivery.TemplateServiceSnapshot, legacyValues legacydelivery.TemplateValues) (portalInput, error) {
	group := strings.EqualFold(portalText(row, "templateType"), "groupModel")
	names, found, err := legacyappmodel.EngineeringStepParameters(ctx, tx, app, portalText(row, "id"), group)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, basicInvalid("当前环境没有所选模板或运行组成员")
	}
	normalize := strings.NewReplacer(".", "_", "-", "_")
	result := map[string]legacydelivery.TemplateValue{}
	if captured == nil {
		for _, entry := range append(orderedValidationValues(legacyValues.Service), orderedValidationValues(legacyValues.Global)...) {
			result[normalize.Replace(entry.Name)] = entry.TemplateValue
		}
		return templateParameterResult(names, result, false), nil
	}
	current, err := legacydelivery.ReadTemplateApplicationValues(ctx, tx, app, s.options.Delivery.CredentialKey)
	if err != nil {
		return nil, err
	}
	// Application-wide values are appended last. Open only captured values
	// that can actually supply a required parameter after normalization.
	for _, entry := range current {
		result[normalize.Replace(entry.Name)] = entry.TemplateValue
	}
	required := map[string]bool{}
	for _, name := range names {
		if _, present := result[name]; !present {
			required[name] = true
		}
	}
	for i := len(captured) - 1; i >= 0; i-- {
		name := normalize.Replace(captured[i].Name)
		if !required[name] {
			continue
		}
		value, err := legacydelivery.ResolveTemplateServiceParameters(captured[i:i+1], s.options.Delivery.CredentialKey)
		if err != nil {
			return nil, err
		}
		result[name] = value[0].TemplateValue
		delete(required, name)
	}
	return templateParameterResult(names, result, false), nil
}

func applyTemplateOverrides(document portalInput, native bool, overrides map[string]legacydelivery.TemplateValue) (portalInput, portalInput, error) {
	spec := mapField(document, "spec")
	if spec == nil && (document["spec"] != nil || (!native && len(overrides) > 0)) {
		return nil, nil, basicInvalid("模板 spec 须为对象，应用服务参数时不能为空")
	}
	data := mapField(spec, "data")
	if spec["data"] != nil && data == nil {
		return nil, nil, basicInvalid("模板 spec.data 须为参数对象")
	}
	inputs := portalInput(nil)
	if native {
		// The native resource schema allows root inputs. Explicit spec.data
		// still takes precedence, just as spec.data does over globals.
		inputs = mapField(document, "inputs")
		if document["inputs"] != nil && inputs == nil {
			return nil, nil, basicInvalid("模板 inputs 须为参数对象")
		}
		for key := range inputs {
			item := mapField(inputs, key)
			if item == nil {
				return nil, nil, basicInvalid("模板 inputs 参数条目须为对象")
			}
			if override, configured := overrides[key]; configured {
				item["value"] = override.Value
			}
		}
	}
	if len(overrides) > 0 {
		if spec == nil {
			spec = portalInput{}
			document["spec"] = spec
		}
		if data == nil {
			data = portalInput{}
			spec["data"] = data
		}
		for key, value := range overrides {
			entry := mapField(data, key)
			if entry == nil {
				if _, exists := data[key]; exists {
					return nil, nil, basicInvalid("模板 spec.data 参数条目须为对象")
				}
				entry = portalInput{"type": "string", "description": ""}
				data[key] = entry
			}
			entry["value"] = value.Value
		}
	}
	return inputs, data, nil
}

func orderedValidationValues(values map[string]legacydelivery.TemplateValue) []legacydelivery.NamedTemplateValue {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	out := make([]legacydelivery.NamedTemplateValue, 0, len(keys))
	for _, key := range keys {
		out = append(out, legacydelivery.NamedTemplateValue{Name: key, TemplateValue: values[key]})
	}
	return out
}

func engineeringTemplateValue(raw any) string {
	if raw == nil {
		return ""
	}
	if text, ok := raw.(string); ok {
		return text
	}
	data, _ := json.Marshal(raw)
	return string(data)
}

func templateParameterResult(expected []string, values map[string]legacydelivery.TemplateValue, iac bool) portalInput {
	missing := []string{}
	warn := map[string]string{}
	normal := map[string]string{}
	for _, key := range expected {
		item, ok := values[key]
		value := item.Value
		switch {
		case !ok:
			missing = append(missing, key)
		case strings.TrimSpace(value) == "" || (!iac && strings.EqualFold(strings.TrimSpace(value), "null")):
			switch {
			case iac:
				warn[key] = ""
			case item.Sensitive && value != "":
				warn[key] = "******"
			default:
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
	state, message := "success", "模板校验成功"
	if len(missing) > 0 {
		state, message = "fail", "校验失败，请查看校验结果明细信息"
	} else if len(warn) > 0 {
		state, message = "warn", "校验存在警告，请查看校验结果明细信息"
	}
	return portalInput{"status": state, "message": message, "result": portalInput{"missingList": missing, "warnMap": warn, "normalMap": normal}}
}
