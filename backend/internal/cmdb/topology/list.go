package topology

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/httpx"
)

const (
	defaultPageLimit = 200
	maxCursorLen     = 2048
	maxQueryRunes    = 200
	cursorKind       = "cmdb_topology"
	cursorVersion    = 1
)

// CMDBTopologyPage 按创建顺序返回当前应用的节点，total 是全部命中数。
type CMDBTopologyPage struct {
	Items      []CMDBTopologyNodeResult `json:"items" label:"业务节点" required:"true"`
	Total      int                      `json:"total" label:"符合条件的节点数" required:"true"`
	NextCursor string                   `json:"nextCursor,omitempty" label:"下一页游标"`
}

// cursor 绑定环境、应用、身份和搜索词，换了任何一个都不能接着翻。
type cursor struct {
	Version int    `json:"v"`
	Kind    string `json:"kind"`
	EnvID   string `json:"env"`
	AppID   string `json:"app"`
	Subject string `json:"sub"`
	Query   string `json:"q,omitempty"`
	Seq     *int64 `json:"seq"`
	ID      string `json:"id"`
}

type pageQuery struct {
	cursor // 上一页的最后一行；第一页的 Seq 是 nil
	limit  int
}

func plainText(s string) bool { return utf8.ValidString(s) && !strings.ContainsRune(s, 0) }

// queryValues 取需要的查询参数。标准解析会悄悄丢掉转义写错的参数，这里记成错误。
func queryValues(raw string, names ...string) (values map[string]string, bad map[string]bool) {
	values, bad = map[string]string{}, map[string]bool{}
	for part := range strings.SplitSeq(raw, "&") {
		rawKey, rawValue, _ := strings.Cut(part, "=")
		key, err := url.QueryUnescape(rawKey)
		if err != nil {
			continue
		}
		for _, name := range names {
			if key != name {
				continue
			}
			value, err := url.QueryUnescape(rawValue)
			if err != nil || !plainText(value) {
				bad[name] = true
			} else if _, seen := values[name]; !seen {
				values[name] = strings.TrimSpace(value)
			}
		}
	}
	return values, bad
}

func parsePage(s catalog.Scope, raw string) (pageQuery, *httpx.FieldErrors) {
	var fields httpx.FieldErrors
	values, bad := queryValues(raw, "q", "limit", "cursor")
	q := pageQuery{limit: defaultPageLimit, cursor: cursor{
		Version: cursorVersion, Kind: cursorKind, EnvID: s.Env, AppID: s.App,
		Subject: strings.TrimSpace(s.Actor.SubjectType) + ":" + strings.TrimSpace(s.Actor.ID), Query: values["q"],
	}}
	if bad["q"] {
		fields.Add("q", "查询关键词包含无效字符")
	} else if utf8.RuneCountInString(q.Query) > maxQueryRunes {
		fields.Add("q", "查询关键词不能超过 200 字")
	}
	if text := values["limit"]; bad["limit"] || text != "" {
		n, err := strconv.Atoi(text)
		if bad["limit"] || err != nil || n < 1 || n > httpx.MaxPageSize {
			fields.Add("limit", fmt.Sprintf("单页条数须为 1 至 %d 的整数", httpx.MaxPageSize))
		} else {
			q.limit = n
		}
	}
	if text := values["cursor"]; bad["cursor"] || text != "" {
		if !q.resume(text) || bad["cursor"] {
			fields.Add("cursor", "分页游标无效或已与当前环境、身份或筛选条件不匹配")
		}
	}
	if fields.Any() {
		return pageQuery{}, &fields
	}
	return q, nil
}

func (q *pageQuery) resume(text string) bool {
	var last cursor
	if len(text) > maxCursorLen || httpx.DecodeCursor(text, &last) != nil {
		return false
	}
	if last.Seq == nil || *last.Seq < 0 || strings.TrimSpace(last.ID) == "" || !plainText(last.ID) {
		return false
	}
	seq, id := last.Seq, last.ID
	last.Seq, last.ID = nil, ""
	if last != q.cursor {
		return false
	}
	q.Seq, q.ID = seq, id
	return true
}

func (q pageQuery) run(ctx context.Context, db *sql.DB) (CMDBTopologyPage, error) {
	out := CMDBTopologyPage{Items: []CMDBTopologyNodeResult{}}
	args := []any{q.AppID}
	where := "app_id=$1"
	if q.Query != "" {
		args = append(args, q.Query)
		where += ` AND (strpos(lower(id),lower($2))>0 OR strpos(lower(name),lower($2))>0
 OR strpos(lower(level),lower($2))>0 OR strpos(lower(description),lower($2))>0)`
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM cmdb_topology_nodes WHERE `+where, args...).Scan(&out.Total); err != nil {
		return out, err
	}
	if q.Seq != nil {
		where += fmt.Sprintf(" AND (seq,id)>($%d,$%d)", len(args)+1, len(args)+2)
		args = append(args, *q.Seq, q.ID)
	}
	args = append(args, q.limit+1)
	rows, err := db.QueryContext(ctx, `SELECT seq,id,coalesce(parent_id,''),name,level,description,updated_by,updated_at
 FROM cmdb_topology_nodes WHERE `+where+` ORDER BY seq,id LIMIT $`+strconv.Itoa(len(args)), args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(out.Items) == q.limit {
			out.NextCursor = httpx.EncodeCursor(q.cursor)
			break
		}
		var node CMDBTopologyNodeResult
		var seq int64
		var at time.Time
		if err := rows.Scan(&seq, &node.ID, &node.ParentID, &node.Name, &node.Level, &node.Description, &node.UpdatedBy, &at); err != nil {
			return out, err
		}
		node.AppID, node.UpdatedAt = q.AppID, at.UTC().Format(time.RFC3339)
		out.Items = append(out.Items, node)
		q.Seq, q.ID = &seq, node.ID
	}
	return out, rows.Err()
}

func (a API) list(w http.ResponseWriter, r *http.Request) {
	scope, ok := a.Read(w, r)
	if !ok {
		return
	}
	query, invalid := parsePage(scope, r.URL.RawQuery)
	if invalid != nil {
		httpx.FailFields(w, invalid.List())
		return
	}
	out, err := query.run(r.Context(), scope.DB)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}
