package objectstore

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/store"
	"io"
	"strconv"
	"strings"
	"time"
)

func nativeName(prefix string) string {
	// Prefixes are fixed identifiers and the suffix is an unsigned integer.
	return prefix + strconv.FormatUint(nativeSequence.Add(1), 10)
}

type nativeReader struct {
	ctx       context.Context
	tx        *sql.Tx
	name      string
	ownTx     bool
	closed    bool
	contents  []byte
	remaining int64
}

func (o ObjectStore) nativeOpen(ctx context.Context, bucket, key string, maxSize int64) (io.ReadCloser, int64, error) {
	pathname, err := o.nativePath(bucket, key, false)
	if err != nil {
		return nil, 0, err
	}
	n := o.native
	tx := n.tx
	own := tx == nil
	if own {
		tx, err = n.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return nil, 0, err
		}
	}
	name := nativeName("hiops_object_read_")
	// This cursor retains the initial MVCC snapshot in READ COMMITTED.
	// FETCH completes each query before the caller can write on the same tx.
	_, err = tx.ExecContext(ctx, "DECLARE "+name+` NO SCROLL CURSOR FOR
 SELECT total, CASE WHEN total <= $4 THEN substring(contents FROM position FOR $3::integer) ELSE ''::bytea END
 FROM (
  SELECT f.contents, octet_length(f.contents) AS total, chunk.position
  FROM `+store.LegacyTablePrefix+`transfer_file f
  CROSS JOIN LATERAL generate_series(1,
   CASE WHEN octet_length(f.contents) <= $4 THEN greatest(1,octet_length(f.contents)) ELSE 1 END,
   $3::integer) AS chunk(position)
  WHERE f.appid=$1 AND f.pathname=$2
  ORDER BY chunk.position OFFSET 0
 ) ordered
 ORDER BY position`, n.app, pathname, nativeChunk, maxSize)
	if err != nil {
		if own {
			_ = tx.Rollback()
		}
		return nil, 0, err
	}
	r := &nativeReader{ctx: ctx, tx: tx, name: name, ownTx: own}
	var size int64
	err = tx.QueryRowContext(ctx, "FETCH NEXT FROM "+name).Scan(&size, &r.contents)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrObjectNotFound
	}
	if err == nil && size > maxSize {
		err = ErrObjectTooLarge
	}
	if err != nil {
		return nil, 0, errors.Join(err, r.Close())
	}
	r.remaining = size
	return r, size, nil
}

func (r *nativeReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if r.remaining == 0 {
		return 0, io.EOF
	}
	if r.closed {
		return 0, io.ErrClosedPipe
	}
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if len(r.contents) == 0 {
		var size int64
		err := r.tx.QueryRowContext(r.ctx, "FETCH NEXT FROM "+r.name).Scan(&size, &r.contents)
		if errors.Is(err, sql.ErrNoRows) || err == nil && len(r.contents) == 0 {
			return 0, io.ErrUnexpectedEOF
		}
		if err != nil {
			return 0, err
		}
	}
	used := copy(p, r.contents)
	r.contents = r.contents[used:]
	r.remaining -= int64(used)
	return used, nil
}

func (r *nativeReader) Close() error {
	if r.closed {
		return nil
	}
	r.closed, r.contents = true, nil
	if r.ownTx {
		err := r.tx.Rollback()
		if errors.Is(err, sql.ErrTxDone) {
			return nil
		}
		return err
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(r.ctx), 5*time.Second)
	defer cancel()
	_, err := r.tx.ExecContext(cleanup, "CLOSE "+r.name)
	if errors.Is(err, sql.ErrTxDone) {
		return nil
	}
	return err
}

func (o ObjectStore) nativeDirectory(ctx context.Context, bucket, prefix string) ([]DirectoryEntry, error) {
	pathname, err := o.nativePath(bucket, prefix, true)
	if err != nil {
		return nil, err
	}
	rows, err := o.native.queries().QueryContext(ctx, `SELECT pathname,updated_at FROM `+store.LegacyTablePrefix+`transfer_file
 WHERE appid=$1 AND starts_with(pathname,$2) ORDER BY pathname COLLATE "C"`, o.native.app, pathname)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	folders, files := []DirectoryEntry{}, []DirectoryEntry{}
	seen := map[string]bool{}
	for rows.Next() {
		var path string
		var modified time.Time
		if err := rows.Scan(&path, &modified); err != nil {
			return nil, err
		}
		key := strings.TrimPrefix(path, nativeRoot)
		if !validNativeKey(key) {
			continue
		}
		child, _, folder := strings.Cut(strings.TrimPrefix(key, prefix), "/")
		if folder {
			folderKey := prefix + child + "/"
			if !seen[folderKey] {
				seen[folderKey] = true
				folders = append(folders, DirectoryEntry{Key: folderKey, Folder: true})
			}
		} else {
			files = append(files, DirectoryEntry{Key: key, Modified: modified})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return append(folders, files...), nil
}

func (o ObjectStore) nativeRootPrefixes(ctx context.Context, bucket string) ([]string, error) {
	entries, err := o.nativeDirectory(ctx, bucket, "")
	if err != nil {
		return nil, err
	}
	prefixes := []string{}
	for _, entry := range entries {
		if entry.Folder {
			prefixes = append(prefixes, entry.Key)
		}
	}
	return prefixes, nil
}
