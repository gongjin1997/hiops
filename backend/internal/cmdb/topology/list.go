package topology

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"hiops/internal/cmdb/catalog"
	"hiops/internal/envapi"
	"hiops/internal/httpx"
)

const (
	// 不带 limit 的旧调用方一直拿到 200 个，保持不变。
	defaultPageLimit = 200
	maxCursorLen     = 2048
	maxQueryRunes    = 200
	cursorKind       = "cmdb_topology"
	cursorVersion    = 1
)

// page 是拓扑节点的一页。total 是符合条件的总数，不是这一页的条数。
type page struct {
	Items      []map[string]any `json:"items"`
	Total      int              `json:"total"`
	NextCursor string           `json:"nextCursor,omitempty"`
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

func parsePage(s envapi.Scope, raw string) (pageQuery, *httpx.FieldErrors) {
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

// textValue 取一个字符串字段，类型不对当作空。
func textValue(payload, key string) string {
	return `(CASE WHEN jsonb_typeof(` + payload + `->'` + key + `')='string' THEN btrim(` + payload + `->>'` + key + `') ELSE '' END)`
}

// visible 是“这个环境看得到这个节点”的条件，列表、总数和找父节点用的是同一条：
// 没写归属的旧节点和系统节点看得到；归属写成了别的类型、写了别的环境，或者两处互相
// 矛盾的看不到。$1 是应用，$2 是环境。
func visible(alias string) string {
	p := alias + ".payload"
	scalar := func(key string) string {
		return `COALESCE(jsonb_typeof(` + p + `->'` + key + `'),'null') IN ('string','null')`
	}
	app, legacyApp := textValue(p, "appid"), textValue(p, "appId")
	conditions := []string{
		scalar("appid"), scalar("appId"),
		app + ` IN ('','cmdb_system',$1)`, legacyApp + ` IN ('','cmdb_system',$1)`,
		`(` + app + `='' OR ` + legacyApp + `='' OR ` + app + `=` + legacyApp + `)`,
	}
	for _, key := range []string{"envId", "environmentId", "projectId"} {
		conditions = append(conditions, scalar(key), textValue(p, key)+` IN ('',$2)`)
	}
	return `(` + strings.Join(conditions, " AND ") + `)`
}

var searchable = []string{"name", "objName", "instName", "obj_name", "inst_name", "objId", "instId", "level", "description"}

func (q pageQuery) run(ctx context.Context, db *sql.DB) (page, error) {
	out := page{Items: []map[string]any{}}
	args := []any{q.AppID, q.EnvID}
	param := func(value any) string {
		args = append(args, value)
		return "$" + strconv.Itoa(len(args))
	}
	where := visible("t")
	if q.Query != "" {
		pattern := "%" + strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(q.Query)) + "%"
		like := ` LIKE ` + param(pattern) + ` ESCAPE '\'`
		match := []string{`lower(t.id)` + like}
		for _, key := range searchable {
			match = append(match, `lower(COALESCE(t.payload->>'`+key+`',''))`+like)
		}
		where += ` AND (` + strings.Join(match, " OR ") + `)`
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM cmdb_topology_nodes t WHERE `+where, args...).Scan(&out.Total); err != nil {
		return out, err
	}
	if q.Seq != nil {
		where += ` AND (t.seq,t.id) > (` + param(*q.Seq) + `,` + param(q.ID) + `)`
	}
	// 找不到父节点的照样返回，标成 orphan 并写明原因，由页面放到根下面。
	parent := `COALESCE(NULLIF(` + textValue("t.payload", "parentId") + `,''),` + textValue("t.payload", "parent_id") + `)`
	// editable 告诉页面这个节点能不能改，页面不用自己推断归属。
	rows, err := db.QueryContext(ctx, `SELECT id,seq,payload,editable,parent,parent='' OR parent<>id AND EXISTS(
  SELECT 1 FROM cmdb_topology_nodes p WHERE `+visible("p")+` AND p.id=n.parent)
 FROM (SELECT t.id,t.seq,t.payload,coalesce(`+standalone+`,false) AS editable,`+parent+` AS parent FROM cmdb_topology_nodes t WHERE `+where+`
  ORDER BY t.seq,t.id LIMIT `+param(q.limit+1)+`) n ORDER BY seq,id`, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, parent string
		var seq int64
		var raw []byte
		var editable, parentFound bool
		if err := rows.Scan(&id, &seq, &raw, &editable, &parent, &parentFound); err != nil {
			return out, err
		}
		if len(out.Items) == q.limit {
			out.NextCursor = httpx.EncodeCursor(q.cursor)
			break
		}
		node := readNode(id, raw)
		node["editable"] = editable
		if !parentFound {
			node["orphan"], node["orphanReason"] = true, "父节点不存在或不在当前环境"
			if parent == id {
				node["orphanReason"] = "节点不能以自身为父节点"
			}
		}
		out.Items = append(out.Items, node)
		q.Seq, q.ID = &seq, id
	}
	return out, rows.Err()
}

// maxNested 是旧版内嵌子节点最多处理的层数。
const maxNested = 24

func readNode(id string, raw []byte) map[string]any {
	node := map[string]any{}
	// 内容不是对象的坏行也列出来，只是没有名称，方便发现和删除。
	if json.Unmarshal(raw, &node) != nil || node == nil {
		node = map[string]any{}
	}
	delete(node, "orphan")
	delete(node, "orphanReason")
	normalize(node, 0)
	node["id"] = id
	return node
}

// normalize 把旧版的名称和层级写法统一成 name、level，内嵌的子节点也一样。
func normalize(node map[string]any, depth int) {
	node["name"] = catalog.FirstText(node, "name", "objName", "instName", "obj_name", "inst_name", "objId", "instId")
	if catalog.FirstText(node, "level") == "" {
		if level := legacyLevels[catalog.FirstText(node, "objId", "obj_id")]; level != "" {
			node["level"] = level
		}
	}
	children, _ := node["child"].([]any)
	if depth > maxNested {
		return
	}
	for _, entry := range children {
		if child, ok := entry.(map[string]any); ok && child != nil {
			normalize(child, depth+1)
		}
	}
}

var legacyLevels = map[string]string{"m_biz": "business", "m_set": "cluster", "m_module": "module"}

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
