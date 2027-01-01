package software

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"unicode"

	"hiops/internal/httpx"
	"hiops/internal/store"
)

// DistributionFile 是软件仓库里可按原始字节分发的制品。
type DistributionFile struct {
	Platform  *TargetPlatform `json:"platform,omitempty" label:"适用平台"`
	ID        string          `json:"id" label:"仓库文件编号" required:"true"`
	Name      string          `json:"name" label:"文件名" required:"true"`
	Software  string          `json:"software" label:"软件名称" required:"true"`
	Version   string          `json:"version" label:"软件版本" required:"true"`
	SHA256    string          `json:"sha256" label:"内容摘要" required:"true" pattern:"^[a-f0-9]{64}$"`
	SizeBytes int64           `json:"sizeBytes" label:"字节数" required:"true" minimum:"1"`
}

func (x DistributionFile) Equal(y DistributionFile) bool {
	a, b := x.Platform, y.Platform
	x.Platform, y.Platform = nil, nil
	return x == y && (a == b || a != nil && b != nil && *a == *b)
}

var distributionID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// ValidDistributionID 只认仓库文件编号，不认路径。
func ValidDistributionID(id string) bool {
	return id != "." && id != ".." && distributionID.MatchString(id)
}

// Reference includes physical identifiers only for internal dispatch.
type Reference struct {
	DistributionFile
	FileID, Scope string
}

func (x *Reference) scan(row interface{ Scan(...any) error }) error {
	var data []byte
	if err := row.Scan(&x.ID, &x.Software, &x.Version, &x.Name, &x.SHA256, &x.SizeBytes, &x.FileID, &x.Scope, &data); err != nil {
		return err
	}
	var err error
	x.Platform, err = DecodePlatform(data)
	return err
}
func (x *Reference) usable() bool {
	return ValidDistributionID(x.ID) && strings.TrimSpace(x.Name) != "" && x.Name != "." && x.Name != ".." &&
		!strings.ContainsAny(x.Name, "/\\:?#") && strings.IndexFunc(x.Name, unicode.IsControl) < 0
}

const distributionRows = `SELECT a.id,a.name,a.version,a.filename,f.sha256,f.size_bytes,f.id,f.scope,a.platform FROM software_artifacts a
 JOIN artifact_files f ON f.id=a.file_id WHERE a.environment_id=$1 AND f.published_at IS NOT NULL AND f.size_bytes>0`

type SoftwareFileCandidates struct {
	Items      []DistributionFile `json:"items" label:"可分发的仓库文件" required:"true"`
	NextCursor string             `json:"nextCursor,omitempty" label:"下一页游标"`
}

type distributionCursor struct {
	ID    string `json:"id"`
	Check string `json:"check"`
}

// WriteDistributionPage 在调用方已经核对权限的只读快照中列出文件。游标仅用于同一入口、用户、环境和搜索条件。
func WriteDistributionPage(w http.ResponseWriter, r *http.Request, tx *sql.Tx, actor httpx.Actor) {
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
	items, err := listDistributionFiles(r.Context(), tx, env, pg.Query, after.ID, pg.Limit+1)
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

func listDistributionFiles(ctx context.Context, tx *sql.Tx, env, q, after string, count int) ([]DistributionFile, error) {
	if strings.TrimSpace(env) == "" || count <= 0 || count > httpx.MaxPageSize+1 {
		return nil, errors.New("仓库查询条件无效")
	}
	out := make([]DistributionFile, 0, count)
	// Skip invalid identifiers without losing the next valid row.
	limit := count
	for len(out) < count {
		rows, err := tx.QueryContext(ctx, distributionRows+`
 AND a.id COLLATE "C">$2
 AND ($3='' OR strpos(lower(a.filename),lower($3))>0 OR strpos(lower(a.name),lower($3))>0 OR strpos(lower(a.version),lower($3))>0 OR strpos(lower(a.id),lower($3))>0 OR strpos(lower(a.platform::text),lower($3))>0)
 ORDER BY a.id COLLATE "C" LIMIT $4`, env, after, q, limit)
		if err != nil {
			return nil, err
		}
		n := 0
		for rows.Next() {
			var x Reference
			if err := x.scan(rows); err != nil {
				rows.Close()
				return nil, err
			}
			after = x.ID
			n++
			if len(out) < count && x.usable() {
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

// ResolveDistribution checks a selected package in this environment without
// reading any payload. Actual bytes are verified on the Agent download path.
func ResolveDistribution(ctx context.Context, tx *sql.Tx, env, id, digest string, lock bool) (Reference, error) {
	var x Reference
	if strings.TrimSpace(env) == "" || !ValidDistributionID(id) {
		return x, sql.ErrNoRows
	}
	query := distributionRows + " AND a.id=$2 AND f.sha256=$3"
	if lock {
		query += " FOR SHARE OF a"
	}
	if err := x.scan(tx.QueryRowContext(ctx, query, env, id, digest)); err != nil {
		return x, err
	}
	if !x.usable() {
		return Reference{}, sql.ErrNoRows
	}
	return x, nil
}
