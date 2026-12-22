package openapi

import (
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"

	"hiops/internal/httpx"
)

// Document is an OpenAPI 3.1.0 specification document assembled from registered routes
// and domain schema fragments (方案 3.4, P5-01).
type Document struct {
	OpenAPI    string                    `json:"openapi"`
	Info       Info                      `json:"info"`
	Servers    []Server                  `json:"servers"`
	Tags       []Tag                     `json:"tags,omitempty"`
	Paths      map[string]map[string]any `json:"paths"`
	Components Components                `json:"components"`
	Security   []map[string][]string     `json:"security,omitempty"`
	Extensions map[string]any            `json:"-"`

	// Retain declarations supplied only by Build fragments so validation
	// can detect a missing operation or body. Never serialize this index.
	deleteBodyOverrides map[string]bool
}

type Info struct {
	Title       string `json:"title"`
	Version     string `json:"version"`
	Description string `json:"description,omitempty"`
}

type Server struct {
	URL         string `json:"url"`
	Description string `json:"description,omitempty"`
}

type Tag struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type Components struct {
	SecuritySchemes map[string]any `json:"securitySchemes"`
	Schemas         map[string]any `json:"schemas"`
}

// OperationOverride lets a domain fragment enrich an auto-discovered route with exact
// request/response schema references, query parameters, and summaries.
type OperationOverride struct {
	Summary           string
	Description       string
	Tag               string
	OperationID       string
	RequestSchema     string // Component schema name (e.g. "LoginRequest")
	ResponseSchema    string // Component schema name (e.g. "MeResponse")
	SuccessStatus     string // Defaults to "200" (or "202" if spec.AsyncAccepted)
	QueryParameters   []map[string]any
	AdditionalErrors  map[string]any // HTTP status to another JSON shape besides ErrorEnvelope
	PassThrough       bool           // Upstream status and payload may replace a platform response.
	ResponseTypes     []any          // Alternative JSON results, e.g. a bare list or a page
	SuccessMediaTypes []string
	AdditionalSuccess []string
	ResponseHeaders   map[string]any
	ErrorStatuses     map[string]string

	// RequestBodyOptional allows omission of a declared body. It neither
	// creates a request schema nor changes required properties within it.
	RequestBodyOptional bool
}

// Fragment contributes domain-level component schemas and route operation overrides
// to the merged /api/v1/openapi.json document.
type Fragment struct {
	Name    string
	Tags    []Tag
	Schemas map[string]any
	// Reflected identifies Go types already emitted into this fragment. The
	// same types may be nested in a response registered by another route.
	Reflected  *Reflector
	Operations map[string]OperationOverride // Key: "METHOD /canonical/pattern"
}

var pathParamPattern = regexp.MustCompile(`\{([^}]+)\}`)

func normalizeOperationKey(key string) string {
	trimmed := strings.TrimSpace(key)
	method, pattern, ok := strings.Cut(trimmed, " ")
	if !ok {
		return trimmed
	}
	return strings.ToUpper(strings.TrimSpace(method)) + " " + strings.TrimSpace(pattern)
}

