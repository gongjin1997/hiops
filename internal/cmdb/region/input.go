package region

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
)

const (
	defaultPriority = 100
	maxPriority     = 100000
	maxNameRunes    = 128
	maxDescRunes    = 500
	maxConditions   = 64
	maxLabels       = 32
	maxLabelKey     = 64
	maxTextBytes    = 255
)

var inputFields = []string{"id", "name", "priority", "enabled", "cidrs", "hostnamePatterns", "labels",
	"targetRegion", "targetSecurityZone", "targetTopologyNode", "description"}

// readRule 读一条规则并把所有字段的问题一次报全。
func readRule(w http.ResponseWriter, r *http.Request) (RegionRule, bool) {
	body, ok := httpx.ReadJSONObject(w, r, catalog.MaxBodyBytes, false)
	if !ok {
		return RegionRule{}, false
	}
	rule := RegionRule{ID: readID(body), Name: readName(body), Priority: readPriority(body)}
	enabled := true
	if raw, ok := body.Value("enabled"); ok && json.Unmarshal(raw, &enabled) != nil {
		body.Reject("enabled", "启用状态须为布尔值")
	}
	rule.Enabled = &enabled
	rule.CIDRs = readList(body, "cidrs", "网段 CIDR 列表须为字符串数组", "网段 CIDR 项须为字符串",
		"单条规则最多配置 64 个网段 CIDR", func(text string) (string, string) {
			prefix, err := netip.ParsePrefix(text)
			if err != nil {
				return "", "网段格式不对，例如 10.18.0.0/16"
			}
			return prefix.Masked().String(), ""
		})
	rule.HostnamePatterns = readList(body, "hostnamePatterns", "主机名通配符列表须为字符串数组", "主机名通配符须为字符串",
		"单条规则最多配置 64 个主机名通配符", func(text string) (string, string) {
			if strings.ContainsAny(text, "\x00\r\n") {
				return "", "主机名通配符不能包含换行或空字符"
			}
			if len(text) > maxTextBytes {
				return "", "主机名通配符不能超过 255 字节"
			}
			return text, ""
		})
	rule.Labels = readLabels(body)
	body.Only(inputFields...)
	if !body.Bad("cidrs") && !body.Bad("hostnamePatterns") && !body.Bad("labels") &&
		len(rule.CIDRs)+len(rule.HostnamePatterns)+len(rule.Labels) == 0 {
		body.Reject("cidrs", "区域规则至少需配置网段 CIDR、主机名通配符或标签中的一项条件")
	}
	rule.TargetRegion = readTarget(body, "targetRegion", "目标区域")
	rule.TargetSecurityZone = readTarget(body, "targetSecurityZone", "目标安全域")
	rule.TargetTopologyNode = readTarget(body, "targetTopologyNode", "目标业务拓扑节点")
	if !body.Bad("targetRegion") && !body.Bad("targetSecurityZone") && !body.Bad("targetTopologyNode") &&
		rule.TargetRegion+rule.TargetSecurityZone+rule.TargetTopologyNode == "" {
		body.Reject("targetRegion", "区域规则至少需配置目标区域、安全域或业务拓扑节点中的一项")
	}
	rule.Description, _ = body.Text("description", "规则说明须为字符串")
	switch {
	case body.Bad("description"):
	case strings.ContainsRune(rule.Description, 0):
		body.Reject("description", "规则说明不能包含空字符")
	case len([]rune(rule.Description)) > maxDescRunes:
		body.Reject("description", "规则说明不能超过 500 个字符")
	}
	return rule, body.OK(w)
}

func readID(body *httpx.JSONObject) string {
	id, _ := body.Text("id", "规则编号须为字符串")
	switch {
	case body.Bad("id"):
	case strings.ContainsAny(id, "\x00\r\n"):
		body.Reject("id", "规则编号不能包含换行或空字符")
	case len([]rune(id)) > maxNameRunes:
		body.Reject("id", "规则编号不能超过 128 个字符")
	case id != "" && strings.TrimSpace(id) == "":
		body.Reject("id", "规则编号不能仅为空白字符")
	}
	return strings.TrimSpace(id)
}

