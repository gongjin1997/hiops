// Package masterdata provides standalone read-only G03 cursor pagination over
// environment-scoped config_master_data rows without adding files to the
// 15-file-bounded internal/configcenter root directory.
package masterdata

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
	// DefaultPageLimit preserves legacy GET /master-data behavior (up to 200
	// items on page 1 when ?limit= is omitted) while enabling cursor pagination
	// past 200 rows.
	DefaultPageLimit     = 200
	maxCursorLen         = 2048
	maxQueryRunes        = 200
	maxSourceTypeRunes   = 128
	masterDataCursorKind = "config_master_data"
	masterDataCursorVer  = 1
)

// PageQuery configures a read-only G03 cursor-paginated query over
// config_master_data scoped to one environment/application and subject.
type PageQuery struct {
	EnvID      string
	AppID      string
	Subject    string
	SourceType string
	Query      string
	Limit      int
	Cursor     string
}

// PageResponse is backwards-compatible with the legacy {"items":[...],"total":N}
// response while returning the true full total across pages and G03 nextCursor.
type PageResponse struct {
	Items      []map[string]any `json:"items"`
	Total      int              `json:"total"`
	NextCursor string           `json:"nextCursor,omitempty"`
}

type pageCursor struct {
	Version    int    `json:"v"`
	Kind       string `json:"kind"`
	EnvID      string `json:"env"`
	AppID      string `json:"app"`
	Subject    string `json:"sub"`
	SourceType string `json:"sourceType,omitempty"`
	Query      string `json:"q,omitempty"`
	Sequence   *int64 `json:"seq"`
	ID         string `json:"id"`
}

func cursorSubject(actor httpx.Actor) string {
	return strings.TrimSpace(actor.SubjectType) + ":" + strings.TrimSpace(actor.ID)
}

func isValidPGText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsRune(s, 0)
}

func escapeLikeLiteral(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(strings.ToLower(s)) + "%"
}

// visibleScopeSQL enforces unified ownership visibility across list, total
// count, and parent EXISTS checks:
//   - preserves legacy empty/null ownership and 'cmdb_system' system rows;
//   - rejects abnormal non-string/non-null JSON types on appId, appid, envId,
//     environmentId, or projectId;
//   - rejects explicit foreign environments on appId, appid, envId,
//     environmentId, or projectId;
//   - rejects mutually conflicting non-empty appId and appid values.
func envLabelScopeSQL(p, key string) string {
	val := `(CASE WHEN jsonb_typeof(` + p + `->'` + key + `') = 'string' THEN btrim(` + p + `->>'` + key + `') ELSE '' END)`
	return `(((NOT (` + p + ` ? '` + key + `')) OR jsonb_typeof(` + p + `->'` + key + `') IN ('string', 'null')) AND ` + val + ` IN ('', $2))`
}

func visibleScopeSQL(alias string) string {
	p := alias + ".payload"
	lowerVal := `(CASE WHEN jsonb_typeof(` + p + `->'appid') = 'string' THEN btrim(` + p + `->>'appid') ELSE '' END)`
	camelVal := `(CASE WHEN jsonb_typeof(` + p + `->'appId') = 'string' THEN btrim(` + p + `->>'appId') ELSE '' END)`
	return `(` +
		`((NOT (` + p + ` ? 'appid')) OR jsonb_typeof(` + p + `->'appid') IN ('string', 'null'))` +
		` AND ((NOT (` + p + ` ? 'appId')) OR jsonb_typeof(` + p + `->'appId') IN ('string', 'null'))` +
		` AND ` + lowerVal + ` IN ('', 'cmdb_system', $1)` +
		` AND ` + camelVal + ` IN ('', 'cmdb_system', $1)` +
		` AND (` + lowerVal + ` = '' OR ` + camelVal + ` = '' OR ` + lowerVal + ` = ` + camelVal + `)` +
		` AND ` + envLabelScopeSQL(p, "envId") +
		` AND ` + envLabelScopeSQL(p, "environmentId") +
		` AND ` + envLabelScopeSQL(p, "projectId") +
		`)`
}

