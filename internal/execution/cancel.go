package execution

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/httpx"
)

// ErrTerminalCancel reports a cancel on a run that already finished.
var ErrTerminalCancel = httpx.Rejection("执行已处于终态，不能取消")

const stopWaitingMsg = "已请求停止，等待节点确认"

type externalCancel struct {
	exec StepExecutor
	req  CancelRequest
}

// CancelRun closes queued work in the run transaction. Dispatched targets
// keep their instance locks until they report a real result. Signal their
// executors only after committing the attempt-specific cancellation events.
func (s *Service) CancelRun(ctx context.Context, envID, runID string, in ResolutionInput) (Run, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Run{}, err
	}
	defer tx.Rollback()
	if err := LockRunTx(ctx, tx, envID, runID); err != nil {
		return Run{}, err
	}
	run, err := s.loadRunTx(ctx, tx, runID, runWithTargets)
	if err != nil {
		return Run{}, err
	}
	if run.EnvID != envID {
		return Run{}, sql.ErrNoRows
	}
	if IsTerminalStatus(run.Status) {
		return Run{}, ErrTerminalCancel
	}

	now := time.Now().UTC()
	reason := strings.TrimSpace(in.Rationale)
	if reason == "" {
		reason = "人工取消执行"
	}
	var closed, immediate, active, waitingSteps []string
	var signals []externalCancel
	openSteps := 0
	for i := range run.Steps {
		st := &run.Steps[i]
		if IsTerminalStatus(st.Status) {
			continue
		}
		openSteps++
		closed, _ = st.stopQueuedTargets(closed, reason, now)
		exec, ok := s.Registry.Get(st.ExecutorType)
		before := len(active)
		for _, tgt := range st.Targets {
			if IsTerminalStatus(tgt.Status) {
				continue
			}
			// Dispatch may belong to another worker and not have a reference
			// yet. Its persisted attempt is enough to retain the lock.
			if (tgt.Status == StatusRunning || tgt.Status == StatusUnconfirmed) && (tgt.AttemptCount > 0 || tgt.ExternalRef != "") {
				active = append(active, tgt.ID)
				if ok && tgt.ExternalRef != "" {
					signals = append(signals, externalCancel{exec: exec, req: CancelRequest{EnvID: envID, RunID: runID, StepID: st.ID, TargetID: tgt.ID, TargetKey: tgt.TargetKey, ExternalRef: tgt.ExternalRef, Receipt: tgt.Receipt}})
				}
			} else {
				immediate = append(immediate, tgt.ID)
			}
		}
		if len(active) > before {
			waitingSteps = append(waitingSteps, st.ID)
		}
	}
	if err := stopQueuedTargetsTx(ctx, tx, runID, closed, reason, now); err != nil {
		return Run{}, err
	}
	if err := cancelRowsTx(ctx, tx, len(immediate), `UPDATE exec_targets SET status='cancelled',error_message=$3,
 max_attempts=attempt_count,next_retry_at=NULL,finished_at=$4,updated_at=$4
 WHERE run_id=$1 AND id=ANY($2)`, runID, pq.StringArray(immediate), reason, now); err != nil {
		return Run{}, err
	}

	// Store each event from the corresponding updated row, in target order.
	// A missed transition or event must abort the entire cancellation.
	if err := cancelRowsTx(ctx, tx, len(active), `WITH waiting AS (
 UPDATE exec_targets SET status='unconfirmed',error_message=$3,next_retry_at=NULL,updated_at=$4
 WHERE run_id=$1 AND id=ANY($2::text[]) AND status IN ('running','unconfirmed')
 RETURNING id,step_id,attempt_count
 )
 INSERT INTO exec_events(run_id,env_id,step_id,target_id,event_type,status,message,payload_json)
 SELECT $1,$5,w.step_id,w.id,'target.cancel_requested','unconfirmed',$3,
 jsonb_build_object('actor',$6::text,'attempt',w.attempt_count,'rationale',$7::text)
 FROM waiting w JOIN unnest($2::text[]) WITH ORDINALITY ids(id,ord) ON ids.id=w.id ORDER BY ids.ord`,
		runID, pq.StringArray(active), stopWaitingMsg, now, envID, in.ActorID, reason); err != nil {
		return Run{}, err
	}

	if err := cancelRowsTx(ctx, tx, openSteps, `UPDATE exec_steps SET
 status=CASE WHEN id=ANY($2::text[]) THEN 'unconfirmed' ELSE 'cancelled' END,
 error_message=CASE WHEN id=ANY($2::text[]) THEN $3 ELSE $4 END,
 finished_at=CASE WHEN id=ANY($2::text[]) THEN NULL ELSE $5::timestamptz END,updated_at=$5
 WHERE run_id=$1 AND status NOT IN ('succeeded','succeeded_with_warnings','failed','skipped','cancelled')`,
		runID, pq.StringArray(waitingSteps), stopWaitingMsg, reason, now); err != nil {
		return Run{}, err
	}

	status, event, message := StatusCancelled, "run.cancelled", reason
	detail := map[string]any{"rationale": reason}
	if len(active) > 0 {
		status, event, message = StatusUnconfirmed, "run.cancel_requested", stopWaitingMsg
		detail["inFlightTargets"] = len(active)
	}
	if err := cancelRowsTx(ctx, tx, 1, `UPDATE exec_runs SET status=$2,error_message=$3,
 finished_at=CASE WHEN $2='cancelled' THEN $4::timestamptz ELSE NULL END,
 due=CASE WHEN $2='unconfirmed' THEN $5 ELSE due END,updated_at=$4
 WHERE id=$1 AND env_id=$6 AND status=$7`, runID, status, message, now, now.Add(500*time.Millisecond), envID, run.Status); err != nil {
		return Run{}, err
	}
	if len(active) == 0 {
		if err := ReleaseTargetLocksTx(ctx, tx, runID); err != nil {
			return Run{}, err
		}
	} else {
		// Multiple steps can share a service/target. Retain a lock if any of
		// those steps is still awaiting confirmation.
		if _, err := tx.ExecContext(ctx, `DELETE FROM exec_target_locks l WHERE l.run_id=$1 AND NOT EXISTS(
      SELECT 1 FROM exec_targets t WHERE t.run_id=$1 AND t.status='unconfirmed'
      AND t.target_kind IN ('host','container') AND t.target_key=l.target_key
      AND COALESCE(NULLIF(t.service_name,''),$2)=l.service_name)`, runID, run.ServiceName); err != nil {
			return Run{}, err
		}
	}
	if err := appendEventTx(ctx, tx, runID, envID, "", "", event, status, message, map[string]any{"actor": in.ActorID, "rationale": reason}); err != nil {
		return Run{}, err
	}
	updated, err := s.loadRunTx(ctx, tx, runID, runWithHistory)
	if err != nil {
		return Run{}, err
	}
	if err := s.notifyLoadedTargetsTx(ctx, tx, updated, append(closed, immediate...)); err != nil {
		return Run{}, err
	}
	if len(active) == 0 && s.OnRunTerminal != nil {
		if err := s.OnRunTerminal(ctx, tx, updated); err != nil {
			return Run{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Run{}, err
	}
	for _, signal := range signals {
		_ = signal.exec.Cancel(ctx, signal.req)
	}
	s.recordAudit(ctx, envID, in.ActorID, in.ActorName, in.ActorType, "execution.cancel", runID, detail)
	return updated, nil
}

func cancelRowsTx(ctx context.Context, tx *sql.Tx, want int, query string, args ...any) error {
	if want == 0 {
		return nil
	}
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != int64(want) {
		return errors.New("停止执行时未能写入全部记录")
	}
	return nil
}
