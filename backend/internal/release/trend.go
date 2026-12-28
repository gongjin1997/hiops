package release

import (
	"context"
	"database/sql"

	"hiops/internal/execution"

	"github.com/lib/pq"
)

// OverviewCountsTx 保留所有发布的总数和活动数，包含编排下发的发布。
func OverviewCountsTx(ctx context.Context, tx *sql.Tx, envID string) (total, active int64, err error) {
	err = tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE status IN ('queued','running'))
 FROM release_records WHERE environment_id=$1`, envID).Scan(&total, &active)
	return
}

// VisitReleasesTx 按创建时记录的归属筛选，步骤重试不会改变旧发布的归属。
func VisitReleasesTx(ctx context.Context, tx *sql.Tx, w execution.TrendWindow, visit func(execution.TrendRecord)) error {
	rows, err := tx.QueryContext(ctx, `SELECT id,
 CASE WHEN status IN ('queued','running') AND EXISTS
 (SELECT 1 FROM release_tasks t WHERE t.release_id=release_records.id AND t.result_uncertain)
 THEN 'unconfirmed' ELSE status END,created_at,
 CASE WHEN status IN ('succeeded','failed','cancelled') THEN updated_at END,
 name,application || COALESCE('@'||NULLIF(artifact_version,''),''),requested_by,operation
 FROM release_records WHERE environment_id=$1
 AND created_at>=$2 AND created_at<$3
 AND (($4::text[] IS NULL AND flow_run_id IS NULL) OR id=ANY($4))`, w.EnvID, w.From, w.Until, pq.Array(w.HostIDs))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var r execution.TrendRecord
		if err := rows.Scan(&r.ID, &r.Status, &r.StartedAt, &r.FinishedAt, &r.Name, &r.Object, &r.Actor, &r.Summary); err != nil {
			return err
		}
		visit(r)
	}
	return rows.Err()
}
