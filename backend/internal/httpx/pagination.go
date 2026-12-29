package httpx

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	DefaultPageSize = 20
	MaxPageSize     = 200
)

// PageParams represents normalized offset/page query parameters per 方案 3.4:
// ?q=&filter[field]=&page=&pageSize=
type PageParams struct {
	Query    string
	Filters  map[string]string
	Page     int
	PageSize int
}

// Offset returns the SQL OFFSET corresponding to Page and PageSize.
func (p PageParams) Offset() int {
	if p.Page <= 1 {
		return 0
	}
	return (p.Page - 1) * p.PageSize
}

// CursorParams represents normalized cursor-paginated query parameters per 方案 3.4:
// ?q=&limit=&before=
type CursorParams struct {
	Query  string
	Limit  int
	Before string
}

// ReadPageParams parses and validates standard page/pageSize/q/filter[...] query parameters.
// maxSize is clamped to MaxPageSize (200) if <= 0 or > MaxPageSize.
func ReadPageParams(w http.ResponseWriter, r *http.Request, defaultSize, maxSize int) (PageParams, bool) {
	if defaultSize <= 0 {
		defaultSize = DefaultPageSize
	}
	if maxSize <= 0 || maxSize > MaxPageSize {
		maxSize = MaxPageSize
	}
	if defaultSize > maxSize {
		defaultSize = maxSize
	}
	q := r.URL.Query()
	out := PageParams{
		Query:    strings.TrimSpace(q.Get("q")),
		Page:     1,
		PageSize: defaultSize,
		Filters:  map[string]string{},
	}
	if raw := strings.TrimSpace(q.Get("page")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 || v > 100000 {
			FailCode(w, http.StatusBadRequest, ErrCodeBadRequest, "页码参数无效", map[string]any{"field": "page"})
			return PageParams{}, false
		}
		out.Page = v
	}
	rawSize := strings.TrimSpace(q.Get("pageSize"))
	if rawSize == "" {
		rawSize = strings.TrimSpace(q.Get("limit"))
	}
	if rawSize != "" {
		v, err := strconv.Atoi(rawSize)
		if err != nil || v < 1 || v > maxSize {
			FailCode(w, http.StatusBadRequest, ErrCodeBadRequest, "分页大小须在 1 至 "+strconv.Itoa(maxSize)+" 之间", map[string]any{"field": "pageSize", "max": maxSize})
			return PageParams{}, false
		}
		out.PageSize = v
	}
	for key, vals := range q {
		if strings.HasPrefix(key, "filter[") && strings.HasSuffix(key, "]") && len(vals) > 0 {
			field := strings.TrimSpace(key[len("filter[") : len(key)-1])
			if field != "" {
				out.Filters[field] = strings.TrimSpace(vals[0])
			}
		}
	}
	return out, true
}

// cursorLimit 只读 limit。pageSize 属于按页码翻页的列表。
func cursorLimit(w http.ResponseWriter, raw string, defaultLimit, maxLimit int) (int, bool) {
	if maxLimit <= 0 || maxLimit > MaxPageSize {
		maxLimit = MaxPageSize
	}
	if raw = strings.TrimSpace(raw); raw == "" {
		if defaultLimit <= 0 {
			defaultLimit = DefaultPageSize
		}
		return min(defaultLimit, maxLimit), true
	}
	v, err := strconv.Atoi(raw)
	if err != nil || v < 1 || v > maxLimit {
		FailCode(w, http.StatusBadRequest, ErrCodeBadRequest, "单页条数须在 1 至 "+strconv.Itoa(maxLimit)+" 之间", map[string]any{"field": "limit", "max": maxLimit})
		return 0, false
	}
	return v, true
}

// ReadCursorParams 用于带 before 或其他业务筛选项的历史列表。
func ReadCursorParams(w http.ResponseWriter, r *http.Request, defaultLimit, maxLimit int) (CursorParams, bool) {
	q := r.URL.Query()
	if q.Has("pageSize") {
		FailCode(w, http.StatusBadRequest, ErrCodeBadRequest, "此列表使用 limit 指定条数", map[string]any{"field": "query"})
		return CursorParams{}, false
	}
	limit, ok := cursorLimit(w, q.Get("limit"), defaultLimit, maxLimit)
	if !ok {
		return CursorParams{}, false
	}
	return CursorParams{Query: strings.TrimSpace(q.Get("q")), Limit: limit, Before: strings.TrimSpace(q.Get("before"))}, true
}

// ReadSingleQuery 只接受接口声明的单值条件，解析失败时不能把原本有筛选的请求变成全量查询。
func ReadSingleQuery(w http.ResponseWriter, r *http.Request, keys ...string) (url.Values, bool) {
	bad := func(field string) (url.Values, bool) {
		FailCode(w, http.StatusBadRequest, ErrCodeBadRequest, "查询参数无效", map[string]any{"field": field})
		return nil, false
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		// ParseQuery 丢弃转义错误的项。只回传已声明的字段名，不能靠游标是否出现猜测出错字段。
		for part := range strings.SplitSeq(r.URL.RawQuery, "&") {
			key, raw, _ := strings.Cut(part, "=")
			if _, e := url.QueryUnescape(raw); e != nil && slices.Contains(keys, key) {
				return bad(key)
			}
		}
		return bad("query")
	}
	for key, v := range q {
		if !slices.Contains(keys, key) {
			return bad("query")
		}
		if len(v) != 1 || !utf8.ValidString(v[0]) || strings.ContainsRune(v[0], 0) {
			return bad(key)
		}
	}
	return q, true
}

type CandidateParams struct {
	Query, Cursor string
	Limit         int
	Filters       map[string]string
}

// ReadCandidateParams 读取 q、limit、cursor 和接口明确声明的单值筛选项。筛选项保持原值，由业务接口校验。
func ReadCandidateParams(w http.ResponseWriter, r *http.Request, defaultLimit int, filters ...string) (CandidateParams, bool) {
	values, ok := ReadSingleQuery(w, r, append([]string{"q", "limit", "cursor"}, filters...)...)
	if !ok {
		return CandidateParams{}, false
	}
	limit, ok := cursorLimit(w, values.Get("limit"), defaultLimit, MaxPageSize)
	if !ok {
		return CandidateParams{}, false
	}
	out := CandidateParams{Query: strings.TrimSpace(values.Get("q")), Limit: limit, Cursor: values.Get("cursor")}
	if len(out.Cursor) > 32768 {
		FailCode(w, http.StatusBadRequest, ErrCodeBadRequest, "游标无效", map[string]any{"field": "cursor"})
		return CandidateParams{}, false
	}
	if len(filters) > 0 {
		out.Filters = make(map[string]string, len(filters))
		for _, key := range filters {
			if values.Has(key) {
				out.Filters[key] = values.Get(key)
			}
		}
	}
	return out, true
}

// EncodeCursor serializes an arbitrary structured cursor payload into an opaque URL-safe token.
func EncodeCursor(v any) string {
	raw, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// DecodeCursor decodes an opaque URL-safe cursor token created by EncodeCursor.
func DecodeCursor(token string, dst any) error {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(token))
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, dst)
}