// Build assembles a deterministic OpenAPI 3.1.0 document from registered RouteSpecs
// and all registered domain fragments.
func Build(specs []httpx.RouteSpec, extraFragments ...Fragment) Document {
	frags := RegisteredFragments()
	frags = append(frags, extraFragments...)

	schemas := baseSchemas()
	opOverrides := map[string]OperationOverride{}
	tagDesc := defaultTagDescriptions()

	for _, f := range frags {
		for _, t := range f.Tags {
			if t.Name != "" {
				tagDesc[t.Name] = t.Description
			}
		}
		for name, s := range f.Schemas {
			schemas[name] = cloneSchemaNode(s)
		}
		for key, ov := range f.Operations {
			opOverrides[normalizeOperationKey(key)] = ov
		}
	}

	// Enforce writeOnly: true on every secret/credential property across all schemas (方案 3.4, P5-01).
	enforceWriteOnlySecrets(schemas)
	// One reflector for the whole document, so a Go type shared by several
	// routes is one schema (F-14).
	reflector := NewReflector(schemas)
	for _, f := range frags {
		if f.Reflected == nil {
			continue
		}
		for typ, name := range f.Reflected.seen {
			if _, found := f.Schemas[name]; found {
				reflector.seen[typ] = name
			}
		}
	}

	// Sort specs deterministically by pattern then method.
	sortedSpecs := make([]httpx.RouteSpec, len(specs))
	copy(sortedSpecs, specs)
	sort.Slice(sortedSpecs, func(i, j int) bool {
		if sortedSpecs[i].Pattern != sortedSpecs[j].Pattern {
			return sortedSpecs[i].Pattern < sortedSpecs[j].Pattern
		}
		return sortedSpecs[i].Method < sortedSpecs[j].Method
	})

	paths := map[string]map[string]any{}
	usedTags := map[string]bool{}
	usedOpIDs := map[string]int{}

	type bodySpec struct {
		op         map[string]any
		request    any
		override   string
		optional   bool
		media      string
		additional []string
	}
	var deletes []bodySpec
	var deleteOverrides map[string]bool
	requestRefs := map[reflect.Type]string{}
	attach := func(body bodySpec, reuse bool) {
		schema := map[string]any{"type": "object"}
		required := false
		if name := strings.TrimSpace(body.override); name != "" {
			schema = map[string]any{"$ref": "#/components/schemas/" + name}
			required = true
		} else if body.request != nil {
			typ := reflect.TypeOf(body.request)
			for typ.Kind() == reflect.Pointer {
				typ = typ.Elem()
			}
			if ref := requestRefs[typ]; reuse && ref != "" {
				schema = map[string]any{"$ref": ref}
				required = true
			} else if reflected := reflector.Schema(body.request); len(reflected) > 0 {
				schema, required = reflected, true
				if ref, ok := schema["$ref"].(string); ok {
					requestRefs[typ] = ref
				}
			}
		}
		if body.media == "application/octet-stream" && schema["type"] == "string" {
			schema["format"] = "binary"
		}
		content := map[string]any{body.media: map[string]any{"schema": schema}}
		for _, media := range body.additional {
			content[media] = content[body.media]
		}
		body.op["requestBody"] = map[string]any{
			"required": required && !body.optional,
			"content":  content,
		}
	}
	for _, spec := range sortedSpecs {
		methodLower := strings.ToLower(strings.TrimSpace(spec.Method))
		if methodLower == "" || spec.Pattern == "" {
			continue
		}
		key := normalizeOperationKey(spec.Method + " " + spec.Pattern)
		ov := opOverrides[key]

		tag := ov.Tag
		if tag == "" {
			tag = spec.Tag
		}
		if tag == "" {
			tag = inferTag(spec.Pattern)
		}
		usedTags[tag] = true

		opID := ov.OperationID
		if opID == "" {
			opID = spec.OperationID
		}
		if opID == "" {
			opID = buildOperationID(spec.Method, spec.Pattern)
		}
		if count := usedOpIDs[opID]; count > 0 {
			usedOpIDs[opID] = count + 1
			opID = opID + "_" + strings.ToLower(methodLower)
		} else {
			usedOpIDs[opID] = 1
		}

		summary := ov.Summary
		if summary == "" {
			summary = spec.Summary
		}
		if summary == "" {
			summary = spec.Method + " " + spec.Pattern
		}

		params := make([]map[string]any, 0)
		for _, match := range pathParamPattern.FindAllStringSubmatch(spec.Pattern, -1) {
			paramName := strings.TrimSuffix(match[1], "...")
			params = append(params, map[string]any{
				"name":     paramName,
				"in":       "path",
				"required": true,
				"schema":   map[string]any{"type": "string"},
			})
		}
		if spec.Idempotent {
			params = append(params, map[string]any{
				"name":        httpx.IdempotencyKeyHeader,
				"in":          "header",
				"required":    false,
				"description": "幂等键：同键同内容返回原结果，同键不同内容返回 409",
				"schema":      map[string]any{"type": "string", "minLength": 1, "maxLength": 128},
			})
		}
		if spec.StreamSSE {
			params = append(params, map[string]any{
				"name":        "Last-Event-ID",
				"in":          "header",
				"required":    false,
				"description": "断线续读的事件编号",
				"schema":      map[string]any{"type": "string"},
			})
		}
		params = append(params, ov.QueryParameters...)

		successStatus := strings.TrimSpace(ov.SuccessStatus)
		if successStatus == "" {
			if spec.AsyncAccepted {
				successStatus = "202"
			} else {
				successStatus = "200"
			}
		}

		successResp := successResponse(spec, ov, reflector, successStatus)

		errRef := map[string]any{
			"application/json": map[string]any{
				"schema": map[string]any{"$ref": "#/components/schemas/ErrorEnvelope"},
			},
		}
		responses := map[string]any{
			successStatus: successResp,
			"400":         map[string]any{"description": "请求参数错误", "content": errRef},
			"401":         map[string]any{"description": "未认证或会话已失效", "content": errRef},
			"403":         map[string]any{"description": "无权执行该操作", "content": errRef},
			"404":         map[string]any{"description": "资源不存在", "content": errRef},
			"409":         map[string]any{"description": "状态冲突、版本过期、门控未满足或幂等键冲突", "content": errRef},
			"422":         map[string]any{"description": "业务校验失败", "content": errRef},
			"500":         map[string]any{"description": "服务端内部错误", "content": errRef},
		}

		for _, code := range ov.AdditionalSuccess {
			if code == "204" || strings.HasPrefix(code, "3") {
				responses[code] = successResponse(spec, ov, reflector, code)
			} else {
				responses[code] = successResp
			}
		}
		for code, description := range ov.ErrorStatuses {
			responses[code] = map[string]any{"description": description, "content": errRef}
		}

		for code, alt := range ov.AdditionalErrors {
			choices := []any{map[string]any{"$ref": "#/components/schemas/ErrorEnvelope"}, reflector.Schema(alt)}
			responses[code] = map[string]any{
				"description": "平台错误或额外的认证要求",
				"content":     map[string]any{"application/json": map[string]any{"schema": map[string]any{"anyOf": choices}}},
			}
		}
		if ov.PassThrough {
			responses["default"] = map[string]any{"description": "上游原始状态与正文，平台拒绝时返回 ErrorEnvelope", "content": successResp["content"]}
			for code, response := range responses {
				if strings.HasPrefix(code, "4") || strings.HasPrefix(code, "5") {
					response.(map[string]any)["content"] = successResp["content"]
				}
			}
		}

		op := map[string]any{
			"operationId":   opID,
			"tags":          []string{tag},
			"summary":       summary,
			"responses":     responses,
			"x-hiops-scope": string(spec.Scope),
		}
		if ov.Description != "" {
			op["description"] = ov.Description
		}
		if len(params) > 0 {
			op["parameters"] = params
		}
		perms := spec.EffectivePermissions()
		if spec.PlatformPermission != "" && !slices.Contains(perms, spec.PlatformPermission) {
			perms = append(perms, spec.PlatformPermission)
		}
		if len(perms) > 0 {
			op["x-hiops-permissions"] = perms
		}
		if spec.Scope == httpx.ScopePublic {
			op["security"] = []map[string][]string{}
		}
		if !spec.NoRequestBody && usesRequestBody(methodLower, spec.Request != nil || strings.TrimSpace(ov.RequestSchema) != "") {
			body := bodySpec{op: op, request: spec.Request, override: ov.RequestSchema, optional: spec.RequestOptional || ov.RequestBodyOptional, media: requestMedia(spec), additional: spec.AdditionalMediaTypes}
			if methodLower == "delete" {
				// A DELETE may sort before an existing POST that uses the same
				// request. Resolve these last to keep existing component names stable.
				deletes = append(deletes, body)
				if spec.Request == nil {
					if deleteOverrides == nil {
						deleteOverrides = make(map[string]bool)
					}
					deleteOverrides[spec.Pattern] = true
				}
			} else {
				attach(body, false)
			}
		}

		if paths[spec.Pattern] == nil {
			paths[spec.Pattern] = map[string]any{}
		}
		paths[spec.Pattern][methodLower] = op
	}

	for _, body := range deletes {
		attach(body, true)
	}

	// Enforce writeOnly: true on every secret/credential property across all schemas
	// (including schemas reflected from RouteSpec.Request / RouteSpec.Response, G01).
	enforceWriteOnlySecrets(schemas)

	tagNames := make([]string, 0, len(usedTags))
	for name := range usedTags {
		tagNames = append(tagNames, name)
	}
	sort.Strings(tagNames)
	tags := make([]Tag, 0, len(tagNames))
	for _, name := range tagNames {
		tags = append(tags, Tag{Name: name, Description: tagDesc[name]})
	}

	return Document{
		OpenAPI: "3.1.0",
		Info: Info{
			Title:       "Hand Infra OPS API",
			Version:     "1.0.0",
			Description: "汉得基础架构运维平台（Hand Infra OPS）统一 /api/v1 接口规范",
		},
		Servers: []Server{{URL: httpx.APIV1Prefix, Description: "平台统一 API 前缀"}},
		Tags:    tags,
		Paths:   paths,
		Security: []map[string][]string{
			{"cookieSession": {}},
			{"bearerToken": {}},
		},
		Components: Components{
			SecuritySchemes: map[string]any{
				"cookieSession": map[string]any{
					"type": "apiKey",
					"in":   "cookie",
					"name": httpx.SessionCookieName,
				},
				"bearerToken": map[string]any{
					"type":         "http",
					"scheme":       "bearer",
					"bearerFormat": "hiops-token",
				},
			},
			Schemas: schemas,
		},
		deleteBodyOverrides: deleteOverrides,
	}
}

