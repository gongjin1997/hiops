package ops

import (
	"context"
	"database/sql"
	_ "embed"
	"time"

	"hiops/internal/execution"
	"hiops/internal/httpx"
)

const BasicPrefix = httpx.LegacyPrefix + "/foundation/api/basicom"

//go:embed dashboard.sql
var DashboardSchema string

// VisitStandaloneJobsTx reads the scoped environment, where appid identifies
// an application, not the environment. Transport jobs belong to their parent
// execution. Direct stack commands and stack configuration pushes are jobs.
func VisitStandaloneJobsTx(ctx context.Context, tx *sql.Tx, w execution.TrendWindow, visit func(execution.TrendRecord)) error {
	rows, err := tx.QueryContext(ctx, `SELECT j.job_oid,COALESCE(COALESCE(j.start_time,j.created_date) AT TIME ZONE 'UTC',now()),j.status,
 CASE WHEN lower(j.status) IN ('success','succeeded','fail','failed','cancel','cancelled') THEN j.last_updated_date AT TIME ZONE 'UTC' END,
 COALESCE(j.job_name,''),concat_ws('/',NULLIF(j.appid,''),NULLIF(j.job_group,'')),COALESCE(j.created_by,''),COALESCE(j.job_group,'')
 FROM ops_jobs j
 WHERE ($5 OR (COALESCE(j.start_time,j.created_date) >= ($1::timestamptz AT TIME ZONE 'UTC')
 AND COALESCE(j.start_time,j.created_date) < ($2::timestamptz AT TIME ZONE 'UTC')))
 AND j.created_by IS DISTINCT FROM 'execution-kernel'
 AND NOT EXISTS (SELECT 1 FROM ops_basic_jobs b WHERE b.job=j.job_oid AND
    (starts_with(b.fingerprint,$3) OR starts_with(b.fingerprint,$4) OR b.parameters ? 'modelScript'))`,
		w.From, w.Until, ServiceCheckFingerprintPrefix, ModelFileFingerprintPrefix, w.IncludeUndated)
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
	var name, app, group, actor, content, log string
	var start time.Time
	var end sql.NullTime
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(job_name,''),appid,COALESCE(job_group,''),status,COALESCE(created_by,''),COALESCE(content,''),
 COALESCE(COALESCE(start_time,created_date) AT TIME ZONE 'UTC',now()),
 CASE WHEN lower(status) IN ('success','succeeded','fail','failed','cancel','cancelled') THEN last_updated_date AT TIME ZONE 'UTC' END,
 COALESCE((SELECT running_log FROM ops_job_logs WHERE job_oid=$1 ORDER BY created_date DESC LIMIT 1),'')
 FROM ops_jobs WHERE job_oid=$1`, id).Scan(&name, &app, &group, &result.Status, &actor, &content, &start, &end, &log)
	if err != nil {
		return result, err
	}
	result.Fields = map[string]any{"name": name, "appId": app, "jobGroup": group, "actor": actor, "startedAt": start, "endedAt": end.Time, "content": content, "runningLog": log}
	return result, nil
}