func decodeCursor(raw string, wantEnv, wantApp, wantSub, wantSourceType, wantQ string) (pageCursor, bool) {
	if !isValidPGText(raw) {
		return pageCursor{}, false
	}
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxCursorLen {
		return pageCursor{}, false
	}
	data, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(data) == 0 {
		return pageCursor{}, false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var cur pageCursor
	if err := dec.Decode(&cur); err != nil {
		return pageCursor{}, false
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return pageCursor{}, false
	}
	if cur.Version != masterDataCursorVer ||
		cur.Kind != masterDataCursorKind ||
		cur.EnvID != wantEnv ||
		cur.AppID != wantApp ||
		cur.Subject != wantSub ||
		cur.SourceType != wantSourceType ||
		cur.Query != wantQ ||
		cur.Sequence == nil ||
		*cur.Sequence < 0 ||
		strings.TrimSpace(cur.ID) == "" ||
		!isValidPGText(cur.ID) ||
		!isValidPGText(cur.EnvID) ||
		!isValidPGText(cur.AppID) ||
		!isValidPGText(cur.Subject) ||
		!isValidPGText(cur.SourceType) ||
		!isValidPGText(cur.Query) {
		return pageCursor{}, false
	}
	return cur, true
}

type rawPageQuery struct {
	sourceType    string
	q             string
	limit         string
	cursor        string
	badSourceType bool
	badQ          bool
	badLimit      bool
	badCursor     bool
}

func parseRawQuery(rawQuery string) rawPageQuery {
	var out rawPageQuery
	var seenType, seenQ, seenLimit, seenCursor bool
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
		case "sourceType", "q", "limit", "cursor":
		default:
			continue
		}
		val, err := url.QueryUnescape(rawVal)
		if err != nil {
			switch key {
			case "sourceType":
				out.badSourceType = true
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
		case "sourceType":
			if !isValidPGText(val) {
				out.badSourceType = true
			}
			if !seenType {
				out.sourceType = val
				seenType = true
			}
		case "q":
			if !isValidPGText(val) {
				out.badQ = true
			}
			if !seenQ {
				out.q = val
				seenQ = true
			}
		case "limit":
			if !isValidPGText(val) {
				out.badLimit = true
			}
			if !seenLimit {
				out.limit = val
				seenLimit = true
			}
		case "cursor":
			if !isValidPGText(val) {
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

func validatePageQuery(req *PageQuery, rawLimit string, hasRawLimit bool, badType, badQ, badLimit, badCursor bool) (pageCursor, bool, *httpx.FieldErrors) {
	var fe httpx.FieldErrors

	if !isValidPGText(req.EnvID) {
		fe.Add("envId", "环境标识包含无效字符")
	} else {
		req.EnvID = strings.TrimSpace(req.EnvID)
	}
	if !isValidPGText(req.AppID) {
		fe.Add("appId", "应用标识包含无效字符")
	} else {
		req.AppID = strings.TrimSpace(req.AppID)
	}
	if !isValidPGText(req.Subject) {
		fe.Add("subject", "调用主体标识包含无效字符")
	} else {
		req.Subject = strings.TrimSpace(req.Subject)
	}

	if badType || !isValidPGText(req.SourceType) {
		fe.Add("sourceType", "基础数据类型包含无效字符")
	} else {
		req.SourceType = strings.TrimSpace(req.SourceType)
		if utf8.RuneCountInString(req.SourceType) > maxSourceTypeRunes {
			fe.Add("sourceType", "基础数据类型长度无效")
		}
	}

	if badQ || !isValidPGText(req.Query) {
		fe.Add("q", "查询关键词包含无效字符")
	} else {
		req.Query = strings.TrimSpace(req.Query)
		if utf8.RuneCountInString(req.Query) > maxQueryRunes {
			fe.Add("q", "查询关键词不能超过 200 字")
		}
	}

	if badLimit {
		fe.Add("limit", "单页条数须为 1 至 "+strconv.Itoa(httpx.MaxPageSize)+" 的整数")
	} else if hasRawLimit {
		if !isValidPGText(rawLimit) {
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
			req.Limit = DefaultPageLimit
		} else if req.Limit < 1 || req.Limit > httpx.MaxPageSize {
			fe.Add("limit", "单页条数须为 1 至 "+strconv.Itoa(httpx.MaxPageSize)+" 的整数")
		}
	}

	var cur pageCursor
	hasCursor := false
	if badCursor {
		fe.Add("cursor", "分页游标无效或已与当前环境、身份或筛选条件不匹配")
	} else if !isValidPGText(req.Cursor) {
		fe.Add("cursor", "分页游标无效或已与当前环境、身份或筛选条件不匹配")
	} else {
		req.Cursor = strings.TrimSpace(req.Cursor)
		hasCursor = req.Cursor != ""
		if hasCursor {
			decoded, ok := decodeCursor(req.Cursor, req.EnvID, req.AppID, req.Subject, req.SourceType, req.Query)
			if !ok {
				fe.Add("cursor", "分页游标无效或已与当前环境、身份或筛选条件不匹配")
			} else {
				cur = decoded
			}
		}
	}

	if fe.Any() {
		return pageCursor{}, false, &fe
	}
	return cur, hasCursor, nil
}

func tableExists(ctx context.Context, db *sql.DB) bool {
	if db == nil {
		return false
	}
	var ok bool
	if err := db.QueryRowContext(ctx, `SELECT to_regclass('config_master_data') IS NOT NULL`).Scan(&ok); err != nil {
		return false
	}
	return ok
}

func isRootParentSentinel(parent string) bool {
	if parent == "" || parent == "0" {
		return true
	}
	return strings.EqualFold(parent, "default")
}

// QueryPageForTest executes a deterministic, keyset-paginated read over
// config_master_data ordered by sequence ASC, id ASC.
//
// It applies unified ownership filtering across list, count, and parent EXISTS
// checks, preserves legacy payload fields (including sourceId, sourceParentId,
// parentId, sourceObj, sourceGrandId), keeps legacy root sentinels ("",
// "default", "0") non-orphan, and marks true orphan nodes against the full
// visible environment set without false positives across pages or filters.
func QueryPageForTest(ctx context.Context, envDB *sql.DB, req PageQuery) (PageResponse, error) {
	cur, hasCursor, fe := validatePageQuery(&req, "", false, false, false, false, false)
	if fe != nil {
		return PageResponse{}, fe
	}
	return queryPageValidated(ctx, envDB, req, cur, hasCursor)
}

func queryPageValidated(ctx context.Context, envDB *sql.DB, req PageQuery, cur pageCursor, hasCursor bool) (PageResponse, error) {
	if !tableExists(ctx, envDB) {
		return PageResponse{Items: []map[string]any{}, Total: 0}, nil
	}

	visibleCond := visibleScopeSQL("m")
	parentVisibleCond := visibleScopeSQL("p")
	const parentExpr = `COALESCE(
		NULLIF(CASE WHEN jsonb_typeof(m.payload->'sourceParentId')='string' THEN btrim(m.payload->>'sourceParentId') ELSE '' END, ''),
		NULLIF(CASE WHEN jsonb_typeof(m.payload->'parentId')='string' THEN btrim(m.payload->>'parentId') ELSE '' END, ''),
		''
	)`
	const sourceIDExpr = `COALESCE(NULLIF(CASE WHEN jsonb_typeof(m.payload->'sourceId')='string' THEN btrim(m.payload->>'sourceId') ELSE '' END, ''), m.id)`

	filterCond := visibleCond
	filterArgs := []any{req.AppID, req.EnvID}
	if req.SourceType != "" {
		filterArgs = append(filterArgs, req.SourceType)
		idx := strconv.Itoa(len(filterArgs))
		filterCond += ` AND (CASE WHEN jsonb_typeof(m.payload->'sourceType')='string' THEN m.payload->>'sourceType' ELSE '' END) = $` + idx
	}
	if req.Query != "" {
		likePat := escapeLikeLiteral(req.Query)
		filterArgs = append(filterArgs, likePat)
		idx := strconv.Itoa(len(filterArgs))
		filterCond += ` AND (
			LOWER(m.id) LIKE $` + idx + ` ESCAPE '\'
			OR LOWER(COALESCE(m.payload->>'sourceId', '')) LIKE $` + idx + ` ESCAPE '\'
			OR LOWER(COALESCE(m.payload->>'sourceName', '')) LIKE $` + idx + ` ESCAPE '\'
			OR LOWER(COALESCE(m.payload->>'code', '')) LIKE $` + idx + ` ESCAPE '\'
			OR LOWER(CASE WHEN jsonb_typeof(m.payload->'sourceObj')='object' THEN COALESCE(m.payload->'sourceObj'->>'data', '') ELSE '' END) LIKE $` + idx + ` ESCAPE '\'
			OR LOWER(COALESCE(m.payload->>'description', '')) LIKE $` + idx + ` ESCAPE '\'
		)`
	}

	var total int
	if err := envDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM config_master_data m WHERE `+filterCond, filterArgs...).Scan(&total); err != nil {
		return PageResponse{}, err
	}

	queryArgs := append([]any{}, filterArgs...)
	pageCond := filterCond
	if hasCursor {
		queryArgs = append(queryArgs, *cur.Sequence, cur.ID)
		seqIdx := strconv.Itoa(len(queryArgs) - 1)
		idIdx := strconv.Itoa(len(queryArgs))
		pageCond += ` AND (m.sequence > $` + seqIdx + ` OR (m.sequence = $` + seqIdx + ` AND m.id > $` + idIdx + `))`
	}
	queryArgs = append(queryArgs, req.Limit+1)
	limitIdx := strconv.Itoa(len(queryArgs))

	pageSQL := `SELECT
		m.id,
		m.sequence,
		m.payload,
		` + sourceIDExpr + ` AS source_id,
		` + parentExpr + ` AS parent_ref,
		CASE
			WHEN (` + parentExpr + `) = '' OR LOWER(` + parentExpr + `) = 'default' OR (` + parentExpr + `) = '0' THEN true
			WHEN (` + parentExpr + `) = m.id OR (` + parentExpr + `) = (` + sourceIDExpr + `) THEN false
			ELSE EXISTS (
				SELECT 1 FROM config_master_data p
				WHERE ` + parentVisibleCond + `
				  AND (
				    p.id = (` + parentExpr + `)
				    OR (jsonb_typeof(p.payload->'sourceId')='string' AND btrim(p.payload->>'sourceId') = (` + parentExpr + `))
				  )
			)
		END AS parent_exists
	FROM config_master_data m
	WHERE ` + pageCond + `
	ORDER BY m.sequence ASC, m.id ASC
	LIMIT $` + limitIdx

	rows, err := envDB.QueryContext(ctx, pageSQL, queryArgs...)
	if err != nil {
		return PageResponse{}, err
	}
	defer rows.Close()

	type scannedRow struct {
		id           string
		seq          int64
		doc          map[string]any
		sourceID     string
		parentRef    string
		parentExists bool
	}
	scanned := make([]scannedRow, 0, req.Limit+1)
	for rows.Next() {
		var r scannedRow
		var raw []byte
		if err := rows.Scan(&r.id, &r.seq, &raw, &r.sourceID, &r.parentRef, &r.parentExists); err != nil {
			return PageResponse{}, err
		}
		var doc map[string]any
		_ = json.Unmarshal(raw, &doc)
		if doc == nil {
			doc = map[string]any{}
		}
		doc["id"] = r.id
		delete(doc, "orphan")
		delete(doc, "orphanReason")
		if !isRootParentSentinel(r.parentRef) {
			if r.parentRef == r.id || (r.sourceID != "" && r.parentRef == r.sourceID) {
				doc["orphan"] = true
				doc["orphanReason"] = "节点不能以自身为父节点"
			} else if !r.parentExists {
				doc["orphan"] = true
				doc["orphanReason"] = "父节点不存在或不在当前环境"
			}
		}
		r.doc = doc
		scanned = append(scanned, r)
	}
	if err := rows.Err(); err != nil {
		return PageResponse{}, err
	}

	var nextCursor string
	if len(scanned) > req.Limit {
		scanned = scanned[:req.Limit]
		last := scanned[len(scanned)-1]
		seq := last.seq
		nextCursor = httpx.EncodeCursor(pageCursor{
			Version:    masterDataCursorVer,
			Kind:       masterDataCursorKind,
			EnvID:      req.EnvID,
			AppID:      req.AppID,
			Subject:    req.Subject,
			SourceType: req.SourceType,
			Query:      req.Query,
			Sequence:   &seq,
			ID:         last.id,
		})
	}

	items := make([]map[string]any, 0, len(scanned))
	lookupKeys := make([]nodeLookupKey, 0, len(scanned))
	for i, r := range scanned {
		idKeys, matchVals := extractNodeKeys(r.id, r.doc)
		lookupKeys = append(lookupKeys, nodeLookupKey{
			Idx:       i,
			ID:        r.id,
			IDKeys:    idKeys,
			MatchVals: matchVals,
		})
		items = append(items, r.doc)
	}
	refCounts, err := batchCountReferences(ctx, envDB, nil, req.EnvID, req.AppID, lookupKeys)
	if err != nil {
		return PageResponse{}, err
	}
	for i, c := range refCounts {
		items[i]["childCount"] = c.Children
		items[i]["hostCount"] = c.Hosts
		items[i]["ruleCount"] = c.Rules
		items[i]["referenceCount"] = c.TotalRefs()
	}
	return PageResponse{
		Items:      items,
		Total:      total,
		NextCursor: nextCursor,
	}, nil
}

// ServePaged is the read-only G03 cursor-paginated HTTP handler intended for
// Home to wire into GET /environments/{project}/master-data inside
// internal/configcenter/api_v1.go without touching any write endpoints.
func ServePaged(
	w http.ResponseWriter,
	r *http.Request,
	projectAuth func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool),
	openEnvDB func(context.Context, string) (*sql.DB, string, error),
) {
	actor, ok := projectAuth(w, r, "viewer")
	if !ok {
		return
	}
	envID := strings.TrimSpace(r.PathValue("project"))
	envDB, appID, err := openEnvDB(r.Context(), envID)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	rq := parseRawQuery(r.URL.RawQuery)
	rawLimit := strings.TrimSpace(rq.limit)
	req := PageQuery{
		EnvID:      envID,
		AppID:      appID,
		Subject:    cursorSubject(actor),
		SourceType: rq.sourceType,
		Query:      rq.q,
		Cursor:     rq.cursor,
	}
	cur, hasCursor, fe := validatePageQuery(&req, rawLimit, rawLimit != "", rq.badSourceType, rq.badQ, rq.badLimit, rq.badCursor)
	if fe != nil {
		httpx.FailFields(w, fe.List())
		return
	}
	resp, err := queryPageValidated(r.Context(), envDB, req, cur, hasCursor)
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
