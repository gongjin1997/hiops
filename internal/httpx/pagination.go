package httpx

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

const (
	DefaultPageSize = 20
	MaxPageSize     = 200
)

// PageParams represents normalized offset/page query parameters per 方案 3.4:
// ?q=&filter[field]=&sort=-updatedAt&page=&pageSize=
type PageParams struct {
	Query    string
	Filters  map[string]string
	Sort     string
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

// PageResponse is the canonical offset-paginated list response envelope (DESIGN.md「数据层」).
type PageResponse[T any] struct {
	Items    []T   `json:"items"`
	Total    int64 `json:"total"`
	Page     int   `json:"page"`
	PageSize int   `json:"pageSize"`
}

// CursorParams represents normalized cursor-paginated query parameters per 方案 3.4:
// ?q=&limit=&before=
type CursorParams struct {
	Query  string
	Limit  int
	Before string
}

// CursorResponse is the canonical cursor-paginated list response envelope (DESIGN.md「数据层」).
type CursorResponse[T any] struct {
	Items []T    `json:"items"`
	Next  string `json:"next,omitempty"`
}

// ReadPageParams parses and validates standard page/pageSize/q/sort/filter[...] query parameters.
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
		Sort:     strings.TrimSpace(q.Get("sort")),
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

// ReadCursorParams parses and validates cursor pagination parameters (?limit=&before=&q=).
// maxLimit is clamped to MaxPageSize (200) if <= 0 or > MaxPageSize.
func ReadCursorParams(w http.ResponseWriter, r *http.Request, defaultLimit, maxLimit int) (CursorParams, bool) {
	if defaultLimit <= 0 {
		defaultLimit = DefaultPageSize
	}
	if maxLimit <= 0 || maxLimit > MaxPageSize {
		maxLimit = MaxPageSize
	}
	if defaultLimit > maxLimit {
		defaultLimit = maxLimit
	}
	q := r.URL.Query()
	out := CursorParams{
		Query:  strings.TrimSpace(q.Get("q")),
		Limit:  defaultLimit,
		Before: strings.TrimSpace(q.Get("before")),
	}
	rawLimit := strings.TrimSpace(q.Get("limit"))
	if rawLimit == "" {
		rawLimit = strings.TrimSpace(q.Get("pageSize"))
	}
	if rawLimit != "" {
		v, err := strconv.Atoi(rawLimit)
		if err != nil || v < 1 || v > maxLimit {
			FailCode(w, http.StatusBadRequest, ErrCodeBadRequest, "单页条数须在 1 至 "+strconv.Itoa(maxLimit)+" 之间", map[string]any{"field": "limit", "max": maxLimit})
			return CursorParams{}, false
		}
		out.Limit = v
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
