package execution

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/lib/pq"
)

const (
	expiredPendingMessage = "整体执行超时，目标未下发"
	expiredQueueMessage   = "整体执行超时，已停止下发和自动重试"
)

func (r *Run) expired(now time.Time) bool {
	return r.Deadline != nil && !now.Before(*r.Deadline)
}

func (st *Step) hasInFlightTarget() bool {
	for i := range st.Targets {
		if status := st.Targets[i].Status; status == StatusRunning || status == StatusUnconfirmed {
			return true
		}
	}
	return false
}

// Close only work that hasn't been sent. Running targets still need their
// real result or explicit reconciliation. A failed attempt keeps its original
// evidence, but cannot schedule another dispatch once the budget is exhausted.
func expireQueueTx(ctx context.Context, tx *sql.Tx, run *Run, now time.Time) ([]string, error) {
	var targets, steps []string
	stoppedRetries := 0
	for i := range run.Steps {
		st := &run.Steps[i]
		if IsTerminalStatus(st.Status) || st.Status == StatusManualIntervention {
			continue
		}
		if st.Status == StatusPending {
			st.Status = StatusCancelled
			steps = append(steps, st.ID)
		}
		var retries int
		targets, retries = st.stopQueuedTargets(targets, expiredPendingMessage, now)
		stoppedRetries += retries
	}
	if len(targets) == 0 && len(steps) == 0 {
		return nil, nil
	}
	if len(steps) > 0 {
		res, err := tx.ExecContext(ctx, `UPDATE exec_steps SET status='cancelled',error_message=$3,finished_at=$4,updated_at=$4
 WHERE run_id=$1 AND id=ANY($2) AND status='pending'`, run.ID, pq.StringArray(steps), expiredPendingMessage, now)
		if err != nil {
			return nil, err
		}
		if n, err := res.RowsAffected(); err != nil || n != int64(len(steps)) {
			return nil, errors.New("未能结束全部超时步骤")
		}
	}
	if err := stopQueuedTargetsTx(ctx, tx, run.ID, targets, expiredPendingMessage, now); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE exec_runs SET error_message=$2,updated_at=$3 WHERE id=$1`, run.ID, expiredQueueMessage, now); err != nil {
		return nil, err
	}
	err := appendEventTx(ctx, tx, run.ID, run.EnvID, "", "", "run.deadline_reached", run.Status, expiredQueueMessage, map[string]int{
		"cancelledTargets": len(targets) - stoppedRetries, "stoppedRetries": stoppedRetries,
	})
	return targets, err
}
