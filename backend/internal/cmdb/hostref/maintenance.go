package hostref

import (
	"context"
	"database/sql"

	"github.com/lib/pq"

	"hiops/internal/store"
)

// MaintenanceNodes 在当前环境的台账里找维护中的节点。ids 为 nil 时看整个环境。
// 节点和主机之间只认已登记的关联。
func MaintenanceNodes(ctx context.Context, tx *sql.Tx, env string, ids []string) ([]string, error) {
	if ids != nil && len(ids) == 0 {
		return nil, nil
	}
	var nodes []string
	err := store.WithEnvironmentTablesIfScoped(ctx, tx, env, func() error {
		var err error
		nodes, err = store.Rows(ctx, tx, func(r *sql.Rows, id *string) error { return r.Scan(id) }, `SELECT n.id
 FROM node_agents n JOIN cmdb_hosts h ON h.id=n.host_asset_id
 WHERE n.environment_id=$1 AND n.retired_at IS NULL AND h.deleted_at IS NULL AND h.lifecycle='maintenance'
 AND ($2::text[] IS NULL OR n.id=ANY($2)) ORDER BY n.id`, env, pq.Array(ids))
		return err
	})
	return nodes, err
}
