package ops

import (
	"context"
	"database/sql"
	"time"

	"hiops/internal/execution"

	"github.com/lib/pq"
)

// VisitStandaloneJobsTx counts direct jobs. The parent run or service check
// supplies the top-level record for all other dispatches.
func VisitStandaloneJobsTx(ctx context.Context, tx *sql.Tx, w execution.TrendWindow, visit func(execution.TrendRecord)) error {
	rows, err := tx.QueryContext(ctx, `SELECT id,started_at,status,finished_at,name,concat_ws('/',NULLIF(app_id,''),kind),requester,kind
 FROM ops_jobs WHERE run_id IS NULL AND NOT starts_with(fingerprint,$3)
 AND started_at >= $1 AND started_at < $2 AND ($4::text[] IS NULL OR id=ANY($4))`,
		w.From, w.Until, ServiceCheckFingerprintPrefix, pq.Array(w.HostIDs))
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

// ReadJobDetailTx retains direct access to transport jobs independently of
// their inclusion in the top-level list.
func ReadJobDetailTx(ctx context.Context, tx *sql.Tx, id string) (execution.RecordDetail, error) {
	var result execution.RecordDetail
	var name, app, group, actor, log string
	var start time.Time
	var end sql.NullTime
	// Execution parameters and payloads are private to the worker.
	err := tx.QueryRowContext(ctx, `SELECT name,app_id,kind,status,requester,started_at,finished_at,
 COALESCE((SELECT running_log FROM ops_job_logs WHERE job=$1 ORDER BY created_date DESC LIMIT 1),'')
 FROM ops_jobs WHERE id=$1`, id).Scan(&name, &app, &group, &result.Status, &actor, &start, &end, &log)
	if err != nil {
		return result, err
	}
	result.Fields = map[string]any{"name": name, "appId": app, "jobGroup": group, "actor": actor, "startedAt": start, "endedAt": end.Time, "runningLog": log}
	return result, nil
}
