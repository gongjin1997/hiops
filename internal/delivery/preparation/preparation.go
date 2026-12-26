package preparation

import (
	"context"
	"database/sql"
	_ "embed"
)

//go:embed preparation.sql
var PreparationSchema string

func Lock(ctx context.Context, tx *sql.Tx, scope string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "legacy-delivery/"+scope)
	return err
}
