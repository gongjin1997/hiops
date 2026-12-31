package gateway

import (
	"context"
	"net/http"
	"net/url"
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

func init() {
	const base = "/environments/{environment}/gateway"
	schemas := map[string]any{}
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
	forward := openapi.OperationOverride{PassThrough: true, SuccessMediaTypes: []string{"application/json", "text/plain"}, AdditionalSuccess: []string{"204"}}
	sendJSON, sendQuery := forward, forward
	sendJSON.RequestSchema = "GatewayInvokeJSON"
	sendJSON.Description = "按规则转发 JSON 请求。成功取得上游响应时返回原状态码和 JSON 或纯文本正文，204 无正文。"
	sendQuery.Description = "按规则转发查询参数。成功取得上游响应时返回原状态码和 JSON 或纯文本正文，204 无正文。"
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "gateway_manage_v1",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"POST " + base + "/invoke/{rule}":   sendJSON,
			"PUT " + base + "/invoke/{rule}":    sendJSON,
			"PATCH " + base + "/invoke/{rule}":  sendJSON,
			"GET " + base + "/invoke/{rule}":    sendQuery,
			"DELETE " + base + "/invoke/{rule}": sendQuery,
			"GET " + base + "/rules/{id}/monitor": {
				Description: "在现场时区按日统计已记录的调用，包含起止时刻。缺少结果的调用只计入调用量。平均耗时只用非负的已记录毫秒数。",
				QueryParameters: []map[string]any{
					{"in": "query", "name": "from", "description": "调用起始时间（含），省略时不限制起点", "schema": map[string]any{"type": "string", "format": "date-time"}},
					{"in": "query", "name": "to", "description": "调用结束时间（含），省略时不限制终点", "schema": map[string]any{"type": "string", "format": "date-time"}},
				},
			},
			"POST " + base + "/routers": {
				SuccessStatus: "201",
				Description:   "在当前环境新建接口路由，协议和域名分别保存。",
			},
			"PUT " + base + "/routers/{id}": {
				Description: "更新当前环境指定接口路由；启用默认路由时会在同一事务内取消同环境原默认路由。",
			},
			"POST " + base + "/upstreams": {
				SuccessStatus: "201",
				Description:   "在当前环境登记固定 HTTPS 上游服务；受出站安全策略约束，超时省略时默认 15000 毫秒。",
			},
			"PUT " + base + "/upstreams/{id}": {
				Description: "服务别名登记后不能修改。省略的字段保留原值，健康检查路径和说明可传空字符串清除。",
			},
			"POST " + base + "/rules": {
				Description: "新建接口规则，省略 revision 或传 0。",
			},
			"PUT " + base + "/rules/{id}": {
				Description: "按路径编号和当前修订号更新接口，不回写授权名单。",
			},
			"PUT " + base + "/rules/{id}/auth": {
				Description: "按当前修订号修改授权状态和应用名单，返回新修订号。",
			},
		},
	})
}

// RouterInput is the request payload for creating or updating an environment gateway router (P5-24 G01/G05).
type RouterInput struct {
	Name       string `json:"name" label:"路由名称" desc:"环境内唯一路由名称，仅支持中文、英文、数字和 ._-，长度不超过 64 个字符" required:"true" minLength:"1" maxLength:"64"`
	URLType    string `json:"urlType" label:"协议类型" desc:"目标协议" required:"true" enum:"https,http"`
	DomainName string `json:"domainName" label:"域名与端口" desc:"目标域名与可选端口或固定路径前缀（如 api.internal.example.com 或 127.0.0.1:8443），仅支持中文、英文、数字和 /_-.:" required:"true" minLength:"1" maxLength:"256"`
	IsDefault  bool   `json:"isDefault" label:"设为默认路由" desc:"开启后作为当前环境默认接口路由，并自动取消同环境原默认路由标记"`
}

