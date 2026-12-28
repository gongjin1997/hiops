package executions

import (
	"context"
	"database/sql"
	"time"
)

type recordDetail struct {
	Status string
	Fields map[string]any
}

func readJob(ctx context.Context, tx *sql.Tx, id string) (recordDetail, error) {
	var result recordDetail
	var name, app, group, actor, log string
	var start time.Time
	var end sql.NullTime
	// Execution parameters and payloads are private to the worker.
	err := tx.QueryRowContext(ctx, `SELECT name,app_id,kind,`+jobStatus+`,requester,started_at,finished_at,
 COALESCE((SELECT running_log FROM ops_job_logs WHERE job=$1 ORDER BY created_date DESC LIMIT 1),'')
 FROM ops_jobs WHERE id=$1`, id).Scan(&name, &app, &group, &result.Status, &actor, &start, &end, &log)
	if err != nil {
		return result, err
	}
	result.Fields = map[string]any{"name": name, "appId": app, "jobGroup": group, "actor": actor, "startedAt": start, "endedAt": end.Time, "runningLog": log}
	return result, nil
}

func readFlow(ctx context.Context, tx *sql.Tx, env, id string) (recordDetail, error) {
	var result recordDetail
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
