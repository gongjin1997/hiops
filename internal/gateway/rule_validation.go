package gateway

import (
	"bytes"
	"encoding/json"
	"errors"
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
	maxRuleRouterURLLen    = 512
	maxRuleDescUTF16Len    = 512
	maxRulePerMinuteLimit  = 6000
	maxRuleTargetURLLen    = 512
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
	ID                  string               `json:"id" label:"规则编号" desc:"接口规则唯一标识"`
	NeedAuthorize       bool                 `json:"needAuthorize" label:"开启调用授权" desc:"更新后的调用授权开关状态"`
	AuthAppIDs          []map[string]*string `json:"authAppIds" label:"已授权应用列表" desc:"归一化去重后的已授权应用条目（含 appid 与 createdTime）"`
	AuthServiceAccounts []string             `json:"authServiceAccounts" label:"已授权服务账号" desc:"归一化去重后的已授权服务账号列表"`
}

var allowedRuleFields = map[string]bool{
	"tags":                true,
	"id":                  true,
	"name":                true,
	"service":             true,
	"upstreamAlias":       true,
	"routerId":            true,
	"routerUrl":           true,
	"appId":               true,
	"appKey":              true,
	"method":              true,
	"path":                true,
	"targetUrl":           true,
	"queryKeys":           true,
	"strictQueryKeys":     true,
	"uriVariables":        true,
	"parameters":          true,
	"description":         true,
	"isLimit":             true,
	"perMinute":           true,
	"perHour":             true,
	"perDay":              true,
	"needAuthorize":       true,
	"authAppIds":          true,
	"authServiceAccounts": true,
	"enabled":             true,
	"default":             true,
	"revision":            true,
}

var allowedParameterFields = map[string]bool{
	"type":   true,
	"name":   true,
	"value":  true,
	"source": true,
	"target": true,
	"desc":   true,
}

var allowedRuleAuthFields = map[string]bool{
	"needAuthorize":       true,
	"authAppIds":          true,
	"authServiceAccounts": true,
}

type ruleDecodeMeta struct {
	skip              map[string]bool
	usedUpstreamAlias bool
	arrayBadElem      map[string]map[int]bool
	paramSkip         map[int]map[string]bool
	paramBadElem      map[int]bool
}

func parseJSONObjectMembers(trimmed []byte) (map[string]json.RawMessage, map[string]bool, bool) {
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, nil, false
	}
	objDec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := objDec.Token()
	if err != nil {
		return nil, nil, false
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '{' {
		return nil, nil, false
	}
	fields := make(map[string]json.RawMessage)
	dups := make(map[string]bool)
	for objDec.More() {
		keyTok, err := objDec.Token()
		if err != nil {
			return nil, nil, false
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, nil, false
		}
		var val json.RawMessage
		if err := objDec.Decode(&val); err != nil {
			return nil, nil, false
		}
		if _, exists := fields[key]; exists {
			dups[key] = true
			continue
		}
		fields[key] = bytes.TrimSpace(val)
	}
	if _, err := objDec.Token(); err != nil {
		return nil, nil, false
	}
	return fields, dups, true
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
		if safeGatewayFieldName.MatchString(k) {
			fe.Add(prefix+"."+k, "不支持该字段")
			continue
		}
		if !unsafeAdded {
			fe.Add(prefix, "包含不支持的字段")
			unsafeAdded = true
		}
	}
}

func decodeOptionalStringArrayField(raw map[string]json.RawMessage, dups map[string]bool, key, arrayMsg, elemMsg string, dst *[]string, fe *httpx.FieldErrors, skip map[string]bool, badElems map[string]map[int]bool) {
	if dups[key] {
		fe.Add(key, "请求包含重复字段")
		skip[key] = true
		return
	}
	val, exists := raw[key]
	if !exists || isJSONNull(val) {
		return
	}
	var elems []json.RawMessage
	if err := json.Unmarshal(val, &elems); err != nil {
		fe.Add(key, arrayMsg)
		skip[key] = true
		return
	}
	out := make([]string, len(elems))
	for i, elem := range elems {
		trimmed := bytes.TrimSpace(elem)
		if isJSONNull(trimmed) {
			fe.Add(fmt.Sprintf("%s[%d]", key, i), elemMsg)
			if badElems[key] == nil {
				badElems[key] = make(map[int]bool)
			}
			badElems[key][i] = true
			continue
		}
		var s string
		if err := json.Unmarshal(trimmed, &s); err != nil {
			fe.Add(fmt.Sprintf("%s[%d]", key, i), elemMsg)
			if badElems[key] == nil {
				badElems[key] = make(map[int]bool)
			}
			badElems[key][i] = true
			continue
		}
		out[i] = s
	}
	*dst = out
}

