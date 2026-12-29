package openapi

import (
	"encoding/json"
	"reflect"
	"regexp"
	"slices"
	"sync"
)

var (
	fragmentMu sync.RWMutex
	fragments  []Fragment
)

// RegisterFragment registers a domain OpenAPI fragment to be merged into /api/v1/openapi.json.
func RegisterFragment(f Fragment) {
	fragmentMu.Lock()
	defer fragmentMu.Unlock()
	for i := range fragments {
		if fragments[i].Name == f.Name && f.Name != "" {
			fragments[i] = f
			return
		}
	}
	fragments = append(fragments, f)
}

// RegisteredFragments returns a snapshot of all registered domain fragments.
func RegisteredFragments() []Fragment {
	fragmentMu.RLock()
	defer fragmentMu.RUnlock()
	out := make([]Fragment, len(fragments))
	copy(out, fragments)
	return out
}

func baseSchemas() map[string]any {
	return map[string]any{
		"ErrorBody": map[string]any{
			"type":     "object",
			"required": []string{"code", "message"},
			"properties": map[string]any{
				"code":    map[string]any{"type": "string", "description": "平台错误码"},
				"message": map[string]any{"type": "string", "description": "面向用户的中文错误说明"},
				"details": map[string]any{"type": "object", "additionalProperties": true, "description": "可选的结构化错误明细（如字段错误或门控原因）"},
			},
		},
		"ErrorEnvelope": map[string]any{
			"type":     "object",
			"required": []string{"error"},
			"properties": map[string]any{
				"error": map[string]any{"$ref": "#/components/schemas/ErrorBody"},
			},
		},
		"CommandResult": map[string]any{
			"type":     "object",
			"required": []string{"action", "resourceId", "status"},
			"properties": map[string]any{
				"action":     map[string]any{"type": "string"},
				"resourceId": map[string]any{"type": "string"},
				"status":     map[string]any{"type": "string"},
				"message":    map[string]any{"type": "string"},
				"details":    map[string]any{"type": "object", "additionalProperties": true},
			},
		},
	}
}

// SchemaConflicts 列出几个包用了同一个组件名、内容却不一样的情况。合并时后来的会盖掉先来的，
// 前一个接口的类型就悄悄变了；生成类型和契约测试时查它。
func SchemaConflicts(frags []Fragment) []string {
	owner := map[string]Fragment{}
	var conflicts []string
	for _, f := range frags {
		for name, schema := range f.Schemas {
			first, taken := owner[name]
			if !taken {
				owner[name] = f
			} else if !reflect.DeepEqual(first.Schemas[name], schema) {
				conflicts = append(conflicts, name+"（"+first.Name+"、"+f.Name+"）")
			}
		}
	}
	slices.Sort(conflicts)
	return conflicts
}

var schemaRef = regexp.MustCompile(`"\$ref":"#/components/schemas/([^"]+)"`)

// ValidateSchemaReferences 从路径开始追踪请求、响应和错误体，避免只在旧组件间互相引用的类型继续进入前端。
func ValidateSchemaReferences(doc Document) []string {
	var issues []string
	seen := map[string]bool{}
	pending := []any{doc.Paths}
	for len(pending) > 0 {
		text, err := json.Marshal(pending[0])
		if err != nil {
			return []string{err.Error()}
		}
		pending = pending[1:]
		for _, match := range schemaRef.FindAllSubmatch(text, -1) {
			name := string(match[1])
			if seen[name] {
				continue
			}
			seen[name] = true
			if schema := doc.Components.Schemas[name]; schema != nil {
				pending = append(pending, schema)
			} else {
				issues = append(issues, "接口引用了未登记的组件 "+name)
			}
		}
	}
	for name := range doc.Components.Schemas {
		if !seen[name] {
			issues = append(issues, "接口未使用的组件 "+name)
		}
	}
	slices.Sort(issues)
	return issues
}
