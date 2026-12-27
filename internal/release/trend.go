package release

import (
	"context"
	"database/sql"

	"hiops/internal/execution"

	"github.com/lib/pq"
)

// OverviewCountsTx preserves the all-time release counters. Only the links
// needed to resolve in-window releases against kernel parents are returned.
func OverviewCountsTx(ctx context.Context, tx *sql.Tx, w execution.TrendWindow) (total, active int64, links []string, err error) {
	err = tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE status IN ('queued','running')),
 array_agg(execution_run_id) FILTER (WHERE execution_run_id<>'' AND created_at>=$2 AND created_at<$3)
 FROM release_records WHERE project_id=$1`, w.EnvID, w.From, w.Until).Scan(&total, &active, pq.Array(&links))
	return total, active, links, err
}

// VisitReleasesTx includes links to in-window kernel runs even when their
// business record was created on another day. Only internally hashed dispatch
// keys can identify an earlier attempt after a workflow step is retried.
func VisitReleasesTx(ctx context.Context, tx *sql.Tx, w execution.TrendWindow, runIDs []string, visit func(r execution.TrendRecord, runID, dispatchKey string)) error {
	rows, err := tx.QueryContext(ctx, `SELECT id,execution_run_id,
 CASE WHEN operation='deploy' AND request_hash=encode(sha256(convert_to(idempotency_key,'UTF8')),'hex') THEN idempotency_key ELSE '' END,
 CASE WHEN status IN ('queued','running') AND EXISTS
 (SELECT 1 FROM release_tasks t WHERE t.release_id=release_records.id AND t.result_uncertain)
 THEN 'unconfirmed' ELSE status END,created_at,
 CASE WHEN status IN ('succeeded','failed','cancelled') THEN updated_at END,
 name,application || COALESCE('@'||NULLIF(artifact_version,''),''),environment,requested_by,operation
 FROM release_records WHERE project_id=$1
 AND ((created_at>=$2 AND created_at<$3) OR (execution_run_id<>'' AND execution_run_id=ANY($4)))`, w.EnvID, w.From, w.Until, pq.Array(runIDs))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var r execution.TrendRecord
		var runID, key, operation string
		if err := rows.Scan(&r.ID, &runID, &key, &r.Status, &r.StartedAt, &r.FinishedAt, &r.Name, &r.Object, &r.Environment, &r.Actor, &operation); err != nil {
			return err
		}
		r.Summary = operation + " -> " + r.Environment
		visit(r, runID, key)
	}
	return rows.Err()
}
