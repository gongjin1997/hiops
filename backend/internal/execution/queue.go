package execution

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/lib/pq"
)

// Cancellation, expiration and manual retries can change the persisted
// limit. Reapplying the original policy here would reopen exhausted retries.
func (t *Target) hasAttemptsLeft() bool {
	return t.AttemptCount < t.MaxAttempts
}

// Stop unsent work and delayed retries without losing the last real failure.
func (st *Step) stopQueuedTargets(ids []string, message string, now time.Time) ([]string, int) {
	retries := 0
	for i := range st.Targets {
		t := &st.Targets[i]
		switch {
		case t.Status == StatusPending:
			t.Status = StatusCancelled
			t.ErrorMessage = message
		case t.Status == StatusFailed && t.hasAttemptsLeft():
			retries++
		default:
			continue
		}
		t.MaxAttempts = t.AttemptCount
		t.NextRetryAt = nil
		if t.FinishedAt == nil {
			t.FinishedAt = &now
		}
		ids = append(ids, t.ID)
	}
	return ids, retries
}

func stopQueuedTargetsTx(ctx context.Context, tx *sql.Tx, runID string, targets []string, message string, now time.Time) error {
	if len(targets) == 0 {
		return nil
	}
	res, err := tx.ExecContext(ctx, `UPDATE exec_targets SET
 status=CASE WHEN status='pending' THEN 'cancelled' ELSE status END,
 error_message=CASE WHEN status='pending' THEN $3 ELSE error_message END,
 max_attempts=attempt_count,next_retry_at=NULL,finished_at=COALESCE(finished_at,$4),updated_at=$4
 WHERE run_id=$1 AND id=ANY($2) AND (status='pending' OR (status='failed' AND attempt_count<max_attempts))`, runID, pq.StringArray(targets), message, now)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != int64(len(targets)) {
		return errors.New("未能结束全部排队目标")
	}
	return nil
}
