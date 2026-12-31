package gateway

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/iam/token"
	"hiops/internal/store"
)

// A continuation follows the same order as the first page.
// Total describes that first read. Newer calls are visible after a refresh.
type callCursor struct {
	At    time.Time `json:"at"`
	ID    string    `json:"id"`
	Total int       `json:"total"`
	Scope string    `json:"scope"`
	// 按耗时排时，上一页最后一条的耗时。还没结束的没有
	Elapsed *int64 `json:"elapsed,omitempty"`
}

// callOrder 是调用记录的一种顺序。各列同一个方向，才能接着上一页最后一条往下翻。
type callOrder struct {
	// rank 排在时间前面，%s 是耗时；空的只按时间排
	rank, direction, compare string
}

var callOrders = map[string]callOrder{
	"":           {"", "DESC", "<"},
	"-createdAt": {"", "DESC", "<"},
	"createdAt":  {"", "ASC", ">"},
	"-duration":  {"coalesce(%s,-1)", "DESC", "<"},
	"duration":   {"coalesce(%s,9223372036854775807)", "ASC", ">"},
}

func (o callOrder) by() string {
	order := " ORDER BY "
	if o.rank != "" {
		order += fmt.Sprintf(o.rank, "c.elapsed_ms") + " " + o.direction + ","
	}
	return order + "c.created_at " + o.direction + ",c.id " + o.direction
}

// after 是接着上一页往下读的条件，参数从第 n 个开始编号。
func (o callOrder) after(n int, last callCursor) (string, []any) {
	if o.rank == "" {
		return fmt.Sprintf(" AND (c.created_at,c.id)%s($%d,$%d)", o.compare, n, n+1), []any{last.At, last.ID}
	}
	return fmt.Sprintf(" AND (%s,c.created_at,c.id)%s(%s,$%d,$%d)", fmt.Sprintf(o.rank, "c.elapsed_ms"), o.compare,
		fmt.Sprintf(o.rank, fmt.Sprintf("$%d::bigint", n)), n+1, n+2), []any{last.Elapsed, last.At, last.ID}
}

// Bind to the effective filters without exposing caller search text. Each
// request still goes through the route permission and environment checks.
func (c callCursor) encode(project string, actor httpx.Actor, where string, args []any) string {
	c.Scope = ""
	raw, _ := json.Marshal([]any{"gateway/calls", project, actor.SubjectType, actor.ID, where, args, c})
	c.Scope = store.TokenDigest(string(raw))
	return httpx.EncodeCursor(c)
}

func (c *UnifiedCallView) sanitizePath() {
	if c.RequestPath == "" {
		return
	}
	u, err := url.Parse(c.RequestPath)
	c.RequestPath = ""
	if err != nil || !strings.HasPrefix(u.Path, "/") || strings.ContainsAny(u.Path, "?#\r\n") {
		return
	}
	lower := strings.ToLower(u.Path)
	if strings.Contains(lower, token.PATTokenPrefix) || httpx.RedactSensitiveText(u.Path) != u.Path {
		return
	}
	c.RequestPath = u.EscapedPath()
}
