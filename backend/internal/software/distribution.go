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
	"strconv"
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

// Uploaded rows carry the result of the complete text check. Skip known
// binaries in SQL, before reading any large inline bodies. For other rows
// the list verifies the actual file without buffering it.
const distributionColumns = `SELECT id,name,version,filename,lower(digest),size_bytes,
 storage_kind,storage_location,coalesce(metadata->'distributionText'='true'::jsonb,false),
 coalesce(metadata->>'distributionMtime',''),`

const distributionRows = ` FROM software_artifacts
 WHERE environment_id=$1 AND artifact_type='release' AND size_bytes BETWEEN 1 AND $2
 AND digest ~ '^[0-9a-fA-F]{64}$'
 AND metadata->'distributionText' IS DISTINCT FROM 'false'::jsonb
 AND ((storage_kind='inline' AND octet_length(body)=size_bytes)
   OR (storage_kind='local' AND body IS NULL))`

type distributionRow struct {
	DistributionFile
	kind, location string
	isText         bool
	mtime          string
	body           []byte
}

func (x *distributionRow) scan(row interface{ Scan(...any) error }) error {
	return row.Scan(&x.ID, &x.Software, &x.Version, &x.Name, &x.SHA256, &x.SizeBytes, &x.kind, &x.location, &x.isText, &x.mtime, &x.body)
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
	if x.kind == "inline" {
		return x.isText || matchesText(x.body, x.SHA256)
	}
	f, stat, err := openLocal(x.location, x.SizeBytes)
	if err != nil {
		return false
	}
	defer f.Close()
	if x.isText && strconv.FormatInt(stat.ModTime().UnixNano(), 10) == x.mtime {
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

// ListDistributionFiles 按编号顺序列出 after 之后最多 count 个能分发的文件。
func ListDistributionFiles(ctx context.Context, tx *sql.Tx, env, q, after string, count, maxBytes int) ([]DistributionFile, error) {
	if strings.TrimSpace(env) == "" || count <= 0 || count > 201 {
		return nil, errors.New("仓库查询条件无效")
	}
	out := make([]DistributionFile, 0, count)
	// Uploaded files usually fill a page in one read. If disk entries
	// are missing, scan ahead in batches even when only one slot remains.
	limit := count
	for len(out) < count {
		rows, err := tx.QueryContext(ctx, distributionColumns+`
 CASE WHEN storage_kind='inline' AND (metadata->'distributionText') IS DISTINCT FROM 'true'::jsonb THEN body END`+distributionRows+`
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
			// Retain only metadata, even when many inline bodies need a read.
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
	if err := x.scan(tx.QueryRowContext(ctx, distributionColumns+"body"+distributionRows+" AND id=$3", env, maxBytes, id)); err != nil {
		return nil, err
	}
	if !x.usable() || x.SHA256 != digest {
		return nil, sql.ErrNoRows
	}
	content := x.body
	if x.kind == "local" {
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
