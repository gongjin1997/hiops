package catalog

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"hiops/internal/httpx"
)

const (
	// DefaultTopologyPageLimit keeps legacy callers without ?limit= receiving
	// the full 200-item first page while enabling cursor paging past 200 rows.
	DefaultTopologyPageLimit = 200
	maxTopologyCursorLen     = 2048
	maxTopologyQueryRunes    = 200
	topologyCursorKind       = "cmdb_topology"
	topologyCursorVersion    = 1
)

// TopologyPageQuery configures a read-only G03 cursor-paginated query over
// cmdb_topology_nodes scoped to one environment/application and subject.
type TopologyPageQuery struct {
	EnvID   string
	AppID   string
	Subject string
	Query   string
	Limit   int
	Cursor  string
}

// TopologyPageResponse is backwards-compatible with the legacy
// {"items": [...], "total": N} list payload and adds G03 nextCursor paging
// plus the true full total across all pages.
type TopologyPageResponse struct {
	Items      []map[string]any `json:"items"`
	Total      int              `json:"total"`
	NextCursor string           `json:"nextCursor,omitempty"`
}

type topologyPageCursor struct {
	Version int    `json:"v"`
	Kind    string `json:"kind"`
	EnvID   string `json:"env"`
	AppID   string `json:"app"`
	Subject string `json:"sub"`
	Query   string `json:"q,omitempty"`
	Seq     *int64 `json:"seq"`
	ID      string `json:"id"`
}

func topologyCursorSubject(actor httpx.Actor) string {
	return strings.TrimSpace(actor.SubjectType) + ":" + strings.TrimSpace(actor.ID)
}

func isValidTopologyPGText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

func escapeTopologyLikeLiteral(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(strings.ToLower(s)) + "%"
}

// topologyVisibleScopeSQL enforces unified ownership visibility across list,
// total count, and parent EXISTS checks:
//   - preserves legacy empty/null ownership and 'cmdb_system' system nodes;
//   - rejects abnormal non-string/non-null JSON types on appid, appId, envId,
//     environmentId, or projectId;
//   - rejects explicit foreign environments on appid, appId, envId,
//     environmentId, or projectId;
//   - rejects mutually conflicting non-empty appid and appId values.
func topologyEnvLabelScopeSQL(p, key string) string {
	val := `(CASE WHEN jsonb_typeof(` + p + `->'` + key + `') = 'string' THEN btrim(` + p + `->>'` + key + `') ELSE '' END)`
	return `(((NOT (` + p + ` ? '` + key + `')) OR jsonb_typeof(` + p + `->'` + key + `') IN ('string', 'null')) AND ` + val + ` IN ('', $2))`
}

func topologyVisibleScopeSQL(alias string) string {
	p := alias + ".payload"
	lowerVal := `(CASE WHEN jsonb_typeof(` + p + `->'appid') = 'string' THEN btrim(` + p + `->>'appid') ELSE '' END)`
	camelVal := `(CASE WHEN jsonb_typeof(` + p + `->'appId') = 'string' THEN btrim(` + p + `->>'appId') ELSE '' END)`
	return `(` +
		`((NOT (` + p + ` ? 'appid')) OR jsonb_typeof(` + p + `->'appid') IN ('string', 'null'))` +
		` AND ((NOT (` + p + ` ? 'appId')) OR jsonb_typeof(` + p + `->'appId') IN ('string', 'null'))` +
		` AND ` + lowerVal + ` IN ('', 'cmdb_system', $1)` +
		` AND ` + camelVal + ` IN ('', 'cmdb_system', $1)` +
		` AND (` + lowerVal + ` = '' OR ` + camelVal + ` = '' OR ` + lowerVal + ` = ` + camelVal + `)` +
		` AND ` + topologyEnvLabelScopeSQL(p, "envId") +
		` AND ` + topologyEnvLabelScopeSQL(p, "environmentId") +
		` AND ` + topologyEnvLabelScopeSQL(p, "projectId") +
		`)`
}

