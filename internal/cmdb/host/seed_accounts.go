package host

import (
	"context"
	"database/sql"

	"hiops/internal/cmdb/catalog"
)

func restoreLegacyAssetAccounts(ctx context.Context, tx *sql.Tx, app string) error {
	// Legacy SQL source tables are optional. Honor the environment schema as
	// the authoritative source even if search_path includes the installed schema.
	var hasUsers, hasHosts bool
	if err := tx.QueryRowContext(ctx, `SELECT
 to_regclass(format('%I.ops_system_user_t',current_schema())) IS NOT NULL,
 to_regclass(format('%I.ops_sys_user_host_t',current_schema())) IS NOT NULL`).Scan(&hasUsers, &hasHosts); err != nil {
		return err
	}
	if !hasUsers {
		return nil
	}
	users, err := legacyAssetAccountRows(ctx, tx, `SELECT jsonb_build_object(
 'system_user_oid',u.ops_system_user_oid,'name',u.name,'disabled',u.disabled,'delay_execute',u.delay_execute,
 'account_type',u.account_type,'group',u."group",'home_dir',u.home_dir,'uid',u.uid,'gid',u.gid,'appid',u.app_id,
 'description',u.description,'created_date',u.created_date,'created_by',u.created_by,
 'last_updated_date',u.last_updated_date,'last_updated_by',u.last_updated_by)
 FROM ops_system_user_t u WHERE u.app_id=$1 ORDER BY u.name,u.ops_system_user_oid`, app)
	if err != nil {
		return err
	}
	accountIDs := make(map[string]string, len(users))
	for _, user := range users {
		name, sourceID := user.Str("name"), user.Str("system_user_oid")
		if !catalog.HasText(name) {
			continue
		}
		key := catalog.Where(catalog.SystemUserKind)
		key.Match("appid", app)
		key.Match("name", name)
		existing, err := catalog.First(ctx, tx, key)
		if err != nil {
			return err
		}
		if existing != nil {
			if sourceID != "" {
				accountIDs[sourceID] = existing.Str("system_user_oid")
			}
			continue
		}
		targetID := sourceID
		if targetID == "" {
			targetID = catalog.NewID(false)
		} else {
			accountIDs[sourceID] = targetID
		}
		user["id"], user["system_user_oid"] = catalog.NewID(true), targetID
		if err := catalog.Persist(ctx, tx, catalog.SystemUserKind, user, true); err != nil {
			return err
		}
	}
	if !hasHosts || len(accountIDs) == 0 {
		return nil
	}
	hosts, err := legacyAssetAccountRows(ctx, tx, `SELECT jsonb_build_object(
 'id',h.id,'system_user_oid',h.ops_system_user_oid,'appid',h.app_id,
 'host_name',h.host_name,'home_dir',h.home_dir,'group_name',h.group_name,'uid',h.uid,'gid',h.gid,
 'created_by',h.created_by,'created_date',h.created_date,'last_updated_by',h.last_updated_by,
 'last_updated_date',h.last_updated_date)
 FROM ops_sys_user_host_t h WHERE h.app_id=$1 ORDER BY h.id`, app)
	if err != nil {
		return err
	}
	for _, host := range hosts {
		owner, name := accountIDs[host.Str("system_user_oid")], host.Str("host_name")
		if owner == "" || name == "" {
			continue
		}
		key := catalog.Where(catalog.SystemUserHost)
		key.Match("appid", app)
		key.Match("system_user_oid", owner)
		key.Match("host_name", name)
		existing, err := catalog.First(ctx, tx, key)
		if err != nil {
			return err
		}
		if existing != nil {
			continue
		}
		id := host.Str("id")
		if id == "" {
			id = catalog.NewID(true)
		} else if existing, err := catalog.ByID(ctx, tx, catalog.SystemUserHost, id); err != nil {
			return err
		} else if existing != nil {
			id = catalog.NewID(true)
		}
		host["id"], host["system_user_oid"] = id, owner
		if err := catalog.Persist(ctx, tx, catalog.SystemUserHost, host, true); err != nil {
			return err
		}
	}
	return nil
}

func legacyAssetAccountRows(ctx context.Context, tx *sql.Tx, query, app string) ([]catalog.Doc, error) {
	rows, err := tx.QueryContext(ctx, query, app)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []catalog.Doc
	for rows.Next() {
		row, err := catalog.ScanDocument(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, row)
	}
	return records, rows.Err()
}
