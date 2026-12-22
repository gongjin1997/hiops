package host

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"unicode/utf16"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
	"hiops/internal/openapi"
)

const (
	maxHostManageBodyBytes  = 2 << 20
	maxHostAddressLen       = 64
	maxHostRefLen           = 128
	maxHostDescUTF16Len     = 500
	maxHostLabelsCount      = 64
	maxHostLabelKeyLen      = 64
	maxHostLabelValLen      = 256
	maxHostReasonBytes      = 2400
	maxHostUsageUserLen     = 128
	maxHostUsageExpiresLen  = 64
	defaultHostReturnReason = "归还主机使用登记"
)

var safeHostFieldName = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}$`)

func init() {
	const base = "/environments/{project}/hosts"
	usageKey := []map[string]any{{"name": httpx.IdempotencyKeyHeader, "in": "header", "required": false,
		"description": "同一用户对同一路径带同键同正文重试时返回原成功结果，换正文返回冲突。旧调用可省略。",
		"schema":      map[string]any{"type": "string", "minLength": 1, "maxLength": 128}}}
	schemas := map[string]any{}
	openapi.ReflectSchema(CreateHostRequest{}, schemas)
	openapi.ReflectSchema(UpdateHostLifecycleRequest{}, schemas)
	openapi.ReflectSchema(CreateHostUsageRequest{}, schemas)
	openapi.ReflectSchema(ReturnHostUsageRequest{}, schemas)
	openapi.ReflectSchema(HostAssetView{}, schemas)
	openapi.ReflectSchema(DeleteHostsRequest{}, schemas)
	openapi.ReflectSchema(DeleteHostsResult{}, schemas)
	openapi.RegisterFragment(openapi.Fragment{
		Name:    "cmdb_host_manage_v1",
		Schemas: schemas,
		Operations: map[string]openapi.OperationOverride{
			"POST " + base: {
				SuccessStatus:  "201",
				RequestSchema:  "CreateHostRequest",
				ResponseSchema: "HostAssetView",
				Description:    "在当前环境登记主机资产；未指定区域时按区域规则自动归类，新建主机仅支持 planned、active 或 maintenance 状态。",
			},
			"POST " + base + "/batch-delete": {
				RequestSchema:  "DeleteHostsRequest",
				ResponseSchema: "DeleteHostsResult",
				Description:    "标记删除一批主机（1 至 100 台）：主机从列表、业务树和执行目标里移除，数据保留，名称和地址可以再登记；绑定的 Go 节点一起标记退役。有未结束的使用登记或在途作业的主机不能删，一台不能删时整批都不删（409，写明主机和原因）；有主机不存在或已删除时 404。",
			},
			"PUT " + base + "/{hostId}/lifecycle": {
				RequestSchema:  "UpdateHostLifecycleRequest",
				ResponseSchema: "HostAssetView",
				Description:    "变更主机生命周期状态（planned、active、maintenance、retired）；退役原因选填，须无未归还使用登记或在途任务；退役主机可改回其他状态恢复使用（同名或同地址已有在用主机时不能恢复）。",
			},
			"POST " + base + "/{hostId}/requests": {
				QueryParameters: usageKey,
				SuccessStatus:   "201",
				RequestSchema:   "CreateHostUsageRequest",
				ResponseSchema:  "HostReqView",
				Description:     "按 DESIGN 7.6 直接登记主机使用并即时生效为 assigned（无审批环节），已退役主机不可登记使用。",
			},
			"POST " + base + "/{hostId}/requests/{requestId}/return": {
				QueryParameters:     usageKey,
				RequestSchema:       "ReturnHostUsageRequest",
				RequestBodyOptional: true,
				ResponseSchema:      "HostReqView",
				Description:         "归还当前主机指定的使用登记记录（状态由 assigned 转为 returned 并记审计）；请求体可选，省略或留空 reason 时记录默认归还说明。",
			},
		},
	})
}

// CreateHostRequest is the request payload for POST /environments/{project}/hosts (P5-24 G01/G05).
type CreateHostRequest struct {
	HostName        string            `json:"hostName" label:"主机名" desc:"环境内唯一主机名，仅支持字母、数字、点、下划线和短横线，长度 1 至 64 个字符" required:"true" minLength:"1" maxLength:"64" pattern:"^[A-Za-z0-9_.-]+$"`
	Address         string            `json:"address" label:"IP 地址" desc:"有效的 IPv4 或 IPv6 地址，在当前环境内唯一" required:"true" minLength:"1" maxLength:"64"`
	LifecycleStatus string            `json:"lifecycleStatus,omitempty" label:"生命周期" desc:"初始生命周期状态，省略时默认 active；新建主机仅支持 planned、active、maintenance" enum:"planned,active,maintenance"`
	RegionID        string            `json:"regionId,omitempty" label:"区域" desc:"基础数据中的区域标识或编码；省略时按区域规则自动归类" maxLength:"128"`
	SecurityZoneID  string            `json:"securityZoneId,omitempty" label:"安全域" desc:"基础数据中的安全域标识或编码" maxLength:"128"`
	BusinessGroup   string            `json:"businessGroup,omitempty" label:"业务节点" desc:"主机所属业务模块或分组名称" maxLength:"128"`
	Description     string            `json:"description,omitempty" label:"说明" desc:"主机用途或备注说明，长度不超过 500 个字符" maxLength:"500"`
	Labels          map[string]string `json:"labels,omitempty" label:"标签" desc:"可选自定义键值标签（键值均为字符串，最多 64 项）"`
}

// UpdateHostLifecycleRequest is the request payload for PUT /environments/{project}/hosts/{hostId}/lifecycle (P5-24 G01/G05).
type UpdateHostLifecycleRequest struct {
	Revision int    `json:"revision,omitempty" label:"当前主机修订" desc:"提交前读取的主机修订号，过期返回冲突。兼容旧请求省略。" minimum:"1"`
	Status   string `json:"status" label:"生命周期状态" desc:"目标生命周期状态，可选 planned、active、maintenance、retired；已退役主机可改回其他状态恢复" required:"true" enum:"planned,active,maintenance,retired"`
	Reason   string `json:"reason,omitempty" label:"变更原因" desc:"变更依据选填，记入审计，不超过 2400 字节且不能含空字符" maxLength:"2400"`
}

// CreateHostUsageRequest is the request payload for POST /environments/{project}/hosts/{hostId}/requests (P5-24 G01/G05).
type CreateHostUsageRequest struct {
	User      string `json:"user,omitempty" label:"使用人" desc:"实际使用人姓名或账号标识（可选，默认记录当前操作人）" maxLength:"128"`
	Purpose   string `json:"purpose,omitempty" label:"使用用途" desc:"主机使用用途说明，与 reason 至少填写一项，不超过 2400 字节且不能含空字符" maxLength:"2400"`
	ExpiresAt string `json:"expiresAt,omitempty" label:"预计到期时间" desc:"可选预计归还或使用到期时间说明" maxLength:"64"`
	Reason    string `json:"reason,omitempty" label:"使用依据" desc:"兼容字段；当 purpose 留空时作为使用用途与审计依据" maxLength:"2400"`
}

// ReturnHostUsageRequest is the optional request payload for POST /environments/{project}/hosts/{hostId}/requests/{requestId}/return (P5-24 G01/G05).
type ReturnHostUsageRequest struct {
	Reason string `json:"reason,omitempty" label:"归还原因" desc:"归还主机说明（可选；可省略请求体或传空对象，留空时默认记录“归还主机使用登记”，不超过 2400 字节）" maxLength:"2400"`
}

var (
	allowedCreateHostFields = map[string]bool{
		"hostName":        true,
		"address":         true,
		"lifecycleStatus": true,
		"regionId":        true,
		"securityZoneId":  true,
		"businessGroup":   true,
		"description":     true,
		"labels":          true,
	}
	allowedHostLifecycleFields = map[string]bool{
		"revision": true,
		"status":   true,
		"reason":   true,
	}
	allowedHostUsageFields = map[string]bool{
		"user":      true,
		"purpose":   true,
		"expiresAt": true,
		"reason":    true,
	}
	allowedHostReturnFields = map[string]bool{
		"reason": true,
	}
)

func decodeHostJSONObject(w http.ResponseWriter, r *http.Request, allowEmptyBody bool) (map[string]json.RawMessage, map[string]bool, bool) {
	if r.Body == nil {
		if allowEmptyBody {
			return map[string]json.RawMessage{}, map[string]bool{}, true
		}
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxHostManageBodyBytes)
	dec := json.NewDecoder(r.Body)
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		if allowEmptyBody && err == io.EOF {
			return map[string]json.RawMessage{}, map[string]bool{}, true
		}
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
	fields, dups, ok := parseHostObjectMembers(trimmed)
	if !ok {
		httpx.Fail(w, http.StatusBadRequest, "请求内容无效")
		return nil, nil, false
	}
	return fields, dups, true
}

func parseHostObjectMembers(trimmed []byte) (map[string]json.RawMessage, map[string]bool, bool) {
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

func isHostJSONNull(raw json.RawMessage) bool {
	return len(raw) == 0 || bytes.Equal(raw, []byte("null"))
}

func decodeHostStringField(raw map[string]json.RawMessage, dups map[string]bool, key, typeMsg string, dst *string, fe *httpx.FieldErrors, skip map[string]bool) {
	if dups[key] {
		fe.Add(key, "请求包含重复字段")
		skip[key] = true
		return
	}
	val, exists := raw[key]
	if !exists || isHostJSONNull(val) {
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

func decodeHostLabelsField(raw map[string]json.RawMessage, dups map[string]bool, dst *map[string]string, fe *httpx.FieldErrors, skip map[string]bool) {
	if dups["labels"] {
		fe.Add("labels", "请求包含重复字段")
		skip["labels"] = true
		return
	}
	val, exists := raw["labels"]
	if !exists || isHostJSONNull(val) {
		return
	}
	entries, entryDups, ok := parseHostObjectMembers(val)
	if !ok {
		fe.Add("labels", "标签必须为键值字符串对象")
		skip["labels"] = true
		return
	}
	if len(entries) > maxHostLabelsCount {
		fe.Add("labels", "标签数量不能超过 64 项")
		skip["labels"] = true
		return
	}
	keys := make([]string, 0, len(entries))
	for k := range entries {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make(map[string]string, len(entries))
	unsafeKeyAdded := false
	for _, k := range keys {
		safeField := "labels"
		if safeHostFieldName.MatchString(k) {
			safeField = "labels." + k
		}
		if entryDups[k] {
			fe.Add(safeField, "标签包含重复键名")
			continue
		}
		trimmedKey := strings.TrimSpace(k)
		if trimmedKey == "" || len(k) > maxHostLabelKeyLen || strings.ContainsAny(k, "\r\n\x00") {
			if !unsafeKeyAdded {
				fe.Add("labels", "标签键名不能为空、不能超过 64 字符且不能包含控制字符")
				unsafeKeyAdded = true
			}
			continue
		}
		vRaw := entries[k]
		if isHostJSONNull(vRaw) {
			fe.Add(safeField, "标签值必须为字符串")
			continue
		}
		var vStr string
		if err := json.Unmarshal(vRaw, &vStr); err != nil {
			fe.Add(safeField, "标签值必须为字符串")
			continue
		}
		if len(vStr) > maxHostLabelValLen || strings.IndexByte(vStr, 0) >= 0 {
			fe.Add(safeField, "标签值长度不能超过 256 字节且不能包含非法控制字符")
			continue
		}
		out[k] = vStr
	}
	*dst = out
}

func rejectUnknownHostFields(raw map[string]json.RawMessage, allowed map[string]bool, fe *httpx.FieldErrors) {
	var unknown []string
	for k := range raw {
		if !allowed[k] {
			unknown = append(unknown, k)
		}
	}
	sort.Strings(unknown)
	unsafeAdded := false
	for _, k := range unknown {
		if safeHostFieldName.MatchString(k) {
			fe.Add(k, "不支持该字段")
			continue
		}
		if !unsafeAdded {
			fe.Add("body", "请求包含不支持的字段")
			unsafeAdded = true
		}
	}
}

func decodeCreateHostRequest(w http.ResponseWriter, r *http.Request) (CreateHostRequest, httpx.FieldErrors, map[string]bool, bool) {
	raw, dups, ok := decodeHostJSONObject(w, r, false)
	if !ok {
		return CreateHostRequest{}, httpx.FieldErrors{}, nil, false
	}
	var in CreateHostRequest
	var fe httpx.FieldErrors
	skip := make(map[string]bool)
	decodeHostStringField(raw, dups, "hostName", "主机名必须为字符串", &in.HostName, &fe, skip)
	decodeHostStringField(raw, dups, "address", "IP 地址必须为字符串", &in.Address, &fe, skip)
	decodeHostStringField(raw, dups, "lifecycleStatus", "生命周期必须为字符串", &in.LifecycleStatus, &fe, skip)
	decodeHostStringField(raw, dups, "regionId", "区域标识必须为字符串", &in.RegionID, &fe, skip)
	decodeHostStringField(raw, dups, "securityZoneId", "安全域标识必须为字符串", &in.SecurityZoneID, &fe, skip)
	decodeHostStringField(raw, dups, "businessGroup", "业务节点必须为字符串", &in.BusinessGroup, &fe, skip)
	decodeHostStringField(raw, dups, "description", "说明必须为字符串", &in.Description, &fe, skip)
	decodeHostLabelsField(raw, dups, &in.Labels, &fe, skip)
	rejectUnknownHostFields(raw, allowedCreateHostFields, &fe)
	return in, fe, skip, true
}

func validateCreateHostRequest(fe *httpx.FieldErrors, in *CreateHostRequest, skip map[string]bool) string {
	rawHostName := in.HostName
	rawAddress := in.Address
	rawRegionID := in.RegionID
	rawSecurityZoneID := in.SecurityZoneID
	rawBusinessGroup := in.BusinessGroup
	rawDescription := in.Description

	in.HostName = strings.TrimSpace(in.HostName)
	in.Address = strings.TrimSpace(in.Address)
	in.RegionID = strings.TrimSpace(in.RegionID)
	in.SecurityZoneID = strings.TrimSpace(in.SecurityZoneID)
	in.BusinessGroup = strings.TrimSpace(in.BusinessGroup)
	in.Description = strings.TrimSpace(in.Description)

	if !skip["hostName"] {
		if strings.ContainsAny(rawHostName, "\r\n\x00") {
			fe.Add("hostName", "主机名只能由字母、数字、点、下划线和短横线组成")
		} else if in.HostName == "" {
			fe.Add("hostName", "请填写主机名")
		} else if catalog.JavaLength(in.HostName) > catalog.MaxHostNameLen {
			fe.Add("hostName", fmt.Sprintf("主机名长度不能超过 %d 个字符", catalog.MaxHostNameLen))
		} else if !catalog.HostNamePattern.MatchString(in.HostName) {
			fe.Add("hostName", "主机名只能由字母、数字、点、下划线和短横线组成")
		}
	}

	if !skip["address"] {
		if strings.ContainsAny(rawAddress, "\r\n\x00") {
			fe.Add("address", "请输入有效的 IP 地址")
		} else if in.Address == "" {
			fe.Add("address", "请填写 IP 地址")
		} else if len(in.Address) > maxHostAddressLen || net.ParseIP(in.Address) == nil {
			fe.Add("address", "请输入有效的 IP 地址")
		}
	}

	lifecycle := catalog.NormalizeHostLifecycle(in.LifecycleStatus)
	if !skip["lifecycleStatus"] {
		if strings.ContainsAny(in.LifecycleStatus, "\r\n\x00") || lifecycle == "" || lifecycle == catalog.HostLifecycleRetired {
			fe.Add("lifecycleStatus", "新建主机的生命周期状态只能为 planned、active 或 maintenance")
		}
	}

	if !skip["regionId"] && rawRegionID != "" {
		if len(rawRegionID) > maxHostRefLen || strings.ContainsAny(rawRegionID, "\r\n\x00") {
			fe.Add("regionId", "区域标识格式无效或长度超过 128 字符")
		}
	}
	if !skip["securityZoneId"] && rawSecurityZoneID != "" {
		if len(rawSecurityZoneID) > maxHostRefLen || strings.ContainsAny(rawSecurityZoneID, "\r\n\x00") {
			fe.Add("securityZoneId", "安全域标识格式无效或长度超过 128 字符")
		}
	}
	if !skip["businessGroup"] && rawBusinessGroup != "" {
		if len(rawBusinessGroup) > maxHostRefLen || strings.ContainsAny(rawBusinessGroup, "\r\n\x00") {
			fe.Add("businessGroup", "业务节点名称格式无效或长度超过 128 字符")
		}
	}
	if !skip["description"] && rawDescription != "" {
		if strings.IndexByte(rawDescription, 0) >= 0 {
			fe.Add("description", "说明不能包含非法控制字符")
		} else if len(utf16.Encode([]rune(rawDescription))) > maxHostDescUTF16Len {
			fe.Add("description", "说明长度不能超过 500 个字符")
		}
	}

	return lifecycle
}

func decodeUpdateHostLifecycleRequest(w http.ResponseWriter, r *http.Request) (UpdateHostLifecycleRequest, httpx.FieldErrors, map[string]bool, bool) {
	raw, dups, ok := decodeHostJSONObject(w, r, false)
	if !ok {
		return UpdateHostLifecycleRequest{}, httpx.FieldErrors{}, nil, false
	}
	var in UpdateHostLifecycleRequest
	var fe httpx.FieldErrors
	skip := make(map[string]bool)
	decodeHostStringField(raw, dups, "status", "生命周期状态必须为字符串", &in.Status, &fe, skip)
	decodeHostStringField(raw, dups, "reason", "变更原因必须为字符串", &in.Reason, &fe, skip)
	if value, present := raw["revision"]; present {
		if dups["revision"] || json.Unmarshal(value, &in.Revision) != nil || in.Revision <= 0 {
			fe.Add("revision", "请提供当前主机的有效修订号")
		}
	}
	rejectUnknownHostFields(raw, allowedHostLifecycleFields, &fe)
	return in, fe, skip, true
}

func validateUpdateHostLifecycleRequest(fe *httpx.FieldErrors, hostID string, in *UpdateHostLifecycleRequest, skip map[string]bool) string {
	if strings.TrimSpace(hostID) == "" {
		fe.Add("hostId", "主机编号不能为空")
	}
	rawStatus := in.Status
	trimmedStatus := strings.TrimSpace(rawStatus)
	var normalized string
	if !skip["status"] {
		if strings.ContainsAny(rawStatus, "\r\n\x00") {
			fe.Add("status", "无效的主机生命周期状态，可选 planned、active、maintenance 或 retired")
		} else if trimmedStatus == "" {
			fe.Add("status", "请选择目标生命周期状态")
		} else {
			normalized = catalog.NormalizeHostLifecycle(trimmedStatus)
			if normalized == "" {
				fe.Add("status", "无效的主机生命周期状态，可选 planned、active、maintenance 或 retired")
			}
		}
	}
	rawReason := in.Reason
	in.Reason = strings.TrimSpace(rawReason)
	if !skip["reason"] {
		if normalized == catalog.HostLifecycleRetired {
			if !httpx.ChangeReason(rawReason) {
				fe.Add("reason", "退役原因不能超过 2400 字节，也不能含空字符")
			}
		} else if rawReason != "" {
			if len(rawReason) > maxHostReasonBytes || strings.IndexByte(rawReason, 0) >= 0 {
				fe.Add("reason", "变更原因长度不能超过 2400 字节且不能包含非法控制字符")
			}
		}
	}
	return normalized
}

func decodeCreateHostUsageRequest(w http.ResponseWriter, r *http.Request) (CreateHostUsageRequest, httpx.FieldErrors, map[string]bool, bool) {
	raw, dups, ok := decodeHostJSONObject(w, r, false)
	if !ok {
		return CreateHostUsageRequest{}, httpx.FieldErrors{}, nil, false
	}
	var in CreateHostUsageRequest
	var fe httpx.FieldErrors
	skip := make(map[string]bool)
	decodeHostStringField(raw, dups, "user", "使用人必须为字符串", &in.User, &fe, skip)
	decodeHostStringField(raw, dups, "purpose", "使用用途必须为字符串", &in.Purpose, &fe, skip)
	decodeHostStringField(raw, dups, "expiresAt", "预计到期时间必须为字符串", &in.ExpiresAt, &fe, skip)
	decodeHostStringField(raw, dups, "reason", "使用依据必须为字符串", &in.Reason, &fe, skip)
	rejectUnknownHostFields(raw, allowedHostUsageFields, &fe)
	return in, fe, skip, true
}

func validateCreateHostUsageRequest(fe *httpx.FieldErrors, hostID string, in *CreateHostUsageRequest, skip map[string]bool) string {
	if strings.TrimSpace(hostID) == "" {
		fe.Add("hostId", "主机编号不能为空")
	}
	rawUser := in.User
	rawPurpose := in.Purpose
	rawExpiresAt := in.ExpiresAt
	rawReason := in.Reason

	in.User = strings.TrimSpace(rawUser)
	in.Purpose = strings.TrimSpace(rawPurpose)
	in.ExpiresAt = strings.TrimSpace(rawExpiresAt)
	in.Reason = strings.TrimSpace(rawReason)

	if !skip["user"] && rawUser != "" {
		if len(rawUser) > maxHostUsageUserLen || strings.ContainsAny(rawUser, "\r\n\x00") {
			fe.Add("user", "使用人格式无效或长度超过 128 字符")
		}
	}
	if !skip["expiresAt"] && rawExpiresAt != "" {
		if len(rawExpiresAt) > maxHostUsageExpiresLen || strings.ContainsAny(rawExpiresAt, "\r\n\x00") {
			fe.Add("expiresAt", "预计到期时间格式无效或长度超过 64 字符")
		}
	}

	purposeInvalid := false
	reasonInvalid := false
	if !skip["purpose"] && rawPurpose != "" {
		if len(rawPurpose) > maxHostReasonBytes || strings.IndexByte(rawPurpose, 0) >= 0 || (in.Purpose != "" && !httpx.ChangeReason(rawPurpose)) {
			fe.Add("purpose", "主机使用用途不能超过 2400 字节，也不能含空字符")
			purposeInvalid = true
		}
	}
	if !skip["reason"] && rawReason != "" {
		if len(rawReason) > maxHostReasonBytes || strings.IndexByte(rawReason, 0) >= 0 || (in.Reason != "" && !httpx.ChangeReason(rawReason)) {
			if !purposeInvalid || rawReason != rawPurpose {
				fe.Add("reason", "主机使用依据不能超过 2400 字节，也不能含空字符")
			}
			reasonInvalid = true
		}
	}
	if !skip["purpose"] && !skip["reason"] && !purposeInvalid && !reasonInvalid && in.Purpose == "" && in.Reason == "" {
		fe.Add("purpose", "请填写主机使用用途或依据")
	}

	purpose := in.Purpose
	if purpose == "" {
		purpose = in.Reason
	}
	return purpose
}

func decodeReturnHostUsageRequest(w http.ResponseWriter, r *http.Request) (ReturnHostUsageRequest, httpx.FieldErrors, map[string]bool, bool) {
	raw, dups, ok := decodeHostJSONObject(w, r, true)
	if !ok {
		return ReturnHostUsageRequest{}, httpx.FieldErrors{}, nil, false
	}
	var in ReturnHostUsageRequest
	var fe httpx.FieldErrors
	skip := make(map[string]bool)
	decodeHostStringField(raw, dups, "reason", "归还原因必须为字符串", &in.Reason, &fe, skip)
	rejectUnknownHostFields(raw, allowedHostReturnFields, &fe)
	return in, fe, skip, true
}

func validateReturnHostUsageRequest(fe *httpx.FieldErrors, hostID, reqID string, in *ReturnHostUsageRequest, skip map[string]bool) string {
	if strings.TrimSpace(hostID) == "" {
		fe.Add("hostId", "主机编号不能为空")
	}
	if strings.TrimSpace(reqID) == "" {
		fe.Add("requestId", "使用登记编号不能为空")
	}
	rawReason := in.Reason
	in.Reason = strings.TrimSpace(rawReason)
	if !skip["reason"] && rawReason != "" {
		if len(rawReason) > maxHostReasonBytes || strings.IndexByte(rawReason, 0) >= 0 {
			fe.Add("reason", "归还原因长度不能超过 2400 字节且不能包含非法控制字符")
		}
	}
	if in.Reason == "" {
		return defaultHostReturnReason
	}
	return in.Reason
}
