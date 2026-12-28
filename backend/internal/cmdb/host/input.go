package host

import (
	"encoding/json"
	"fmt"
	"net"
	"slices"
	"strings"
	"unicode/utf16"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
)

const (
	maxBodyBytes  = 2 << 20
	maxBatch      = 100
	maxHostName   = 32
	maxAddress    = 64
	maxReference  = 128
	maxDesc       = 500
	maxLabels     = 64
	maxLabelKey   = 64
	maxLabelValue = 256
	maxReason     = 2400
)

// optional 取一个可以不写的字符串：没写或 null 返回 nil，写了就是值，空串也算写了。
// 与浏览器输入框的 maxLength 一样，按 UTF-16 码元计数。
func inputLength(value string) int {
	n := 0
	for _, r := range value {
		n += utf16.RuneLen(r)
	}
	return n
}

func optional(body *httpx.JSONObject, field, typeMessage string) *string {
	text, ok := body.Text(field, typeMessage)
	if !ok {
		return nil
	}
	return &text
}

func readHostName(body *httpx.JSONObject, required bool) *string {
	const charset = "主机名只能由字母、数字、点、下划线和短横线组成"
	raw := optional(body, "hostName", "主机名必须为字符串")
	if body.Bad("hostName") || raw == nil && !required {
		return nil
	}
	name := ""
	if raw != nil {
		name = strings.TrimSpace(*raw)
	}
	switch {
	case raw != nil && strings.ContainsAny(*raw, "\r\n\x00"):
		body.Reject("hostName", charset)
	case name == "":
		body.Reject("hostName", "请填写主机名")
	case inputLength(name) > maxHostName:
		body.Reject("hostName", "主机名长度不能超过 32 个字符")
	case !catalog.HostNamePattern.MatchString(name):
		body.Reject("hostName", charset)
	}
	return &name
}

func readAddress(body *httpx.JSONObject, required bool) *string {
	raw := optional(body, "address", "IP 地址必须为字符串")
	if body.Bad("address") || raw == nil && !required {
		return nil
	}
	address := ""
	if raw != nil {
		address = strings.TrimSpace(*raw)
	}
	switch {
	case raw != nil && strings.ContainsAny(*raw, "\r\n\x00"):
		body.Reject("address", "请输入有效的 IP 地址")
	case address == "":
		body.Reject("address", "请填写 IP 地址")
	case len(address) > maxAddress || net.ParseIP(address) == nil:
		body.Reject("address", "请输入有效的 IP 地址")
	}
	return &address
}

func readReference(body *httpx.JSONObject, field, label string) *string {
	raw := optional(body, field, label+"必须为字符串")
	if raw == nil {
		return nil
	}
	if len(*raw) > maxReference || strings.ContainsAny(*raw, "\r\n\x00") {
		body.Reject(field, label+"格式无效或长度超过 128 字符")
	}
	ref := strings.TrimSpace(*raw)
	return &ref
}

func readDescription(body *httpx.JSONObject) *string {
	raw := optional(body, "description", "说明必须为字符串")
	if raw == nil {
		return nil
	}
	if strings.IndexByte(*raw, 0) >= 0 {
		body.Reject("description", "说明不能包含非法控制字符")
	} else if inputLength(*raw) > maxDesc {
		body.Reject("description", "说明长度不能超过 500 个字符")
	}
	text := strings.TrimSpace(*raw)
	return &text
}

func readLabels(body *httpx.JSONObject) *map[string]string {
	raw, ok := body.Value("labels")
	if !ok {
		return nil
	}
	members, duplicate, ok := httpx.JSONMembers(raw)
	if !ok {
		body.Reject("labels", "标签必须为键值字符串对象")
		return nil
	}
	if len(members) > maxLabels {
		body.Reject("labels", "标签数量不能超过 64 项")
		return nil
	}
	keys := make([]string, 0, len(members))
	for key := range members {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	out, badKey := map[string]string{}, false
	for _, key := range keys {
		path := "labels"
		if httpx.SafeFieldName.MatchString(key) {
			path = "labels." + key
		}
		var value string
		switch {
		case duplicate[key]:
			body.RejectAt("labels", path, "标签包含重复键名")
		case strings.TrimSpace(key) == "" || len(key) > maxLabelKey || strings.ContainsAny(key, "\r\n\x00"):
			if !badKey {
				body.Reject("labels", "标签键名不能为空、不能超过 64 字符且不能包含控制字符")
			}
			badKey = true
		case httpx.JSONNull(members[key]) || json.Unmarshal(members[key], &value) != nil:
			body.RejectAt("labels", path, "标签值必须为字符串")
		case len(value) > maxLabelValue || strings.IndexByte(value, 0) >= 0:
			body.RejectAt("labels", path, "标签值长度不能超过 256 字节且不能包含非法控制字符")
		default:
			out[key] = value
		}
	}
	return &out
}

// readIDs 读一批主机编号。verb 是要做的事，用在提示里。
func readIDs(body *httpx.JSONObject, verb string) []string {
	raw, ok := body.Value("ids")
	var ids []string
	switch {
	case body.Bad("ids"):
	case ok && json.Unmarshal(raw, &ids) != nil:
		body.Reject("ids", "主机编号必须为字符串数组")
	case len(ids) == 0:
		body.Reject("ids", "请选择要"+verb+"的主机")
	case len(ids) > maxBatch:
		body.Reject("ids", fmt.Sprintf("一次最多%s %d 台主机", verb, maxBatch))
	default:
		seen := make(map[string]bool, len(ids))
		for i, id := range ids {
			id = strings.TrimSpace(id)
			if id == "" || len(id) > maxReference || strings.ContainsRune(id, 0) {
				body.RejectAt("ids", fmt.Sprintf("ids[%d]", i), "主机编号无效")
			} else if seen[id] {
				body.RejectAt("ids", fmt.Sprintf("ids[%d]", i), "主机编号重复")
			}
			seen[id] = true
			ids[i] = id
		}
	}
	return ids
}

func readLifecycle(body *httpx.JSONObject) string {
	raw, _ := body.Text("status", "生命周期状态必须为字符串")
	if body.Bad("status") {
		return ""
	}
	if strings.TrimSpace(raw) == "" {
		body.Reject("status", "请选择目标生命周期状态")
		return ""
	}
	status := catalog.NormalizeHostLifecycle(raw)
	if status == "" || strings.ContainsAny(raw, "\r\n\x00") {
		body.Reject("status", "无效的主机生命周期状态，可选 planned、active、maintenance 或 retired")
	}
	return status
}

func readReason(body *httpx.JSONObject, retiring bool) string {
	raw, _ := body.Text("reason", "变更原因必须为字符串")
	switch {
	case body.Bad("reason"):
	case retiring && !httpx.ChangeReason(raw):
		body.Reject("reason", "退役原因不能超过 2400 字节，也不能含空字符")
	case len(raw) > maxReason || strings.IndexByte(raw, 0) >= 0:
		body.Reject("reason", "变更原因长度不能超过 2400 字节且不能包含非法控制字符")
	}
	return strings.TrimSpace(raw)
}

func readRevision(body *httpx.JSONObject) int {
	raw, ok := body.Value("revision")
	var revision int
	if !body.Bad("revision") && (!ok || json.Unmarshal(raw, &revision) != nil || revision <= 0) {
		body.Reject("revision", "请提供当前主机的有效修订号")
	}
	return revision
}
