package configcenter

import (
	"context"
	"database/sql"
	"errors"
)

// Each environment has its own label relation. Label moves and deployment
// updates need exclusive access. Ordinary edits still run concurrently.
const configLockKey = "(659,('config_labels'::regclass::oid::bigint-2147483648)::integer)"

func TryLockDeploymentConfigs(ctx context.Context, tx *sql.Tx) (bool, error) {
	var acquired bool
	err := tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock"+configLockKey).Scan(&acquired)
	return acquired, err
}

var errConfigBusy = errors.New("configuration is being updated")

func beginConfigWrite(ctx context.Context, db *sql.DB, opts *sql.TxOptions, exclusive bool) (*sql.Tx, error) {
	tx, err := db.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	var acquired bool
	if exclusive {
		acquired, err = TryLockDeploymentConfigs(ctx, tx)
	} else {
		err = tx.QueryRowContext(ctx, "SELECT pg_try_advisory_xact_lock_shared"+configLockKey).Scan(&acquired)
	}
	if err != nil || !acquired {
		_ = tx.Rollback()
		if err != nil {
			return nil, err
		}
		return nil, errConfigBusy
	}
	return tx, nil
}