func inferTag(pattern string) string {
	p := strings.TrimPrefix(pattern, "/")
	switch {
	case strings.HasPrefix(p, "login"), strings.HasPrefix(p, "logout"), strings.HasPrefix(p, "bootstrap"),
		strings.HasPrefix(p, "session"), strings.HasPrefix(p, "account"), strings.HasPrefix(p, "me"),
		strings.HasPrefix(p, "auth"), strings.HasPrefix(p, "sso"), strings.HasPrefix(p, "ui/"):
		return "auth"
	case strings.HasPrefix(p, "openapi.json"):
		return "system"
	case strings.HasPrefix(p, "system/"), strings.HasPrefix(p, "accounts"), strings.HasPrefix(p, "environments") && !strings.Contains(p, "/"):
		return "system"
	case strings.Contains(p, "/delivery"), strings.Contains(p, "/artifact-rule"):
		return "delivery"
	case strings.Contains(p, "/deploy"), strings.Contains(p, "/stack"), strings.Contains(p, "/api-call-rules"):
		return "deploy"
	case strings.Contains(p, "/releases"), strings.Contains(p, "/changes"), strings.Contains(p, "/artifacts"):
		return "release"
	case strings.Contains(p, "/workflows"), strings.Contains(p, "/schedules"):
		return "flow"
	case strings.Contains(p, "/assets"), strings.Contains(p, "/inventory"), strings.Contains(p, "/region-rules"), strings.Contains(p, "/hosts"):
		return "cmdb"
	case strings.Contains(p, "/configs"), strings.Contains(p, "/dictionaries"), strings.Contains(p, "/config-files"):
		return "config"
	case strings.Contains(p, "/ops"), strings.Contains(p, "/executions"), strings.Contains(p, "/scripts"), strings.Contains(p, "/software"):
		return "ops"
	case strings.Contains(p, "/nodes"), strings.Contains(p, "/node-"), strings.Contains(p, "/salt"), strings.Contains(p, "/peer-probe"):
		return "node"
	case strings.Contains(p, "/gateway"):
		return "gateway"
	case strings.Contains(p, "/checks"), strings.Contains(p, "/alerts"), strings.Contains(p, "/incidents"), strings.Contains(p, "/metrics"), strings.Contains(p, "/overview"):
		return "observe"
	case strings.Contains(p, "/audit"):
		return "audit"
	case strings.Contains(p, "/approval"), strings.Contains(p, "/risk"):
		return "approval"
	case strings.Contains(p, "/environments/"):
		return "environment"
	default:
		return "general"
	}
}

