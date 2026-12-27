package execution

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
)

// A user-supplied generic execution cannot resubmit a previously sealed step.
const APICallType = "sendAPI"

// MaxAPICallSeconds bounds one platform API request. The scheduler renews the
// advancing worker's lease while the request is in flight, so a slow endpoint
// does not hand the run to another worker.
const MaxAPICallSeconds = 300

func checkAPIAdmission(r CreateRunRequest) error {
	for _, s := range r.Steps {
		if strings.TrimSpace(s.ExecutorType) != APICallType {
			continue
		}
		if !s.PreparedAPI || r.Kind != KindTemplate || r.Actor == "" || r.SourceRef == "" ||
			(r.ActorType != "user" && r.ActorType != "personal_token") || s.Policy.RetryCount != 0 ||
			s.Policy.TimeoutSeconds <= 0 || s.Policy.TimeoutSeconds > MaxAPICallSeconds || s.Policy.FailureTolerancePercent != 0 || s.Policy.EffectiveOnFailure() != OnFailureFail {
			return runRejection{errors.New("接口调用仅接受部署预检后的单次平台请求")}
		}
	}
	return nil
}

var ErrAPICallUnknown = errors.New("接口调用可能已发送，请核对后处理，不会重复发送")

// ReserveAPICall owns the kernel lock. Revalidate inside it, then durably
// consume the single send before returning. Never do network I/O in check.
// Attempt history is authoritative even if a later action clears external_ref.
func ReserveAPICall(ctx context.Context, db *sql.DB, req DispatchRequest, check func(*sql.Tx) error) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = LockRunTx(ctx, tx, req.EnvID, req.RunID); err != nil {
		return err
	}
	if err = check(tx); err != nil {
		return err
	}
	ref := "api:" + req.IdempotencyKey
	var id string
	err = tx.QueryRowContext(ctx, `UPDATE exec_targets t SET external_ref=$1,
 receipt_json='{"state":"sending"}',updated_at=clock_timestamp()
 FROM exec_runs r,exec_steps s,exec_attempts a
 WHERE t.id=$2 AND t.run_id=$3 AND t.step_id=$4 AND t.status='running' AND t.attempt_count=$5 AND t.external_ref=''
 AND t.target_kind='external' AND t.target_key=$6 AND t.deadline>clock_timestamp()
 AND r.id=t.run_id AND r.environment_id=$7 AND r.kind=$12 AND r.actor=$8 AND r.status='running'
 AND (r.deadline IS NULL OR r.deadline>clock_timestamp())
 AND s.id=t.step_id AND s.run_id=r.id AND s.executor_type='sendAPI' AND s.step_key=$9
 AND s.status='running' AND s.input_json=$10::jsonb
 AND a.target_id=t.id AND a.step_id=s.id AND a.run_id=r.id AND a.attempt_no=t.attempt_count
 AND a.idempotency_key=$11 AND a.status='running'
 AND NOT EXISTS (SELECT 1 FROM exec_attempts old WHERE old.target_id=t.id AND old.external_ref<>'')
 RETURNING a.id`, ref, req.TargetID, req.RunID, req.StepID, req.AttemptNo, req.TargetKey, req.EnvID, req.Actor, req.StepKey, string(req.StepInput), req.IdempotencyKey, KindTemplate).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrAPICallUnknown
	}
	if err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, "UPDATE exec_attempts SET external_ref=$1 WHERE id=$2 AND external_ref=''", ref, id)
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return ErrAPICallUnknown
	}
	if err = appendEventTx(ctx, tx, req.RunID, req.EnvID, req.StepID, req.TargetID, "api.reserved", StatusRunning, "接口调用已登记，等待响应", nil); err != nil {
		return err
	}
	if tx.Commit() != nil {
		return ErrAPICallUnknown
	}
	return nil
}

// RetryRun also reopens cancelled downstream targets outside a selected step.
// Check the sealed original authority again, including for that implicit set.
type APIRetryValidator interface {
	ValidateRetry(context.Context, *sql.Tx, Run, Step) error
}

func (s *Service) checkAPIRetry(ctx context.Context, tx *sql.Tx, run Run, stepID string) error {
	for _, st := range run.Steps {
		if st.ExecutorType != APICallType {
			continue
		}
		selected := stepID == "" || st.ID == stepID || st.StepKey == stepID
		cancelled := st.Status == StatusCancelled
		for _, target := range st.Targets {
			cancelled = cancelled || target.Status == StatusCancelled
		}
		if !cancelled && !(selected && (st.Status == StatusFailed || st.Status == StatusManualIntervention)) {
			continue
		}
		if len(st.Targets) != 1 {
			return ErrAPICallUnknown
		}
		t := st.Targets[0]
		var receipt struct {
			State string `json:"state"`
		}
		if t.TargetKind != TargetExternal || t.ExternalRef != "" || (t.AttemptCount > 0 && (json.Unmarshal(t.Receipt, &receipt) != nil || receipt.State != "not_sent")) {
			return ErrAPICallUnknown
		}
		ex, _ := s.Registry.Get(APICallType)
		v, ok := ex.(APIRetryValidator)
		if !ok || v.ValidateRetry(ctx, tx, run, st) != nil {
			return errors.New("接口调用的原授权、规则或能力已变化，请重新核对")
		}
	}
	return nil
}

// A completion arriving after cancellation, manual resolution or a different
// attempt must not replace that newer state.
// inFlightAttemptStatus reports the target's live status and external_ref when it is still on this
// attempt and in flight (running, or unconfirmed after a cancel request or timeout). current is
// false when the target moved on: cancelled, retried or settled by someone else.
func inFlightAttemptStatus(ctx context.Context, tx *sql.Tx, id string, attempt int) (status, externalRef string, current bool, err error) {
	err = tx.QueryRowContext(ctx, `SELECT status, external_ref FROM exec_targets WHERE id=$1 AND attempt_count=$2 FOR UPDATE`, id, attempt).Scan(&status, &externalRef)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	if err != nil {
		return "", "", false, err
	}
	return status, externalRef, status == StatusRunning || status == StatusUnconfirmed, nil
}

// isAttemptCancelRequestedTx reports whether CancelRun explicitly requested stopping this exact
// target attempt, without consulting historical cancel events from earlier attempts of the run.
func isAttemptCancelRequestedTx(ctx context.Context, tx *sql.Tx, runID, targetID string, attempt int) (bool, error) {
	var requested bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM exec_events
 WHERE run_id=$1 AND target_id=$2 AND event_type='target.cancel_requested' AND payload_json->>'attempt'=$3
)`, runID, targetID, strconv.Itoa(attempt)).Scan(&requested)
	return requested, err
}
