package configcenter

import (
	"context"
	"database/sql"
)

// TryLockDeploymentConfigs takes the write lock on the configuration of the
// selected environment. A step that cannot have it now retries later.
func TryLockDeploymentConfigs(ctx context.Context, tx *sql.Tx) (bool, error) {
	var acquired bool
	err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(659,('config_labels'::regclass::oid::bigint-2147483648)::integer)`).Scan(&acquired)
	return acquired, err
}