func decodeTopologyCursor(raw string, wantEnv, wantApp, wantSub, wantQ string) (topologyPageCursor, bool) {
	if !isValidTopologyPGText(raw) {
		return topologyPageCursor{}, false
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxTopologyCursorLen {
		return topologyPageCursor{}, false
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(data) == 0 {
		return topologyPageCursor{}, false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var cur topologyPageCursor
	if err := dec.Decode(&cur); err != nil {
		return topologyPageCursor{}, false
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return topologyPageCursor{}, false
	}
	if cur.Version != topologyCursorVersion ||
		cur.Kind != topologyCursorKind ||
		cur.EnvID != wantEnv ||
		cur.AppID != wantApp ||
		cur.Subject != wantSub ||
		cur.Query != wantQ ||
		cur.Seq == nil ||
		*cur.Seq < 0 ||
		strings.TrimSpace(cur.ID) == "" ||
		!isValidTopologyPGText(cur.ID) ||
		!isValidTopologyPGText(cur.EnvID) ||
		!isValidTopologyPGText(cur.AppID) ||
		!isValidTopologyPGText(cur.Subject) ||
		!isValidTopologyPGText(cur.Query) {
		return topologyPageCursor{}, false
	}
	return cur, true
}

type topologyRawQuery struct {
	q         string
	limit     string
	cursor    string
	badQ      bool
	badLimit  bool
	badCursor bool
}

func parseTopologyRawQuery(rawQuery string) topologyRawQuery {
	var out topologyRawQuery
	var seenQ, seenLimit, seenCursor bool
	for rawQuery != "" {
		part := rawQuery
		if i := strings.IndexByte(part, '&'); i >= 0 {
			part, rawQuery = part[:i], part[i+1:]
		} else {
			rawQuery = ""
		}
		if part == "" {
			continue
		}
		rawKey, rawVal, _ := strings.Cut(part, "=")
		key, err := url.QueryUnescape(rawKey)
		if err != nil {
			continue
		}
		switch key {
		case "q", "limit", "cursor":
		default:
			continue
		}
		val, err := url.QueryUnescape(rawVal)
		if err != nil {
			switch key {
			case "q":
				out.badQ = true
			case "limit":
				out.badLimit = true
			case "cursor":
				out.badCursor = true
			}
			continue
		}
		switch key {
		case "q":
			if !isValidTopologyPGText(val) {
				out.badQ = true
			}
			if !seenQ {
				out.q = val
				seenQ = true
			}
		case "limit":
			if !isValidTopologyPGText(val) {
				out.badLimit = true
			}
			if !seenLimit {
				out.limit = val
				seenLimit = true
			}
		case "cursor":
			if !isValidTopologyPGText(val) {
				out.badCursor = true
			}
			if !seenCursor {
				out.cursor = val
				seenCursor = true
			}
		}
	}
	return out
}

func validateTopologyPageQuery(req *TopologyPageQuery, rawLimit string, hasRawLimit bool, badQ, badLimit, badCursor bool) (topologyPageCursor, bool, *httpx.FieldErrors) {
	var fe httpx.FieldErrors

	if !isValidTopologyPGText(req.EnvID) {
		fe.Add("envId", "环境标识包含无效字符")
	} else {
		req.EnvID = strings.TrimSpace(req.EnvID)
	}
	if !isValidTopologyPGText(req.AppID) {
		fe.Add("appId", "应用标识包含无效字符")
	} else {
		req.AppID = strings.TrimSpace(req.AppID)
	}
	if !isValidTopologyPGText(req.Subject) {
		fe.Add("subject", "调用主体标识包含无效字符")
	} else {
		req.Subject = strings.TrimSpace(req.Subject)
	}

	if badQ || !isValidTopologyPGText(req.Query) {
		fe.Add("q", "查询关键词包含无效字符")
	} else {
		req.Query = strings.TrimSpace(req.Query)
		if utf8.RuneCountInString(req.Query) > maxTopologyQueryRunes {
			fe.Add("q", "查询关键词不能超过 200 字")
		}
	}

	if badLimit {
		fe.Add("limit", "单页条数须为 1 至 "+strconv.Itoa(httpx.MaxPageSize)+" 的整数")
	} else if hasRawLimit {
		if !isValidTopologyPGText(rawLimit) {
			fe.Add("limit", "单页条数须为 1 至 "+strconv.Itoa(httpx.MaxPageSize)+" 的整数")
		} else {
			v, err := strconv.Atoi(rawLimit)
			if err != nil || v < 1 || v > httpx.MaxPageSize {
				fe.Add("limit", "单页条数须为 1 至 "+strconv.Itoa(httpx.MaxPageSize)+" 的整数")
			} else {
				req.Limit = v
			}
		}
	} else {
		if req.Limit == 0 {
			req.Limit = DefaultTopologyPageLimit
		} else if req.Limit < 1 || req.Limit > httpx.MaxPageSize {
			fe.Add("limit", "单页条数须为 1 至 "+strconv.Itoa(httpx.MaxPageSize)+" 的整数")
		}
	}

	var cur topologyPageCursor
	hasCursor := false
	if badCursor {
		fe.Add("cursor", "分页游标无效或已与当前环境、身份或筛选条件不匹配")
	} else if !isValidTopologyPGText(req.Cursor) {
		fe.Add("cursor", "分页游标无效或已与当前环境、身份或筛选条件不匹配")
	} else {
		req.Cursor = strings.TrimSpace(req.Cursor)
		hasCursor = req.Cursor != ""
		if hasCursor {
			decoded, ok := decodeTopologyCursor(req.Cursor, req.EnvID, req.AppID, req.Subject, req.Query)
			if !ok {
				fe.Add("cursor", "分页游标无效或已与当前环境、身份或筛选条件不匹配")
			} else {
				cur = decoded
			}
		}
	}

	if fe.Any() {
		return topologyPageCursor{}, false, &fe
	}
	return cur, hasCursor, nil
}

// QueryTopologyPage executes a deterministic, keyset-paginated read over
// cmdb_topology_nodes in envDB.
//
// It preserves legacy normalized fields via normalizeTopologyReadDoc, applies
// unified ownership filtering across list, count, and parent EXISTS checks,
// computes the true full total across pages, guarantees zero duplicate/missing
// rows via ORDER BY seq ASC, id ASC, and marks true orphan nodes against the
// full visible environment set without false positives across pages.
func QueryTopologyPage(ctx context.Context, envDB *sql.DB, req TopologyPageQuery) (TopologyPageResponse, error) {
	cur, hasCursor, fe := validateTopologyPageQuery(&req, "", false, false, false, false)
	if fe != nil {
		return TopologyPageResponse{}, fe
	}
	return queryTopologyPageValidated(ctx, envDB, req, cur, hasCursor)
}

func queryTopologyPageValidated(ctx context.Context, envDB *sql.DB, req TopologyPageQuery, cur topologyPageCursor, hasCursor bool) (TopologyPageResponse, error) {
	if envDB == nil || !TableExistsIn(ctx, envDB, "cmdb_topology_nodes") {
		return TopologyPageResponse{Items: []map[string]any{}, Total: 0}, nil
	}

	visibleCond := topologyVisibleScopeSQL("t")
	parentVisibleCond := topologyVisibleScopeSQL("p")
	const parentExpr = `COALESCE(
		NULLIF(CASE WHEN jsonb_typeof(t.payload->'parentId')='string' THEN btrim(t.payload->>'parentId') ELSE '' END, ''),
		NULLIF(CASE WHEN jsonb_typeof(t.payload->'parent_id')='string' THEN btrim(t.payload->>'parent_id') ELSE '' END, ''),
		''
	)`

	filterCond := visibleCond
	filterArgs := []any{req.AppID, req.EnvID}
	if req.Query != "" {
		likePat := escapeTopologyLikeLiteral(req.Query)
		filterArgs = append(filterArgs, likePat)
		idx := strconv.Itoa(len(filterArgs))
		filterCond += ` AND (
			LOWER(t.id) LIKE $` + idx + ` ESCAPE '\'
			OR LOWER(COALESCE(t.payload->>'name', '')) LIKE $` + idx + ` ESCAPE '\'
			OR LOWER(COALESCE(t.payload->>'objName', '')) LIKE $` + idx + ` ESCAPE '\'
			OR LOWER(COALESCE(t.payload->>'instName', '')) LIKE $` + idx + ` ESCAPE '\'
			OR LOWER(COALESCE(t.payload->>'obj_name', '')) LIKE $` + idx + ` ESCAPE '\'
			OR LOWER(COALESCE(t.payload->>'inst_name', '')) LIKE $` + idx + ` ESCAPE '\'
			OR LOWER(COALESCE(t.payload->>'objId', '')) LIKE $` + idx + ` ESCAPE '\'
			OR LOWER(COALESCE(t.payload->>'instId', '')) LIKE $` + idx + ` ESCAPE '\'
			OR LOWER(COALESCE(t.payload->>'level', '')) LIKE $` + idx + ` ESCAPE '\'
			OR LOWER(COALESCE(t.payload->>'description', '')) LIKE $` + idx + ` ESCAPE '\'
		)`
	}

	var total int
	if err := envDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM cmdb_topology_nodes t WHERE `+filterCond, filterArgs...).Scan(&total); err != nil {
		return TopologyPageResponse{}, err
	}

	queryArgs := append([]any{}, filterArgs...)
	pageCond := filterCond
	if hasCursor {
		queryArgs = append(queryArgs, *cur.Seq, cur.ID)
		seqIdx := strconv.Itoa(len(queryArgs) - 1)
		idIdx := strconv.Itoa(len(queryArgs))
		pageCond += ` AND (t.seq > $` + seqIdx + ` OR (t.seq = $` + seqIdx + ` AND t.id > $` + idIdx + `))`
	}
	queryArgs = append(queryArgs, req.Limit+1)
	limitIdx := strconv.Itoa(len(queryArgs))

	pageSQL := `SELECT
		t.id,
		t.seq,
		t.payload,
		` + parentExpr + ` AS parent_ref,
		CASE
			WHEN (` + parentExpr + `) = '' THEN true
			WHEN (` + parentExpr + `) = t.id THEN false
			ELSE EXISTS (
				SELECT 1 FROM cmdb_topology_nodes p
				WHERE ` + parentVisibleCond + `
				  AND p.id = (` + parentExpr + `)
			)
		END AS parent_exists
	FROM cmdb_topology_nodes t
	WHERE ` + pageCond + `
	ORDER BY t.seq ASC, t.id ASC
	LIMIT $` + limitIdx

	rows, err := envDB.QueryContext(ctx, pageSQL, queryArgs...)
	if err != nil {
		return TopologyPageResponse{}, err
	}
	defer rows.Close()

	type scannedRow struct {
		id           string
		seq          int64
		doc          map[string]any
		parentRef    string
		parentExists bool
	}
	scanned := make([]scannedRow, 0, req.Limit+1)
	for rows.Next() {
		var r scannedRow
		var raw []byte
		if err := rows.Scan(&r.id, &r.seq, &raw, &r.parentRef, &r.parentExists); err != nil {
			return TopologyPageResponse{}, err
		}
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		r.doc = normalizeTopologyReadDoc(r.id, doc)
		delete(r.doc, "orphan")
		delete(r.doc, "orphanReason")
		if r.parentRef != "" {
			if r.parentRef == r.id {
				r.doc["orphan"] = true
				r.doc["orphanReason"] = "节点不能以自身为父节点"
			} else if !r.parentExists {
				r.doc["orphan"] = true
				r.doc["orphanReason"] = "父节点不存在或不在当前环境"
			}
		}
		scanned = append(scanned, r)
	}
	if err := rows.Err(); err != nil {
		return TopologyPageResponse{}, err
	}

	var nextCursor string
	if len(scanned) > req.Limit {
		scanned = scanned[:req.Limit]
		last := scanned[len(scanned)-1]
		seq := last.seq
		nextCursor = httpx.EncodeCursor(topologyPageCursor{
			Version: topologyCursorVersion,
			Kind:    topologyCursorKind,
			EnvID:   req.EnvID,
			AppID:   req.AppID,
			Subject: req.Subject,
			Query:   req.Query,
			Seq:     &seq,
			ID:      last.id,
		})
	}

	items := make([]map[string]any, 0, len(scanned))
	for _, r := range scanned {
		items = append(items, r.doc)
	}
	return TopologyPageResponse{
		Items:      items,
		Total:      total,
		NextCursor: nextCursor,
	}, nil
}

// HandleListTopologyPaged is the read-only G03 cursor-paginated HTTP handler
// intended for Home to wire into GET /environments/{project}/cmdb/topology
// in api_v1.go without touching any write endpoints or #146.
func (a V1API) HandleListTopologyPaged(w http.ResponseWriter, r *http.Request) {
	actor, ok := a.ProjectAuth(w, r, "viewer")
	if !ok {
		return
	}
	envID := strings.TrimSpace(r.PathValue("project"))
	envDB, appID, err := a.OpenEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	rq := parseTopologyRawQuery(r.URL.RawQuery)
	rawLimit := strings.TrimSpace(rq.limit)
	req := TopologyPageQuery{
		EnvID:   envID,
		AppID:   appID,
		Subject: topologyCursorSubject(actor),
		Query:   rq.q,
		Cursor:  rq.cursor,
	}
	cur, hasCursor, fe := validateTopologyPageQuery(&req, rawLimit, rawLimit != "", rq.badQ, rq.badLimit, rq.badCursor)
	if fe != nil {
		httpx.FailFields(w, fe.List())
		return
	}
	resp, err := queryTopologyPageValidated(r.Context(), envDB, req, cur, hasCursor)
	if err != nil {
		if fieldErrs, isField := httpx.AsFieldErrors(err); isField {
			httpx.FailFields(w, fieldErrs.List())
			return
		}
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}
