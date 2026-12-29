package gateway

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"hiops/internal/httpx"
)

const (
	maxRuleQueryKeys       = 32
	maxRuleParameters      = 128
	maxRuleAuthPrincipals  = 200
	maxRulePrincipalLen    = 128
	maxRuleAppIDLen        = 64
	maxRuleAppKeyLen       = 128
	maxRuleDescUTF16Len    = 512
	maxRulePerMinuteLimit  = 6000
	maxRuleServiceAliasLen = 64
	maxRuleRouterIDLen     = 64
)

// RuleSaveResult is returned by POST /gateway/rules and PUT /gateway/rules/{id} (P5-24 G01).
type RuleSaveResult struct {
	ID       string `json:"id" label:"规则编号" desc:"已创建或已更新的接口规则编号"`
	Revision int    `json:"revision" label:"修订版本" desc:"保存后的最新修订版本号"`
}

// RuleAuthResult is returned by PUT /gateway/rules/{id}/auth (P5-24 G01).
type RuleAuthResult struct {
	ID string `json:"id" label:"规则编号" desc:"接口规则唯一标识"`
	RuleAuthInput
}

var allowedParameterFields = map[string]bool{
	"type":     true,
	"targetIn": true,
	"value":    true,
	"source":   true,
	"target":   true,
}

