package flow

import (
	"context"
	"database/sql"
	"strconv"
	"time"

	"hiops/internal/execution"
)

// VisitRunsTx 每次编排只统计一条运行记录。
func VisitRunsTx(ctx context.Context, tx *sql.Tx, w execution.TrendWindow, visit func(execution.TrendRecord)) error {
	rows, err := tx.QueryContext(ctx, `SELECT r.id,r.created_at,r.state,r.ended_at,r.template,COALESCE(t.name,r.template),r.revision,r.owner_id
 FROM flow_runs r LEFT JOIN flow_templates t ON t.environment_id=r.environment_id AND t.id=r.template
 WHERE r.environment_id=$1 AND r.created_at>=$2 AND r.created_at<$3`, w.EnvID, w.From, w.Until)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var r execution.TrendRecord
		var rev int
		if err := rows.Scan(&r.ID, &r.StartedAt, &r.Status, &r.FinishedAt, &r.Object, &r.Name, &rev, &r.Actor); err != nil {
			return err
		}
		r.Name += " #r" + strconv.Itoa(rev)
		r.Summary = "编排版本 r" + strconv.Itoa(rev)
		visit(r)
	}
	return rows.Err()
}

// ReadExecutionDetailTx loads the workflow and its steps in one snapshot.
func ReadExecutionDetailTx(ctx context.Context, tx *sql.Tx, env, id string) (execution.RecordDetail, error) {
	var result execution.RecordDetail
	var tpl, owner string
	var revision int
	var start time.Time
	var end sql.NullTime
	if err := tx.QueryRowContext(ctx, `SELECT template,revision,state,owner_id,created_at,ended_at
 FROM flow_runs WHERE environment_id=$1 AND id=$2`, env, id).Scan(&tpl, &revision, &result.Status, &owner, &start, &end); err != nil {
		return result, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT key,kind,state,COALESCE(release_id,''),reason
 FROM flow_steps WHERE environment_id=$1 AND run_id=$2 ORDER BY key`, env, id)
	if err != nil {
		return result, err
	}
	defer rows.Close()
	steps := []map[string]any{}
	for rows.Next() {
		var key, kind, status, rel, reason string
		if err := rows.Scan(&key, &kind, &status, &rel, &reason); err != nil {
			return result, err
		}
		steps = append(steps, map[string]any{"key": key, "kind": kind, "status": status, "releaseId": rel, "reason": reason})
	}
	result.Fields = map[string]any{"template": tpl, "revision": revision, "owner": owner, "startedAt": start, "endedAt": end.Time, "steps": steps}
	return result, rows.Err()
}
