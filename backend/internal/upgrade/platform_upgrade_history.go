package upgrade

import (
	"database/sql"
	"net/http"
)

const visibleUpgrade = `NOT EXISTS(SELECT 1 FROM upgrade_events e WHERE e.upgrade_id=u.id AND e.status='hidden')`

func (s *Service) platformUpgradeDetail(tx *sql.Tx, r *http.Request, id string) (PlatformUpgradeDetail, error) {
	rec, err := s.scanHistory(tx.QueryRowContext(r.Context(), visibleHistory+" WHERE id=$1 ORDER BY kind DESC LIMIT 1", id))
	if err != nil {
		return PlatformUpgradeDetail{}, err
	}
	if rec.RecordKind == RecordKindInstallation {
		return rec.installationDetail(), nil
	}
	logs, err := loadUpgradeEventLogs(r.Context(), tx, rec)
	if err != nil {
		return PlatformUpgradeDetail{}, err
	}
	return PlatformUpgradeDetail{Info: rec.PlatformUpgradeHistoryItem, Logs: logs}, nil
}

func clearUpgradeHistory(tx *sql.Tx, r *http.Request, id, actor string) error {
	ctx := r.Context()
	var installation sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT installation_id FROM upgrade_records
 WHERE id=$1 AND status IN ('success','fail','canceled') FOR UPDATE`, id).Scan(&installation); err != nil {
		return err
	}
	var hidden bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM upgrade_events
 WHERE upgrade_id=$1 AND status='hidden')`, id).Scan(&hidden); err != nil {
		return err
	}
	if hidden {
		return sql.ErrNoRows
	}
	if installation.Valid {
		if _, err := tx.ExecContext(ctx, `UPDATE upgrade_platform_installs SET hidden=true WHERE id=$1`, installation.String); err != nil {
			return err
		}
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO upgrade_events(upgrade_id,stage,status,actor,message)
 VALUES($1,'end','hidden',$2,'管理员已清理可见升级历史')`, id, actor)
	return err
}
