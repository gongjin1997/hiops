package execution

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// A statement can succeed without changing a row. Require both the
// expected state transition and its event before the worker proceeds.
func writeTransitionTx(ctx context.Context, tx *sql.Tx, query string, args ...any) error {
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return errors.New("未能完整登记执行状态")
	}
	return nil
}

// Starting and finishing a run have corresponding lifecycle events.
// Rescheduling an open run only changes its current status and due time.
func (r *Run) transitionTx(ctx context.Context, tx *sql.Tx, status string, now time.Time) error {
	event, message := "run."+status, "执行已结束"
	var finished *time.Time
	if status == StatusRunning {
		event, message = "run.started", "执行开始"
	} else {
		finished = &now
	}
	err := writeTransitionTx(ctx, tx, `WITH changed AS (
 UPDATE exec_runs SET status=$4,updated_at=$5,finished_at=$6,
 started_at=CASE WHEN $4='running' THEN COALESCE(started_at,$5) ELSE started_at END
 WHERE id=$1 AND environment_id=$2 AND status=$3 RETURNING id,environment_id,status
 )
 INSERT INTO exec_events(run_id,environment_id,step_id,target_id,event_type,status,message,payload_json)
 SELECT id,environment_id,'','',$7,status,$8,'{}'::jsonb FROM changed`, r.ID, r.EnvID, r.Status, status, now, finished, event, message)
	if err != nil {
		return err
	}
	if status == StatusRunning && r.StartedAt == nil {
		r.StartedAt = &now
	}
	r.Status, r.UpdatedAt, r.FinishedAt = status, now, finished
	return nil
}

func (r *Run) scheduleTx(ctx context.Context, tx *sql.Tx, status string, due, now time.Time) error {
	return writeTransitionTx(ctx, tx, `UPDATE exec_runs SET status=$2,due=$3,updated_at=$4 WHERE id=$1 AND status=$5`, r.ID, status, due, now, r.Status)
}

func (st *Step) transitionTx(ctx context.Context, tx *sql.Tx, envID, status, message string, now time.Time) error {
	event := "step." + status
	if st.Status == StatusPending && status == StatusRunning {
		event = "step.started"
	}
	var finished *time.Time
	if IsTerminalStatus(status) {
		finished = &now
	}
	err := writeTransitionTx(ctx, tx, `WITH changed AS (
 UPDATE exec_steps SET status=$4,updated_at=$5,finished_at=$6,
 started_at=CASE WHEN $4='running' THEN COALESCE(started_at,$5) ELSE started_at END
 WHERE id=$1 AND run_id=$2 AND status=$3 RETURNING id,run_id,status
 )
 INSERT INTO exec_events(run_id,environment_id,step_id,target_id,event_type,status,message,payload_json)
 SELECT run_id,$7,id,'',$8,status,$9,'{}'::jsonb FROM changed`, st.ID, st.RunID, st.Status, status, now, finished, envID, event, message)
	if err != nil {
		return err
	}
	if status == StatusRunning && st.StartedAt == nil {
		st.StartedAt = &now
	}
	st.Status, st.UpdatedAt, st.FinishedAt = status, now, finished
	return nil
}
