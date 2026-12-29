package version

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/iam/perm"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strings"
	"unicode/utf8"

	"hiops/internal/httpx"
	"hiops/internal/store"
)

const versionFilesPath = "/environments/{environment}/product-versions/{id}/files"

// VersionFileCandidate is a G03 option. The value used by deployment forms
// is the path relative to this manifest, never a storage location or row ID.
type VersionFileCandidate struct {
	ID             string `json:"id" label:"选择值（相对路径）" required:"true"`
	Name           string `json:"name" label:"文件名" required:"true"`
	Description    string `json:"description" label:"登记来源" required:"true"`
	Disabled       bool   `json:"disabled" label:"是否禁选" required:"true"`
	DisabledReason string `json:"disabledReason" label:"禁选原因" required:"true"`
	RelPath        string `json:"relPath" label:"清单相对路径" required:"true"`
	SHA256         string `json:"sha256" label:"登记的 SHA-256" desc:"缺失、无效或冲突时为空" required:"true"`
	SizeBytes      *int64 `json:"sizeBytes,omitempty" label:"登记的文件字节数" desc:"未登记大小时省略"`
}

// VersionFileCandidates returns a non-nil list and an empty cursor at the end.
type VersionFileCandidates struct {
	Items      []VersionFileCandidate `json:"items" label:"齐套文件候选" required:"true"`
	NextCursor string                 `json:"nextCursor" label:"下一页游标" required:"true"`
}

type versionFileCursor struct {
	Scope string `json:"scope"`
	After string `json:"after"`
}

