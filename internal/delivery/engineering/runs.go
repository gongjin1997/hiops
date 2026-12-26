package engineering

import (
	"context"
	"database/sql"
	_ "embed"
	"encoding/json"
	"hiops/internal/recordformat"
	"time"

	"hiops/internal/execution"
	"hiops/internal/httpx"
)

//go:embed runs.sql
var engineeringRunSchema string

// VisitRunsTx reads scoped engineering runs and their provider receipts.
// A run started before the window may still launch a child inside it.
func VisitRunsTx(ctx context.Context, tx *sql.Tx, w execution.TrendWindow, visit func(execution.TrendRecord), link func(kind, id string)) error {
	rows, err := tx.QueryContext(ctx, `SELECT r.id,r.started,r.ended,
 CASE WHEN r.ended IS NULL AND EXISTS(SELECT 1 FROM delivery_engineering_items i WHERE i.run_id=r.id AND i.state='unconfirmed')
 THEN 'unconfirmed' ELSE r.state END,r.project,COALESCE(p.name,r.project),r.actor,r.stage,r.level
 FROM delivery_engineering_runs r LEFT JOIN delivery_projects p ON p.id=r.project
 WHERE r.started>=$1 AND r.started<$2`, w.From, w.Until)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var r execution.TrendRecord
		var stage, level string
		if err := rows.Scan(&r.ID, &r.StartedAt, &r.FinishedAt, &r.Status, &r.Object, &r.Name, &r.Actor, &stage, &level); err != nil {
			return err
		}
		r.Name += " (" + stage + "/" + level + ")"
		r.Summary = "阶段 " + stage + " · 层级 " + level
		visit(r)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	refs, err := tx.QueryContext(ctx, `SELECT ref->>'provider',ref->>'releaseId',ref->>'jobId',ref->>'id'
 FROM delivery_engineering_items i JOIN delivery_engineering_runs r ON r.id=i.run_id
 CROSS JOIN LATERAL jsonb_array_elements(CASE WHEN i.receipt->>'provider'='checks'
 AND jsonb_typeof(i.receipt->'checks')='array' THEN i.receipt->'checks' ELSE jsonb_build_array(i.receipt) END) ref
 WHERE r.started<$2 AND (r.ended IS NULL OR r.ended>=$1)`, w.From, w.Until)
	if err != nil {
		return err
	}
	defer refs.Close()
	for refs.Next() {
		var provider, rel, job, id sql.NullString
		if err := refs.Scan(&provider, &rel, &job, &id); err != nil {
			return err
		}
		switch provider.String {
		case "appDeploy":
			link("stack", job.String)
		case "appDeployGroup":
			if id.String == "" {
				id = job
			}
			link("group", id.String)
		case httpx.LegacyWatchProvider, recordformat.V1().Receipt.Provider:
			link("release", rel.String)
		}
	}
	return refs.Err()
}

// ReadExecutionDetailTx returns the historical execution and associated service receipts.
func ReadExecutionDetailTx(ctx context.Context, tx *sql.Tx, id string, normalize func(string) string) (execution.RecordDetail, error) {
	var result execution.RecordDetail
	var project, stage, level, actor string
	var start time.Time
	var end sql.NullTime
	if err := tx.QueryRowContext(ctx, `SELECT project,stage,level,state,actor,started,ended FROM delivery_engineering_runs WHERE id=$1`, id).
		Scan(&project, &stage, &level, &result.Status, &actor, &start, &end); err != nil {
		return result, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT service,position,state,detail,receipt FROM delivery_engineering_items WHERE run_id=$1 ORDER BY position`, id)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	items := []map[string]any{}
	for rows.Next() {
		var service, status, detail string
		var pos int
		var receipt json.RawMessage
		if err := rows.Scan(&service, &pos, &status, &detail, &receipt); err != nil {
			return result, err
		}
		if !end.Valid && status == execution.StatusUnconfirmed {
			result.Status = status
		}
		items = append(items, map[string]any{"serviceId": service, "position": pos, "status": normalize(status), "rawStatus": status, "detail": detail, "receipt": receipt})
	}
	result.Fields = map[string]any{"projectId": project, "stage": stage, "level": level, "actor": actor, "startedAt": start, "endedAt": end.Time, "items": items}
	return result, rows.Err()
}
