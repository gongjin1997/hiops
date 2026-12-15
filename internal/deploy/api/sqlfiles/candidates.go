package sqlfiles

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"hiops/internal/httpx"
	"hiops/internal/store"
)

const Route = "/environments/{project}/deploy/sql-files/candidates"

type SQLFileCandidate struct {
	Path      string `json:"path" label:"显示用相对路径" required:"true"`
	SQLFile   string `json:"sqlFile" label:"原样保存的 SQL 文件引用" required:"true" maxLength:"512"`
	SizeBytes int64  `json:"sizeBytes" label:"实际字节数" required:"true" minimum:"1" maximum:"4194304"`
	SHA256    string `json:"sha256" label:"选择时内容摘要" required:"true" pattern:"^[a-f0-9]{64}$"`
}

type SQLFileCandidates struct {
	Items      []SQLFileCandidate `json:"items" label:"原生交付库 SQL 文件" required:"true"`
	NextCursor string             `json:"nextCursor,omitempty" label:"下一页游标"`
}

type cursor struct {
	Scope string `json:"scope"`
	After string `json:"after"`
}

func (s Source) List(w http.ResponseWriter, r *http.Request, subject string) {
	w.Header().Set("Cache-Control", "private, no-store")
	invalid := func(k string) {
		httpx.FailCode(w, 400, httpx.ErrCodeBadRequest, "文件查询参数无效", map[string]any{"field": k})
	}
	if subject == store.SubjectTypeServiceAccount {
		Fail(w, ErrDenied, "")
		return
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
	binding := store.TokenDigest(strings.Join([]string{Route, s.Env, s.App, subject, s.Actor, params.Query}, "\x00"))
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
	page := SQLFileCandidates{Items: make([]SQLFileCandidate, 0, limit+1)}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return page, err
	}
	defer tx.Rollback()
	if err = s.authorize(ctx, tx, false); err != nil {
		return page, err
	}
	// Sort paths before calculating the digests. Fetch one extra row
	// for lookahead, continuing in batches past ineligible keys. The
	// cursor belongs only to this read-only transaction and closes on rollback.
	_, err = tx.ExecContext(ctx, `DECLARE deploy_sql_candidates NO SCROLL CURSOR FOR
 SELECT pathname,octet_length(contents),encode(sha256,'hex') FROM (
 SELECT pathname,contents,sha256 FROM software_transfer_files
 WHERE appid=$1 AND starts_with(pathname,$3) AND pathname COLLATE "C">$4
 AND lower(right(pathname,4))='.sql'
 AND ($5='' OR strpos(lower(substr(pathname,length($3)+1)),lower($5))>0)
 ORDER BY pathname COLLATE "C" OFFSET 0
 ) candidates WHERE `+eligible+` ORDER BY pathname COLLATE "C"`, s.App, maxBytes, root, root+after, q)
	if err != nil {
		return page, err
	}
	batch := limit + 1
	for len(page.Items) <= limit {
		rows, err := tx.QueryContext(ctx, "FETCH FORWARD "+strconv.Itoa(batch)+" FROM deploy_sql_candidates")
		if err != nil {
			return page, err
		}
		n := 0
		for rows.Next() {
			n++
			var path string
			var it SQLFileCandidate
			if err = rows.Scan(&path, &it.SizeBytes, &it.SHA256); err != nil {
				rows.Close()
				return page, err
			}
			key, ok := strings.CutPrefix(path, root)
			if !ok || !validKey(key) {
				continue
			}
			it.Path, it.SQLFile = key, prefix+key
			page.Items = append(page.Items, it)
			if len(page.Items) > limit {
				break
			}
		}
		if err = rows.Close(); err != nil {
			return page, err
		}
		if err = rows.Err(); err != nil {
			return page, err
		}
		if n < batch {
			break
		}
		batch = max(batch, httpx.DefaultPageSize)
	}
	return page, nil
}

func Fail(w http.ResponseWriter, err error, field string) {
	switch {
	case errors.Is(err, ErrDenied):
		httpx.Fail(w, 403, "需要本环境成员身份、模板维护和交付文件读取权限")
	case errors.Is(err, ErrUnavailable):
		msg := "本环境原生交付库或 SQL 文件不可用，请核对来源后重新选择"
		var details map[string]any
		if field != "" {
			details = map[string]any{"fields": []httpx.FieldError{{Field: field, Message: msg}}}
		}
		httpx.FailCode(w, 409, httpx.ErrCodeConflict, msg, details)
	default:
		httpx.InternalError(w, err)
	}
}
