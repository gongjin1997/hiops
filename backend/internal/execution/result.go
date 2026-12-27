package execution

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// A query observes an existing job. It must not replace the dispatch
// receipt, which may have been updated by the executor during the query.
func (q QueryResult) observed(ref string) DispatchResult {
	return DispatchResult{Done: q.Done, Status: q.Status, ExternalRef: ref, Message: q.Message, Output: q.Output}
}

// The query ran without locks. Resolve it only against the same job and
// attempt. A run can also be isolated for internal errors while a target is
// still running. Its failure must not reopen an automatic retry.
func currentQueryTx(ctx context.Context, tx *sql.Tx, tgt *Target, manual bool) (string, bool, error) {
	var status, runStatus string
	err := tx.QueryRowContext(ctx, `SELECT t.status,t.max_attempts,r.status FROM exec_targets t
 JOIN exec_runs r ON r.id=t.run_id
 WHERE t.id=$1 AND t.attempt_count=$2 AND t.external_ref=$3 FOR UPDATE OF t`,
		tgt.ID, tgt.AttemptCount, tgt.ExternalRef).Scan(&status, &tgt.MaxAttempts, &runStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	if IsTerminalStatus(runStatus) || runStatus == StatusManualIntervention && !manual {
		return "", false, nil
	}
	if runStatus == StatusManualIntervention {
		tgt.MaxAttempts = tgt.AttemptCount
	}
	return status, status == StatusRunning || status == StatusUnconfirmed || manual && status == StatusManualIntervention, nil
}

// writeResultTx applies the same completion rules to dispatch, automatic
// polling and manual reconciliation. The caller has already checked the
// live attempt number, external reference (for queries) and status under
// the run lock. A completed attempt may still leave the target retryable.
func writeResultTx(ctx context.Context, tx *sql.Tx, envID string, step *Step, tgt *Target, current string, res DispatchResult, now time.Time, manual *ResolutionInput) (bool, error) {
	status, message := res.Status, res.Message
	if strings.TrimSpace(res.ExternalRef) == "" {
		res.ExternalRef = ""
	}
	payload := map[string]any{}
	if manual != nil {
		payload = map[string]any{"actor": manual.ActorID, "rationale": strings.TrimSpace(manual.Rationale)}
	}
	// A contradictory "done" result must never put a dispatched target
	// back into the pending queue. A missing reference is uncertain too.
	invalid := !res.Done || !ValidStatus(status) || status == StatusPending || status == StatusRunning
	if invalid {
		raw := strings.TrimSpace(status)
		if raw == "" {
			raw = "<空>"
		}
		payload["rawStatus"] = status
		status = StatusUnconfirmed
		message = "核对结果不可识别：" + raw
		if !res.Done {
			message = "下发后未取得任务编号，执行结果待核对"
		}
	}
	var attemptEnd, targetEnd, nextRetry *time.Time
	if IsTerminalStatus(status) {
		attemptEnd = &now
		targetEnd = &now
	}
	if status == StatusFailed && current == StatusRunning && tgt.hasAttemptsLeft() {
		next := now.Add(step.Policy.EffectiveRetryInterval())
		nextRetry = &next
		targetEnd = nil
	}
	// A late failure after a timeout, cancellation or human intervention
	// closes this attempt without issuing another external request.
	exhausted := status == StatusFailed && nextRetry == nil || status == StatusCancelled && current == StatusUnconfirmed
	event, eventMessage := "target."+status, message
	switch {
	case invalid:
		event = "target.unrecognized_status"
		if manual != nil {
			event = "target.reconcile_unrecognized"
		}
	case nextRetry != nil:
		event = "target.retry_scheduled"
	case manual != nil:
		event = "target.reconciled"
		if targetEnd != nil {
			eventMessage = "人工核对回写终态: " + message
		} else {
			eventMessage = "人工核对状态更新: " + message
		}
	case current == StatusUnconfirmed && targetEnd != nil:
		event = "target.late_writeback"
	}
	output := res.Output
	if attemptEnd == nil && len(output) == 0 {
		output = tgt.Output
	}
	// The target can only change when the matching attempt was written.
	// Check both rows before appending the event or calling delivery hooks.
	var receipt any
	if len(res.Receipt) > 0 {
		receipt = []byte(res.Receipt)
	}
	result, err := tx.ExecContext(ctx, `WITH recorded AS (
 UPDATE exec_attempts SET status=$2,external_ref=CASE WHEN $3<>'' THEN $3 ELSE external_ref END,
 message=$7,output_json=$5,finished_at=$8
 WHERE target_id=$1 AND attempt_no=$6 AND finished_at IS NULL
 RETURNING target_id
 )
 UPDATE exec_targets SET status=$2,external_ref=CASE WHEN $3<>'' THEN $3 ELSE external_ref END,
 receipt_json=COALESCE($4::jsonb,receipt_json),output_json=$5,error_message=$9,
 next_retry_at=$10,finished_at=$11,updated_at=$12,
 max_attempts=CASE WHEN $13 THEN attempt_count ELSE max_attempts END
 WHERE id=$1 AND attempt_count=$6 AND status=$14 AND id IN (SELECT target_id FROM recorded)`,
		tgt.ID, status, res.ExternalRef, receipt, defaultJSON(output, "{}"), tgt.AttemptCount, message, attemptEnd, errMsgIfFailed(status, message), nextRetry, targetEnd, now, exhausted, current)
	if err != nil {
		return false, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return false, errors.New("未能完整登记执行结果")
	}
	if err := appendEventTx(ctx, tx, step.RunID, envID, step.ID, tgt.ID, event, status, eventMessage, payload); err != nil {
		return false, err
	}
	return targetEnd != nil, nil
}

// A dispatch error does not prove that the request was rejected. A job
// reference in either the reply or the live reservation takes precedence:
// preserve the evidence and wait for the original result.
func (o dispatchOutcome) observed(current, liveRef string, cancelRequested bool) (DispatchResult, bool) {
	res := o.res
	if o.err == nil {
		return res, true
	}
	if strings.TrimSpace(liveRef) != "" || strings.TrimSpace(res.ExternalRef) != "" {
		if liveRef != "" && res.ExternalRef != liveRef {
			res.ExternalRef = liveRef
			res.Receipt = nil
		}
		res.Done, res.Status = true, StatusUnconfirmed
		res.Message = "下发返回任务编号，但结果待核对"
		return res, true
	}
	if current == StatusUnconfirmed {
		// Do not replace a timeout with a transport error. An explicit
		// stop may still settle an interrupted request without a job.
		if !cancelRequested {
			return DispatchResult{}, false
		}
		if errors.Is(o.err, context.Canceled) {
			return DispatchResult{Done: true, Status: StatusCancelled, Message: "执行已取消，下发已中止"}, true
		}
	} else if interrupted(o.err) {
		res.Status, res.Done = StatusUnconfirmed, true
		res.Message = "下发中断，执行结果待核对"
		return res, true
	}
	return DispatchResult{Done: true, Status: StatusFailed, Message: o.err.Error()}, true
}

// Acknowledgement and completion have different semantics. Accepting a
// job never closes an attempt or reopens one that was already stopped.
func acceptDispatchTx(ctx context.Context, tx *sql.Tx, envID string, work dispatchWork, current string, res DispatchResult, now time.Time) error {
	return writeTransitionTx(ctx, tx, `WITH recorded AS (
 UPDATE exec_attempts SET status=$3,external_ref=$4,message=$5
 WHERE target_id=$1 AND attempt_no=$2 AND status IN ('running','unconfirmed') AND finished_at IS NULL
 RETURNING target_id
 ), accepted AS (
 UPDATE exec_targets SET external_ref=$4,receipt_json=$6,updated_at=$7
 WHERE id=$1 AND attempt_count=$2 AND status=$3 AND id IN (SELECT target_id FROM recorded)
 RETURNING run_id,step_id,id,status,external_ref
 )
 INSERT INTO exec_events(run_id,environment_id,step_id,target_id,event_type,status,message,payload_json)
 SELECT run_id,$8,step_id,id,'target.dispatched',status,$5,jsonb_build_object('externalRef',external_ref) FROM accepted`,
		work.target.ID, work.req.AttemptNo, current, res.ExternalRef, res.Message, defaultJSON(res.Receipt, "{}"), now, envID)
}
