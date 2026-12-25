package catalog

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"hiops/internal/httpx"

	"github.com/lib/pq"
)

const (
	HostKind = "cmdb_host_t"
	// DeletedHostKind 是标记删除的主机（P6-09，决策 D59）：行和内容都留着，
	// 按 HostKind 读主机的地方都看不到它，名称和地址可以再用。
	DeletedHostKind = "cmdb_host_deleted"
	SystemUserKind  = "cmdb_system_user_t"
	SystemUserHost  = "cmdb_system_user_host_t"

	GroupsKind       = groups
	ModelsKind       = models
	ColumnsKind      = columns
	TypesKind        = types
	AssociationsKind = associations
	TopologyKind     = topology
	SystemApp        = systemApp

	HostLifecyclePlanned     = "planned"
	HostLifecycleActive      = "active"
	HostLifecycleMaintenance = "maintenance"
	HostLifecycleRetired     = "retired"

	HostChannelAgent = "agent"
	HostChannelSalt  = "salt"
	HostChannelNone  = "none"

	FieldSourcesKey = fieldSourcesKey

	hostKind       = HostKind
	systemUser     = SystemUserKind
	systemUserHost = SystemUserHost
)

var (
	HostNamePattern = regexp.MustCompile("^[A-Za-z0-9_.-]+$")
)

type (
	Doc       = doc
	Reader    = reader
	Predicate = predicate
)

func isStandardSQLState(code string) bool {
	if len(code) != 5 {
		return false
	}
	for i := 0; i < 5; i++ {
		c := code[i]
		if !((c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z')) {
			return false
		}
	}
	return true
}

func InventoryError(w http.ResponseWriter, e error) {
	var p *pq.Error
	if errors.As(e, &p) {
		switch p.Code {
		case "23505":
			id := httpx.SetRequestID(w.Header(), w.Header())
			if isStandardSQLState(string(p.Code)) {
				log.Printf("request failed id=%s op=cmdb.inventory status=409 (type=%T sqlstate=%s)", id, e, p.Code)
			}
			httpx.Fail(w, 409, "名称、资产标识或独占分配发生冲突")
			return
		case "23503", "23514":
			id := httpx.SetRequestID(w.Header(), w.Header())
			if isStandardSQLState(string(p.Code)) {
				log.Printf("request failed id=%s op=cmdb.inventory status=422 (type=%T sqlstate=%s)", id, e, p.Code)
			}
			httpx.Fail(w, 422, "引用的对象、拓扑树或输入无效")
			return
		}
	}
	httpx.ChangeHTTP(w, e)
}

type rejected struct {
	status  int
	message string
}

func (e rejected) Error() string               { return e.message }
func NewRejected(status int, msg string) error { return rejected{status: status, message: msg} }
func IsBusinessError(err error) bool           { var r rejected; return errors.As(err, &r) }

// BusinessErrorMessage extracts the trusted business rejection message from err
// without forwarding any outer wrapped error context.
func BusinessErrorMessage(err error) (string, bool) {
	var r rejected
	if errors.As(err, &r) {
		return r.message, true
	}
	return "", false
}
func Invalid(msg string) error { return rejected{-1, msg} }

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

func IsHostDocRetired(host doc) bool {
	if host == nil {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(host.Str("lifecycle_status")), HostLifecycleRetired) {
		return true
	}
	return strings.TrimSpace(host.Str("retired_at")) != ""
}

func ComputeHostChannelType(host doc) string {
	if host == nil {
		return HostChannelNone
	}
	if strings.TrimSpace(host.Str("go_node_id")) != "" {
		return HostChannelAgent
	}
	if strings.TrimSpace(host.Str("salt_minion_id")) != "" && HostInt64(host["salt_master_id"]) > 0 {
		return HostChannelSalt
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

// TableExists 查一张表在不在。查不了要报错：把“查不了”当成“没有”，会漏掉在途作业的检查。
func TableExists(ctx context.Context, q reader, name string) (ok bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, name).Scan(&ok)
	return ok, err
}
