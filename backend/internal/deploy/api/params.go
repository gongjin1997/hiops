package api

import (
	"fmt"
	"strings"

	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
)

// mergeRunGroupMemberParams merges parameter declarations across run-group member
// templates by key, reporting an error if two members declare incompatible types
// for the same key.
func mergeRunGroupMemberParams(fields *httpx.FieldErrors, templates []TemplateRecord) []contract.TemplateParam {
	var merged []contract.TemplateParam
	indexByKey := map[string]int{}
	for _, tpl := range templates {
		for _, p := range tpl.Parameters {
			key := strings.TrimSpace(p.Key)
			if key == "" {
				continue
			}
			if idx, exists := indexByKey[key]; exists {
				cur := merged[idx]
				if cur.Type != p.Type {
					fields.Add("parameters."+key, fmt.Sprintf("运行组成员模板对参数 %q 声明了冲突的类型（%s 与 %s）", key, cur.Type, p.Type))
					continue
				}
				cur.Required = cur.Required || p.Required
				cur.Sensitive = cur.Sensitive || p.Sensitive
				if !cur.HasDefault() && p.HasDefault() {
					cur.DefaultValue = p.DefaultValue
				}
				merged[idx] = cur
				continue
			}
			indexByKey[key] = len(merged)
			merged = append(merged, p)
		}
	}
	return merged
}