func decodeRuleParametersField(raw map[string]json.RawMessage, dups map[string]bool, dst *[]Parameter, fe *httpx.FieldErrors, meta *ruleDecodeMeta) {
	if dups["parameters"] {
		fe.Add("parameters", "请求包含重复字段")
		meta.skip["parameters"] = true
		return
	}
	val, exists := raw["parameters"]
	if !exists || isJSONNull(val) {
		return
	}
	var elems []json.RawMessage
	if err := json.Unmarshal(val, &elems); err != nil {
		fe.Add("parameters", "参数映射必须为对象数组")
		meta.skip["parameters"] = true
		return
	}
	if len(elems) > maxRuleParameters {
		fe.Add("parameters", "参数映射条目不能超过 128 个")
		meta.skip["parameters"] = true
		return
	}
	out := make([]Parameter, len(elems))
	for i, elem := range elems {
		prefix := fmt.Sprintf("parameters[%d]", i)
		trimmed := bytes.TrimSpace(elem)
		objFields, objDups, ok := parseJSONObjectMembers(trimmed)
		if !ok {
			fe.Add(prefix, "参数映射条目必须为 JSON 对象")
			meta.paramBadElem[i] = true
			continue
		}
		pSkip := make(map[string]bool)
		meta.paramSkip[i] = pSkip
		decodeOptStrPtr := func(field, label string, target **string) {
			if objDups[field] {
				fe.Add(prefix+"."+field, "请求包含重复字段")
				pSkip[field] = true
				return
			}
			v, exists := objFields[field]
			if !exists || isJSONNull(v) {
				return
			}
			var s string
			if err := json.Unmarshal(v, &s); err != nil {
				fe.Add(prefix+"."+field, label+"必须为字符串")
				pSkip[field] = true
				return
			}
			*target = &s
		}
		var p Parameter
		decodeOptStrPtr("type", "映射类型", &p.Type)
		decodeOptStrPtr("name", "参数名", &p.Name)
		decodeOptStrPtr("value", "参数取值", &p.Value)
		decodeOptStrPtr("source", "来源参数", &p.Source)
		decodeOptStrPtr("target", "目标参数", &p.Target)
		decodeOptStrPtr("desc", "参数说明", &p.Description)
		rejectUnknownNestedFields(prefix, objFields, allowedParameterFields, fe)
		out[i] = p
	}
	*dst = out
}

func decodeRuleURIVariablesField(raw map[string]json.RawMessage, dups map[string]bool, dst *map[string]any, fe *httpx.FieldErrors, skip map[string]bool) {
	if dups["uriVariables"] {
		fe.Add("uriVariables", "请求包含重复字段")
		skip["uriVariables"] = true
		return
	}
	val, exists := raw["uriVariables"]
	if !exists || isJSONNull(val) {
		return
	}
	if len(val) == 0 || val[0] != '{' {
		fe.Add("uriVariables", "路径变量模板必须为 JSON 对象")
		skip["uriVariables"] = true
		return
	}
	var m map[string]any
	if err := json.Unmarshal(val, &m); err != nil {
		fe.Add("uriVariables", "路径变量模板必须为 JSON 对象")
		skip["uriVariables"] = true
		return
	}
	*dst = m
}

