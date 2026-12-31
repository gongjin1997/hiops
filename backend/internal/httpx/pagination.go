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

// PageParams 保留校验过的单值条件，页码列表只用 page 和 pageSize。
type PageParams struct {
	Query          string
	Values         url.Values
	Page, PageSize int
}

func (p PageParams) Offset() int { return (p.Page - 1) * p.PageSize }

func ReadPageParams(w http.ResponseWriter, r *http.Request, defaultSize int, fields ...string) (PageParams, bool) {
	q, ok := ReadSingleQuery(w, r, append([]string{"page", "pageSize"}, fields...)...)
	if !ok {
		return PageParams{}, false
	}
	page, ok := pageValue(w, q, "page", 1, 100000)
	if !ok {
		return PageParams{}, false
	}
	size, ok := pageValue(w, q, "pageSize", defaultSize, MaxPageSize)
	if !ok {
		return PageParams{}, false
	}
	return PageParams{Page: page, PageSize: size, Query: strings.TrimSpace(q.Get("q")), Values: q}, true
}

// ReadLimit 使用已验证的查询参数，不再从原始地址重读条件。
func ReadLimit(w http.ResponseWriter, q url.Values, fallback, maximum int) (int, bool) {
	return pageValue(w, q, "limit", fallback, maximum)
}

func pageValue(w http.ResponseWriter, q url.Values, key string, fallback, maximum int) (int, bool) {
	raw := strings.TrimSpace(q.Get(key))
	if raw == "" {
		return fallback, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > maximum {
		name := "单页条数"
		if key == "page" {
			name = "页码"
		}
		FailCode(w, http.StatusBadRequest, ErrCodeBadRequest, name+"须在 1 至 "+strconv.Itoa(maximum)+" 之间", map[string]any{"field": key, "max": maximum})
		return 0, false
	}
	return n, true
}

// ReadSort 读列表的排序参数 sort：字段名从小到大，前面加“-”从大到小。返回放在原有顺序前面的一段，没传时是空的。
// columns 是能排的字段和对应的列，只有写在代码里的列进入 SQL。没有值的始终排在最后。
func ReadSort(w http.ResponseWriter, q url.Values, columns map[string]string) (string, bool) {
	raw := q.Get("sort")
	if raw == "" {
		return "", true
	}
	field, desc := strings.CutPrefix(raw, "-")
	column, ok := columns[field]
	if !ok {
		FailCode(w, http.StatusBadRequest, ErrCodeBadRequest, "不能按这一列排序", map[string]any{"field": "sort"})
		return "", false
	}
	if desc {
		return column + " DESC NULLS LAST,", true
	}
	return column + " NULLS LAST,", true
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
	Values        url.Values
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
	limit, ok := ReadLimit(w, values, defaultLimit, maxLimit)
	if !ok {
		return CursorParams{}, false
	}
	token := values.Get(key)
	if len(token) > 32768 || token != strings.TrimSpace(token) {
		FailCode(w, http.StatusBadRequest, ErrCodeBadRequest, "游标无效", map[string]any{"field": key})
		return CursorParams{}, false
	}
	return CursorParams{Query: strings.TrimSpace(values.Get("q")), Limit: limit, Cursor: token, Values: values}, true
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
