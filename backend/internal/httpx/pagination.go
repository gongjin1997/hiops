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

type CursorParams struct {
	Query, Cursor string
	Limit         int
	Filters       map[string]string
}

// ReadCandidateParams 读取可搜索的候选列表，保留业务筛选项原值。
func ReadCandidateParams(w http.ResponseWriter, r *http.Request, defaultLimit int, filters ...string) (CursorParams, bool) {
	return ReadCursorParams(w, r, "cursor", defaultLimit, MaxPageSize, append([]string{"q"}, filters...)...)
}

// ReadCursorParams 每个接口只声明一种游标和实际支持的筛选项。
func ReadCursorParams(w http.ResponseWriter, r *http.Request, key string, defaultLimit, maxLimit int, filters ...string) (CursorParams, bool) {
	values, ok := ReadSingleQuery(w, r, append([]string{key, "limit"}, filters...)...)
	if !ok {
		return CursorParams{}, false
	}
	limit, ok := cursorLimit(w, values.Get("limit"), defaultLimit, maxLimit)
	if !ok {
		return CursorParams{}, false
	}
	token := values.Get(key)
	if len(token) > 32768 || token != strings.TrimSpace(token) {
		FailCode(w, http.StatusBadRequest, ErrCodeBadRequest, "游标无效", map[string]any{"field": key})
		return CursorParams{}, false
	}
	out := CursorParams{Query: strings.TrimSpace(values.Get("q")), Limit: limit, Cursor: token}
	for _, k := range filters {
		if k != "q" && values.Has(k) {
			if out.Filters == nil {
				out.Filters = make(map[string]string)
			}
			out.Filters[k] = values.Get(k)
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