func decodeRuleAuthAppEntriesField(raw map[string]json.RawMessage, dups map[string]bool, dst *[]map[string]*string, fe *httpx.FieldErrors, skip map[string]bool) {
	if dups["authAppIds"] {
		fe.Add("authAppIds", "请求包含重复字段")
		skip["authAppIds"] = true
		return
	}
	val, exists := raw["authAppIds"]
	if !exists || isJSONNull(val) {
		return
	}
	var elems []json.RawMessage
	if err := json.Unmarshal(val, &elems); err != nil {
		fe.Add("authAppIds", "已授权应用列表必须为对象数组")
		skip["authAppIds"] = true
		return
	}
	if len(elems) > maxRuleAuthPrincipals {
		fe.Add("authAppIds", "已授权应用数量不能超过 200 个")
		skip["authAppIds"] = true
		return
	}
	out := make([]map[string]*string, 0, len(elems))
	for i, elem := range elems {
		trimmed := bytes.TrimSpace(elem)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			fe.Add(fmt.Sprintf("authAppIds[%d]", i), "已授权应用条目必须为 JSON 对象")
			skip["authAppIds"] = true
			continue
		}
		var entry map[string]*string
		if err := json.Unmarshal(trimmed, &entry); err != nil {
			fe.Add(fmt.Sprintf("authAppIds[%d]", i), "已授权应用条目字段值必须为字符串")
			skip["authAppIds"] = true
			continue
		}
		out = append(out, entry)
	}
	*dst = out
}

func decodeNativeRuleInput(w http.ResponseWriter, r *http.Request) (NativeRuleInput, httpx.FieldErrors, ruleDecodeMeta, bool) {
	raw, dups, ok := decodeStrictJSONObject(w, r)
	if !ok {
		return NativeRuleInput{}, httpx.FieldErrors{}, ruleDecodeMeta{}, false
	}
	var in NativeRuleInput
	var fe httpx.FieldErrors
	meta := ruleDecodeMeta{
		skip:         make(map[string]bool),
		arrayBadElem: make(map[string]map[int]bool),
		paramSkip:    make(map[int]map[string]bool),
		paramBadElem: make(map[int]bool),
	}

	decodeOptionalStringField(raw, dups, "id", "规则编号必须为字符串", &in.ID, &fe, meta.skip)
	decodeOptionalStringField(raw, dups, "name", "接口名称必须为字符串", &in.Name, &fe, meta.skip)
	decodeOptionalStringField(raw, dups, "service", "上游服务必须为字符串", &in.Service, &fe, meta.skip)
	decodeOptionalStringField(raw, dups, "upstreamAlias", "上游别名必须为字符串", &in.UpstreamAlias, &fe, meta.skip)
	decodeOptionalStringField(raw, dups, "routerId", "关联路由必须为字符串", &in.RouterID, &fe, meta.skip)
	decodeOptionalStringField(raw, dups, "routerUrl", "路由地址必须为字符串", &in.RouterURL, &fe, meta.skip)
	decodeOptionalStringField(raw, dups, "appId", "所属应用必须为字符串", &in.AppID, &fe, meta.skip)
	decodeOptionalStringField(raw, dups, "appKey", "外部接口键必须为字符串", &in.AppKey, &fe, meta.skip)
	decodeOptionalStringField(raw, dups, "method", "请求方法必须为字符串", &in.Method, &fe, meta.skip)
	decodeOptionalStringField(raw, dups, "path", "固定请求路径必须为字符串", &in.Path, &fe, meta.skip)
	decodeOptionalStringField(raw, dups, "targetUrl", "目标地址必须为字符串", &in.TargetURL, &fe, meta.skip)
	if value, present := raw["tags"]; present && isJSONNull(value) {
		fe.Add("tags", "标签必须为字符串数组，清空请传空数组")
		meta.skip["tags"] = true
	} else {
		decodeOptionalStringArrayField(raw, dups, "tags", "标签必须为字符串数组", "标签必须为文本", &in.Tags, &fe, meta.skip, meta.arrayBadElem)
	}
	decodeOptionalStringArrayField(raw, dups, "queryKeys", "允许透传的查询键必须为字符串数组", "查询参数名称必须为字符串", &in.QueryKeys, &fe, meta.skip, meta.arrayBadElem)
	decodeOptionalBoolPtrField(raw, dups, "strictQueryKeys", "严格校验查询键必须为布尔值", &in.StrictQueryKeys, &fe, meta.skip)
	decodeRuleURIVariablesField(raw, dups, &in.URIVariables, &fe, meta.skip)
	decodeRuleParametersField(raw, dups, &in.Parameters, &fe, &meta)
	decodeOptionalStringField(raw, dups, "description", "说明必须为字符串", &in.Description, &fe, meta.skip)
	decodeOptionalBoolPtrField(raw, dups, "isLimit", "启用流控必须为布尔值", &in.IsLimit, &fe, meta.skip)
	decodeOptionalIntField(raw, dups, "perMinute", "每分钟限额必须为整数", &in.PerMinute, &fe, meta.skip)
	decodeOptionalIntField(raw, dups, "perHour", "每小时限额必须为整数", &in.PerHour, &fe, meta.skip)
	decodeOptionalIntField(raw, dups, "perDay", "每天限额必须为整数", &in.PerDay, &fe, meta.skip)
	decodeOptionalBoolField(raw, dups, "needAuthorize", "需要授权必须为布尔值", &in.NeedAuthorize, &fe, meta.skip)
	decodeRuleAuthAppEntriesField(raw, dups, &in.AuthAppIDs, &fe, meta.skip)
	decodeOptionalStringArrayField(raw, dups, "authServiceAccounts", "已授权服务账号必须为字符串数组", "服务账号标识必须为字符串", &in.AuthServiceAccounts, &fe, meta.skip, meta.arrayBadElem)
	decodeOptionalBoolField(raw, dups, "enabled", "启用接口必须为布尔值", &in.Enabled, &fe, meta.skip)
	decodeOptionalBoolField(raw, dups, "default", "默认规则必须为布尔值", &in.Default, &fe, meta.skip)
	decodeOptionalIntField(raw, dups, "revision", "修订版本必须为整数", &in.Revision, &fe, meta.skip)
	rejectUnknownObjectFields(raw, allowedRuleFields, &fe)

	if strings.TrimSpace(in.Service) == "" && strings.TrimSpace(in.UpstreamAlias) != "" {
		meta.usedUpstreamAlias = true
	}
	return in, fe, meta, true
}

