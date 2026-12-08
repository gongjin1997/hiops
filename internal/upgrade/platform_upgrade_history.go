package upgrade

import (
	"database/sql"
	"encoding/json"
	"net/http"

	"hiops/internal/httpx"
	"hiops/internal/store"
)

const visibleUpgrade = `NOT EXISTS(SELECT 1 FROM ` + store.LegacyTablePrefix + `platform_upgrade_events e WHERE e.upgrade_id=u.id AND e.status='hidden')`

const upgradeHistoryFields = `u.id,u.seq AS sort,u.version,u.version AS "kittingVersion",u.message AS description,
 true AS "` + httpx.LegacyUpgradeFieldUpdate + `",false AS "` + httpx.LegacyUpgradeFieldExternal + `",
 CASE WHEN u.status IN ('waiting','queued') THEN 'running' ELSE u.status END AS status,
 CASE u.stage WHEN 'manualConfirm' THEN '` + httpx.LegacyUpgradeStageCheck + `' WHEN 'install' THEN '` + httpx.LegacyUpgradeStageStart + `' ELSE 'end' END AS stage,
 CASE u.stage WHEN 'manualConfirm' THEN 7 WHEN 'install' THEN 8 ELSE 15 END AS "stageNum",
 CASE WHEN u.status IN ('waiting','queued') THEN 'running' ELSE u.status END AS "stageStatus",
 '` + httpx.LegacyUpgradeAppValue + `' AS "` + httpx.LegacyUpgradeFieldApps + `",u.requested_by AS userid,u.created_at AS "beginTime",u.finished_at AS "endTime",u.updated_at AS "updateTime",
 u.schema_version AS "schemaVersion",u.binary_digest AS "binarySha256",u.status AS "executionStatus"`

func platformUpgradeDetail(tx *sql.Tx, r *http.Request, id string, serviceList bool) (any, error) {
	var info json.RawMessage
	err := tx.QueryRowContext(r.Context(), `SELECT row_to_json(t) FROM (SELECT `+upgradeHistoryFields+`
 FROM `+store.LegacyTablePrefix+`platform_upgrades u WHERE u.id=$1 AND `+visibleUpgrade+`) t`, id).Scan(&info)
	if err != nil {
		return nil, err
	}
	if serviceList {
		return []httpx.PortalInput{hiopsComponent()}, nil
	}
	logs, err := store.ProjectRows(r.Context(), tx, `SELECT upgrade_id AS "projectId",seq AS id,
 CASE stage WHEN 'manualConfirm' THEN '`+httpx.LegacyUpgradeStageCheck+`' WHEN 'install' THEN '`+httpx.LegacyUpgradeStageStart+`' ELSE 'end' END AS stage,
 CASE stage WHEN 'manualConfirm' THEN 7 WHEN 'install' THEN 8 ELSE 15 END AS "stageNum",
 CASE WHEN status IN ('waiting','queued') THEN 'running' ELSE status END AS status,
 message AS "logText",actor AS userid,created_at AS "createTime",created_at AS "updateTime"
 FROM `+store.LegacyTablePrefix+`platform_upgrade_events WHERE upgrade_id=$1 ORDER BY seq`, id)
	return httpx.PortalInput{"info": info, "logs": logs}, err
}

func installHistorySource() string {
	return ` FROM (
 SELECT ` + installFields + `, 'success' AS "executionStatus" FROM ` + store.LegacyTablePrefix + `platform_installs i WHERE NOT hidden
 AND NOT EXISTS(SELECT 1 FROM ` + store.LegacyTablePrefix + `platform_upgrades u WHERE u.installation_id=i.id)
 UNION ALL
 SELECT ` + upgradeHistoryFields + ` FROM ` + store.LegacyTablePrefix + `platform_upgrades u WHERE ` + visibleUpgrade + `
 ) history WHERE ($1='' OR status=$1)`
}

func clearUpgradeHistory(tx *sql.Tx, r *http.Request, id, actor string) error {
	ctx := r.Context()
	var installation sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT installation_id FROM `+store.LegacyTablePrefix+`platform_upgrades
 WHERE id=$1 AND status IN ('success','fail') FOR UPDATE`, id).Scan(&installation); err != nil {
		return err
	}
	var hidden bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+store.LegacyTablePrefix+`platform_upgrade_events
 WHERE upgrade_id=$1 AND status='hidden')`, id).Scan(&hidden); err != nil {
		return err
	}
	if hidden {
		return sql.ErrNoRows
	}
	if installation.Valid {
		if _, err := tx.ExecContext(ctx, `UPDATE `+store.LegacyTablePrefix+`platform_installs SET hidden=true WHERE id=$1`, installation.String); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO `+store.LegacyTablePrefix+`platform_upgrade_events(upgrade_id,stage,status,actor,message)
 VALUES($1,'end','hidden',$2,'管理员已清理可见升级历史')`, id, actor)
	return err
}