type UpstreamUpdateInput struct {
	Name            string `json:"name,omitempty" label:"上游名称" desc:"展示名称，省略时沿用原值，长度不超过 150 字符" maxLength:"150"`
	BaseURL         string `json:"baseUrl,omitempty" label:"基础地址" desc:"固定的 HTTPS 上游基础地址（受出站安全策略约束，不允许凭据、查询参数、片段或相对路径）；省略时沿用原值" maxLength:"512"`
	TimeoutMs       int    `json:"timeoutMs,omitempty" label:"请求超时（毫秒）" desc:"转发请求超时时间，范围 100 至 300000 毫秒；省略时沿用原超时" minimum:"100" maximum:"300000"`
	HealthCheckPath string `json:"healthCheckPath,omitempty" label:"健康检查路径" desc:"可选固定路径，须以 / 开头且不能包含 //、.、..、查询参数或非法字符，长度不超过 256 字符；留空时清空原路径" maxLength:"256"`
	Description     string `json:"description,omitempty" label:"说明" desc:"上游服务用途或变更说明，长度不超过 512 字符；留空时清空原说明" maxLength:"512"`
	Enabled         *bool  `json:"enabled,omitempty" label:"启用上游" desc:"是否启用该上游服务；省略时沿用原启用状态"`
}

func decodeRouterInput(w http.ResponseWriter, r *http.Request, id string, requireID bool) (RouterInput, bool) {
	var in RouterInput
	body, ok := httpx.ReadJSONObject(w, r, maxGatewayManageBodyBytes, false)
	if !ok {
		return in, false
	}
	in.Name, _ = body.Text("name", "路由名称必须为字符串")
	in.URLType, _ = body.Text("urlType", "协议类型必须为字符串")
	in.DomainName, _ = body.Text("domainName", "域名与端口必须为字符串")
	in.IsDefault, _ = httpx.JSONField[bool](body, "isDefault", "设为默认路由必须为布尔值")
	body.Only("name", "urlType", "domainName", "isDefault")
	if requireID && strings.TrimSpace(id) == "" {
		body.Errors.Add("id", "路由编号不能为空")
	}
	if !body.Bad("name") {
		if strings.TrimSpace(in.Name) == "" {
			body.Errors.Add("name", "请输入路由名称")
		} else if len(utf16.Encode([]rune(in.Name))) > maxRouterNameUTF16Len {
			body.Errors.Add("name", "路由名称长度不能超过 64 个字符")
		} else if !routerNamePattern.MatchString(in.Name) {
			body.Errors.Add("name", "路由名称只能由中文、英文、数字和 ._- 组成")
		}
	}
	if !body.Bad("urlType") {
		if strings.TrimSpace(in.URLType) == "" {
			body.Errors.Add("urlType", "请选择协议类型")
		} else if in.URLType != "https" && in.URLType != "http" {
			body.Errors.Add("urlType", "协议类型仅支持 http 或 https")
		}
	}
	if !body.Bad("domainName") {
		if strings.TrimSpace(in.DomainName) == "" {
			body.Errors.Add("domainName", "请输入域名与端口")
		} else if len(utf16.Encode([]rune(in.DomainName))) > maxRouterDomainUTF16Len {
			body.Errors.Add("domainName", "域名与端口长度不能超过 256 个字符")
		} else if !validRouterDomain(in.DomainName) {
			body.Errors.Add("domainName", "请填写有效的域名、可选端口和固定路径，不含协议")
		}
	}
	return in, body.OK(w)
}

// PUT can clear the two optional text fields, so distinguish "" from omission.
type upstreamChange struct {
	UpstreamInput
	setHealth, setDescription bool
}

