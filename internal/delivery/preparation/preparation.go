package preparation

import (
	"context"
	"database/sql"
	_ "embed"

	"hiops/internal/httpx"
)

//go:embed preparation.sql
var PreparationSchema string

const ConfigPrefix = httpx.LegacyPrefix + "/model/api/deploy/config"

func Lock(ctx context.Context, tx *sql.Tx, scope string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext($1))`, "legacy-delivery/"+scope)
	return err
}
