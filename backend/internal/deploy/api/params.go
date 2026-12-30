package api

import (
	"fmt"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
)

// mergeRunGroupMemberParams merges the declarations of all member templates by
// key. Two members cannot declare different types for the same key.
func mergeRunGroupMemberParams(fields *httpx.FieldErrors, templates []TemplateRecord) []contract.TemplateParam {
	var merged []contract.TemplateParam
	positions := make(map[string]int)
	for _, tpl := range templates {
		for _, p := range tpl.Parameters {
			i, exists := positions[p.Key]
			if !exists {
				positions[p.Key] = len(merged)
				merged = append(merged, p)
				continue
			}
			cur := &merged[i]
			if cur.Type != p.Type {
				fields.Add("parameters."+p.Key, fmt.Sprintf("运行组成员模板对参数 %q 声明了冲突的类型（%s 与 %s）", p.Key, cur.Type, p.Type))
				continue
			}
			cur.Required = cur.Required || p.Required
			cur.Sensitive = cur.Sensitive || p.Sensitive
			if cur.DefaultValue == "" {
				cur.DefaultValue = p.DefaultValue
			}
		}
	}
	return merged
}

// A member can only reference its own declarations. A sensitive declaration in
// any sibling also protects the key here. Never modify the template in place.
func indexParams(defs []contract.TemplateParam, group map[string]contract.TemplateParam) map[string]contract.TemplateParam {
	byKey := make(map[string]contract.TemplateParam, len(defs))
	for _, def := range defs {
		key := strings.TrimSpace(def.Key)
		def.Sensitive = def.Sensitive || group[key].Sensitive
		byKey[key] = def
	}
	return byKey
}

// Configuration updates and API requests accept the same scalar parameters.
// During a component or template save there are no runtime values yet.
func (c stepContext) scalarParam(key string) (string, bool) {
	if key == "" || strings.ContainsAny(key, "{}$") {
		return "", false
	}
	if c.component {
		return "", true
	}
	def := c.definitions[key]
	if def.Sensitive || (def.Type != contract.ParamTypeString && def.Type != contract.ParamTypeBool) {
		return "", false
	}
	if !c.run {
		return "", true
	}
	value := c.values[key]
	return value, value != ""
}
