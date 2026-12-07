package legacyappmodel

import (
	"reflect"
	"strings"
)

// ValidateCSBStackTemplateForActor verifies source ownership and the trusted
// job context before predecessor-step outputs are available.
func (p *Provider) ValidateCSBStackTemplateForActor(app, binding, actor string, in CSBStackInput) (string, error) {
	target, _, err := p.csbStackContextTemplate(app, binding, actor, in)
	return target.StackName, err
}

func (p *Provider) csbStackContextTemplate(app, binding, actor string, in CSBStackInput) (CSBStackTarget, CSBStackInput, error) {
	target, err := p.csbStackTemplate(app, binding, in)
	if err != nil {
		return target, in, err
	}
	source := in.DeployBody
	replace, err := p.csbStack.contextReplacer(actor, source)
	if err != nil || replace == nil {
		return target, in, err
	}
	// The original builds this scalar before later input-list substitution.
	// Keep the approved text representation for rendered SHA matching.
	in.DeployBody = replace.Replace(source)
	if len(target.Parameters) > 0 {
		before, beforeOK := csbStackRuleTemplate(target, source)
		after, afterOK := csbStackRuleTemplate(target, in.DeployBody)
		if !beforeOK || !afterOK || !reflect.DeepEqual(replaceCSBStackContextValues(before, replace), after) {
			return target, in, errCSBStackTarget
		}
	}
	return target, in, nil
}

func (p *CSBStackProvider) contextReplacer(actor, source string) (*strings.Replacer, error) {
	cfg := p.config
	replacements := make([]string, 0, 6)
	length := len(source)
	for _, field := range []struct{ name, value, errorText string }{
		{"[userid]", actor, "CSB 部署正文的 [userid] 需要有效的已认证作业操作者"},
		{"[appid]", cfg.LocalApp, "CSB 部署正文的 [appid] 需要有效的已登记应用"},
		{"[enterpriseId]", cfg.JobEnterprise, "CSB 部署正文的 [enterpriseId] 需要登记 jobEnterprise"},
	} {
		count := strings.Count(source, field.name)
		if count == 0 {
			continue
		}
		if !validCSBStackContextID(field.value) {
			return nil, modelError(field.errorText)
		}
		replacements = append(replacements, field.name, field.value)
		length += count * (len(field.value) - len(field.name))
	}
	if len(replacements) == 0 {
		return nil, nil
	}
	if length > maxCSBStackBody {
		return nil, errCSBStackTarget
	}
	return strings.NewReplacer(replacements...), nil
}

func (p *CSBStackProvider) taskField(actor, text string) (string, error) {
	replacer, err := p.contextReplacer(actor, text)
	if err != nil || replacer == nil {
		return text, err
	}
	return replacer.Replace(text), nil
}

func validCSBStackContextID(value string) bool {
	if !csbStackToken.MatchString(value) {
		return false
	}
	first := value[0]
	return first >= '0' && first <= '9' || first >= 'a' && first <= 'z' || first >= 'A' && first <= 'Z'
}

// Context can change string values in rule-based templates. The temporary
// parsed object preserves the registered keys, node kinds and rule positions.
func replaceCSBStackContextValues(value any, replace *strings.Replacer) any {
	switch value := value.(type) {
	case map[string]any:
		for key, child := range value {
			value[key] = replaceCSBStackContextValues(child, replace)
		}
		return value
	case []any:
		for i, child := range value {
			value[i] = replaceCSBStackContextValues(child, replace)
		}
		return value
	case string:
		return replace.Replace(value)
	default:
		return value
	}
}
