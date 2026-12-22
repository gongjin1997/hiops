package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode/utf16"

	"hiops/internal/httpx"
	"hiops/internal/openapi"
	"hiops/internal/outbound"
)

const (
	maxGatewayManageBodyBytes = 2 << 20
	maxRouterNameUTF16Len     = 64
	maxRouterDomainUTF16Len   = 256
	maxUpstreamAliasLen       = 64
	maxUpstreamBaseURLLen     = 512
	maxUpstreamHealthPathLen  = 256
	maxUpstreamDescUTF16Len   = 512
)

var safeGatewayFieldName = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}$`)

func init() {
	const base = "/environments/{project}/gateway"
	schemas := map[string]any{}
	openapi.ReflectSchema(RouterInput{}, schemas)
	openapi.ReflectSchema(UnifiedRouterView{}, schemas)
	openapi.ReflectSchema(UpstreamInput{}, schemas)
	openapi.ReflectSchema(UpstreamUpdateInput{}, schemas)
	openapi.ReflectSchema(Upstream{}, schemas)
	openapi.ReflectSchema(NativeRuleInput{}, schemas)
	openapi.ReflectSchema(RuleSaveResult{}, schemas)
	openapi.ReflectSchema(RuleAuthInput{}, schemas)
	openapi.ReflectSchema(RuleAuthResult{}, schemas)
	// gatewayInvoke validates the raw body with json.Valid. The schema must
	// describe an arbitrary JSON value without adding a wrapper property.
	schemas["GatewayInvokeJSON"] = map[string]any{
		"title":       "接口调用请求正文",
		"description": "必填，最多 1 MiB。允许单个合法 JSON 值，具体内容由目标接口约定。",
		"oneOf": []map[string]any{
			{"type": "object", "additionalProperties": map[string]any{"$ref": "#/components/schemas/GatewayInvokeJSON"}},
			{"type": "array", "items": map[string]any{"$ref": "#/components/schemas/GatewayInvokeJSON"}},
			{"type": "string"}, {"type": "number"}, {"type": "boolean"}, {"type": "null"},
		},
	}
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "gateway_manage_v1",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"POST " + base + "/invoke/{rule}": {PassThrough: true, SuccessMediaTypes: []string{"application/json", "text/plain"}, AdditionalSuccess: []string{"204"},
				RequestSchema: "GatewayInvokeJSON",
				Description:   "按规则转发 JSON 请求。成功取得上游响应时返回原状态码和 JSON 或纯文本正文，204 无正文。",
			},
			"GET " + base + "/invoke/{rule}": {PassThrough: true, SuccessMediaTypes: []string{"application/json", "text/plain"}, AdditionalSuccess: []string{"204"},
				Description: "按规则转发查询参数。成功取得上游响应时返回原状态码和 JSON 或纯文本正文，204 无正文。",
			},
			"GET " + base + "/rules/{id}/monitor": {
				Description: "在现场时区按日统计已记录的调用，包含起止时刻。缺少结果的调用只计入调用量。平均耗时只用非负的已记录毫秒数。",
				QueryParameters: []map[string]any{
					{"in": "query", "name": "from", "description": "调用起始时间（含），省略时不限制起点", "schema": map[string]any{"type": "string", "format": "date-time"}},
					{"in": "query", "name": "to", "description": "调用结束时间（含），省略时不限制终点", "schema": map[string]any{"type": "string", "format": "date-time"}},
				},
			},
			"POST " + base + "/routers": {
				SuccessStatus:  "201",
				RequestSchema:  "RouterInput",
				ResponseSchema: "UnifiedRouterView",
				Description:    "在当前环境新建接口路由；urlType 支持 https、http、https://、http:// 并统一归一化为带 :// 的形式保存。",
			},
			"PUT " + base + "/routers/{id}": {
				RequestSchema:  "RouterInput",
				ResponseSchema: "UnifiedRouterView",
				Description:    "更新当前环境指定接口路由；启用默认路由时会在同一事务内取消同环境原默认路由。",
			},
			"POST " + base + "/upstreams": {
				SuccessStatus:  "201",
				RequestSchema:  "UpstreamInput",
				ResponseSchema: "Upstream",
				Description:    "在当前环境登记固定 HTTPS 上游服务；受出站安全策略约束，超时省略或为 0 时默认 15000 毫秒。",
			},
			"PUT " + base + "/upstreams/{id}": {
				RequestSchema:  "UpstreamUpdateInput",
				ResponseSchema: "Upstream",
				Description:    "更新当前环境指定上游服务；省略 alias、name、baseUrl、timeoutMs(0) 或 enabled 时沿用原值，已被接口规则引用的上游不可修改别名。",
			},
			"POST " + base + "/rules": {
				RequestSchema:  "NativeRuleInput",
				ResponseSchema: "RuleSaveResult",
				Description:    "新建或按 revision 乐观锁更新当前环境接口规则；新建时 revision 须为 0，更新时须传入规则 id 与当前 revision。",
			},
			"PUT " + base + "/rules/{id}": {
				RequestSchema:  "NativeRuleInput",
				ResponseSchema: "RuleSaveResult",
				Description:    "按路径规则编号 {id} 更新当前环境接口规则；若显式传入非零 revision，将按乐观锁校验当前修订版本。",
			},
			"PUT " + base + "/rules/{id}/auth": {
				RequestSchema:  "RuleAuthInput",
				ResponseSchema: "RuleAuthResult",
				Description:    "更新当前环境指定接口规则的调用授权开关及应用、服务账号白名单，并递增规则修订版本号。",
			},
		},
	})
}

// RouterInput is the request payload for creating or updating an environment gateway router (P5-24 G01/G05).
type RouterInput struct {
	Name       string `json:"name" label:"路由名称" desc:"环境内唯一路由名称，仅支持中文、英文、数字和 ._-，长度不超过 64 个字符" required:"true" minLength:"1" maxLength:"64"`
	URLType    string `json:"urlType" label:"协议类型" desc:"目标协议类型，支持 https、http、https://、http://，保存后统一归一化为 https:// 或 http://" required:"true" enum:"https,http,https://,http://"`
	DomainName string `json:"domainName" label:"域名与端口" desc:"目标域名与可选端口或固定路径前缀（如 api.internal.example.com 或 127.0.0.1:8443），仅支持中文、英文、数字和 /_-.:{}" required:"true" minLength:"1" maxLength:"256"`
	IsDefault  bool   `json:"isDefault" label:"设为默认路由" desc:"开启后作为当前环境默认接口路由，并自动取消同环境原默认路由标记"`
}

// UpstreamUpdateInput is the request payload for updating an existing upstream service (P5-24 G01/G05).
// Omitting alias, name, baseUrl, timeoutMs (or 0), or enabled preserves the existing stored values.
type UpstreamUpdateInput struct {
	Alias           string `json:"alias,omitempty" label:"服务别名" desc:"环境内唯一上游别名，省略时沿用原值；修改时须以字母或数字开头，仅支持字母、数字、下划线和连字符，长度不超过 64 字符" maxLength:"64" pattern:"^[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}$"`
	Name            string `json:"name,omitempty" label:"上游名称" desc:"展示名称，省略时沿用原值，长度不超过 150 字符" maxLength:"150"`
	BaseURL         string `json:"baseUrl,omitempty" label:"基础地址" desc:"固定的 HTTPS 上游基础地址（受出站安全策略约束，不允许凭据、查询参数、片段或相对路径）；省略时沿用原值" maxLength:"512"`
	TimeoutMs       int    `json:"timeoutMs,omitempty" label:"请求超时（毫秒）" desc:"转发请求超时时间，范围 100 至 300000 毫秒；省略或为 0 时沿用原超时" minimum:"100" maximum:"300000"`
	HealthCheckPath string `json:"healthCheckPath,omitempty" label:"健康检查路径" desc:"可选固定路径，须以 / 开头且不能包含 //、.、..、查询参数或非法字符，长度不超过 256 字符；留空时清空原路径" maxLength:"256"`
	Description     string `json:"description,omitempty" label:"说明" desc:"上游服务用途或变更说明，长度不超过 512 字符；留空时清空原说明" maxLength:"512"`
	Enabled         *bool  `json:"enabled,omitempty" label:"启用上游" desc:"是否启用该上游服务；省略时沿用原启用状态"`
}

func (u UpstreamUpdateInput) toUpstreamInput() UpstreamInput {
	return UpstreamInput{
		Alias:           u.Alias,
		Name:            u.Name,
		BaseURL:         u.BaseURL,
		TimeoutMs:       u.TimeoutMs,
		HealthCheckPath: u.HealthCheckPath,
		Description:     u.Description,
		Enabled:         u.Enabled,
	}
}

type upstreamValidationError struct {
	fields *httpx.FieldErrors
}

func (e *upstreamValidationError) Error() string {
	if e == nil || e.fields == nil {
		return ErrUpstreamInvalid.Error()
	}
	return e.fields.Error()
}

func (e *upstreamValidationError) Unwrap() []error {
	if e == nil {
		return []error{ErrUpstreamInvalid}
	}
	return []error{ErrUpstreamInvalid, e.fields}
}

func decodeStrictJSONObject(w http.ResponseWriter, r *http.Request) (map[string]json.RawMessage, map[string]bool, bool) {
	if r.Body == nil {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxGatewayManageBodyBytes)
	dec := json.NewDecoder(r.Body)
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, nil, false
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		httpx.Fail(w, http.StatusBadRequest, "请求包含额外内容")
		return nil, nil, false
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		httpx.FailField(w, "body", "请求体须为有效的 JSON 对象")
		return nil, nil, false
	}
	objDec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := objDec.Token()
	if err != nil {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, nil, false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		httpx.FailField(w, "body", "请求体须为有效的 JSON 对象")
		return nil, nil, false
	}
	fields := make(map[string]json.RawMessage)
	dups := make(map[string]bool)
	for objDec.More() {
		keyTok, err := objDec.Token()
		if err != nil {
			httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
			return nil, nil, false
		}
		key, ok := keyTok.(string)
		if !ok {
			httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
			return nil, nil, false
		}
		var val json.RawMessage
		if err := objDec.Decode(&val); err != nil {
			httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
			return nil, nil, false
		}
		if _, exists := fields[key]; exists {
			dups[key] = true
			continue
		}
		fields[key] = bytes.TrimSpace(val)
	}
	if _, err := objDec.Token(); err != nil {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, nil, false
	}
	return fields, dups, true
}

func isJSONNull(raw json.RawMessage) bool {
	return len(raw) == 0 || bytes.Equal(raw, []byte("null"))
}

func decodeOptionalStringField(raw map[string]json.RawMessage, dups map[string]bool, key, typeMsg string, dst *string, fe *httpx.FieldErrors, skip map[string]bool) {
	if dups[key] {
		fe.Add(key, "请求包含重复字段")
		skip[key] = true
		return
	}
	val, exists := raw[key]
	if !exists || isJSONNull(val) {
		return
	}
	var s string
	if err := json.Unmarshal(val, &s); err != nil {
		fe.Add(key, typeMsg)
		skip[key] = true
		return
	}
	*dst = s
}

func decodeOptionalBoolField(raw map[string]json.RawMessage, dups map[string]bool, key, typeMsg string, dst *bool, fe *httpx.FieldErrors, skip map[string]bool) {
	if dups[key] {
		fe.Add(key, "请求包含重复字段")
		skip[key] = true
		return
	}
	val, exists := raw[key]
	if !exists || isJSONNull(val) {
		return
	}
	var b bool
	if err := json.Unmarshal(val, &b); err != nil {
		fe.Add(key, typeMsg)
		skip[key] = true
		return
	}
	*dst = b
}

func decodeOptionalBoolPtrField(raw map[string]json.RawMessage, dups map[string]bool, key, typeMsg string, dst **bool, fe *httpx.FieldErrors, skip map[string]bool) {
	if dups[key] {
		fe.Add(key, "请求包含重复字段")
		skip[key] = true
		return
	}
	val, exists := raw[key]
	if !exists || isJSONNull(val) {
		return
	}
	var b bool
	if err := json.Unmarshal(val, &b); err != nil {
		fe.Add(key, typeMsg)
		skip[key] = true
		return
	}
	*dst = &b
}

func decodeOptionalIntField(raw map[string]json.RawMessage, dups map[string]bool, key, typeMsg string, dst *int, fe *httpx.FieldErrors, skip map[string]bool) {
	if dups[key] {
		fe.Add(key, "请求包含重复字段")
		skip[key] = true
		return
	}
	val, exists := raw[key]
	if !exists || isJSONNull(val) {
		return
	}
	var n int
	if err := json.Unmarshal(val, &n); err != nil {
		fe.Add(key, typeMsg)
		skip[key] = true
		return
	}
	*dst = n
}

func rejectUnknownObjectFields(raw map[string]json.RawMessage, allowed map[string]bool, fe *httpx.FieldErrors) {
	var unknown []string
	for k := range raw {
		if !allowed[k] {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	unsafeAdded := false
	for _, k := range unknown {
		if safeGatewayFieldName.MatchString(k) {
			fe.Add(k, "不支持该字段")
			continue
		}
		if !unsafeAdded {
			fe.Add("body", "请求包含不支持的字段")
			unsafeAdded = true
		}
	}
}

var allowedRouterFields = map[string]bool{
	"name":       true,
	"urlType":    true,
	"domainName": true,
	"isDefault":  true,
}

var allowedUpstreamFields = map[string]bool{
	"alias":           true,
	"name":            true,
	"baseUrl":         true,
	"timeoutMs":       true,
	"healthCheckPath": true,
	"description":     true,
	"enabled":         true,
}

func decodeRouterInput(w http.ResponseWriter, r *http.Request) (RouterInput, httpx.FieldErrors, map[string]bool, bool) {
	raw, dups, ok := decodeStrictJSONObject(w, r)
	if !ok {
		return RouterInput{}, httpx.FieldErrors{}, nil, false
	}
	var in RouterInput
	var fe httpx.FieldErrors
	skip := make(map[string]bool)
	decodeOptionalStringField(raw, dups, "name", "路由名称必须为字符串", &in.Name, &fe, skip)
	decodeOptionalStringField(raw, dups, "urlType", "协议类型必须为字符串", &in.URLType, &fe, skip)
	decodeOptionalStringField(raw, dups, "domainName", "域名与端口必须为字符串", &in.DomainName, &fe, skip)
	decodeOptionalBoolField(raw, dups, "isDefault", "设为默认路由必须为布尔值", &in.IsDefault, &fe, skip)
	rejectUnknownObjectFields(raw, allowedRouterFields, &fe)
	return in, fe, skip, true
}

func validateRouterInputFields(fe *httpx.FieldErrors, id string, in RouterInput, requireID bool, skip map[string]bool) {
	if requireID && javaBlank(&id) {
		fe.Add("id", "路由编号不能为空")
	}
	if !skip["name"] {
		if javaBlank(&in.Name) {
			fe.Add("name", "请输入路由名称")
		} else if len(utf16.Encode([]rune(in.Name))) > maxRouterNameUTF16Len {
			fe.Add("name", "路由名称长度不能超过 64 个字符")
		} else if !routerNamePattern.MatchString(in.Name) {
			fe.Add("name", "路由名称只能由中文、英文、数字和 ._- 组成")
		}
	}
	if !skip["urlType"] {
		if javaBlank(&in.URLType) {
			fe.Add("urlType", "请选择协议类型")
		} else if _, ok := normalizeRouterURLType(in.URLType); !ok {
			fe.Add("urlType", "协议类型仅支持 http、https、http:// 或 https://")
		}
	}
	if !skip["domainName"] {
		if javaBlank(&in.DomainName) {
			fe.Add("domainName", "请输入域名与端口")
		} else if len(utf16.Encode([]rune(in.DomainName))) > maxRouterDomainUTF16Len {
			fe.Add("domainName", "域名与端口长度不能超过 256 个字符")
		} else if !routerDomainPattern.MatchString(in.DomainName) {
			fe.Add("domainName", "域名与端口只能由中文、英文、数字和 /_-.:{} 组成")
		}
	}
}

func decodeUpstreamCreateInput(w http.ResponseWriter, r *http.Request) (UpstreamInput, httpx.FieldErrors, map[string]bool, bool) {
	raw, dups, ok := decodeStrictJSONObject(w, r)
	if !ok {
		return UpstreamInput{}, httpx.FieldErrors{}, nil, false
	}
	var in UpstreamInput
	var fe httpx.FieldErrors
	skip := make(map[string]bool)
	decodeOptionalStringField(raw, dups, "alias", "服务别名必须为字符串", &in.Alias, &fe, skip)
	decodeOptionalStringField(raw, dups, "name", "上游名称必须为字符串", &in.Name, &fe, skip)
	decodeOptionalStringField(raw, dups, "baseUrl", "基础地址必须为字符串", &in.BaseURL, &fe, skip)
	decodeOptionalIntField(raw, dups, "timeoutMs", "请求超时必须为整数毫秒", &in.TimeoutMs, &fe, skip)
	decodeOptionalStringField(raw, dups, "healthCheckPath", "健康检查路径必须为字符串", &in.HealthCheckPath, &fe, skip)
	decodeOptionalStringField(raw, dups, "description", "说明必须为字符串", &in.Description, &fe, skip)
	decodeOptionalBoolPtrField(raw, dups, "enabled", "启用上游必须为布尔值", &in.Enabled, &fe, skip)
	rejectUnknownObjectFields(raw, allowedUpstreamFields, &fe)
	return in, fe, skip, true
}

func decodeUpstreamUpdateInput(w http.ResponseWriter, r *http.Request) (UpstreamUpdateInput, httpx.FieldErrors, map[string]bool, bool) {
	raw, dups, ok := decodeStrictJSONObject(w, r)
	if !ok {
		return UpstreamUpdateInput{}, httpx.FieldErrors{}, nil, false
	}
	var in UpstreamUpdateInput
	var fe httpx.FieldErrors
	skip := make(map[string]bool)
	decodeOptionalStringField(raw, dups, "alias", "服务别名必须为字符串", &in.Alias, &fe, skip)
	decodeOptionalStringField(raw, dups, "name", "上游名称必须为字符串", &in.Name, &fe, skip)
	decodeOptionalStringField(raw, dups, "baseUrl", "基础地址必须为字符串", &in.BaseURL, &fe, skip)
	decodeOptionalIntField(raw, dups, "timeoutMs", "请求超时必须为整数毫秒", &in.TimeoutMs, &fe, skip)
	decodeOptionalStringField(raw, dups, "healthCheckPath", "健康检查路径必须为字符串", &in.HealthCheckPath, &fe, skip)
	decodeOptionalStringField(raw, dups, "description", "说明必须为字符串", &in.Description, &fe, skip)
	decodeOptionalBoolPtrField(raw, dups, "enabled", "启用上游必须为布尔值", &in.Enabled, &fe, skip)
	rejectUnknownObjectFields(raw, allowedUpstreamFields, &fe)
	return in, fe, skip, true
}

func validateUpstreamBaseURLField(ctx context.Context, raw string, fe *httpx.FieldErrors) *url.URL {
	if len(raw) > maxUpstreamBaseURLLen {
		fe.Add("baseUrl", "基础地址长度不能超过 512 个字符")
		return nil
	}
	if strings.ContainsAny(raw, " \t\r\n") {
		fe.Add("baseUrl", "环境级上游服务仅支持固定 HTTPS 地址，且不能包含凭据、查询参数、片段或相对路径")
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || !validEnvUpstreamURL(u) || u.ForceQuery || u.RawQuery != "" || u.RawPath != "" || strings.Contains(raw, "#") || strings.Contains(u.Path, "..") {
		fe.Add("baseUrl", "环境级上游服务仅支持固定 HTTPS 地址，且不能包含凭据、查询参数、片段或相对路径")
		return nil
	}
	if err := outbound.CheckPurposeURLForSave(ctx, nil, outbound.Purpose{
		Name:            "gateway-upstream",
		PlatformPurpose: "gateway_upstream",
	}, raw); err != nil {
		fe.Add("baseUrl", "基础地址未通过出站安全策略校验，请确认地址符合固定 HTTPS 出站限制")
		return nil
	}
	return u
}

func validateUpstreamInputFields(ctx context.Context, fe *httpx.FieldErrors, in UpstreamInput, requireAlias bool, skip map[string]bool) (UpstreamInput, *url.URL) {
	in.Alias = strings.TrimSpace(in.Alias)
	in.Name = strings.TrimSpace(in.Name)
	in.BaseURL = strings.TrimSpace(in.BaseURL)
	in.HealthCheckPath = strings.TrimSpace(in.HealthCheckPath)
	in.Description = strings.TrimSpace(in.Description)

	if !skip["alias"] && requireAlias {
		if in.Alias == "" {
			fe.Add("alias", "请输入服务别名")
		} else if len(in.Alias) > maxUpstreamAliasLen {
			fe.Add("alias", "服务别名长度不能超过 64 个字符")
		} else if !gatewaySlug.MatchString(in.Alias) {
			fe.Add("alias", "服务别名须以字母或数字开头，仅支持字母、数字、下划线和连字符")
		}
	}

	if !skip["name"] {
		if in.Name == "" {
			if in.Alias != "" && len(in.Alias) <= 150 && strings.IndexByte(in.Alias, 0) < 0 {
				in.Name = in.Alias
			} else if !requireAlias {
				fe.Add("name", "上游名称不能为空且不超过 150 字符")
			}
		} else if strings.IndexByte(in.Name, 0) >= 0 {
			fe.Add("name", "上游名称不能包含非法控制字符")
		} else if !validGatewayLabel(in.Name) {
			fe.Add("name", "上游名称不能为空且不超过 150 字符")
		}
	}

	var parsedURL *url.URL
	if !skip["baseUrl"] {
		if in.BaseURL == "" {
			fe.Add("baseUrl", "请输入固定的 HTTPS 基础地址")
		} else {
			parsedURL = validateUpstreamBaseURLField(ctx, in.BaseURL, fe)
		}
	}

	if !skip["timeoutMs"] {
		if in.TimeoutMs == 0 {
			in.TimeoutMs = defaultUpstreamTimeoutMs
		}
		if in.TimeoutMs < minUpstreamTimeoutMs || in.TimeoutMs > maxUpstreamTimeoutMs {
			fe.Add("timeoutMs", "请求超时需在 100 至 300000 毫秒之间")
		}
	}

	if !skip["healthCheckPath"] && in.HealthCheckPath != "" {
		if len(in.HealthCheckPath) > maxUpstreamHealthPathLen {
			fe.Add("healthCheckPath", "健康检查路径长度不能超过 256 个字符")
		} else if !validFixedPath(in.HealthCheckPath) {
			fe.Add("healthCheckPath", "健康检查路径须以 / 开头，且不能包含 //、.、..、查询参数或非法字符")
		}
	}

	if !skip["description"] && in.Description != "" {
		if strings.IndexByte(in.Description, 0) >= 0 {
			fe.Add("description", "说明不能包含非法控制字符")
		} else if len(utf16.Encode([]rune(in.Description))) > maxUpstreamDescUTF16Len {
			fe.Add("description", "说明长度不能超过 512 个字符")
		}
	}

	return in, parsedURL
}

func validateUpstreamPartialFields(ctx context.Context, id string, fe *httpx.FieldErrors, in UpstreamUpdateInput, skip map[string]bool) {
	if strings.TrimSpace(id) == "" {
		fe.Add("id", "上游服务编号不能为空")
	}
	if !skip["alias"] && in.Alias != "" {
		trimmed := strings.TrimSpace(in.Alias)
		if trimmed == "" {
			fe.Add("alias", "服务别名不能为空白")
		} else if len(trimmed) > maxUpstreamAliasLen {
			fe.Add("alias", "服务别名长度不能超过 64 个字符")
		} else if !gatewaySlug.MatchString(trimmed) {
			fe.Add("alias", "服务别名须以字母或数字开头，仅支持字母、数字、下划线和连字符")
		}
	}
	if !skip["name"] && in.Name != "" {
		trimmed := strings.TrimSpace(in.Name)
		if trimmed == "" {
			fe.Add("name", "上游名称不能为空白")
		} else if strings.IndexByte(trimmed, 0) >= 0 {
			fe.Add("name", "上游名称不能包含非法控制字符")
		} else if !validGatewayLabel(trimmed) {
			fe.Add("name", "上游名称不能为空且不超过 150 字符")
		}
	}
	if !skip["baseUrl"] && in.BaseURL != "" {
		trimmed := strings.TrimSpace(in.BaseURL)
		if trimmed == "" {
			fe.Add("baseUrl", "基础地址不能为空白")
		} else {
			validateUpstreamBaseURLField(ctx, trimmed, fe)
		}
	}
	if !skip["timeoutMs"] && in.TimeoutMs != 0 {
		if in.TimeoutMs < minUpstreamTimeoutMs || in.TimeoutMs > maxUpstreamTimeoutMs {
			fe.Add("timeoutMs", "请求超时需在 100 至 300000 毫秒之间")
		}
	}
	if !skip["healthCheckPath"] {
		trimmed := strings.TrimSpace(in.HealthCheckPath)
		if trimmed != "" {
			if len(trimmed) > maxUpstreamHealthPathLen {
				fe.Add("healthCheckPath", "健康检查路径长度不能超过 256 个字符")
			} else if !validFixedPath(trimmed) {
				fe.Add("healthCheckPath", "健康检查路径须以 / 开头，且不能包含 //、.、..、查询参数或非法字符")
			}
		}
	}
	if !skip["description"] {
		trimmed := strings.TrimSpace(in.Description)
		if trimmed != "" {
			if strings.IndexByte(trimmed, 0) >= 0 {
				fe.Add("description", "说明不能包含非法控制字符")
			} else if len(utf16.Encode([]rune(trimmed))) > maxUpstreamDescUTF16Len {
				fe.Add("description", "说明长度不能超过 512 个字符")
			}
		}
	}
}
