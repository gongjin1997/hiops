package keyring

import (
	"context"
	"database/sql"
	"fmt"
)

// Schema creates the example table. In the platform every encrypted field
// is listed once (table, key column, how its owner string is built, value
// column) and Rotate walks each of them.
const Schema = `
CREATE TABLE credentials (
 id bigserial PRIMARY KEY,
 owner text NOT NULL,
 sealed bytea NOT NULL
);`

// RotateBatch rewraps up to batch values not yet sealed with the active
// key, in one transaction. A value that does not open stops the rotation
// with its row named: skipping it would leave data that the next key
// removal makes unreadable.
func RotateBatch(ctx context.Context, db *sql.DB, k *Keyring, batch int) (int, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	header := Header(k.Active())
	rows, err := tx.QueryContext(ctx, `SELECT id, owner, sealed FROM credentials
 WHERE substring(sealed FROM 1 FOR $1) IS DISTINCT FROM $2
 ORDER BY id LIMIT $3 FOR UPDATE SKIP LOCKED`, len(header), header, batch)
	if err != nil {
		return 0, err
	}
	type row struct {
		id     int64
		owner  string
		sealed []byte
	}
	var todo []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.owner, &r.sealed); err != nil {
			rows.Close()
			return 0, err
		}
		todo = append(todo, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, r := range todo {
		plaintext, err := k.Open(r.owner, r.sealed)
		if err != nil {
			return 0, fmt.Errorf("凭据 %d（%s）无法解开，轮换已停止：%w", r.id, r.owner, err)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE credentials SET sealed=$2 WHERE id=$1`, r.id, k.Seal(r.owner, plaintext)); err != nil {
			return 0, err
		}
	}
	return len(todo), tx.Commit()
}

// Rotate rewraps every value with the active key, batch rows per
// transaction. After an interruption, run it again: rows already rewrapped
// are not selected. Write the returned count to the platform audit.
func Rotate(ctx context.Context, db *sql.DB, k *Keyring, batch int) (int, error) {
	total := 0
	for {
		n, err := RotateBatch(ctx, db, k, batch)
		total += n
		if err != nil || n == 0 {
			return total, err
		}
	}
}
