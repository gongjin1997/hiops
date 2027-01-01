// Package library stores files by environment and key. Within an environment,
// the same file is addressed as s3://delivery/<key>.
package library

import (
	"context"
	"database/sql"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"hiops/internal/artifact"
	"hiops/internal/store"
)

const (
	// Scheme starts the address of every file.
	Scheme      = "s3://delivery/"
	maxKeyBytes = 4096
	Purpose     = "delivery-file"
)

// Entry is a file or a folder. A folder only exists through the files in it,
// ends in a slash and shows the time of its latest change.
type Entry struct {
	FileID   string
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
func List(ctx context.Context, q artifact.Queryer, env, folder string, offset, limit int) ([]Entry, error) {
	return store.Rows(ctx, q, func(row *sql.Rows, to *Entry) error {
		return row.Scan(&to.Key, &to.Folder, &to.Modified, &to.Size, &to.SHA256)
	}, `SELECT $2||child,folder,max(updated_at),
 coalesce(max(size) FILTER (WHERE NOT folder),0),coalesce(max(digest) FILTER (WHERE NOT folder),'')
 FROM (SELECT updated_at,f.size_bytes AS size,f.sha256 AS digest,position('/' in rest)>0 AS folder,
  CASE WHEN position('/' in rest)>0 THEN split_part(rest,'/',1)||'/' ELSE rest END AS child
  FROM delivery_files d JOIN artifact_files f ON f.id=d.file_id,substr(key,length($2)+1) AS rest WHERE d.environment_id=$1 AND starts_with(key,$2)) children
 GROUP BY child,folder ORDER BY folder DESC,child COLLATE "C" OFFSET $3 LIMIT $4`, env, folder, offset, limit)
}

// Find returns the entry of one file, or sql.ErrNoRows.
func Find(ctx context.Context, q artifact.Queryer, env, key string) (Entry, error) {
	e := Entry{Key: key}
	err := q.QueryRowContext(ctx, `SELECT d.updated_at,f.id,f.size_bytes,f.sha256 FROM delivery_files d
 JOIN artifact_files f ON f.id=d.file_id WHERE d.environment_id=$1 AND d.key=$2`, env, key).Scan(&e.Modified, &e.FileID, &e.Size, &e.SHA256)
	return e, err
}

// Save changes the key only after the upload is complete. The caller holds
// the environment lock and has already compared the previous ETag.
func Save(ctx context.Context, tx *sql.Tx, env, owner, key, uploadID string) error {
	file, err := artifact.Publish(ctx, tx, artifact.Owner{Env: env, Actor: owner, Purpose: Purpose}, uploadID)
	if err != nil {
		return err
	}
	if err = retire(ctx, tx, env, key); err != nil {
		return err
	}
	return store.RequireOne(tx.ExecContext(ctx, `INSERT INTO delivery_files(environment_id,key,file_id,updated_by)
 VALUES($1,$2,$3,$4) ON CONFLICT(environment_id,key) DO UPDATE SET file_id=excluded.file_id,updated_by=excluded.updated_by,updated_at=now()`, env, key, file.ID, owner))
}

// Keep old immutable manifests briefly for readers that already opened them.
func retire(ctx context.Context, tx *sql.Tx, env, key string) error {
	_, err := tx.ExecContext(ctx, `UPDATE artifact_files SET retired_at=now() WHERE id=(
 SELECT file_id FROM delivery_files WHERE environment_id=$1 AND key=$2) AND scope=$1`, env, key)
	return err
}

func Delete(ctx context.Context, tx *sql.Tx, env, key string) error {
	if err := retire(ctx, tx, env, key); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM delivery_files WHERE environment_id=$1 AND key=$2`, env, key)
	return err
}
