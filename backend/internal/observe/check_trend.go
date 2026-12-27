package observe

import (
	"context"
	"database/sql"

	"hiops/internal/execution"
)

// VisitCheckRunsTx includes manual, scheduled and explicit stack status
// checks. Delivery checks and per-attempt results belong to their parent.
func VisitCheckRunsTx(ctx context.Context, tx *sql.Tx, w execution.TrendWindow, visit func(execution.TrendRecord)) error {
	rows, err := tx.QueryContext(ctx, `SELECT r.id,r.started_at,r.status,r.finished_at,
 COALESCE(NULLIF(c.name,''),NULLIF(r.check_id,''),r.id),COALESCE(NULLIF(r.trigger_ref,''),r.check_id,''),
 r.started_by,r.summary
 FROM observe_check_runs r LEFT JOIN observe_checks c ON c.environment_id=r.environment_id AND c.id=r.check_id
 WHERE r.environment_id=$1 AND r.started_at>=$2 AND r.started_at<$3 AND r.trigger_type IN ($4,$5,$6)`,
		w.EnvID, w.From, w.Until, TriggerManual, TriggerPeriodic, TriggerStack)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var r execution.TrendRecord
		if err := rows.Scan(&r.ID, &r.StartedAt, &r.Status, &r.FinishedAt, &r.Name, &r.Object, &r.Actor, &r.Summary); err != nil {
			return err
		}
		visit(r)
	}
	return rows.Err()
}
