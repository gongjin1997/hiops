package software

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"hiops/internal/httpx"
	"hiops/internal/store"
)

// DistributionFile 是软件仓库里能当文本分发的制品。
type DistributionFile struct {
	ID        string `json:"id" label:"仓库文件编号" required:"true"`
	Name      string `json:"name" label:"文件名" required:"true"`
	Software  string `json:"software" label:"软件名称" required:"true"`
	Version   string `json:"version" label:"软件版本" required:"true"`
	SHA256    string `json:"sha256" label:"内容摘要" required:"true" pattern:"^[a-f0-9]{64}$"`
	SizeBytes int64  `json:"sizeBytes" label:"字节数" required:"true" minimum:"1" maximum:"33554432"`
}

var (
	distributionID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

	ErrStoredContent = errors.New("制品内容缺失或大小不符")
)

// ValidDistributionID 只认仓库文件编号，不认路径。
func ValidDistributionID(id string) bool {
	return id != "." && id != ".." && distributionID.MatchString(id)
}

type inlineContent struct{ *bytes.Reader }

func (inlineContent) Close() error { return nil }

// OpenStored 打开平台自己存的制品：小文件在数据库里，大文件在软件包目录里。
func OpenStored(kind, location string, size int64, body []byte) (io.ReadSeekCloser, error) {
	if kind != "local" {
		if kind != "inline" || body == nil || int64(len(body)) != size {
			return nil, ErrStoredContent
		}
		return inlineContent{bytes.NewReader(body)}, nil
	}
	f, _, err := openLocal(location, size)
	if err != nil {
		return nil, err
	}
	return f, nil
}

func openLocal(location string, size int64) (*os.File, os.FileInfo, error) {
	if location == "" {
		return nil, nil, ErrStoredContent
	}
	f, err := os.Open(location)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != size {
		_ = f.Close()
		return nil, nil, errors.Join(ErrStoredContent, err)
	}
	return f, info, nil
}

// List and dispatch share the upload verdict. Only dispatch fetches the body.
const distributionColumns = `SELECT id,name,version,filename,digest,size_bytes,storage_location,text_mtime_ns,`
const distributionRows = ` FROM software_artifacts
 WHERE environment_id=$1 AND artifact_type='release' AND size_bytes <= $2
 AND text_mtime_ns IS NOT NULL`

type distributionRow struct {
	DistributionFile
	location string
	mtime    int64
	body     []byte
}

func (x *distributionRow) scan(row interface{ Scan(...any) error }) error {
	return row.Scan(&x.ID, &x.Software, &x.Version, &x.Name, &x.SHA256, &x.SizeBytes, &x.location, &x.mtime, &x.body)
}

func (x *distributionRow) usable() bool {
	return ValidDistributionID(x.ID) && strings.TrimSpace(x.Name) != "" && x.Name != "." && x.Name != ".." &&
		!strings.ContainsAny(x.Name, "/\\:?#") && strings.IndexFunc(x.Name, unicode.IsControl) < 0
}

// A changed file must pass a fresh check. Never trust the cached upload
// result for execution, where the exact bytes are pinned by the caller.
func (x *distributionRow) selectable(ctx context.Context) bool {
	if !x.usable() {
		return false
	}
	if x.location == "" {
		return true
	}
	f, stat, err := openLocal(x.location, x.SizeBytes)
	if err != nil {
		return false
	}
	defer f.Close()
	if stat.ModTime().UnixNano() == x.mtime {
		return true
	}
	var text TextInspector
	sum := sha256.New()
	reader := io.LimitReader(f, x.SizeBytes+1)
	var buf [32 << 10]byte
	var total int64
	for !text.binary && ctx.Err() == nil {
		n, err := reader.Read(buf[:])
		total += int64(n)
		sum.Write(buf[:n])
		text.Write(buf[:n])
		if err == io.EOF {
			return total == x.SizeBytes && text.Finish() && hex.EncodeToString(sum.Sum(nil)) == x.SHA256
		}
		if err != nil || total > x.SizeBytes {
			return false
		}
	}
	return false
}

type SoftwareFileCandidates struct {
	Items      []DistributionFile `json:"items" label:"可分发的仓库文本文件" required:"true"`
	NextCursor string             `json:"nextCursor,omitempty" label:"下一页游标"`
}

type distributionCursor struct {
	ID    string `json:"id"`
	Check string `json:"check"`
}