func validRuleTag(tag string) bool {
	return validGatewayLabel(tag) && utf8.ValidString(tag) && strings.IndexFunc(tag, unicode.IsControl) < 0
}

func validateNativeRuleFields(fe *httpx.FieldErrors, in *NativeRuleInput, pathID string, isPut bool, meta ruleDecodeMeta) *dispatchError {
	if isPut {
		if strings.TrimSpace(pathID) == "" {
			fe.Add("id", "规则编号不能为空")
		} else {
			in.ID = strings.TrimSpace(pathID)
		}
	} else {
		in.ID = strings.TrimSpace(in.ID)
		if !meta.skip["id"] && in.ID != "" && (len(in.ID) > maxRulePrincipalLen || strings.ContainsAny(in.ID, "\r\n\x00")) {
			fe.Add("id", "规则编号格式无效")
		}
	}

	if !meta.skip["name"] {
		if strings.TrimSpace(in.Name) == "" {
			fe.Add("name", "请输入接口名称")
		} else if strings.IndexByte(in.Name, 0) >= 0 {
			fe.Add("name", "接口名称不能包含非法控制字符")
		} else if !validGatewayLabel(in.Name) {
			fe.Add("name", "接口名称长度不能超过 150 字节")
		}
	}

	if !meta.skip["method"] {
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

	service := strings.TrimSpace(in.Service)
	if service == "" {
		service = strings.TrimSpace(in.UpstreamAlias)
	}
	in.Service = service
	in.RouterID = strings.TrimSpace(in.RouterID)
	in.RouterURL = strings.TrimSpace(in.RouterURL)
	in.TargetURL = strings.TrimSpace(in.TargetURL)

	pathVal := strings.TrimSpace(in.Path)
	if pathVal == "" && strings.HasPrefix(in.TargetURL, "svc://") {
		alias, fp := parseSvcURL(in.TargetURL)
		if in.Service == "" {
			in.Service = alias
		}
		pathVal = fp
	}
	in.Path = pathVal

	serviceField := "service"
	if meta.usedUpstreamAlias {
		serviceField = "upstreamAlias"
	}
	if !meta.skip["service"] && !meta.skip["upstreamAlias"] && !meta.skip["routerId"] && !meta.skip["targetUrl"] {
		if in.Service == "" && in.RouterID == "" {
			fe.Add("service", "请至少选择一个上游服务或关联路由")
		}
	}
	if !meta.skip["service"] && !meta.skip["upstreamAlias"] && in.Service != "" {
		if len(in.Service) > maxRuleServiceAliasLen || strings.ContainsAny(in.Service, "\r\n\x00") {
			fe.Add(serviceField, "上游服务别名格式无效")
		}
	}
	if !meta.skip["routerId"] && in.RouterID != "" {
		if len(in.RouterID) > maxRuleRouterIDLen || strings.ContainsAny(in.RouterID, "\r\n\x00") {
			fe.Add("routerId", "关联路由编号格式无效")
		}
	}
	if !meta.skip["routerUrl"] && in.RouterURL != "" {
		if len(in.RouterURL) > maxRuleRouterURLLen || strings.ContainsAny(in.RouterURL, "\r\n\x00") {
			fe.Add("routerUrl", "路由地址格式无效或超过长度限制")
		}
	}
	if !meta.skip["targetUrl"] && in.TargetURL != "" {
		if len(in.TargetURL) > maxRuleTargetURLLen || strings.ContainsAny(in.TargetURL, "\r\n\x00") {
			fe.Add("targetUrl", "目标地址格式无效或超过长度限制")
		}
	}
	if !meta.skip["path"] && in.Service != "" {
		if in.Path == "" {
			fe.Add("path", "请输入以 / 开头的固定请求路径")
		} else if !validFixedPath(in.Path) {
			fe.Add("path", "固定请求路径须以 / 开头，长度不超过 400 字符，且不能包含 //、.、..、查询参数或非法字符")
		}
	}
	if !meta.skip["appId"] && in.AppID != "" {
		trimmed := strings.TrimSpace(in.AppID)
		if len(trimmed) > maxRuleAppIDLen || strings.ContainsAny(trimmed, "\r\n\x00") {
			fe.Add("appId", "所属应用标识格式无效或长度超过 64 字符")
		}
	}
	if !meta.skip["appKey"] && in.AppKey != "" {
		trimmed := strings.TrimSpace(in.AppKey)
		if len(trimmed) > maxRuleAppKeyLen || strings.ContainsAny(trimmed, "\r\n\x00") {
			fe.Add("appKey", "外部接口键格式无效或长度超过 128 字符")
		}
	}
	if !meta.skip["description"] && in.Description != "" {
		if strings.IndexByte(in.Description, 0) >= 0 {
			fe.Add("description", "说明不能包含非法控制字符")
		} else if len(utf16.Encode([]rune(in.Description))) > maxRuleDescUTF16Len {
			fe.Add("description", "说明长度不能超过 512 个字符")
		}
	}

	isLimit := true
	if in.IsLimit != nil {
		isLimit = *in.IsLimit
	}
	if !meta.skip["perMinute"] {
		if isLimit && (in.PerMinute < 1 || in.PerMinute > maxRulePerMinuteLimit) {
			fe.Add("perMinute", "启用流控时每分钟限额需在 1 至 6000 之间")
		} else if !isLimit && in.PerMinute < 0 {
			fe.Add("perMinute", "每分钟限额不能为负数")
		}
	}
	if !meta.skip["perHour"] && in.PerHour < 0 {
		fe.Add("perHour", "每小时限额不能为负数")
	}
	if !meta.skip["perDay"] && in.PerDay < 0 {
		fe.Add("perDay", "每天限额不能为负数")
	}
	if !meta.skip["default"] && !meta.skip["enabled"] && in.Default && !in.Enabled {
		fe.Add("default", "停用状态的接口规则不能设为默认规则")
	}
	if !meta.skip["revision"] && in.Revision < 0 {
		fe.Add("revision", "修订版本不能为负数")
	}

	if in.Tags != nil && !meta.skip["tags"] {
		seen := map[string]bool{}
		tags := make([]string, 0, len(in.Tags))
		for i, v := range in.Tags {
			if meta.arrayBadElem["tags"][i] {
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
	if !meta.skip["queryKeys"] {
		if len(in.QueryKeys) > maxRuleQueryKeys {
			fe.Add("queryKeys", "允许透传的查询键最多 32 个")
		}
		badQK := meta.arrayBadElem["queryKeys"]
		seen := make(map[string]bool, len(in.QueryKeys))
		for i, k := range in.QueryKeys {
			if badQK[i] {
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

	if !meta.skip["authServiceAccounts"] {
		if len(in.AuthServiceAccounts) > maxRuleAuthPrincipals {
			fe.Add("authServiceAccounts", "已授权服务账号数量不能超过 200 个")
		}
		badSA := meta.arrayBadElem["authServiceAccounts"]
		for i, sa := range in.AuthServiceAccounts {
			if badSA[i] {
				continue
			}
			trimmed := strings.TrimSpace(sa)
			if strings.ContainsAny(trimmed, "\r\n\x00") {
				fe.Add(fmt.Sprintf("authServiceAccounts[%d]", i), "服务账号标识包含无效控制字符")
			} else if len(trimmed) > maxRulePrincipalLen {
				fe.Add(fmt.Sprintf("authServiceAccounts[%d]", i), "服务账号标识长度不能超过 128 字符")
			}
		}
	}

	var forbiddenErr *dispatchError
	if !meta.skip["parameters"] {
		for i, p := range in.Parameters {
			if meta.paramBadElem[i] {
				continue
			}
			if dErr := validateRuleParameterElement(fe, i, p, meta.paramSkip[i]); dErr != nil && forbiddenErr == nil {
				forbiddenErr = dErr
			}
		}
	}
	return forbiddenErr
}

func validateRuleParameterElement(fe *httpx.FieldErrors, idx int, p Parameter, pSkip map[string]bool) *dispatchError {
	prefix := fmt.Sprintf("parameters[%d]", idx)
	if pSkip["type"] {
		return nil
	}
	typ := strings.ToLower(strings.TrimSpace(val(p.Type)))
	src := strings.TrimSpace(val(p.Source))
	dst := strings.TrimSpace(val(p.Target))
	rawName := val(p.Name)
	name := strings.TrimSpace(rawName)
	rawVal := val(p.Value)

	added := false
	addField := func(sub, msg string) {
		fe.Add(prefix+"."+sub, msg)
		added = true
	}

	switch typ {
	case "query":
		if !pSkip["source"] {
			if src == "" {
				addField("source", "请填写查询映射的源参数名")
			} else if strings.ContainsAny(src, "\r\n\x00") {
				addField("source", "查询参数名称包含无效控制字符")
			}
		}
		if !pSkip["target"] {
			if dst == "" {
				addField("target", "请填写查询映射的目标参数名")
			} else if strings.ContainsAny(dst, "\r\n\x00") {
				addField("target", "目标参数名称包含无效控制字符")
			}
		}
		if !pSkip["value"] && strings.TrimSpace(rawVal) != "" {
			addField("value", "查询参数映射不支持同时填写静态值")
		}
	case "header":
		if !pSkip["source"] && src == "" {
			addField("source", "请填写源请求头名称")
		}
		if !pSkip["target"] && dst == "" {
			addField("target", "请填写目标请求头名称")
		}
		if !pSkip["value"] && strings.TrimSpace(rawVal) != "" {
			addField("value", "请求头映射不支持同时填写静态值")
		}
	case "mapping":
		if !pSkip["source"] && !isParamLocation(src) {
			addField("source", "mapping 参数映射的来源位置仅支持 header、parameter、body")
		}
		if !pSkip["target"] && !isParamLocation(dst) {
			addField("target", "mapping 参数映射的目标位置仅支持 header、parameter、body")
		}
		targetKey := strings.TrimSpace(rawVal)
		if !pSkip["name"] {
			if name == "" {
				addField("name", "请填写 mapping 参数映射的源键名")
			} else if strings.ContainsAny(rawName, "\r\n\x00") {
				addField("name", "参数映射源键名包含无效控制字符")
			}
		}
		if !pSkip["value"] {
			if targetKey == "" {
				addField("value", "请填写 mapping 参数映射的目标键名")
			} else if strings.ContainsAny(targetKey, "\r\n\x00") {
				addField("value", "参数映射目标键名包含无效控制字符")
			}
		}
	case "config", "", "static":
		if !pSkip["target"] && !isParamLocation(dst) {
			addField("target", "静态参数的目标位置仅支持 header、parameter、body")
		}
		if !pSkip["name"] {
			if name == "" {
				addField("name", "请填写静态参数名称")
			} else if strings.ContainsAny(rawName, "\r\n\x00") {
				addField("name", "静态参数名称包含无效控制字符")
			}
		}
	default:
		addField("type", "不支持的参数映射类型，仅支持 query、header、mapping、config、static")
		return nil
	}

	if added || len(pSkip) > 0 {
		return nil
	}
	if _, err := resolveParameter(p); err != nil {
		var de dispatchError
		if errors.As(err, &de) {
			if de.status == http.StatusForbidden {
				return &de
			}
			fe.Add(prefix, de.message)
			return nil
		}
		fe.Add(prefix, "参数映射配置无效")
	}
	return nil
}

func decodeRuleAuthInput(w http.ResponseWriter, r *http.Request) (RuleAuthInput, httpx.FieldErrors, map[string]bool, map[string]map[int]bool, bool) {
	raw, dups, ok := decodeStrictJSONObject(w, r)
	if !ok {
		return RuleAuthInput{}, httpx.FieldErrors{}, nil, nil, false
	}
	var in RuleAuthInput
	var fe httpx.FieldErrors
	skip := make(map[string]bool)
	badElems := make(map[string]map[int]bool)
	decodeOptionalBoolField(raw, dups, "needAuthorize", "开启调用授权必须为布尔值", &in.NeedAuthorize, &fe, skip)
	decodeOptionalStringArrayField(raw, dups, "authAppIds", "已授权应用必须为字符串数组", "已授权应用标识必须为字符串", &in.AuthAppIDs, &fe, skip, badElems)
	decodeOptionalStringArrayField(raw, dups, "authServiceAccounts", "已授权服务账号必须为字符串数组", "服务账号标识必须为字符串", &in.AuthServiceAccounts, &fe, skip, badElems)
	rejectUnknownObjectFields(raw, allowedRuleAuthFields, &fe)
	return in, fe, skip, badElems, true
}

func validateRuleAuthFields(fe *httpx.FieldErrors, id string, in RuleAuthInput, skip map[string]bool, badElems map[string]map[int]bool) {
	if strings.TrimSpace(id) == "" {
		fe.Add("id", "规则编号不能为空")
	}
	validateRulePrincipals(fe, in, skip, badElems)
}

func validateRulePrincipals(fe *httpx.FieldErrors, in RuleAuthInput, skip map[string]bool, badElems map[string]map[int]bool) {
	if !skip["authAppIds"] {
		if len(in.AuthAppIDs) > maxRuleAuthPrincipals {
			fe.Add("authAppIds", "已授权应用数量不能超过 200 个")
		}
		badApp := badElems["authAppIds"]
		for i, app := range in.AuthAppIDs {
			if badApp[i] {
				continue
			}
			trimmed := strings.TrimSpace(app)
			if trimmed == "" {
				fe.Add(fmt.Sprintf("authAppIds[%d]", i), "已授权应用标识不能为空")
			} else if strings.ContainsAny(trimmed, "\r\n\x00") {
				fe.Add(fmt.Sprintf("authAppIds[%d]", i), "已授权应用标识包含无效控制字符")
			} else if len(trimmed) > maxRulePrincipalLen {
				fe.Add(fmt.Sprintf("authAppIds[%d]", i), "已授权应用标识长度不能超过 128 字符")
			}
		}
	}
	if !skip["authServiceAccounts"] {
		if len(in.AuthServiceAccounts) > maxRuleAuthPrincipals {
			fe.Add("authServiceAccounts", "已授权服务账号数量不能超过 200 个")
		}
		badSA := badElems["authServiceAccounts"]
		for i, sa := range in.AuthServiceAccounts {
			if badSA[i] {
				continue
			}
			trimmed := strings.TrimSpace(sa)
			if trimmed == "" {
				fe.Add(fmt.Sprintf("authServiceAccounts[%d]", i), "服务账号标识不能为空")
			} else if strings.ContainsAny(trimmed, "\r\n\x00") {
				fe.Add(fmt.Sprintf("authServiceAccounts[%d]", i), "服务账号标识包含无效控制字符")
			} else if len(trimmed) > maxRulePrincipalLen {
				fe.Add(fmt.Sprintf("authServiceAccounts[%d]", i), "服务账号标识长度不能超过 128 字符")
			}
		}
	}
}
