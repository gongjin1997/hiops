package catalog

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
)

const (
	HostKind = "cmdb_host_t"
	// DeletedHostKind 是标记删除的主机（P6-09，决策 D59）：行和内容都留着，
	// 按 HostKind 读主机的地方都看不到它，名称和地址可以再用。
	DeletedHostKind = "cmdb_host_deleted"
	SystemUserKind  = "cmdb_system_user_t"
	SystemUserHost  = "cmdb_system_user_host_t"

	HostLifecyclePlanned     = "planned"
	HostLifecycleActive      = "active"
	HostLifecycleMaintenance = "maintenance"
	HostLifecycleRetired     = "retired"

	HostChannelAgent = "agent"
	HostChannelNone  = "none"
)

var (
	HostNamePattern = regexp.MustCompile("^[A-Za-z0-9_.-]+$")
)

func HasText(value string) bool {
	for _, char := range value {
		if !unicode.IsSpace(char) || char == '\u00a0' || char == '\u2007' || char == '\u202f' {
			return true
		}
	}
	return false
}
func JavaLength(value string) int { return len(utf16.Encode([]rune(value))) }
func JavaValue(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func Stamp() string { return time.Now().Format("2006-01-02 15:04:05") }

func NormalizeHostLifecycle(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case HostLifecyclePlanned:
		return HostLifecyclePlanned
	case HostLifecycleMaintenance:
		return HostLifecycleMaintenance
	case HostLifecycleRetired:
		return HostLifecycleRetired
	case "", HostLifecycleActive:
		return HostLifecycleActive
	default:
		return ""
	}
}

func IsHostDocRetired(host Doc) bool {
	if host == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(host.Str("lifecycle_status")), HostLifecycleRetired) {
		return true
	}
	return strings.TrimSpace(host.Str("retired_at")) != ""
}

func ComputeHostChannelType(host Doc) string {
	if host == nil {
		return HostChannelNone
	}
	if strings.TrimSpace(host.Str("go_node_id")) != "" {
		return HostChannelAgent
	}
	return HostChannelNone
}

func HostInt64(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	case json.Number:
		n, _ := x.Int64()
		return n
	case string:
		n, _ := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n
	}
	return 0
}
