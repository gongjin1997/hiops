package legacycmdb

import (
	"context"
	"database/sql"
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
		name, sourceID := user.str("name"), user.str("system_user_oid")
		if !hasText(name) {
			continue
		}
		key := where(systemUser)
		key.match("appid", app)
		key.match("name", name)
		existing, err := first(ctx, tx, key)
		if err != nil {
			return err
		}
		if existing != nil {
			if sourceID != "" {
				accountIDs[sourceID] = existing.str("system_user_oid")
			}
			continue
		}
		targetID := sourceID
		if targetID == "" {
			targetID = newID(false)
		} else {
			accountIDs[sourceID] = targetID
		}
		user["id"], user["system_user_oid"] = newID(true), targetID
		if err := persist(ctx, tx, systemUser, user, true); err != nil {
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
		owner, name := accountIDs[host.str("system_user_oid")], host.str("host_name")
		if owner == "" || name == "" {
			continue
		}
		key := where(systemUserHost)
		key.match("appid", app)
		key.match("system_user_oid", owner)
		key.match("host_name", name)
		existing, err := first(ctx, tx, key)
		if err != nil {
			return err
		}
		if existing != nil {
			continue
		}
		id := host.str("id")
		if id == "" {
			id = newID(true)
		} else if existing, err := byID(ctx, tx, systemUserHost, id); err != nil {
			return err
		} else if existing != nil {
			id = newID(true)
		}
		host["id"], host["system_user_oid"] = id, owner
		if err := persist(ctx, tx, systemUserHost, host, true); err != nil {
			return err
		}
	}
	return nil
}

func legacyAssetAccountRows(ctx context.Context, tx *sql.Tx, query, app string) ([]doc, error) {
	rows, err := tx.QueryContext(ctx, query, app)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var records []doc
	for rows.Next() {
		row, err := scanDocument(rows)
		if err != nil {
			return nil, err
		}
		records = append(records, row)
	}
	return records, rows.Err()
}