func defaultTagDescriptions() map[string]string {
	return map[string]string{
		"auth":        "认证、会话与个人账号",
		"system":      "系统管理（用户、角色、集成、升级、环境）",
		"environment": "环境设置、成员、目标与策略",
		"delivery":    "交付工程、产品版本、规划、预检、台账与验收",
		"deploy":      "应用部署模板、组件、运行组与堆栈",
		"release":     "软件发布、制品与受保护变更",
		"flow":        "编排流程与定时任务",
		"cmdb":        "资产模型、主机资产、拓扑与区域规则",
		"config":      "配置中心、配置文件、基础数据与字典",
		"ops":         "运维作业、脚本仓库、软件仓库与执行记录",
		"node":        "Go Agent 执行节点与 Salt 通道",
		"gateway":     "接口规则、路由、上游与调用记录",
		"observe":     "服务检查、运行指标、告警事件与总览",
		"audit":       "平台与环境签名审计日志",
		"approval":    "审批中心与高危操作策略",
	}
}

func buildOperationID(method, pattern string) string {
	parts := strings.FieldsFunc(pattern, func(r rune) bool {
		return r == '/' || r == '-' || r == '_' || r == '.' || r == '{' || r == '}'
	})
	var b strings.Builder
	b.WriteString(strings.ToLower(method))
	for _, p := range parts {
		if p == "" {
			continue
		}
		b.WriteString(strings.ToUpper(p[:1]))
		if len(p) > 1 {
			b.WriteString(p[1:])
		}
	}
	return b.String()
}

