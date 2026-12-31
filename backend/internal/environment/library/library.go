// Package library stores files by environment and key. Within an environment,
// the same file is addressed as s3://delivery/<key>.
package library

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"hiops/internal/store"
)

const (
	// Scheme starts the address of every file.
	Scheme = "s3://delivery/"
	// MaxBytes is the largest value of a PostgreSQL column, which counts its
	// own four-byte header.
	MaxBytes int64 = 1<<30 - 5

	maxKeyBytes = 4096
	chunkBytes  = 512 << 10
)

// Queryer is a pool or transaction.
type Queryer interface {
	store.Queryer
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

var ErrTooLarge = errors.New("文件超过大小上限")

// Entry is a file or a folder. A folder only exists through the files in it,
// ends in a slash and shows the time of its latest change.
type Entry struct {
	Key      string
	Folder   bool
	Modified time.Time
	Size     int64
	SHA256   string
}

// ValidKey reports whether key can name a file: a relative path without empty,
// dot, padded or invisible parts.
func ValidKey(key string) bool {
	if key == "" || len(key) > maxKeyBytes || !utf8.ValidString(key) || strings.ContainsRune(key, '\\') ||
		strings.ContainsFunc(key, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
		return false
	}
	for part := range strings.SplitSeq(key, "/") {
		if part == "" || part == "." || part == ".." || strings.TrimSpace(part) != part {
			return false
		}
	}
	return true
}

// ValidFolder reports whether prefix names a folder. The empty prefix is the
// top of the library.
func ValidFolder(prefix string) bool {
	name, ok := strings.CutSuffix(prefix, "/")
	return prefix == "" || ok && ValidKey(name)
}

// List returns the direct children of a folder, folders first.
func List(ctx context.Context, q Queryer, env, folder string, offset, limit int) ([]Entry, error) {
	return store.Rows(ctx, q, func(row *sql.Rows, to *Entry) error {
		return row.Scan(&to.Key, &to.Folder, &to.Modified, &to.Size, &to.SHA256)
	}, `SELECT $2||child,folder,max(updated_at),
 coalesce(max(size) FILTER (WHERE NOT folder),0),coalesce(max(digest) FILTER (WHERE NOT folder),'')
 FROM (SELECT updated_at,octet_length(contents) AS size,encode(sha256,'hex') AS digest,position('/' in rest)>0 AS folder,
  CASE WHEN position('/' in rest)>0 THEN split_part(rest,'/',1)||'/' ELSE rest END AS child
  FROM delivery_files,substr(key,length($2)+1) AS rest WHERE environment_id=$1 AND starts_with(key,$2)) children
 GROUP BY child,folder ORDER BY folder DESC,child COLLATE "C" OFFSET $3 LIMIT $4`, env, folder, offset, limit)
}

// Find returns the entry of one file, or sql.ErrNoRows.
func Find(ctx context.Context, q Queryer, env, key string) (Entry, error) {
	e := Entry{Key: key}
	return e, q.QueryRowContext(ctx, `SELECT updated_at,octet_length(contents),encode(sha256,'hex')
 FROM delivery_files WHERE environment_id=$1 AND key=$2`, env, key).Scan(&e.Modified, &e.Size, &e.SHA256)
}

// Open reads the content of a file Find returned, piece by piece. The reader
// fails when the file is replaced or deleted in the meantime.
func Open(ctx context.Context, q Queryer, env string, file Entry) io.Reader {
	return &reader{ctx: ctx, q: q, env: env, file: file}
}

type reader struct {
	env    string
	ctx    context.Context
	q      Queryer
	file   Entry
	offset int64
	chunk  []byte
}

func (r *reader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if len(r.chunk) == 0 {
		if r.offset == r.file.Size {
			return 0, io.EOF
		}
		digest, err := hex.DecodeString(r.file.SHA256)
		if err != nil {
			return 0, err
		}
		err = r.q.QueryRowContext(r.ctx, `SELECT substring(contents FROM $4 FOR $5) FROM delivery_files
 WHERE environment_id=$1 AND key=$2 AND sha256=$3`, r.env, r.file.Key, digest, r.offset+1, chunkBytes).Scan(&r.chunk)
		if errors.Is(err, sql.ErrNoRows) || err == nil && len(r.chunk) == 0 {
			return 0, io.ErrUnexpectedEOF
		}
		if err != nil {
			return 0, err
		}
		r.offset += int64(len(r.chunk))
	}
	n := copy(p, r.chunk)
	r.chunk = r.chunk[n:]
	return n, nil
}

// Save creates or replaces a file once all size bytes have arrived. A
// transaction can save one file.
func Save(ctx context.Context, tx *sql.Tx, env, owner, key string, body io.Reader, size int64) error {
	if size > MaxBytes {
		return ErrTooLarge
	}
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE delivery_file_parts(n bigint PRIMARY KEY,contents bytea NOT NULL) ON COMMIT DROP`); err != nil {
		return err
	}
	chunk := make([]byte, min(size, chunkBytes))
	for offset := int64(0); offset < size; {
		part := chunk[:min(size-offset, chunkBytes)]
		if _, err := io.ReadFull(body, part); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO pg_temp.delivery_file_parts VALUES($1,$2)`, offset, part); err != nil {
			return err
		}
		offset += int64(len(part))
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO delivery_files(environment_id,key,contents,sha256,updated_by)
 SELECT $1,$2,contents,sha256(contents),$3 FROM (SELECT coalesce(string_agg(contents,''::bytea ORDER BY n),''::bytea) AS contents FROM pg_temp.delivery_file_parts) body
 ON CONFLICT(environment_id,key) DO UPDATE SET contents=excluded.contents,sha256=excluded.sha256,updated_by=excluded.updated_by,updated_at=now()`, env, key, owner)
	return err
}

// Delete removes one file.
func Delete(ctx context.Context, tx *sql.Tx, env, key string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM delivery_files WHERE environment_id=$1 AND key=$2`, env, key)
	return err
}
