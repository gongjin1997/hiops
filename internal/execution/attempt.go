package execution

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"hiops/internal/store"
)

func deadlineAfter(now time.Time, seconds int) *time.Time {
	if seconds <= 0 {
		return nil
	}
	at := now.Add(time.Duration(seconds) * time.Second)
	return &at
}

// Start fresh and retried targets through the same path. Dispatch uses the
// exact attempt and idempotency key recorded here, after commit. The previous
// attempt remains in exec_attempts, never as the current job's reference.
func startAttemptTx(ctx context.Context, tx *sql.Tx, run *Run, st *Step, tgt *Target, exec StepExecutor, now time.Time) (DispatchRequest, error) {
	req := DispatchRequest{
		EnvID: run.EnvID, RunID: run.ID, StepID: st.ID, StepKey: st.StepKey,
		TargetID: tgt.ID, TargetKind: tgt.TargetKind, TargetKey: tgt.TargetKey,
		Actor: run.Actor, AttemptNo: tgt.AttemptCount + 1, StepInput: st.Input,
	}
	req.IdempotencyKey = exec.IdempotencyKey(req)
	if req.IdempotencyKey == "" {
		req.IdempotencyKey = DefaultIdempotencyKey(req)
	}

	// Local configuration updates use a durable batch receipt to avoid
	// reapplying a previously committed write. Only these receipts carry over.
	_, keepReceipt := exec.(configUpdateExecutor)
	deadline := deadlineAfter(now, st.Policy.TimeoutSeconds)
	result, err := tx.ExecContext(ctx, `UPDATE exec_targets
 SET status=$2, attempt_count=$3, started_at=$4, deadline=$5, next_retry_at=NULL, updated_at=$4,
     finished_at=NULL, error_message='', external_ref='', output_json='{}',
     receipt_json=CASE WHEN $6 THEN receipt_json ELSE '{}'::jsonb END
 WHERE id=$1 AND status=$7 AND attempt_count=$8`, tgt.ID, StatusRunning, req.AttemptNo, now, deadline, keepReceipt, tgt.Status, tgt.AttemptCount)
	if err != nil {
		return DispatchRequest{}, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return DispatchRequest{}, errors.New("未能登记本次执行目标")
	}
	result, err = tx.ExecContext(ctx, `INSERT INTO exec_attempts(id, run_id, step_id, target_id, attempt_no, idempotency_key, status, started_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, store.UID(), run.ID, st.ID, tgt.ID, req.AttemptNo, req.IdempotencyKey, StatusRunning, now)
	if err != nil {
		return DispatchRequest{}, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return DispatchRequest{}, errors.New("未能登记本次执行尝试")
	}
	if tgt.Status == StatusFailed {
		if err := appendEventTx(ctx, tx, run.ID, run.EnvID, st.ID, tgt.ID, "target.retry", StatusRunning, fmt.Sprintf("开始第 %d 次重试", req.AttemptNo-1), nil); err != nil {
			return DispatchRequest{}, err
		}
	}
	tgt.Status, tgt.AttemptCount = StatusRunning, req.AttemptNo
	tgt.StartedAt, tgt.UpdatedAt, tgt.Deadline = &now, now, deadline
	tgt.NextRetryAt, tgt.FinishedAt = nil, nil
	tgt.ExternalRef, tgt.ErrorMessage, tgt.Output = "", "", nil
	if !keepReceipt {
		tgt.Receipt = nil
	}
	return req, nil
}
