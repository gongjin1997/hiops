package legacyagent

import (
	"database/sql"
	"fmt"
	"net/http"
)

func (s Service) scanRegisteredNodes(r *http.Request, target table, kind, action string) (doc, bool, error) {
	project := r.PathValue("project")
	application := app(r)
	if project == "" || application == "" {
		return nil, false, nil
	}
	ctx := r.Context()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, false, err
	}
	defer tx.Rollback()
	if s.scanLock != nil {
		if err := s.scanLock(ctx, tx, project); err != nil {
			return nil, false, err
		}
	}
	var catalogPresent bool
	if err := tx.QueryRowContext(ctx, "SELECT to_regclass('nodes') IS NOT NULL").Scan(&catalogPresent); err != nil || !catalogPresent {
		return nil, false, err
	}
	query := `SELECT d.id,
 CASE WHEN n.disabled_at IS NULL AND n.last_seen>=statement_timestamp()-interval '2 minutes' THEN 0 ELSE 1 END,
 ''::text, NULL::integer FROM ` + target.name + ` d
 JOIN nodes n ON n.project_id=$2 AND (n.name=d.host_name OR (n.address<>'' AND n.address=d.host_ip))
 WHERE d.app_id=$1 ORDER BY d.id,n.id LIMIT 10001 FOR SHARE OF n`
	args := []any{application, project}
	if s.nativeRole != nil && (kind == "master" || kind == "router") {
		query = observedRoleDirectory(target.name)
		args = append(args, kind)
	} else if kind == "router" {
		query = `SELECT d.id, 1, ''::text, NULL::integer FROM ap_router_t d
 JOIN nodes n ON n.project_id=$2 AND n.name=d.host_name AND n.address=d.host_ip AND n.address<>''
 WHERE d.app_id=$1 ORDER BY d.id,n.id LIMIT 10001 FOR SHARE OF n`
	} else if s.nativeProvision != nil && kind == "agent" {
		query = observedAgentDirectory(target.name)
	}
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	type observation struct {
		state   int
		version string
		parent  sql.NullInt32
	}
	states := map[int]observation{}
	for rows.Next() {
		var id int
		var found observation
		if err := rows.Scan(&id, &found.state, &found.version, &found.parent); err != nil {
			return nil, false, err
		}
		if _, found := states[id]; found {
			return fail("节点目录与多个已登记节点匹配，请核对主机名和地址"), true, nil
		}
		states[id] = found
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if err := rows.Close(); err != nil {
		return nil, false, err
	}
	if len(states) == 0 {
		return nil, false, nil
	}
	if len(states) > 10000 {
		return fail("本环境节点数超过单次扫描上限"), true, nil
	}
	var total int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM "+target.name+" WHERE app_id=$1", application).Scan(&total); err != nil {
		return nil, false, err
	}
	partial := total != len(states)
	if partial && (action != "refresh" || s.provider != nil) {
		return fail("存在未与当前环境绑定的目录节点，请核对绑定或配置原节点提供方"), false, nil
	}
	pending := map[int]bool{}
	if s.scanLock != nil {
		// A live child can already be running while its final boot/parent
		// receipt is in flight. Only the role action may publish that change.
		jobs, err := tx.QueryContext(ctx, `SELECT (lifecycle_binding->>'directoryId')::integer
 FROM relay_node_agent_installs WHERE project_id=$1 AND role=$2 AND lifecycle_binding->>'application'=$3
 AND action IN ('start','stop') AND status IN ('queued','leased')`, project, kind, application)
		if err != nil {
			return nil, false, err
		}
		for jobs.Next() {
			var id int
			if err := jobs.Scan(&id); err != nil {
				jobs.Close()
				return nil, false, err
			}
			pending[id] = true
		}
		if err := jobs.Err(); err != nil {
			jobs.Close()
			return nil, false, err
		}
		if err := jobs.Close(); err != nil {
			return nil, false, err
		}
	}
	for id, found := range states {
		if pending[id] {
			continue
		}
		update := "UPDATE " + target.name + " SET state=$3"
		params := []any{id, application, found.state}
		if action == "refresh" && found.state == 0 && found.version != "" {
			update += ",version=$4,last_updated_by=$5,last_updated_date=clock_timestamp()"
			params = append(params, found.version, actor(r))
			if kind == "router" && found.parent.Valid {
				update += ",parent_id=$6"
				params = append(params, found.parent.Int32)
			}
		}
		result, err := tx.ExecContext(ctx, update+" WHERE id=$1 AND app_id=$2", params...)
		if err != nil {
			return nil, false, err
		}
		if count, err := result.RowsAffected(); err != nil || count != 1 {
			return nil, false, sql.ErrNoRows
		}
	}
	summaries := map[string]string{"agent": "扫描节点状态完成！", "master": "扫描主节点状态完成！", "router": "扫描路由状态完成！"}
	summary := summaries[kind]
	if action == "refresh" {
		summary = "已刷新当前环境登记节点的状态及已认证版本、路由回执"
	}
	result := "completed"
	if partial {
		summary = fmt.Sprintf("已刷新 %d 个登记节点，另有 %d 个目录项没有环境绑定", len(states), total-len(states))
		result = "partial"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO ap_operate_log_t(app_id,target_type,operate_type,operate_result,operate_log,created_by,created_date)
 VALUES($1,$2,$3,$4,$5,$6,now())`, application, kind, action, result, fmt.Sprintf("%s，已核对 %d 个节点", summary, len(states)), actor(r)); err != nil {
		return nil, false, err
	}
	if err := tx.Commit(); err != nil {
		return nil, false, err
	}
	if partial {
		return fail(summary), true, nil
	}
	return message(summary), true, nil
}
