package catalog

import (
	"context"
	"database/sql"
	"strings"
)

const (
	processCatalog     = "cmdb_process_t"
	hostProcessCatalog = "cmdb_host_process_t"
	bizCatalog         = "cmdb_biz_group_t"
	tableViewCatalog   = "cmdb_model_table_show_t"
)

type assetCatalog struct {
	kind, label, appKey  string
	queryKeys, fuzzyKeys string
	bodyFields           map[string]string
}

var processAssets = assetCatalog{processCatalog, "process", "appid", "process_id appid group_id protocol port run_user is_scan", "process_rule host_name name", map[string]string{
	"processId": "process_id", "processRule": "process_rule", "protocol": "protocol", "port": "port", "name": "name", "workPath": "work_path",
	"command": "command", "runUser": "run_user", "runningStatus": "running_status", "delayExecute": "delay_execute", "logPath": "log_path",
	"isScan": "is_scan", "groupId": "group_id", "groupName": "group_name",
}}
var userAssets = assetCatalog{systemUser, "user", "appid", "system_user_oid appid account_type uid gid group disabled", "name", map[string]string{
	"systemUserOid": "system_user_oid", "name": "name", "group": "group", "homeDir": "home_dir", "uid": "uid", "gid": "gid",
	"description": "description", "accountType": "account_type", "disabled": "disabled", "delayExecute": "delay_execute",
}}

var hostProcessAssets = assetCatalog{hostProcessCatalog, "host process", "appid", "appid process_id", "name host_name process_rule", nil}
var businessAssets = assetCatalog{bizCatalog, "BizGroup", "appid", "instId instName objId objName accountId type groupType sourceType visible location", "", nil}

func AssetPredicate(c assetCatalog, app string, params doc) predicate {
	p := Where(c.kind)
	p.Match(c.appKey, app)
	if id := JavaValue(params["id"]); HasText(id) {
		p.Add("id=?", id)
	}
	for _, key := range strings.Fields(c.queryKeys) {
		if key != c.appKey {
			p.Optional(key, JavaValue(params[key]))
		}
	}
	for _, key := range strings.Fields(c.fuzzyKeys) {
		if value := JavaValue(params[key]); HasText(value) {
			p.Add("position(? in coalesce(payload->>'"+key+"',''))>0", value)
		}
	}
	return p
}

func CatalogRow(ctx context.Context, q reader, c assetCatalog, app, id string) (doc, error) {
	p := AssetPredicate(c, app, doc{"id": id})
	return First(ctx, q, p)
}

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
