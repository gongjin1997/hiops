package rotate

import (
	"context"
	"database/sql"
	"fmt"

	"hiops/internal/environment/dbconn"
	"hiops/internal/keyring"
)

const databaseConnectionStore = "env_database_connections"

type databaseConnectionRow struct {
	dbconn.Connection
	sealed []byte
}

// The selection suffix is fixed by each of the two callers. Verification
// scans every row, including those already carrying the active header.
func scanDatabaseConnections(ctx context.Context, tx *sql.Tx, suffix string, visit func(databaseConnectionRow) error, args ...any) error {
	rows, err := tx.QueryContext(ctx, `SELECT env_id,id,name,dbname,revision,sealed FROM env_database_connections`+suffix, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var row databaseConnectionRow
		if err := rows.Scan(&row.Env, &row.ID, &row.Name, &row.DBName, &row.Revision, &row.sealed); err != nil {
			return err
		}
		if err := visit(row); err != nil {
			return err
		}
	}
	return rows.Err()
}

func rotateDatabaseConnections(ctx context.Context, db *sql.DB, schema string, kr *keyring.Keyring, batch int) (int64, error) {
	hdr := keyring.Header(kr.Active())
	return runBatches(ctx, func() (int, error) {
		tx, err := beginScopedTx(ctx, db, schema, false)
		if err != nil {
			return 0, err
		}
		defer tx.Rollback()
		if ok, err := tableExists(ctx, tx, databaseConnectionStore); err != nil || !ok {
			return 0, err
		}
		// Wait for a concurrent edit instead of reporting success with a locked
		// old row skipped. Committed batches drop out of the next selection.
		var todo []databaseConnectionRow
		err = scanDatabaseConnections(ctx, tx, `
 WHERE substring(sealed FROM 1 FOR $1) IS DISTINCT FROM $2
 ORDER BY id LIMIT $3 FOR UPDATE`, func(row databaseConnectionRow) error {
			owner := row.CredentialBinding()
			plain, err := kr.Open(owner, row.sealed)
			if err != nil {
				return fmt.Errorf("表 env_database_connections 记录 id=%s 凭据无法解开，轮换已停止", row.ID)
			}
			row.sealed = kr.Seal(owner, plain)
			clear(plain)
			todo = append(todo, row)
			return nil
		}, len(hdr), hdr, batch)
		if err != nil {
			return 0, err
		}
		for _, row := range todo {
			result, err := tx.ExecContext(ctx, `UPDATE env_database_connections SET sealed=$1
 WHERE env_id=$2 AND id=$3 AND revision=$4`, row.sealed, row.Env, row.ID, row.Revision)
			if err != nil {
				return 0, err
			}
			if n, err := result.RowsAffected(); err != nil || n != 1 {
				return 0, fmt.Errorf("数据库连接轮换写入失败，记录 id=%s", row.ID)
			}
		}
		if err := tx.Commit(); err != nil {
			return 0, err
		}
		return len(todo), nil
	})
}
