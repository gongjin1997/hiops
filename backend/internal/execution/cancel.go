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
	if in.StepID != "" || in.TargetID != "" {
		return Run{}, httpx.Rejection("取消操作适用于整次执行，不能指定步骤或目标")
	}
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
			if (tgt.Status == StatusRunning || tgt.needsResolution()) && (tgt.AttemptCount > 0 || tgt.ExternalRef != "") {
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
 WHERE run_id=$1 AND id=ANY($2::text[]) AND status IN ('running','unconfirmed','manual_intervention')
 RETURNING id,step_id,attempt_count
 )
 INSERT INTO exec_events(run_id,environment_id,step_id,target_id,event_type,status,message,payload_json)
 SELECT $1,$5,w.step_id,w.id,'target.cancel_requested','unconfirmed',$3,
 jsonb_build_object('actor',$6::text,'attempt',w.attempt_count,'rationale',$7::text)
 FROM waiting w JOIN unnest($2::text[]) WITH ORDINALITY ids(id,ord) ON ids.id=w.id ORDER BY ids.ord`,
		runID, pq.StringArray(active), stopWaitingMsg, now, envID, in.ActorID, reason); err != nil {
		return Run{}, err
	}

	header, err := finishCancellationTx(ctx, tx, run, openSteps, waitingSteps, reason, in.ActorID, now)
	if err != nil {
		return Run{}, err
	}
	updated, err := loadRunDetailsTx(ctx, tx, header, runWithHistory)
	if err != nil {
		return Run{}, err
	}
	// The owning project must already be stopped inside this transaction
	// when terminal callbacks run. Otherwise a queued cancellation could
	// briefly become a failed project with a spurious terminal event.
	detail := map[string]any{"rationale": reason}
	if len(active) > 0 {
		detail["inFlightTargets"] = len(active)
	}
	if err := in.recordActionTx(ctx, tx, updated, "execution.cancel", detail); err != nil {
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
	return updated, nil
}

// Persist the step states, run and event with one database call. A
// service/target may occur in multiple steps. Keep its lock as long as
// any corresponding target is still waiting on a remote result.
func finishCancellationTx(ctx context.Context, tx *sql.Tx, run Run, openSteps int, waitingSteps []string, reason, actor string, now time.Time) (Run, error) {
	status, event, message := StatusCancelled, "run.cancelled", reason
	if len(waitingSteps) > 0 {
		status, event, message = StatusUnconfirmed, "run.cancel_requested", stopWaitingMsg
	}
	header, err := scanRun(tx.QueryRowContext(ctx, `WITH steps AS (
 UPDATE exec_steps SET
  status=CASE WHEN id=ANY($2::text[]) THEN 'unconfirmed' ELSE 'cancelled' END,
  error_message=CASE WHEN id=ANY($2::text[]) THEN $3 ELSE $4 END,
  finished_at=CASE WHEN id=ANY($2::text[]) THEN NULL ELSE $5::timestamptz END,updated_at=$5
 WHERE run_id=$1 AND status NOT IN ('succeeded','succeeded_with_warnings','failed','skipped','cancelled')
 RETURNING 1
 ), stopped AS (
 UPDATE exec_runs SET status=$6,error_message=$3,
  finished_at=CASE WHEN $6='cancelled' THEN $5 ELSE NULL END,
  due=CASE WHEN $6='unconfirmed' THEN $7 ELSE due END,updated_at=$5
 WHERE id=$1 AND environment_id=$8 AND status=$9 AND (SELECT count(*) FROM steps)=$10
 RETURNING `+runColumns+`
 ), held AS (
 SELECT COALESCE(NULLIF(t.service_name,''),$11::text) AS service_name,t.target_key
 FROM exec_targets t WHERE t.run_id=$1 AND t.status='unconfirmed' AND $6='unconfirmed'
  AND t.target_kind IN ('host','container')
 ), expected AS (
 SELECT count(*) AS n FROM exec_target_locks
 WHERE run_id=$1 AND (service_name,target_key) NOT IN (SELECT service_name,target_key FROM held)
 ), released AS (
 DELETE FROM exec_target_locks
 WHERE run_id=$1 AND (service_name,target_key) NOT IN (SELECT service_name,target_key FROM held)
 RETURNING 1
 ), logged AS (
 INSERT INTO exec_events(run_id,environment_id,step_id,target_id,event_type,status,message,payload_json)
 SELECT id,environment_id,'','',$12,status,error_message,jsonb_build_object('actor',$13::text,'rationale',$4::text)
 FROM stopped WHERE (SELECT count(*) FROM released)=(SELECT n FROM expected)
 RETURNING 1
 ) SELECT `+runColumns+` FROM stopped WHERE EXISTS(SELECT 1 FROM logged)`,
		run.ID, pq.StringArray(waitingSteps), message, reason, now, status, now.Add(500*time.Millisecond),
		run.EnvID, run.Status, openSteps, run.ServiceName, event, actor))
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, errors.New("停止执行时未能写入全部记录")
	}
	return header, err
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