func (s *Service) handleListVersionFiles(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor, ok := s.ProjectAuth(w, r, perm.LevelRead)
	if !ok {
		return
	}
	env, id := r.PathValue("environment"), r.PathValue("id")
	if env == "" || id == "" || strings.ContainsRune(id, 0) || !utf8.ValidString(id) {
		httpx.Fail(w, http.StatusNotFound, "当前环境没有该可用产品版本")
		return
	}
	bad := func(field, msg string) {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, msg, map[string]any{"field": field})
	}
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		bad("q", "文件查询参数无效")
		return
	}
	for _, key := range []string{"q", "limit", "pageSize", "cursor", "before"} {
		if len(values[key]) > 1 {
			bad(key, "文件查询参数不能重复")
			return
		}
		v := values.Get(key)
		if !utf8.ValidString(v) || strings.ContainsRune(v, 0) {
			bad(key, "文件查询参数无效")
			return
		}
	}
	pg, ok := httpx.ReadCursorParams(w, r, httpx.DefaultPageSize, httpx.MaxPageSize)
	if !ok {
		return
	}
	if !utf8.ValidString(pg.Query) || strings.ContainsRune(pg.Query, 0) {
		bad("q", "文件搜索词无效")
		return
	}
	// The cursor only resumes the same user's query. Every page independently
	// checks membership above and version visibility in the database.
	scope := store.TokenDigest(strings.Join([]string{"version-files", actor.SubjectType, actor.ID, env, id, pg.Query}, "\x00"))
	var cursor versionFileCursor
	rawCursor := strings.TrimSpace(values.Get("cursor"))
	rawBefore := strings.TrimSpace(values.Get("before"))
	if rawCursor != "" && rawBefore != "" {
		bad("cursor", "文件翻页游标无效，请重新查询")
		return
	}
	if rawCursor == "" {
		rawCursor = rawBefore
	}
	if rawCursor != "" {
		if len(rawCursor) > 32768 || httpx.DecodeCursor(rawCursor, &cursor) != nil || cursor.Scope != scope ||
			cursor.After == "" || !utf8.ValidString(cursor.After) || strings.ContainsRune(cursor.After, 0) ||
			httpx.EncodeCursor(cursor) != rawCursor {
			bad("cursor", "文件翻页游标无效，请重新查询")
			return
		}
	}
	out, err := s.listVersionFiles(r.Context(), id, pg.Query, cursor.After, pg.Limit)
	if errors.Is(err, sql.ErrNoRows) {
		httpx.Fail(w, http.StatusNotFound, "当前环境没有该可用产品版本")
		return
	}
	if err != nil {
		requestID := store.UID()
		slog.ErrorContext(r.Context(), "查询齐套文件失败", "requestId", requestID, "error", err)
		httpx.FailCode(w, 500, httpx.ErrCodeInternal, "无法查询齐套文件，请稍后重试", map[string]any{"requestId": requestID})
		return
	}
	if len(out.Items) > pg.Limit {
		out.Items = out.Items[:pg.Limit]
		out.NextCursor = httpx.EncodeCursor(versionFileCursor{Scope: scope, After: out.Items[pg.Limit-1].RelPath})
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// Version visibility and the page use a single snapshot. Joining from visible
// distinguishes an empty file list from an inaccessible version. Never call
// GetReadyVersion here: it loads script bodies and calculates lengths from content.
//
// The delivery format allows a single leading slash relative to the manifest.
// Reject unsafe paths instead of cleaning them into different selectable files.
// A size of zero can mean absent; only a verified transfer proves zero bytes.
const versionFilePageSQL = `WITH visible AS MATERIALIZED (
 SELECT id FROM delivery_product_versions WHERE id=$1 AND ` + readyVersion + `
), registered AS (
 SELECT a.rel_path AS raw_path,a.sha256,
        CASE WHEN a.size_bytes>0 OR (a.size_bytes=0 AND a.transferred) THEN a.size_bytes END AS bytes,
        '制品'::text AS source
 FROM visible v JOIN delivery_version_artifacts a ON a.version_id=v.id
 UNION ALL
 SELECT s.script_path,s.sha256,NULL,'脚本'
 FROM visible v JOIN delivery_version_scripts s ON s.version_id=v.id
 UNION ALL
 SELECT f.rel_path,f.sha256,NULL,
        CASE f.kind WHEN 'sql' THEN '数据库脚本' WHEN 'sql_rollback' THEN '数据库回退脚本' WHEN 'container_manifest' THEN '容器清单' END
 FROM visible v JOIN delivery_version_files f ON f.version_id=v.id
 WHERE f.kind IN ('sql','sql_rollback','container_manifest')
), normalized AS (
 SELECT regexp_replace(raw_path,'^/','') AS rel,
        CASE WHEN sha256 COLLATE "C" ~ '^[0-9A-Fa-f]{64}$' THEN lower(sha256) END AS digest,bytes,source
 FROM registered
), page AS (
 SELECT rel COLLATE "C" AS file_path,
        string_agg(DISTINCT source,'、' ORDER BY source) AS sources,
        CASE WHEN count(digest)=count(*) AND min(digest)=max(digest) THEN min(digest) ELSE '' END AS digest,
        min(digest) IS DISTINCT FROM max(digest) AS conflicting,
        CASE WHEN min(bytes)=max(bytes) THEN min(bytes) END AS size_bytes
 FROM normalized
 WHERE rel COLLATE "C">$2 AND strpos(lower(rel),lower($3))>0
   AND rel=btrim(rel) AND rel !~ '(^|/)([.]{1,2})?(/|$)|[[:cntrl:]:\\?#]'
   AND rel !~* '%(00|25|2e|2f|5c)'
 GROUP BY rel COLLATE "C"
 ORDER BY file_path LIMIT $4
)
SELECT p.file_path,p.sources,p.digest,p.conflicting,p.size_bytes
FROM visible LEFT JOIN page p ON true ORDER BY p.file_path`

func (s *Service) listVersionFiles(ctx context.Context, id, q, after string, limit int) (VersionFileCandidates, error) {
	out := VersionFileCandidates{Items: []VersionFileCandidate{}}
	rows, err := s.DB.QueryContext(ctx, versionFilePageSQL, id, after, q, limit+1)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	visible := false
	for rows.Next() {
		visible = true
		var rel, description, digest sql.NullString
		var conflict sql.NullBool
		var size *int64
		if err := rows.Scan(&rel, &description, &digest, &conflict, &size); err != nil {
			return out, err
		}
		if !rel.Valid {
			continue
		}
		x := VersionFileCandidate{
			ID: rel.String, Name: path.Base(rel.String), RelPath: rel.String,
			Description: description.String, SHA256: digest.String, SizeBytes: size,
		}
		if x.SHA256 == "" {
			x.Disabled = true
			x.DisabledReason = "未登记有效的 SHA-256 摘要"
			if conflict.Bool {
				x.DisabledReason = "同一路径登记了不同的 SHA-256 摘要"
			}
		}
		out.Items = append(out.Items, x)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if !visible {
		return out, sql.ErrNoRows
	}
	return out, nil
}
