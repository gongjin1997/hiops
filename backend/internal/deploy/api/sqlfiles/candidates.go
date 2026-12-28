package sqlfiles

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"unicode/utf8"

	"hiops/internal/delivery/library"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

const Route = "/environments/{environment}/deploy/sql-files/candidates"

type SQLFileCandidate struct {
	Path      string `json:"path" label:"显示用相对路径" required:"true"`
	SQLFile   string `json:"sqlFile" label:"原样保存的 SQL 文件引用" required:"true" maxLength:"512"`
	SizeBytes int64  `json:"sizeBytes" label:"实际字节数" required:"true" minimum:"1" maximum:"4194304"`
	SHA256    string `json:"sha256" label:"选择时内容摘要" required:"true" pattern:"^[a-f0-9]{64}$"`
}

type SQLFileCandidates struct {
	Items      []SQLFileCandidate `json:"items" label:"交付文件库里的 SQL 文件" required:"true"`
	NextCursor string             `json:"nextCursor,omitempty" label:"下一页游标"`
}

type cursor struct {
	Scope string `json:"scope"`
	After string `json:"after"`
}

func (s Source) List(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	invalid := func(k string) {
		httpx.FailCode(w, 400, httpx.ErrCodeBadRequest, "文件查询参数无效", map[string]any{"field": k})
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		invalid("q")
		return
	}
	for _, k := range []string{"q", "limit", "cursor"} {
		if len(values[k]) > 1 {
			invalid(k)
			return
		}
	}
	params, ok := httpx.ReadCursorParams(w, r, httpx.DefaultPageSize, httpx.MaxPageSize)
	if !ok {
		return
	}
	if !utf8.ValidString(params.Query) || strings.ContainsRune(params.Query, 0) {
		invalid("q")
		return
	}
	binding := store.TokenDigest(strings.Join([]string{Route, s.Env, s.Actor, params.Query}, "\x00"))
	var after cursor
	if raw := strings.TrimSpace(values.Get("cursor")); raw != "" {
		if len(raw) > 32768 || httpx.DecodeCursor(raw, &after) != nil || after.Scope != binding || !validKey(after.After) || httpx.EncodeCursor(after) != raw {
			invalid("cursor")
			return
		}
	}
	page, err := s.page(r.Context(), params.Query, after.After, params.Limit)
	if err != nil {
		Fail(w, err, "")
		return
	}
	if len(page.Items) > params.Limit {
		page.Items = page.Items[:params.Limit]
		page.NextCursor = httpx.EncodeCursor(cursor{Scope: binding, After: page.Items[params.Limit-1].Path})
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (s Source) page(ctx context.Context, q, after string, limit int) (SQLFileCandidates, error) {
	page := SQLFileCandidates{Items: []SQLFileCandidate{}}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return page, err
	}
	defer tx.Rollback()
	if err = s.checkMember(ctx, tx, false); err != nil {
		return page, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT key,octet_length(contents),encode(sha256,'hex') FROM delivery_files
 WHERE key>$3 AND ($4='' OR strpos(lower(key),lower($4))>0) AND `+usable+` ORDER BY key LIMIT $5`,
		maxBytes, maxKey, after, q, limit+1)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var it SQLFileCandidate
		if err = rows.Scan(&it.Path, &it.SizeBytes, &it.SHA256); err != nil {
			return page, err
		}
		it.SQLFile = library.Scheme + it.Path
		page.Items = append(page.Items, it)
	}
	return page, rows.Err()
}

func Fail(w http.ResponseWriter, err error, field string) {
	switch {
	case errors.Is(err, ErrDenied):
		httpx.Fail(w, 403, "需要本环境成员身份、模板维护和交付文件读取权限")
	case errors.Is(err, ErrUnavailable):
		msg := "交付文件库里没有这个 SQL 文件，或者它不能执行，请重新选择"
		var details map[string]any
		if field != "" {
			details = map[string]any{"fields": []httpx.FieldError{{Field: field, Message: msg}}}
		}
		httpx.FailCode(w, 409, httpx.ErrCodeConflict, msg, details)
	default:
		httpx.InternalError(w, err)
	}
}
