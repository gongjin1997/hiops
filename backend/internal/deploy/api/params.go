package api

import (
	"fmt"
	"slices"

	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
)

// mergeRunGroupMemberParams merges the declarations of all member templates by
// key. Two members cannot declare different types for the same key.
func mergeRunGroupMemberParams(fields *httpx.FieldErrors, templates []TemplateRecord) []contract.TemplateParam {
	var merged []contract.TemplateParam
	for _, tpl := range templates {
		for _, p := range tpl.Parameters {
			i := slices.IndexFunc(merged, func(m contract.TemplateParam) bool { return m.Key == p.Key })
			if i < 0 {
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
