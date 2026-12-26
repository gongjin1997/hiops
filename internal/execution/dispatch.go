package execution

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// A batch is reserved atomically, but its external calls can take time.
// Recheck this exact attempt immediately before handing it off. A different
// worker can have stopped the run while an earlier call was in progress.
// No transaction or database connection is held while the executor runs.
func (s *Service) dispatchReserved(ctx context.Context, exec StepExecutor, req DispatchRequest) (DispatchResult, error, bool) {
	var status, ref, runStatus string
	var deadline, overall *time.Time
	err := s.DB.QueryRowContext(ctx, `SELECT t.status, t.external_ref, r.status, t.deadline, r.deadline
 FROM exec_targets t JOIN exec_runs r ON r.id=t.run_id
 WHERE t.id=$1 AND t.attempt_count=$2 AND t.run_id=$3 AND t.step_id=$4`,
		req.TargetID, req.AttemptNo, req.RunID, req.StepID).Scan(&status, &ref, &runStatus, &deadline, &overall)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (ref != "" || status != StatusRunning && status != StatusUnconfirmed) {
		// Superseded, already dispatched or settled. There is no new result.
		return DispatchResult{}, nil, false
	}
	now := time.Now()
	var reason string
	switch {
	case ctx.Err() != nil:
		reason = "调度中断，目标未下发"
	case err != nil:
		reason = "无法核对下发状态，目标未下发"
	case status != StatusRunning || runStatus != StatusRunning:
		reason = "执行已停止，目标未下发"
	case overall != nil && !now.Before(*overall):
		reason = expiredPendingMessage
	case deadline != nil && !now.Before(*deadline):
		reason = "步骤执行超时，目标未下发"
	default:
		result, dispatchErr := exec.Dispatch(ctx, req)
		return result, dispatchErr, true
	}
	result := DispatchResult{Done: true, Status: StatusCancelled, Message: reason}
	if exec.Type() == APICallType {
		result.Receipt = json.RawMessage(`{"state":"not_sent"}`)
	}
	return result, nil, true
}
