package software

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"hiops/internal/agentproto"
)

// DistributionFile is the only public projection of a verified repository file.
type DistributionFile struct {
	ID        string `json:"id" label:"仓库文件编号" required:"true"`
	Name      string `json:"name" label:"文件名" required:"true"`
	SHA256    string `json:"sha256" label:"实际内容摘要" required:"true" pattern:"^[a-f0-9]{64}$"`
	SizeBytes int64  `json:"sizeBytes" label:"实际字节数" required:"true" minimum:"0" maximum:"33554432"`
}

// Only join registered, application-owned material already present in this
// environment's transfer table. Never dereference a catalog location as a URL
// or open it on the server. The delivery library has separate access rules.
const distributionRows = `SELECT a.id,a.filename,a.storage_location,a.digest,a.size_bytes,f.sha256,f.contents
 FROM software_artifacts a JOIN software_transfer_files f
 ON f.appid=a.app_id AND f.pathname=CASE WHEN left(a.storage_location,1)='/' THEN a.storage_location ELSE '/'||a.storage_location END
 WHERE a.app_id=$1 AND a.project_id=$1 AND a.artifact_type IN ('repository','manual_upload')
 AND a.storage_kind IN ('local','object_store') AND octet_length(f.contents)<=$2
 AND NOT starts_with(f.pathname,'/delivery/')`

var distributionID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// ValidDistributionID accepts a repository identity, never a path or attachment reference.
func ValidDistributionID(id string) bool {
	return id != "." && id != ".." && distributionID.MatchString(id)
}

type distributionRow struct {
	id, filename, location, digest string
	size                           int64
	transferDigest, content        []byte
}

func (x *distributionRow) scan(row interface{ Scan(...any) error }) error {
	return row.Scan(&x.id, &x.filename, &x.location, &x.digest, &x.size, &x.transferDigest, &x.content)
}

// SaveFile can leave the catalog digest and size unset. The transfer SHA-256
// is mandatory. A legacy MD5 is only an additional catalog consistency check.
func (x distributionRow) verified() (DistributionFile, bool) {
	key, err := logicalPath(x.location)
	if err != nil || !agentproto.ValidOperationPath(key) || key != "/"+strings.TrimPrefix(x.location, "/") ||
		strings.ContainsAny(key, ":?#") || !ValidDistributionID(x.id) || strings.TrimSpace(x.filename) == "" ||
		x.filename == "." || x.filename == ".." || strings.ContainsAny(x.filename, "/\\:?#") || strings.IndexFunc(x.filename, unicode.IsControl) >= 0 ||
		(x.size != 0 && x.size != int64(len(x.content))) || !utf8.Valid(x.content) || bytes.IndexByte(x.content, 0) >= 0 {
		return DistributionFile{}, false
	}
	sum := sha256.Sum256(x.content)
	if !bytes.Equal(sum[:], x.transferDigest) {
		return DistributionFile{}, false
	}
	digest := hex.EncodeToString(sum[:])
	if x.digest != "" && !strings.EqualFold(x.digest, digest) {
		legacy := md5.Sum(x.content)
		if !strings.EqualFold(x.digest, hex.EncodeToString(legacy[:])) {
			return DistributionFile{}, false
		}
	}
	return DistributionFile{ID: x.id, Name: x.filename, SHA256: digest, SizeBytes: int64(len(x.content))}, true
}

// ListDistributionFiles reads at most count valid metadata entries. A cursor
// limits bytes buffered by the driver while invalid rows are skipped.
func ListDistributionFiles(ctx context.Context, tx *sql.Tx, app, q, after string, count, maxBytes int) ([]DistributionFile, error) {
	if strings.TrimSpace(app) == "" || count <= 0 || count > 201 {
		return nil, errors.New("invalid repository query")
	}
	_, err := tx.ExecContext(ctx, `DECLARE repository_files NO SCROLL CURSOR FOR `+distributionRows+`
 AND a.id COLLATE "C">$3 AND ($4='' OR strpos(lower(a.filename),lower($4))>0 OR strpos(lower(a.id),lower($4))>0)
 ORDER BY a.id COLLATE "C"`, app, maxBytes, after, q)
	if err != nil {
		return nil, err
	}
	out := make([]DistributionFile, 0, count)
	for len(out) < count {
		rows, err := tx.QueryContext(ctx, "FETCH FORWARD 8 FROM repository_files")
		if err != nil {
			return nil, err
		}
		n := 0
		for len(out) < count && rows.Next() {
			n++
			var x distributionRow
			if err = x.scan(rows); err != nil {
				rows.Close()
				return nil, err
			}
			if it, ok := x.verified(); ok {
				out = append(out, it)
			}
		}
		if err = rows.Close(); err != nil {
			return nil, err
		}
		if err = rows.Err(); err != nil {
			return nil, err
		}
		if n < 8 {
			break
		}
	}
	return out, nil
}

// ResolveDistributionText checks the pinned digest against the exact bytes
// returned to the caller. Missing, foreign and stale records look the same.
func ResolveDistributionText(ctx context.Context, tx *sql.Tx, app, id, digest string, maxBytes int) ([]byte, error) {
	if strings.TrimSpace(app) == "" || !ValidDistributionID(id) {
		return nil, sql.ErrNoRows
	}
	var x distributionRow
	if err := x.scan(tx.QueryRowContext(ctx, distributionRows+" AND a.id=$3", app, maxBytes, id)); err != nil {
		return nil, err
	}
	it, ok := x.verified()
	if !ok || it.SHA256 != digest {
		return nil, sql.ErrNoRows
	}
	return x.content, nil
}