var secretFieldKeywords = []string{
	"password", "secret", "privatekey", "accesskey", "secretkey",
	"clientsecret", "bindpassword", "kubeconfig", "passphrase", "apikey",
}

func isSecretFieldName(name string) bool {
	low := strings.ToLower(strings.TrimSpace(name))
	if low == "" || strings.HasPrefix(low, "has") || strings.HasPrefix(low, "is") ||
		strings.HasSuffix(low, "configured") || strings.HasSuffix(low, "set") ||
		strings.HasSuffix(low, "hash") || strings.HasSuffix(low, "id") ||
		strings.HasSuffix(low, "count") || strings.HasSuffix(low, "at") ||
		strings.HasSuffix(low, "days") || strings.HasSuffix(low, "length") ||
		strings.HasSuffix(low, "prefix") || strings.HasSuffix(low, "hint") ||
		strings.HasSuffix(low, "required") || strings.HasSuffix(low, "expired") ||
		strings.HasSuffix(low, "policy") {
		return false
	}
	for _, kw := range secretFieldKeywords {
		if strings.Contains(low, kw) {
			return true
		}
	}
	return low == "token" || low == "credential" || low == "credentials"
}

// Fragment maps are registered globally. Secret annotations added by Build
// must not mutate those shared maps when handlers start concurrently.
func cloneSchemaNode(node any) any {
	switch x := node.(type) {
	case map[string]any:
		m := make(map[string]any, len(x))
		for k, v := range x {
			m[k] = cloneSchemaNode(v)
		}
		return m
	case []any:
		a := make([]any, len(x))
		for i, v := range x {
			a[i] = cloneSchemaNode(v)
		}
		return a
	}
	return node
}

