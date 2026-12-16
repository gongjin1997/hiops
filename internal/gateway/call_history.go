package gateway

import (
	"encoding/json"
	"net/url"
	"regexp"
	"strings"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/iam/token"
	"hiops/internal/store"
)

// A continuation follows the same (created_at, id) order as the first page.
// Total describes that first read. Newer calls are visible after a refresh.
type callCursor struct {
	At    time.Time `json:"at"`
	ID    string    `json:"id"`
	Total int       `json:"total"`
	Scope string    `json:"scope"`
}

// Bind to the effective filters without exposing caller search text. Each
// request still goes through the route permission and environment checks.
func (c callCursor) encode(project string, actor httpx.Actor, where string, args []any) string {
	c.Scope = ""
	raw, _ := json.Marshal([]any{"gateway/calls", project, actor.SubjectType, actor.ID, where, args, c})
	c.Scope = store.TokenDigest(string(raw))
	return httpx.EncodeCursor(c)
}

var httpCallSummary = regexp.MustCompile(`^HTTP [1-5][0-9]{2}$`)

// Migrated previews can contain full URLs and free-form response bodies.
// Only expose a path and the same HTTP summary produced by both dispatchers.
func (c *UnifiedCallView) sanitizeSummary() {
	if c.ResponseInfo != nil && *c.ResponseInfo != "" && !httpCallSummary.MatchString(*c.ResponseInfo) {
		*c.ResponseInfo = "******"
	}
	if c.RequestPath == "" {
		return
	}
	u, err := url.Parse(c.RequestPath)
	c.RequestPath = ""
	if err != nil || !strings.HasPrefix(u.Path, "/") || strings.ContainsAny(u.Path, "?#\r\n") {
		return
	}
	lower := strings.ToLower(u.Path)
	if strings.Contains(lower, token.PATTokenPrefix) || strings.Contains(lower, token.ServiceAccountTokenPrefix) || httpx.RedactSensitiveText(u.Path) != u.Path {
		return
	}
	c.RequestPath = u.EscapedPath()
}
