package hostref

import (
	"context"
	"database/sql"

	"github.com/lib/pq"

	"hiops/internal/store"
)

// MaintenanceNodes 在当前环境的台账里找维护中的节点。ids 为 nil 时看整个环境。
// 主机和节点两边都能记录关联，不能只保留同一资产下的最后一个节点。
// 旧数据两边都没记编号时才按主机名和地址一起匹配。
func MaintenanceNodes(ctx context.Context, tx *sql.Tx, env string, ids []string) ([]string, error) {
	if ids != nil && len(ids) == 0 {
		return nil, nil
	}
	var nodes []string
	err := store.WithEnvironmentTablesIfScoped(ctx, tx, env, func() error {
		var err error
		nodes, err = readMaintenanceNodes(ctx, tx, env, ids)
		return err
	})
	return nodes, err
}

func readMaintenanceNodes(ctx context.Context, tx *sql.Tx, env string, ids []string) ([]string, error) {
	var hasCMDB bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('cmdb_instances') IS NOT NULL`).Scan(&hasCMDB); err != nil || !hasCMDB {
		return nil, err
	}
	rows, err := tx.QueryContext(ctx, `WITH maintenance AS MATERIALIZED (
 SELECT h.id,coalesce(h.payload->>'go_node_id','') AS node,
  lower(h.payload->>'host_name') AS name,h.payload->>'host_innerip' AS address
 FROM cmdb_instances h WHERE `+InUse("h")+` AND lower(h.payload->>'lifecycle_status')='maintenance')
 SELECT n.id FROM node_agents n WHERE n.project_id=$1 AND ($2::text[] IS NULL OR n.id=ANY($2))
 AND (n.host_asset_id IN (SELECT id FROM maintenance)
  OR n.id IN (SELECT node FROM maintenance WHERE node<>'')
  OR (coalesce(n.host_asset_id,'')='' AND n.address<>'' AND (lower(n.name),n.address) IN
      (SELECT name,address FROM maintenance WHERE node='')))`, env, pq.Array(ids))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		result = append(result, id)
	}
	return result, rows.Err()
}