func readName(body *httpx.JSONObject) string {
	name, _ := body.Text("name", "规则名称须为字符串")
	switch {
	case body.Bad("name"):
	case strings.ContainsRune(name, 0):
		body.Reject("name", "规则名称不能包含空字符")
	case strings.TrimSpace(name) == "":
		body.Reject("name", "请输入规则名称")
	case len([]rune(name)) > maxNameRunes:
		body.Reject("name", "规则名称不能超过 128 个字符")
	}
	return strings.TrimSpace(name)
}

func readPriority(body *httpx.JSONObject) int {
	raw, ok := body.Value("priority")
	if !ok {
		return defaultPriority
	}
	var n int64
	if json.Unmarshal(raw, &n) != nil {
		body.Reject("priority", "规则优先级须为整数")
	} else if n < 0 || n > maxPriority {
		body.Reject("priority", "规则优先级须在 1 至 100000 之间（省略或为 0 时默认 100）")
	}
	if n == 0 {
		return defaultPriority
	}
	return int(n)
}

func readTarget(body *httpx.JSONObject, field, label string) string {
	target, _ := body.Text(field, label+"须为字符串")
	if strings.ContainsAny(target, "\x00\r\n") {
		body.Reject(field, label+"不能包含换行或空字符")
	}
	return strings.TrimSpace(target)
}

// readList 读一组字符串条件，空白项丢掉。clean 返回规范后的值，或者这一项哪里不对。
func readList(body *httpx.JSONObject, field, listMessage, itemMessage, countMessage string, clean func(string) (string, string)) []string {
	out := []string{}
	raw, ok := body.Value(field)
	if !ok {
		return out
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		body.Reject(field, listMessage)
		return out
	}
	reject := func(i int, message string) {
		body.RejectAt(field, fmt.Sprintf("%s[%d]", field, i), fmt.Sprintf("第 %d 项%s", i+1, message))
	}
	for i, item := range items {
		var text string
		if httpx.JSONNull(item) || json.Unmarshal(item, &text) != nil {
			reject(i, itemMessage)
			continue
		}
		if !strings.ContainsAny(text, "\x00\r\n") {
			if text = strings.TrimSpace(text); text == "" {
				continue
			}
		}
		value, message := clean(text)
		if message != "" {
			reject(i, message)
			continue
		}
		out = append(out, value)
	}
	if len(out) > maxConditions {
		body.Reject(field, countMessage)
	}
	return out
}

// readLabels 读标签条件。只有能安全写进响应的键才出现在错误的字段名里，同一个问题只报一次。
func readLabels(body *httpx.JSONObject) map[string]string {
	out := map[string]string{}
	raw, ok := body.Value("labels")
	if !ok {
		return out
	}
	members, duplicate, ok := httpx.JSONMembers(raw)
	if !ok {
		body.Reject("labels", "标签条件须为键值对象")
		return out
	}
	reported := map[string]bool{}
	reject := func(field, message string) {
		if !reported[field+message] {
			reported[field+message] = true
			body.RejectAt("labels", field, message)
		}
	}
	keys := make([]string, 0, len(members))
	for key := range members {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, rawKey := range keys {
		key, field := strings.TrimSpace(rawKey), "labels"
		if key == strings.Trim(rawKey, " \t") && httpx.SafeFieldName.MatchString(key) {
			field = "labels." + key
		}
		_, repeated := out[key]
		if duplicate[rawKey] || repeated {
			reject(field, "标签条件包含重复键")
			continue
		}
		var value string
		switch {
		case strings.ContainsAny(rawKey, "\x00\r\n"):
			reject("labels", "标签键不能包含换行或空字符")
		case key == "":
			reject("labels", "标签键不能为空")
		case len(key) > maxLabelKey:
			reject("labels", "标签键不能超过 64 字节")
		case httpx.JSONNull(members[rawKey]) || json.Unmarshal(members[rawKey], &value) != nil:
			reject(field, "标签值须为字符串")
		case strings.ContainsAny(value, "\x00\r\n"):
			reject(field, "标签值不能包含换行或空字符")
		case strings.TrimSpace(value) == "":
			reject(field, "标签值不能为空")
		case len(strings.TrimSpace(value)) > maxTextBytes:
			reject(field, "标签值不能超过 255 字节")
		default:
			out[key] = strings.TrimSpace(value)
		}
	}
	if len(out) > maxLabels {
		reject("labels", "单条规则最多配置 32 个标签条件")
	}
	return out
}
