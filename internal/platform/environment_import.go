package platform

import (
	"context"
	"database/sql"
	"errors"
)

// ImportTarget selects a business schema without starting the service or any
// of its workers. An empty Environment keeps the original installed DB path.
type ImportTarget struct {
	Environment, InstalledEnvironment, InstalledApp string
	Check                                           bool
}

func (target ImportTarget) Run(ctx context.Context, db *sql.DB, apply func(*sql.Tx, string) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	installed := target.InstalledEnvironment
	if installed == "" {
		installed = defaultInstalledEnvironment
	}
	if target.Environment != "" {
		var existing string
		err = tx.QueryRowContext(ctx, "SELECT id FROM projects WHERE id=$1 FOR SHARE", target.Environment).Scan(&existing)
		if errors.Is(err, sql.ErrNoRows) {
			return errors.New("指定的目标环境不存在")
		}
		if err != nil {
			return err
		}
	}
	if target.Environment == "" || target.Environment == installed {
		app := target.InstalledApp
		if app == "" {
			app = installed
		}
		err = apply(tx, app)
	} else {
		_, namespace, prepareErr := prepareEnvironmentStorage(ctx, tx, target.Environment)
		if prepareErr != nil {
			return prepareErr
		}
		err = withEnvironmentTables(ctx, tx, namespace, func() error { return apply(tx, target.Environment) })
	}
	if err != nil || target.Check {
		return err
	}
	return tx.Commit()
}
