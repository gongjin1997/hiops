package software

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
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

	errStoredContent = errors.New("制品内容缺失或大小不符")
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
		if body == nil {
			return nil, errStoredContent
		}
		return inlineContent{bytes.NewReader(body)}, nil
	}
	if location == "" {
		return nil, errStoredContent
	}
	f, err := os.Open(location)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() != size {
		_ = f.Close()
		return nil, errors.Join(errStoredContent, err)
	}
	return f, nil
}

// 只列上传到软件仓库的制品。上传后不能改，摘要在上传时算好。
const distributionRows = `SELECT id,name,version,filename,lower(digest),coalesce(octet_length(body),size_bytes),
 storage_kind,storage_location,CASE WHEN storage_kind='inline' THEN body END
 FROM software_artifacts WHERE environment_id=$1 AND artifact_type='release' AND storage_kind IN ('inline','local')
 AND coalesce(octet_length(body),size_bytes) BETWEEN 1 AND $2`

type distributionRow struct {
	DistributionFile
	kind, location string
	body           []byte
}

func (x *distributionRow) scan(row interface{ Scan(...any) error }) error {
	return row.Scan(&x.ID, &x.Software, &x.Version, &x.Name, &x.SHA256, &x.SizeBytes, &x.kind, &x.location, &x.body)
}

// usable 看编号和文件名能不能拿去分发。
func (x *distributionRow) usable() bool {
	return ValidDistributionID(x.ID) && strings.TrimSpace(x.Name) != "" && x.Name != "." && x.Name != ".." &&
		!strings.ContainsAny(x.Name, "/\\:?#") && strings.IndexFunc(x.Name, unicode.IsControl) < 0
}

const textProbe = 64 << 10

// looksText 读开头一段判断是不是文本，列表里不出现安装包这类文件。整个文件在分发前再核对一遍。
func (x *distributionRow) looksText() bool {
	f, err := OpenStored(x.kind, x.location, x.SizeBytes, x.body)
	if err != nil {
		return false
	}
	defer f.Close()
	head, err := io.ReadAll(io.LimitReader(f, textProbe))
	if err != nil || bytes.IndexByte(head, 0) >= 0 {
		return false
	}
	if int64(len(head)) < x.SizeBytes {
		// 最后一个字可能被截断。
		for n := 0; n < utf8.UTFMax && len(head) > 0; n++ {
			if r, size := utf8.DecodeLastRune(head); r != utf8.RuneError || size > 1 {
				break
			}
			head = head[:len(head)-1]
		}
	}
	return utf8.Valid(head)
}

// ListDistributionFiles 按编号顺序列出 after 之后最多 count 个能分发的文件。
func ListDistributionFiles(ctx context.Context, tx *sql.Tx, env, q, after string, count, maxBytes int) ([]DistributionFile, error) {
	if strings.TrimSpace(env) == "" || count <= 0 || count > 201 {
		return nil, errors.New("仓库查询条件无效")
	}
	out := make([]DistributionFile, 0, count)
	for len(out) < count {
		batch, err := distributionBatch(ctx, tx, env, q, after, maxBytes)
		if err != nil {
			return nil, err
		}
		for i := range batch {
			after = batch[i].ID
			if len(out) < count && batch[i].usable() && batch[i].looksText() {
				out = append(out, batch[i].DistributionFile)
			}
		}
		if len(batch) < distributionBatchSize {
			break
		}
	}
	return out, nil
}

const distributionBatchSize = 32

func distributionBatch(ctx context.Context, tx *sql.Tx, env, q, after string, maxBytes int) ([]distributionRow, error) {
	rows, err := tx.QueryContext(ctx, distributionRows+` AND id COLLATE "C">$3
 AND ($4='' OR strpos(lower(filename),lower($4))>0 OR strpos(lower(name),lower($4))>0 OR strpos(lower(id),lower($4))>0)
 ORDER BY id COLLATE "C" LIMIT $5`, env, maxBytes, after, q, distributionBatchSize)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []distributionRow
	for rows.Next() {
		var x distributionRow
		if err = x.scan(rows); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// ResolveDistributionText 读出整个文件，核对选择时记下的摘要。别的环境的、不是文本的、内容对不上的，都当作没有。
func ResolveDistributionText(ctx context.Context, tx *sql.Tx, env, id, digest string, maxBytes int) ([]byte, error) {
	if strings.TrimSpace(env) == "" || !ValidDistributionID(id) {
		return nil, sql.ErrNoRows
	}
	var x distributionRow
	if err := x.scan(tx.QueryRowContext(ctx, distributionRows+" AND id=$3", env, maxBytes, id)); err != nil {
		return nil, err
	}
	if !x.usable() {
		return nil, sql.ErrNoRows
	}
	f, err := OpenStored(x.kind, x.location, x.SizeBytes, x.body)
	if err != nil {
		return nil, sql.ErrNoRows
	}
	defer f.Close()
	content, err := io.ReadAll(f)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(content)
	if hex.EncodeToString(sum[:]) != digest || x.SHA256 != digest || !utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0 {
		return nil, sql.ErrNoRows
	}
	return content, nil
}
