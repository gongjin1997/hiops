package catalog

import (
	"context"
	"database/sql"
)

const (
	processCatalog     = "cmdb_process_t"
	hostProcessCatalog = "cmdb_host_process_t"
	bizCatalog         = "cmdb_biz_group_t"
	tableViewCatalog   = "cmdb_model_table_show_t"
)

func CatalogLockKey(app string) string { return "cmdb-catalog:" + app }

func CatalogLock(ctx context.Context, tx *sql.Tx, app string) error {
	_, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", CatalogLockKey(app))
	return err
}

func AssetChanges(d doc, actor string, created bool) {
	d["last_updated_by"], d["last_updated_date"] = actor, Stamp()
	if created {
		d["created_by"], d["created_date"] = actor, d["last_updated_date"]
	}
}
