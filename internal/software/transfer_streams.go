package software

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/store"
	"io"
)

// PostgreSQL varlena allocation includes the four-byte value header.
const MaxFileBytes int64 = (1 << 30) - 5

var ErrFileTooLarge = errors.New("文件超过本地存储容量")

// SaveStream replaces an environment file only when every byte has arrived.
// Each PostgreSQL connection owns its temporary chunks until transaction end.
func SaveStream(ctx context.Context, tx *sql.Tx, app, user, filename string, reader io.Reader, length int64) error {
	name, err := logicalPath(filename)
	if err != nil {
		return err
	}
	if app == "" || user == "" {
		return errors.New("缺少文件所属环境或用户")
	}
	if err := StageStream(ctx, tx, reader, length); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`transfer_file(appid,pathname,contents,sha256,owner_id)
 SELECT $1,$2,body,sha256(body),$3 FROM (SELECT coalesce(string_agg(contents,''::bytea ORDER BY n),''::bytea) body FROM pg_temp.`+store.LegacyTablePrefix+`incoming_parts) payload
 ON CONFLICT(appid,pathname) DO UPDATE SET contents=excluded.contents,sha256=excluded.sha256,owner_id=excluded.owner_id,updated_at=now()`, app, name, user)
	return err
}

// StageStream writes complete bounded bytes into a transaction-local table.
// A consumer can insert its own immutable snapshot from temporary incoming parts table
// ordered by n, in the same transaction, without publishing a library file.
func StageStream(ctx context.Context, tx *sql.Tx, reader io.Reader, length int64) error {
	if length > MaxFileBytes {
		return ErrFileTooLarge
	}
	if _, err := tx.ExecContext(ctx, `CREATE TEMP TABLE IF NOT EXISTS `+store.LegacyTablePrefix+`incoming_parts(n integer PRIMARY KEY,contents bytea NOT NULL) ON COMMIT DROP`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "TRUNCATE pg_temp."+store.LegacyTablePrefix+"incoming_parts"); err != nil {
		return err
	}
	buf := make([]byte, 512<<10)
	var count int64
	for index := 0; ; index++ {
		n, e := reader.Read(buf)
		count += int64(n)
		if count > MaxFileBytes {
			return ErrFileTooLarge
		}
		if n > 0 {
			if _, err := tx.ExecContext(ctx, "INSERT INTO pg_temp."+store.LegacyTablePrefix+"incoming_parts VALUES($1,$2)", index, buf[:n]); err != nil {
				return err
			}
		}
		if e == io.EOF {
			break
		}
		if e != nil {
			return e
		}
		if n == 0 {
			return io.ErrNoProgress
		}
		if e = ctx.Err(); e != nil {
			return e
		}
	}
	if length >= 0 && length != count {
		return io.ErrUnexpectedEOF
	}
	return nil
}
