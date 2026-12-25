package openapi

import (
	"reflect"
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
		"FieldError": map[string]any{
			"type":     "object",
			"required": []string{"field", "message"},
			"properties": map[string]any{
				"field":   map[string]any{"type": "string", "title": "字段路径"},
				"message": map[string]any{"type": "string", "title": "错误说明"},
			},
		},
		"GateViolation": map[string]any{
			"type":     "object",
			"required": []string{"gate", "message"},
			"properties": map[string]any{
				"gate":    map[string]any{"type": "string"},
				"code":    map[string]any{"type": "string"},
				"message": map[string]any{"type": "string"},
				"target":  map[string]any{"type": "string"},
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
		"Actor": map[string]any{
			"type":     "object",
			"required": []string{"id", "name", "username", "isAdmin"},
			"properties": map[string]any{
				"id":          map[string]any{"type": "string"},
				"name":        map[string]any{"type": "string"},
				"username":    map[string]any{"type": "string"},
				"role":        map[string]any{"type": "string"},
				"isAdmin":     map[string]any{"type": "boolean"},
				"subjectType": map[string]any{"type": "string", "enum": []string{"user", "personal_token", "service_account"}},
			},
		},
		"LoginRequest": map[string]any{
			"type":     "object",
			"required": []string{"username", "password"},
			"properties": map[string]any{
				"username": map[string]any{"type": "string"},
				"password": map[string]any{"type": "string", "format": "password", "writeOnly": true},
				"totpCode": map[string]any{"type": "string"},
			},
		},
		"PasswordChangeRequest": map[string]any{
			"type":     "object",
			"required": []string{"currentPassword", "newPassword"},
			"properties": map[string]any{
				"currentPassword": map[string]any{"type": "string", "format": "password", "writeOnly": true},
				"newPassword":     map[string]any{"type": "string", "format": "password", "writeOnly": true},
			},
		},
		"IntegrationCredentialInput": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"accessKey":    map[string]any{"type": "string", "writeOnly": true},
				"secretKey":    map[string]any{"type": "string", "writeOnly": true},
				"password":     map[string]any{"type": "string", "writeOnly": true},
				"token":        map[string]any{"type": "string", "writeOnly": true},
				"clientSecret": map[string]any{"type": "string", "writeOnly": true},
				"kubeconfig":   map[string]any{"type": "string", "writeOnly": true},
			},
		},
		"IntegrationView": map[string]any{
			"type":     "object",
			"required": []string{"scope", "kind", "enabled", "status", "hasCredentials"},
			"properties": map[string]any{
				"scope":           map[string]any{"type": "string"},
				"kind":            map[string]any{"type": "string"},
				"source":          map[string]any{"type": "string"},
				"enabled":         map[string]any{"type": "boolean"},
				"configured":      map[string]any{"type": "boolean"},
				"status":          map[string]any{"type": "string"},
				"statusLabel":     map[string]any{"type": "string"},
				"hasCredentials":  map[string]any{"type": "boolean"},
				"lastTestStatus":  map[string]any{"type": "string"},
				"lastTestMessage": map[string]any{"type": "string"},
				"config":          map[string]any{"type": "object", "additionalProperties": true},
			},
		},
		"UpgradeLeftoverItem": map[string]any{
			"type":     "object",
			"required": []string{"id", "migration", "category", "source", "itemKey", "reason"},
			"properties": map[string]any{
				"id":             map[string]any{"type": "integer"},
				"migration":      map[string]any{"type": "integer"},
				"category":       map[string]any{"type": "string"},
				"environmentId":  map[string]any{"type": "string"},
				"source":         map[string]any{"type": "string"},
				"itemKey":        map[string]any{"type": "string"},
				"reason":         map[string]any{"type": "string"},
				"resolvedBy":     map[string]any{"type": "string"},
				"resolutionNote": map[string]any{"type": "string"},
				"payload":        map[string]any{"type": "object", "additionalProperties": true},
			},
		},
		"NavigationItem": map[string]any{
			"type":     "object",
			"required": []string{"id", "code", "name", "path"},
			"properties": map[string]any{
				"id":       map[string]any{"type": "string"},
				"code":     map[string]any{"type": "string"},
				"name":     map[string]any{"type": "string"},
				"path":     map[string]any{"type": "string"},
				"icon":     map[string]any{"type": "string"},
				"order":    map[string]any{"type": "integer"},
				"enabled":  map[string]any{"type": "boolean"},
				"children": map[string]any{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/NavigationItem"}},
			},
		},
		"AuditEntry": map[string]any{
			"type":     "object",
			"required": []string{"id", "occurredAt", "actorType", "actorId", "action", "outcome"},
			"properties": map[string]any{
				"id":           map[string]any{"type": "integer"},
				"projectId":    map[string]any{"type": "string"},
				"occurredAt":   map[string]any{"type": "string", "format": "date-time"},
				"actorType":    map[string]any{"type": "string"},
				"actorId":      map[string]any{"type": "string"},
				"actorName":    map[string]any{"type": "string"},
				"action":       map[string]any{"type": "string"},
				"resourceType": map[string]any{"type": "string"},
				"resourceId":   map[string]any{"type": "string"},
				"outcome":      map[string]any{"type": "string"},
				"sourceIp":     map[string]any{"type": "string"},
				"requestId":    map[string]any{"type": "string"},
				"detail":       map[string]any{"type": "object", "additionalProperties": true},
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