func rejectUnknownNestedFields(prefix string, raw map[string]json.RawMessage, allowed map[string]bool, fe *httpx.FieldErrors) {
	var unknown []string
	for k := range raw {
		if !allowed[k] {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	unsafeAdded := false
	for _, k := range unknown {
		if httpx.SafeFieldName.MatchString(k) {
			fe.Add(prefix+"."+k, "不支持该字段")
			continue
		}
		if !unsafeAdded {
			fe.Add(prefix, "包含不支持的字段")
			unsafeAdded = true
		}
	}
}

func ruleStrings(body *httpx.JSONObject, key, arrayMsg, elemMsg string) []string {
	elems, ok := httpx.JSONField[[]json.RawMessage](body, key, arrayMsg)
	if !ok {
		return nil
	}
	out := make([]string, len(elems))
	for i, elem := range elems {
		if httpx.JSONNull(elem) || json.Unmarshal(elem, &out[i]) != nil {
			body.Reject(fmt.Sprintf("%s[%d]", key, i), elemMsg)
		}
	}
	return out
}

func ruleParameters(body *httpx.JSONObject) []Parameter {
	elems, ok := httpx.JSONField[[]json.RawMessage](body, "parameters", "参数映射必须为对象数组")
	if !ok {
		return nil
	}
	if len(elems) > maxRuleParameters {
		body.Reject("parameters", "参数映射条目不能超过 128 个")
		return nil
	}
	out := make([]Parameter, len(elems))
	for i, elem := range elems {
		prefix := fmt.Sprintf("parameters[%d]", i)
		fields, dups, ok := httpx.JSONMembers(elem)
		if !ok {
			body.Reject(prefix, "参数映射条目必须为 JSON 对象")
			continue
		}
		decodeString := func(field, label string, dst *string) {
			if dups[field] {
				body.Reject(prefix+"."+field, "请求包含重复字段")
			} else if v, exists := fields[field]; exists && (httpx.JSONNull(v) || json.Unmarshal(v, dst) != nil) {
				body.Reject(prefix+"."+field, label+"必须为字符串")
			}
		}
		p := &out[i]
		decodeString("type", "来源", &p.Type)
		decodeString("source", "来源参数名", &p.Source)
		decodeString("value", "静态取值", &p.Value)
		decodeString("targetIn", "目标位置", &p.TargetIn)
		decodeString("target", "目标参数名", &p.Target)
		rejectUnknownNestedFields(prefix, fields, allowedParameterFields, &body.Errors)
	}
	return out
}

func decodeNativeRuleInput(w http.ResponseWriter, r *http.Request, id string, update bool) (NativeRuleInput, bool) {
	var in NativeRuleInput
	body, ok := httpx.ReadJSONObject(w, r, maxGatewayManageBodyBytes, false)
	if !ok {
		return in, false
	}
	in.Name, _ = body.Text("name", "接口名称必须为字符串")
	in.Service, _ = body.Text("service", "上游服务必须为字符串")
	in.RouterID, _ = body.Text("routerId", "关联路由必须为字符串")
	in.AppID, _ = body.Text("appId", "所属应用必须为字符串")
	in.AppKey, _ = body.Text("appKey", "外部接口键必须为字符串")
	in.Method, _ = body.Text("method", "请求方法必须为字符串")
	in.Path, _ = body.Text("path", "固定请求路径必须为字符串")
	in.Tags = ruleStrings(body, "tags", "标签必须为字符串数组", "标签必须为文本")
	if body.Has("tags") && in.Tags == nil && !body.Bad("tags") {
		body.Reject("tags", "标签必须为字符串数组，清空请传空数组")
	}
	in.QueryKeys = ruleStrings(body, "queryKeys", "允许透传的查询键必须为字符串数组", "查询参数名称必须为字符串")
	in.StrictQueryKeys, _ = httpx.JSONField[*bool](body, "strictQueryKeys", "严格校验查询键必须为布尔值")
	in.Parameters = ruleParameters(body)
	in.Description, _ = body.Text("description", "说明必须为字符串")
	in.IsLimit, _ = httpx.JSONField[*bool](body, "isLimit", "启用流控必须为布尔值")
	in.PerMinute, _ = httpx.JSONField[int](body, "perMinute", "每分钟限额必须为整数")
	in.PerHour, _ = httpx.JSONField[int](body, "perHour", "每小时限额必须为整数")
	in.PerDay, _ = httpx.JSONField[int](body, "perDay", "每天限额必须为整数")
	in.NeedAuthorize, _ = httpx.JSONField[bool](body, "needAuthorize", "需要授权必须为布尔值")
	in.Enabled, _ = httpx.JSONField[bool](body, "enabled", "启用接口必须为布尔值")
	in.Default, _ = httpx.JSONField[bool](body, "default", "默认规则必须为布尔值")
	in.Revision, _ = httpx.JSONField[int](body, "revision", "修订版本必须为整数")
	body.Only("tags", "name", "service", "routerId", "appId", "appKey", "method", "path", "queryKeys", "strictQueryKeys",
		"parameters", "description", "isLimit", "perMinute", "perHour", "perDay", "needAuthorize", "enabled", "default", "revision")
	if err := validateNativeRuleFields(body, &in, id, update); err != nil {
		httpx.Fail(w, err.status, err.message)
		return in, false
	}
	return in, body.OK(w)
}

func validRuleTag(tag string) bool {
	return validGatewayLabel(tag) && utf8.ValidString(tag) && strings.IndexFunc(tag, unicode.IsControl) < 0
}

func validateNativeRuleFields(body *httpx.JSONObject, in *NativeRuleInput, pathID string, isPut bool) *dispatchError {
	fe := &body.Errors
	if isPut && pathID == "" {
		fe.Add("id", "规则编号不能为空")
	}

	if !body.Bad("name") {
		if strings.TrimSpace(in.Name) == "" {
			fe.Add("name", "请输入接口名称")
		} else if strings.IndexByte(in.Name, 0) >= 0 {
			fe.Add("name", "接口名称不能包含非法控制字符")
		} else if !validGatewayLabel(in.Name) {
			fe.Add("name", "接口名称长度不能超过 150 字节")
		}
	}

	if !body.Bad("method") {
		in.Method = strings.ToUpper(strings.TrimSpace(in.Method))
		if in.Method == "" {
			fe.Add("method", "请选择请求方法")
		} else {
			switch in.Method {
			case "GET", "POST", "PUT", "DELETE", "PATCH", "HEAD":
			default:
				fe.Add("method", "请求方法仅支持 GET、POST、PUT、DELETE、PATCH、HEAD")
			}
		}
	}

	in.Service = strings.TrimSpace(in.Service)
	in.RouterID = strings.TrimSpace(in.RouterID)
	in.Path = strings.TrimSpace(in.Path)
	if !body.Bad("service") && !body.Bad("routerId") && in.Service == "" && in.RouterID == "" {
		fe.Add("service", "请至少选择一个上游服务或关联路由")
	}
	if !body.Bad("service") && in.Service != "" {
		if len(in.Service) > maxRuleServiceAliasLen || strings.ContainsAny(in.Service, "\r\n\x00") {
			fe.Add("service", "上游服务别名格式无效")
		}
	}
	if !body.Bad("routerId") && in.RouterID != "" {
		if len(in.RouterID) > maxRuleRouterIDLen || strings.ContainsAny(in.RouterID, "\r\n\x00") {
			fe.Add("routerId", "关联路由编号格式无效")
		}
	}
	if !body.Bad("path") {
		if in.Path == "" {
			fe.Add("path", "请输入以 / 开头的固定请求路径")
		} else if len(in.Path) > 400 || !validFixedPath(rulePathToken.ReplaceAllString(in.Path, "v")) {
			fe.Add("path", "固定请求路径须以 / 开头，长度不超过 400 字符，且不能包含 //、.、..、查询参数或非法字符")
		}
	}
	if !body.Bad("appId") && in.AppID != "" {
		trimmed := strings.TrimSpace(in.AppID)
		if len(trimmed) > maxRuleAppIDLen || strings.ContainsAny(trimmed, "\r\n\x00") {
			fe.Add("appId", "所属应用标识格式无效或长度超过 64 字符")
		}
	}
	if !body.Bad("appKey") && in.AppKey != "" {
		trimmed := strings.TrimSpace(in.AppKey)
		if len(trimmed) > maxRuleAppKeyLen || strings.ContainsAny(trimmed, "\r\n\x00") {
			fe.Add("appKey", "外部接口键格式无效或长度超过 128 字符")
		}
	}
	if !body.Bad("description") && in.Description != "" {
		if strings.IndexByte(in.Description, 0) >= 0 {
			fe.Add("description", "说明不能包含非法控制字符")
		} else if len(utf16.Encode([]rune(in.Description))) > maxRuleDescUTF16Len {
			fe.Add("description", "说明长度不能超过 512 个字符")
		}
	}

	isLimit := in.IsLimit == nil || *in.IsLimit
	if !body.Bad("perMinute") {
		if isLimit && (in.PerMinute < 1 || in.PerMinute > maxRulePerMinuteLimit) {
			fe.Add("perMinute", "启用流控时每分钟限额需在 1 至 6000 之间")
		} else if !isLimit && (in.PerMinute < 0 || in.PerMinute > maxRulePerMinuteLimit) {
			fe.Add("perMinute", "每分钟限额需在 0 至 6000 之间")
		}
	}
	if !body.Bad("perHour") && (in.PerHour < 0 || in.PerHour > 60*maxRulePerMinuteLimit) {
		fe.Add("perHour", "每小时限额需在 0 至 360000 之间")
	}
	if !body.Bad("perDay") && (in.PerDay < 0 || in.PerDay > 24*60*maxRulePerMinuteLimit) {
		fe.Add("perDay", "每天限额需在 0 至 8640000 之间")
	}
	if !body.Bad("default") && !body.Bad("enabled") && in.Default && !in.Enabled {
		fe.Add("default", "停用状态的接口规则不能设为默认规则")
	}
	if !body.Bad("revision") {
		if isPut && in.Revision < 1 {
			fe.Add("revision", "更新接口须传入当前修订号")
		} else if in.Revision < 0 {
			fe.Add("revision", "修订版本不能为负数")
		}
	}

	if in.Tags != nil && !body.Bad("tags") {
		seen := map[string]bool{}
		tags := make([]string, 0, len(in.Tags))
		for i, v := range in.Tags {
			if body.Bad(fmt.Sprintf("tags[%d]", i)) {
				continue
			}
			tag := strings.TrimSpace(v)
			if !validRuleTag(tag) {
				fe.Add(fmt.Sprintf("tags[%d]", i), "标签不能为空、包含控制字符或超过 150 字节")
				continue
			}
			if !seen[tag] {
				tags = append(tags, tag)
				seen[tag] = true
			}
		}
		in.Tags = tags
	}
	if !body.Bad("queryKeys") {
		if len(in.QueryKeys) > maxRuleQueryKeys {
			fe.Add("queryKeys", "允许透传的查询键最多 32 个")
		}
		seen := make(map[string]bool, len(in.QueryKeys))
		for i, k := range in.QueryKeys {
			if body.Bad(fmt.Sprintf("queryKeys[%d]", i)) {
				continue
			}
			if !gatewaySlug.MatchString(k) {
				fe.Add(fmt.Sprintf("queryKeys[%d]", i), "查询参数名称须以字母或数字开头，仅支持字母、数字、下划线和连字符")
				continue
			}
			if seen[k] {
				fe.Add(fmt.Sprintf("queryKeys[%d]", i), "查询参数名称不能重复")
				continue
			}
			seen[k] = true
		}
	}

	var forbiddenErr *dispatchError
	if !body.Bad("parameters") {
		for i := range in.Parameters {
			if body.Bad(fmt.Sprintf("parameters[%d]", i)) {
				continue
			}
			if dErr := validateRuleParameterElement(fe, i, &in.Parameters[i], body.Bad); dErr != nil && forbiddenErr == nil {
				forbiddenErr = dErr
			}
		}
	}
	return forbiddenErr
}

// type 表示取值来源，targetIn 表示写入位置。保存和执行使用同一套字段规则。
func validateRuleParameterElement(fe *httpx.FieldErrors, idx int, p *Parameter, bad func(string) bool) *dispatchError {
	add := func(field, message string) {
		key := fmt.Sprintf("parameters[%d].%s", idx, field)
		if bad == nil || !bad(key) {
			fe.Add(key, message)
		}
	}
	if strings.IndexFunc(p.Source, unicode.IsControl) >= 0 {
		add("source", "来源参数名不能包含控制字符")
	}
	if strings.IndexFunc(p.Target, unicode.IsControl) >= 0 {
		add("target", "目标参数名不能包含控制字符")
	}
	p.Source, p.Target = strings.TrimSpace(p.Source), strings.TrimSpace(p.Target)
	switch p.Type {
	case "query", "header", "body":
		if p.Source == "" {
			add("source", "请填写来源参数名")
		}
		if p.Value != "" {
			add("value", "只有静态附加可以填写静态取值")
		}
	case "static":
		if p.Source != "" {
			add("source", "静态附加不填写来源参数名")
		}
	default:
		add("type", "来源仅支持查询参数、请求头、请求体和静态附加")
	}
	switch p.TargetIn {
	case "query", "header", "body":
	default:
		add("targetIn", "请选择查询参数、请求头或请求体作为目标位置")
	}
	if p.Type == "header" && forbiddenOutbound(p.Source) {
		return &dispatchError{http.StatusForbidden, "受保护请求头不能参与转发"}
	}
	if p.TargetIn == "header" && (forbiddenOutbound(p.Target) || strings.ContainsAny(p.Value, "\r\n\x00")) {
		return &dispatchError{http.StatusForbidden, "请求头不能参与转发"}
	}
	if p.Target == "" {
		add("target", "请填写目标参数名")
	}
	return nil
}

func decodeRuleAuthInput(w http.ResponseWriter, r *http.Request, id string) (RuleAuthInput, bool) {
	var in RuleAuthInput
	body, ok := httpx.ReadJSONObject(w, r, maxGatewayManageBodyBytes, false)
	if !ok {
		return in, false
	}
	in.Revision, _ = httpx.JSONField[int](body, "revision", "修订版本必须为整数")
	if !body.Bad("revision") && in.Revision < 1 {
		body.Reject("revision", "更新授权须传入当前修订号")
	}
	in.NeedAuthorize, ok = httpx.JSONField[bool](body, "needAuthorize", "开启调用授权必须为布尔值")
	if !ok && !body.Bad("needAuthorize") {
		body.Reject("needAuthorize", "请明确是否开启调用授权")
	}
	in.AuthAppIDs = ruleStrings(body, "authAppIds", "已授权应用必须为字符串数组", "已授权应用标识必须为字符串")
	if in.AuthAppIDs == nil && !body.Bad("authAppIds") {
		body.Reject("authAppIds", "请明确授权应用列表")
	}
	body.Only("revision", "needAuthorize", "authAppIds")
	if strings.TrimSpace(id) == "" {
		body.Reject("id", "规则编号不能为空")
	}
	validateRulePrincipals(body, in.AuthAppIDs)
	return in, body.OK(w)
}

func validateRulePrincipals(body *httpx.JSONObject, apps []string) {
	if len(apps) > maxRuleAuthPrincipals {
		body.Errors.Add("authAppIds", "已授权应用数量不能超过 200 个")
	}
	for i, app := range apps {
		key := fmt.Sprintf("authAppIds[%d]", i)
		if body.Bad(key) {
			continue
		}
		trimmed := strings.TrimSpace(app)
		if trimmed == "" {
			body.Errors.Add(key, "已授权应用标识不能为空")
		} else if strings.ContainsAny(trimmed, "\r\n\x00") {
			body.Errors.Add(key, "已授权应用标识包含无效控制字符")
		} else if len(trimmed) > maxRulePrincipalLen {
			body.Errors.Add(key, "已授权应用标识长度不能超过 128 字符")
		}
	}
}