func enforceWriteOnlySecrets(schemas map[string]any) {
	for _, raw := range schemas {
		enforceWriteOnlyRecursive(raw)
	}
}

func enforceWriteOnlyRecursive(node any) {
	obj, ok := node.(map[string]any)
	if !ok {
		return
	}
	if props, ok := obj["properties"].(map[string]any); ok {
		for fieldName, propVal := range props {
			if propMap, ok := propVal.(map[string]any); ok {
				if isSecretFieldName(fieldName) {
					if _, explicit := propMap["readOnly"]; !explicit {
						propMap["writeOnly"] = true
					}
				}
				enforceWriteOnlyRecursive(propMap)
			}
		}
	}
	if items, ok := obj["items"]; ok {
		enforceWriteOnlyRecursive(items)
	}
}

// CheckISS24Typos scans all paths and schema property names in doc and returns any
// legacy misspelled identifiers forbidden by ISS-24.
func CheckISS24Typos(doc Document) []string {
	banned := []string{
		"deoloy", "ceact", "authorisation", "managem", "sucess",
		"querapp", "dwnloads", "pacakge", "statistatus",
	}
	var hits []string
	check := func(loc, text string) {
		low := strings.ToLower(text)
		for _, bad := range banned {
			if strings.Contains(low, bad) {
				hits = append(hits, loc+": contains typo "+bad+" in "+text)
			}
		}
	}
	// Fragments use both typed slices and JSON-decoded arrays. Only inspect
	// names in the contract, never historical values, examples or prose.
	walkList := func(v any, visit func(map[string]any)) {
		switch entries := v.(type) {
		case []map[string]any:
			for _, entry := range entries {
				visit(entry)
			}
		case []any:
			for _, entry := range entries {
				if obj, ok := entry.(map[string]any); ok {
					visit(obj)
				}
			}
		}
	}
	var walkSchema func(string, any)
	walkSchema = func(prefix string, v any) {
		m, ok := v.(map[string]any)
		if !ok {
			return
		}
		props, _ := m["properties"].(map[string]any)
		for k, pv := range props {
			check("schema."+prefix, k)
			walkSchema(prefix+"."+k, pv)
		}
		for _, key := range []string{"items", "additionalProperties", "not"} {
			if child, ok := m[key]; ok {
				walkSchema(prefix+"."+key, child)
			}
		}
		for _, key := range []string{"oneOf", "allOf", "anyOf", "prefixItems"} {
			walkList(m[key], func(child map[string]any) { walkSchema(prefix+"."+key, child) })
		}
	}
	walkContent := func(prefix string, v any) {
		body, _ := v.(map[string]any)
		content, _ := body["content"].(map[string]any)
		for mime, item := range content {
			media, _ := item.(map[string]any)
			walkSchema(prefix+"."+mime, media["schema"])
		}
	}
	for path, methods := range doc.Paths {
		check("path", path)
		for method, raw := range methods {
			op, _ := raw.(map[string]any)
			where := method + " " + path
			walkList(op["parameters"], func(param map[string]any) {
				name, _ := param["name"].(string)
				check(where+" parameter", name)
				walkSchema(where+"."+name, param["schema"])
			})
			walkContent(where+".request", op["requestBody"])
			responses, _ := op["responses"].(map[string]any)
			for status, response := range responses {
				walkContent(where+"."+status, response)
			}
		}
	}
	for name, s := range doc.Components.Schemas {
		check("schema", name)
		walkSchema(name, s)
	}
	sort.Strings(hits)
	return hits
}