func decodeUpstreamChange(w http.ResponseWriter, r *http.Request, creating bool) (upstreamChange, bool) {
	var in upstreamChange
	body, ok := httpx.ReadJSONObject(w, r, maxGatewayManageBodyBytes, false)
	if !ok {
		return in, false
	}
	if creating {
		in.Alias, _ = body.Text("alias", "服务别名必须为字符串")
	} else if body.Has("alias") {
		body.Reject("alias", "服务别名登记后不能修改")
	}
	var hasName, hasURL, hasTimeout bool
	in.Name, hasName = body.Text("name", "上游名称必须为字符串")
	in.BaseURL, hasURL = body.Text("baseUrl", "基础地址必须为字符串")
	in.TimeoutMs, hasTimeout = httpx.JSONField[int](body, "timeoutMs", "请求超时必须为整数毫秒")
	in.HealthCheckPath, in.setHealth = body.Text("healthCheckPath", "健康检查路径必须为字符串")
	in.Description, in.setDescription = body.Text("description", "说明必须为字符串")
	in.Enabled, _ = httpx.JSONField[*bool](body, "enabled", "启用上游必须为布尔值")
	body.Only("alias", "name", "baseUrl", "timeoutMs", "healthCheckPath", "description", "enabled")
	in.Alias = strings.TrimSpace(in.Alias)
	in.Name = strings.TrimSpace(in.Name)
	in.BaseURL = strings.TrimSpace(in.BaseURL)
	in.HealthCheckPath = strings.TrimSpace(in.HealthCheckPath)
	in.Description = strings.TrimSpace(in.Description)

	if creating && !body.Bad("alias") {
		if in.Alias == "" {
			body.Errors.Add("alias", "请输入服务别名")
		} else if len(in.Alias) > maxUpstreamAliasLen {
			body.Errors.Add("alias", "服务别名长度不能超过 64 个字符")
		} else if !httpx.ValidSlug(in.Alias) {
			body.Errors.Add("alias", "服务别名须以字母或数字开头，仅支持字母、数字、下划线和连字符")
		}
	}

	if creating && in.Name == "" {
		in.Name = in.Alias
	}
	if hasName && !validGatewayLabel(in.Name) {
		body.Errors.Add("name", "上游名称不能为空且不超过 150 字符")
	} else if strings.IndexByte(in.Name, 0) >= 0 {
		body.Errors.Add("name", "上游名称不能包含非法控制字符")
	}
	if !body.Bad("baseUrl") && (creating || hasURL) {
		if in.BaseURL == "" {
			body.Errors.Add("baseUrl", "请输入固定的 HTTPS 基础地址")
		} else {
			validateUpstreamBaseURLField(r.Context(), in.BaseURL, &body.Errors)
		}
	}
	if hasTimeout {
		if in.TimeoutMs < minUpstreamTimeoutMs || in.TimeoutMs > maxUpstreamTimeoutMs {
			body.Errors.Add("timeoutMs", "请求超时需在 100 至 300000 毫秒之间")
		}
	} else if creating {
		in.TimeoutMs = defaultUpstreamTimeoutMs
	}

	if in.HealthCheckPath != "" {
		if len(in.HealthCheckPath) > maxUpstreamHealthPathLen {
			body.Errors.Add("healthCheckPath", "健康检查路径长度不能超过 256 个字符")
		} else if !validFixedPath(in.HealthCheckPath) {
			body.Errors.Add("healthCheckPath", "健康检查路径须以 / 开头，且不能包含 //、.、..、查询参数或非法字符")
		}
	}

	if in.Description != "" {
		if strings.IndexByte(in.Description, 0) >= 0 {
			body.Errors.Add("description", "说明不能包含非法控制字符")
		} else if len(utf16.Encode([]rune(in.Description))) > maxUpstreamDescUTF16Len {
			body.Errors.Add("description", "说明长度不能超过 512 个字符")
		}
	}

	return in, body.OK(w)
}

func validateUpstreamBaseURLField(ctx context.Context, raw string, fe *httpx.FieldErrors) {
	if len(raw) > maxUpstreamBaseURLLen {
		fe.Add("baseUrl", "基础地址长度不能超过 512 个字符")
		return
	}
	if strings.ContainsAny(raw, " \t\r\n") {
		fe.Add("baseUrl", "环境级上游服务仅支持固定 HTTPS 地址，且不能包含凭据、查询参数、片段或相对路径")
		return
	}
	u, err := url.Parse(raw)
	if err != nil || !validEnvUpstreamURL(u) || u.ForceQuery || u.RawQuery != "" || u.RawPath != "" || strings.Contains(raw, "#") || strings.Contains(u.Path, "..") {
		fe.Add("baseUrl", "环境级上游服务仅支持固定 HTTPS 地址，且不能包含凭据、查询参数、片段或相对路径")
		return
	}
	if err := outbound.CheckPurposeURLForSave(ctx, outbound.Purpose{
		Name:            "gateway-upstream",
		PlatformPurpose: "gateway_upstream",
	}, raw); err != nil {
		fe.Add("baseUrl", "基础地址未通过出站安全策略校验，请确认地址符合固定 HTTPS 出站限制")
	}
}
