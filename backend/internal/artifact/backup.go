package artifact

import (
	"context"
	"database/sql"
	"errors"
	"io"

	"hiops/internal/objectstore"
	"hiops/internal/store"
)

// PostgreSQL holds the ordered manifest, sizes and digests in database.dump.
// The companion stream contains only referenced, distinct external blocks.
// Source and candidate use byte ordering even when their database locales differ.
type backupBlock struct {
	scope, target, digest, version string
	size                           int
}

func externalBlocks(ctx context.Context, tx *sql.Tx, handle func(backupBlock) error) error {
	if _, err := tx.ExecContext(ctx, `DECLARE external_blocks NO SCROLL CURSOR FOR
 SELECT b.scope,b.target,b.sha256,b.version_id,b.size_bytes FROM artifact_blocks b
 WHERE b.target<>'' AND EXISTS (SELECT 1 FROM artifact_parts p WHERE
 (p.scope,p.target,p.sha256)=(b.scope,b.target,b.sha256))
 ORDER BY b.target COLLATE "C",b.scope COLLATE "C",b.sha256 COLLATE "C"`); err != nil {
		return err
	}
	for {
		rows, err := store.Rows(ctx, tx, func(r *sql.Rows, b *backupBlock) error {
			return r.Scan(&b.scope, &b.target, &b.digest, &b.version, &b.size)
		}, "FETCH FORWARD 128 FROM external_blocks")
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		for _, b := range rows {
			if err := handle(b); err != nil {
				return err
			}
		}
	}
}

// Export requires quiesced writers, as does the database dump it accompanies.
func (s Store) Export(ctx context.Context, dst io.Writer) error {
	return store.ReadSnapshot(ctx, s.DB, func(tx *sql.Tx) error {
		if err := checkManifests(ctx, tx); err != nil {
			return err
		}
		var target string
		var client objectstore.Store
		return externalBlocks(ctx, tx, func(b backupBlock) error {
			if target != b.target {
				var err error
				client, err = remote(ctx, tx, b.target, s.Key)
				if err != nil {
					return err
				}
				target = b.target
			}
			data, err := client.ReadBlock(ctx, key(b.scope, b.digest), b.version, b.size, b.digest)
			if err != nil {
				return errors.Join(ErrStorage, err)
			}
			n, err := dst.Write(data)
			if err == nil && n != len(data) {
				return io.ErrShortWrite
			}
			return err
		})
	})
}

// RestoreLocal is for an isolated, offline candidate only. Rebind every
// manifest, including resumable uploads, without writing to the source bucket.
// A failed restore cannot commit partial data or switch the selected target.
func RestoreLocal(ctx context.Context, db *sql.DB, src io.Reader) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	buf := make([]byte, maxStoredBytes)
	if err := externalBlocks(ctx, tx, func(b backupBlock) error {
		data := buf[:b.size]
		if _, err := io.ReadFull(src, data); err != nil {
			return errors.Join(ErrIntegrity, err)
		}
		if store.SHA256Hex(data) != b.digest {
			return ErrIntegrity
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO artifact_blocks(scope,target,sha256,size_bytes,body)
 VALUES($1,'',$2,$3,$4) ON CONFLICT DO NOTHING`, b.scope, b.digest, b.size, data)
		return err
	}); err != nil {
		return err
	}
	if n, err := io.ReadFull(src, buf[:1]); n != 0 || err != io.EOF {
		return ErrIntegrity
	}
	if _, err := tx.ExecContext(ctx, `UPDATE artifact_files SET store_id=NULL WHERE store_id IS NOT NULL;
 DELETE FROM artifact_blocks WHERE target<>'';
 UPDATE artifact_storage SET store_id=NULL,revision=revision+1 WHERE store_id IS NOT NULL`); err != nil {
		return err
	}
	if err := checkManifests(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// A primary key guarantees distinct, non-negative part numbers. Checking the
// last index, each block's expected length and the count detects gaps too.
func checkManifests(ctx context.Context, tx *sql.Tx) error {
	var bad bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
 SELECT 1 FROM artifact_blocks b WHERE target='' AND encode(sha256(body),'hex')<>b.sha256
 ) OR EXISTS(
 SELECT 1 FROM artifact_files f LEFT JOIN (
 SELECT p.file_id,count(*) AS n,max(p.part_no) AS last,sum(coalesce(p.plain_size,b.size_bytes)) AS bytes,
 max(p.part_no) FILTER (WHERE coalesce(p.plain_size,b.size_bytes)<>$1) AS tail,
 count(*) FILTER (WHERE coalesce(p.plain_size,b.size_bytes)<>$1) AS short,
 count(p.plain_size) AS protected,
 max(coalesce(p.plain_size,b.size_bytes)) AS largest
 FROM artifact_parts p JOIN artifact_blocks b USING(scope,target,sha256)
 GROUP BY p.file_id
 ) x ON x.file_id=f.id WHERE f.size_bytes<>coalesce(x.bytes,0) OR x.last<>x.n-1
 OR x.largest>$1 OR x.protected<>CASE WHEN f.wrapped_key IS NULL THEN 0 ELSE x.n END
 OR x.short>1 OR x.tail<>x.last OR (x.short>0 AND f.sealed_at IS NULL))`, BlockBytes).Scan(&bad)
	if err == nil && bad {
		return ErrIntegrity
	}
	return err
}