// WriteDistributionPage 在调用方已经核对权限的只读快照中列出文件。游标仅用于同一入口、用户、环境和搜索条件。
func WriteDistributionPage(w http.ResponseWriter, r *http.Request, tx *sql.Tx, actor httpx.Actor, maxBytes int) {
	pg, ok := httpx.ReadCandidateParams(w, r, httpx.DefaultPageSize)
	if !ok {
		return
	}
	env := r.PathValue("environment")
	cursor := func(id string) string {
		scope := strings.Join([]string{r.URL.Path, env, actor.SubjectType, actor.ID, pg.Query, id}, "\x00")
		return httpx.EncodeCursor(distributionCursor{ID: id, Check: store.TokenDigest(scope)})
	}
	var after distributionCursor
	if raw := pg.Cursor; raw != "" && (len(raw) > 1024 || httpx.DecodeCursor(raw, &after) != nil || !ValidDistributionID(after.ID) || raw != cursor(after.ID)) {
		httpx.FailCode(w, http.StatusBadRequest, httpx.ErrCodeBadRequest, "仓库文件翻页游标无效", map[string]any{"field": "cursor"})
		return
	}
	items, err := listDistributionFiles(r.Context(), tx, env, pg.Query, after.ID, pg.Limit+1, maxBytes)
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	page := SoftwareFileCandidates{Items: items}
	if len(items) > pg.Limit {
		page.Items = items[:pg.Limit]
		page.NextCursor = cursor(items[pg.Limit-1].ID)
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

func listDistributionFiles(ctx context.Context, tx *sql.Tx, env, q, after string, count, maxBytes int) ([]DistributionFile, error) {
	if strings.TrimSpace(env) == "" || count <= 0 || count > httpx.MaxPageSize+1 {
		return nil, errors.New("仓库查询条件无效")
	}
	out := make([]DistributionFile, 0, count)
	// Uploaded files usually fill a page in one read. If disk entries
	// are missing, scan ahead in batches even when only one slot remains.
	limit := count
	for len(out) < count {
		rows, err := tx.QueryContext(ctx, distributionColumns+"NULL"+distributionRows+`
 AND id COLLATE "C">$3
 AND ($4='' OR strpos(lower(filename),lower($4))>0 OR strpos(lower(name),lower($4))>0 OR strpos(lower(version),lower($4))>0 OR strpos(lower(id),lower($4))>0)
 ORDER BY id COLLATE "C" LIMIT $5`, env, maxBytes, after, q, limit)
		if err != nil {
			return nil, err
		}
		n := 0
		for rows.Next() {
			var x distributionRow
			if err := x.scan(rows); err != nil {
				rows.Close()
				return nil, err
			}
			after = x.ID
			n++
			if len(out) < count && x.selectable(ctx) {
				out = append(out, x.DistributionFile)
			}
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		if n < limit {
			break
		}
		limit = max(32, count-len(out))
	}
	return out, nil
}

func matchesText(content []byte, digest string) bool {
	if len(content) == 0 || !utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0 {
		return false
	}
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:]) == digest
}

// ResolveDistributionText 读出整个文件，核对选择时记下的摘要。别的环境的、不是文本的、内容对不上的，都当作没有。
func ResolveDistributionText(ctx context.Context, tx *sql.Tx, env, id, digest string, maxBytes int) ([]byte, error) {
	if strings.TrimSpace(env) == "" || !ValidDistributionID(id) {
		return nil, sql.ErrNoRows
	}
	var x distributionRow
	if err := x.scan(tx.QueryRowContext(ctx, distributionColumns+"body"+distributionRows+" AND id=$3 AND digest=$4", env, maxBytes, id, digest)); err != nil {
		return nil, err
	}
	if !x.usable() {
		return nil, sql.ErrNoRows
	}
	content := x.body
	if x.location != "" {
		f, _, err := openLocal(x.location, x.SizeBytes)
		if err != nil {
			return nil, sql.ErrNoRows
		}
		defer f.Close()
		// Bound reads even if the file changes after Stat. Avoid growing
		// and copying a 32 MiB buffer repeatedly.
		content = make([]byte, x.SizeBytes+1)
		n, err := io.ReadFull(f, content)
		if err != io.ErrUnexpectedEOF || int64(n) != x.SizeBytes {
			return nil, sql.ErrNoRows
		}
		content = content[:n]
	}
	if !matchesText(content, digest) {
		return nil, sql.ErrNoRows
	}
	return content, nil
}
