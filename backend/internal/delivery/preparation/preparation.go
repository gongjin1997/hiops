package preparation

import (
	"context"
	"database/sql"
	_ "embed"
)

//go:embed preparation.sql
var PreparationSchema string

// LockParameters keeps two writers from changing the environment parameters at once.
func LockParameters(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "legacy-delivery/parameters")
	return err
}
