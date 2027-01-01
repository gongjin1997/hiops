package execution

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/lib/pq"

	"hiops/internal/store"
)

func deadlineAfter(now time.Time, seconds int) *time.Time {
	if seconds <= 0 {
		return nil
	}
	at := now.Add(time.Duration(seconds) * time.Second)
	return &at
}

// All work items refer to the locked run snapshot. Only immutable request
// data is passed to an executor after the reservation transaction commits.
type dispatchWork struct {
	step   *Step
	target *Target
	exec   StepExecutor
	req    DispatchRequest
}

func prepareDispatch(run *Run, st *Step, tgt *Target, exec StepExecutor) dispatchWork {
	req := DispatchRequest{
		RunKind: run.Kind, EnvID: run.EnvID, RunID: run.ID, StepID: st.ID, StepKey: st.StepKey,
		TargetID: tgt.ID, TargetKind: tgt.TargetKind, TargetKey: tgt.TargetKey,
		Actor: run.Actor, AttemptNo: tgt.AttemptCount + 1, StepInput: st.Input,
	}
	req.IdempotencyKey = exec.IdempotencyKey(req)
	if req.IdempotencyKey == "" {
		req.IdempotencyKey = DefaultIdempotencyKey(req)
	}
	return dispatchWork{step: st, target: tgt, exec: exec, req: req}
}

// Reserve all eligible targets in a single step together. The stored
// attempt numbers and keys must match the requests handed to Dispatch.
// Only a local configuration update may carry a durable receipt over
// from a previously committed attempt.
func reserveAttemptsTx(ctx context.Context, tx *sql.Tx, work []dispatchWork, now time.Time) error {
	if len(work) == 0 {
		return nil
	}
	_, keepReceipt := work[0].exec.(configUpdateExecutor)
	deadline := deadlineAfter(now, work[0].step.Policy.TimeoutSeconds)
	var err error
	if len(work) == 1 {
		err = reserveSingleTx(ctx, tx, &work[0], now, deadline, keepReceipt)
	} else {
		err = reserveBatchTx(ctx, tx, work, now, deadline, keepReceipt)
	}
	if err != nil {
		return err
	}
	for i := range work {
		tgt := work[i].target
		tgt.Status, tgt.AttemptCount = StatusRunning, work[i].req.AttemptNo
		tgt.StartedAt, tgt.UpdatedAt, tgt.Deadline = &now, now, deadline
		tgt.NextRetryAt, tgt.FinishedAt = nil, nil
		tgt.ExternalRef, tgt.ErrorMessage, tgt.Output = "", "", nil
		if !keepReceipt {
			tgt.Receipt = nil
		}
	}
	return nil
}

// Most control steps have one target. Avoid allocating and planning an
// array join on this path. A skipped update cannot create an attempt.
func reserveSingleTx(ctx context.Context, tx *sql.Tx, w *dispatchWork, now time.Time, deadline *time.Time, keepReceipt bool) error {
	tgt, req := w.target, &w.req
	res, err := tx.ExecContext(ctx, `WITH reserved AS (
 UPDATE exec_targets
 SET status=$2,attempt_count=$3,started_at=$4,deadline=$5,next_retry_at=NULL,updated_at=$4,
  finished_at=NULL,error_message='',external_ref='',output_json='{}',
  receipt_json=CASE WHEN $6 THEN receipt_json ELSE '{}'::jsonb END
 WHERE id=$1 AND status=$7 AND attempt_count=$8
 RETURNING id,run_id,step_id,attempt_count
 )
 INSERT INTO exec_attempts(id,run_id,step_id,target_id,attempt_no,idempotency_key,status,started_at)
 SELECT $9,run_id,step_id,id,attempt_count,$10,$2,$4 FROM reserved`,
		tgt.ID, StatusRunning, req.AttemptNo, now, deadline, keepReceipt, tgt.Status, tgt.AttemptCount, store.UID(), req.IdempotencyKey)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return errors.New("未能登记本次执行尝试")
	}
	if tgt.Status == StatusFailed {
		return appendEventTx(ctx, tx, req.RunID, req.EnvID, req.StepID, tgt.ID, "target.retry", StatusRunning, fmt.Sprintf("开始第 %d 次重试", req.AttemptNo-1), nil)
	}
	return nil
}

func reserveBatchTx(ctx context.Context, tx *sql.Tx, work []dispatchWork, now time.Time, deadline *time.Time, keepReceipt bool) error {
	n := len(work)
	ids, states := make(pq.StringArray, n), make(pq.StringArray, n)
	attempts, keys := make(pq.StringArray, n), make(pq.StringArray, n)
	counts := make(pq.Int64Array, n)
	retries := 0
	for i := range work {
		tgt := work[i].target
		ids[i], states[i], counts[i] = tgt.ID, tgt.Status, int64(tgt.AttemptCount)
		attempts[i], keys[i] = store.UID(), work[i].req.IdempotencyKey
		if tgt.Status == StatusFailed {
			retries++
		}
	}
	req := &work[0].req
	var registered, events int
	err := tx.QueryRowContext(ctx, `WITH reserved AS (
 UPDATE exec_targets t
 SET status='running',attempt_count=q.prior+1,started_at=$8,deadline=$9,next_retry_at=NULL,updated_at=$8,
  finished_at=NULL,error_message='',external_ref='',output_json='{}',
  receipt_json=CASE WHEN $10 THEN t.receipt_json ELSE '{}'::jsonb END
 FROM unnest($1::text[],$2::text[],$3::int[],$4::text[],$5::text[]) WITH ORDINALITY
  AS q(target_id,state,prior,attempt_id,idem,ord)
 WHERE t.id=q.target_id AND t.run_id=$6 AND t.step_id=$7
  AND t.status=q.state AND t.attempt_count=q.prior
 RETURNING t.id,t.attempt_count,q.attempt_id,q.idem,q.state,q.ord
 ), registered AS (
 INSERT INTO exec_attempts(id,run_id,step_id,target_id,attempt_no,idempotency_key,status,started_at)
 SELECT attempt_id,$6,$7,id,attempt_count,idem,'running',$8 FROM reserved
 RETURNING 1
 ), events AS (
 INSERT INTO exec_events(run_id,environment_id,step_id,target_id,event_type,status,message,payload_json)
 SELECT $6,$11,$7,id,'target.retry','running','开始第 '||(attempt_count-1)::text||' 次重试','{}'::jsonb
 FROM reserved WHERE state='failed' ORDER BY ord
 RETURNING 1
 ) SELECT (SELECT count(*) FROM registered),(SELECT count(*) FROM events)`,
		ids, states, counts, attempts, keys, req.RunID, req.StepID, now, deadline, keepReceipt, req.EnvID).Scan(&registered, &events)
	if err != nil {
		return err
	}
	if registered != n || events != retries {
		return errors.New("未能完整登记执行尝试和重试事件")
	}
	return nil
}
