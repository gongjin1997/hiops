package execution

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"hiops/internal/execution/hoststep"
	"hiops/internal/httpx"
)

// ResolutionInput carries actor identity and optional target selector + mandatory rationale
// for audited manual intervention actions (方案 6.7 / P5-15).
type ResolutionInput struct {
	TargetID  string `json:"targetId,omitempty" label:"目标编号"`
	StepID    string `json:"stepId,omitempty" label:"步骤编号"`
	Rationale string `json:"rationale,omitempty" label:"处理依据"`
	ActorID   string `json:"-"`
	ActorName string `json:"-"`
	ActorType string `json:"-"`
}

// ErrTerminalCancel reports a cancel on a run that already finished.
var ErrTerminalCancel = httpx.Rejection("执行已处于终态，不能取消")

// CancelRun cancels an active execution run, invokes StepExecutor.Cancel on in-flight
// targets outside DB locks, releases exec_target_locks, and writes audit records.
func (s *Service) CancelRun(ctx context.Context, envID, runID string, in ResolutionInput) (Run, error) {
	type cancelTarget struct {
		exec   StepExecutor
		step   Step
		target Target
	}
	var toCancel []cancelTarget

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Run{}, err
	}
	defer tx.Rollback()

	if err := LockRunTx(ctx, tx, envID, runID); err != nil {
		return Run{}, err
	}
	run, err := s.loadRunTx(ctx, tx, runID, true)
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
	const stopWaitingMsg = "已请求停止，等待节点确认"

	type inFlightTarget struct {
		id      string
		stepID  string
		attempt int
	}
	var cancelTerminalTargets []string
	var retryStoppedTargets []string
	var inFlightTargets []inFlightTarget
	inFlightStepIDs := map[string]bool{}
	inFlightLockKeys := map[string]bool{}
	for _, st := range run.Steps {
		if IsTerminalStatus(st.Status) {
			continue
		}
		exec, ok := s.Registry.Get(st.ExecutorType)
		for _, tgt := range st.Targets {
			if tgt.Status == StatusFailed && tgt.AttemptCount < tgt.MaxAttempts {
				// Prevent a previously failed target awaiting next_retry_at from auto-retrying after cancel.
				retryStoppedTargets = append(retryStoppedTargets, tgt.ID)
				continue
			}
			if IsTerminalStatus(tgt.Status) {
				continue
			}
			// B20 #1: Dispatched in-flight targets (external_ref != "") transition to unconfirmed
			// ("已请求停止，等待节点确认") until external cancellation/receipt is confirmed.
			// P-04: a target whose dispatch is still running here has no external_ref yet. Keep
			// treating it as in-flight across repeated CancelRun calls while this attempt is still
			// dispatching, retain its lock, and let Phase 3 send the late Cancel.
			activeAttempt, hasDisp := s.inflightDispatches.Load(tgt.ID)
			dispatching := hasDisp && activeAttempt == tgt.AttemptCount && (tgt.Status == StatusRunning || tgt.Status == StatusUnconfirmed)
			if dispatching || ((tgt.Status == StatusRunning || tgt.Status == StatusUnconfirmed) && tgt.ExternalRef != "") {
				inFlightTargets = append(inFlightTargets, inFlightTarget{id: tgt.ID, stepID: st.ID, attempt: tgt.AttemptCount})
				inFlightStepIDs[st.ID] = true
				svc := tgt.ServiceName
				if svc == "" {
					svc = run.ServiceName
				}
				if svc != "" {
					inFlightLockKeys[svc+"\x00"+tgt.TargetKey] = true
				}
				if ok && tgt.ExternalRef != "" {
					toCancel = append(toCancel, cancelTarget{exec: exec, step: st, target: tgt})
				}
				continue
			}
			cancelTerminalTargets = append(cancelTerminalTargets, tgt.ID)
		}
	}

	// Cancel pending automatic retries on already-failed targets.
	for _, tid := range retryStoppedTargets {
		if _, err := tx.ExecContext(ctx, `UPDATE exec_targets SET max_attempts=attempt_count, next_retry_at=NULL, finished_at=COALESCE(finished_at,$2), updated_at=$2 WHERE id=$1`,
			tid, now); err != nil {
			return Run{}, err
		}
	}
	// Mark undispatched non-terminal targets as cancelled immediately.
	for _, tid := range cancelTerminalTargets {
		if _, err := tx.ExecContext(ctx, `UPDATE exec_targets SET status=$2, error_message=$3, max_attempts=attempt_count, next_retry_at=NULL, finished_at=$4, updated_at=$4 WHERE id=$1`,
			tid, StatusCancelled, reason, now); err != nil {
			return Run{}, err
		}
	}
	// Mark dispatched/dispatching in-flight targets as unconfirmed awaiting node confirmation,
	// recording attempt-scoped cancel intent so later retries never inherit an earlier cancel.
	for _, ift := range inFlightTargets {
		if _, err := tx.ExecContext(ctx, `UPDATE exec_targets SET status=$2, error_message=$3, next_retry_at=NULL, updated_at=$4 WHERE id=$1`,
			ift.id, StatusUnconfirmed, stopWaitingMsg, now); err != nil {
			return Run{}, err
		}
		if err := appendEventTx(ctx, tx, runID, envID, ift.stepID, ift.id, "target.cancel_requested", StatusUnconfirmed, stopWaitingMsg, map[string]any{
			"actor":     in.ActorID,
			"attempt":   ift.attempt,
			"rationale": reason,
		}); err != nil {
			return Run{}, err
		}
	}

	if len(inFlightTargets) > 0 {
		for _, st := range run.Steps {
			if IsTerminalStatus(st.Status) {
				continue
			}
			if inFlightStepIDs[st.ID] {
				if _, err := tx.ExecContext(ctx, `UPDATE exec_steps SET status=$2, error_message=$3, updated_at=$4 WHERE id=$1`,
					st.ID, StatusUnconfirmed, stopWaitingMsg, now); err != nil {
					return Run{}, err
				}
			} else {
				if _, err := tx.ExecContext(ctx, `UPDATE exec_steps SET status=$2, error_message=$3, finished_at=$4, updated_at=$4 WHERE id=$1`,
					st.ID, StatusCancelled, reason, now); err != nil {
					return Run{}, err
				}
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE exec_runs SET status=$2, error_message=$3, due=$4, updated_at=$5 WHERE id=$1`,
			runID, StatusUnconfirmed, stopWaitingMsg, now.Add(500*time.Millisecond), now); err != nil {
			return Run{}, err
		}
		// Keep target locks for in-flight unconfirmed targets; release locks for all already-settled targets.
		rows, lerr := tx.QueryContext(ctx, `SELECT env_id, service_name, target_key FROM exec_target_locks WHERE run_id=$1`, runID)
		if lerr != nil {
			return Run{}, lerr
		}
		type lk struct{ envID, svc, key string }
		var release []lk
		for rows.Next() {
			var item lk
			if err := rows.Scan(&item.envID, &item.svc, &item.key); err != nil {
				rows.Close()
				return Run{}, err
			}
			if !inFlightLockKeys[item.svc+"\x00"+item.key] {
				release = append(release, item)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return Run{}, err
		}
		rows.Close()
		for _, item := range release {
			if _, err := tx.ExecContext(ctx, `DELETE FROM exec_target_locks WHERE run_id=$1 AND env_id=$2 AND service_name=$3 AND target_key=$4`,
				runID, item.envID, item.svc, item.key); err != nil {
				return Run{}, err
			}
		}
		if err := appendEventTx(ctx, tx, runID, envID, "", "", "run.cancel_requested", StatusUnconfirmed, stopWaitingMsg, map[string]any{"actor": in.ActorID, "rationale": reason}); err != nil {
			return Run{}, err
		}
		if err := s.notifyTargetsTerminalTx(ctx, tx, runID, cancelTerminalTargets); err != nil {
			return Run{}, err
		}
		updated, err := s.loadRunTx(ctx, tx, runID, true)
		if err != nil {
			return Run{}, err
		}
		if err := tx.Commit(); err != nil {
			return Run{}, err
		}
		// Invoke StepExecutor.Cancel outside DB lock so agents receive cancel signal on heartbeat.
		for _, tc := range toCancel {
			_ = tc.exec.Cancel(ctx, CancelRequest{
				EnvID:       envID,
				RunID:       runID,
				StepID:      tc.step.ID,
				TargetID:    tc.target.ID,
				TargetKey:   tc.target.TargetKey,
				ExternalRef: tc.target.ExternalRef,
				Receipt:     tc.target.Receipt,
			})
		}
		s.recordAudit(ctx, envID, in.ActorID, in.ActorName, in.ActorType, "execution.cancel", runID, map[string]any{"rationale": reason, "inFlightTargets": len(inFlightTargets)})
		return updated, nil
	}

	if _, err := tx.ExecContext(ctx, `UPDATE exec_steps SET status=$2, error_message=$3, finished_at=$4, updated_at=$4
 WHERE run_id=$1 AND status NOT IN ('succeeded','succeeded_with_warnings','failed','skipped','cancelled')`, runID, StatusCancelled, reason, now); err != nil {
		return Run{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE exec_runs SET status=$2, error_message=$3, finished_at=$4, updated_at=$4 WHERE id=$1`,
		runID, StatusCancelled, reason, now); err != nil {
		return Run{}, err
	}
	if err := ReleaseTargetLocksTx(ctx, tx, runID); err != nil {
		return Run{}, err
	}
	if err := appendEventTx(ctx, tx, runID, envID, "", "", "run.cancelled", StatusCancelled, reason, map[string]any{"actor": in.ActorID}); err != nil {
		return Run{}, err
	}
	if err := s.notifyTargetsTerminalTx(ctx, tx, runID, cancelTerminalTargets); err != nil {
		return Run{}, err
	}
	updated, err := s.loadRunTx(ctx, tx, runID, true)
	if err != nil {
		return Run{}, err
	}
	if s.OnRunTerminal != nil {
		if err := s.OnRunTerminal(ctx, tx, updated); err != nil {
			return Run{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Run{}, err
	}
	s.recordAudit(ctx, envID, in.ActorID, in.ActorName, in.ActorType, "execution.cancel", runID, map[string]any{"rationale": reason})
	return updated, nil
}

// Retry probes do not hold the run lock. A completed probe belongs only to
// the observed attempt. An intervening retry can finish before we take the
// lock, so checking just the terminal run status is insufficient.
func sameRetryObservation(before, locked Run) bool {
	if before.ID != locked.ID || before.EnvID != locked.EnvID || before.Status != locked.Status ||
		!before.UpdatedAt.Equal(locked.UpdatedAt) || len(before.Steps) != len(locked.Steps) {
		return false
	}
	for i := range before.Steps {
		a, b := &before.Steps[i], &locked.Steps[i]
		if a.ID != b.ID || a.Status != b.Status || a.ExecutorType != b.ExecutorType || !a.UpdatedAt.Equal(b.UpdatedAt) ||
			!bytes.Equal(a.Input, b.Input) || len(a.Targets) != len(b.Targets) {
			return false
		}
		for j := range a.Targets {
			x, y := &a.Targets[j], &b.Targets[j]
			if x.ID != y.ID || x.Status != y.Status || x.AttemptCount != y.AttemptCount || x.ExternalRef != y.ExternalRef ||
				x.TargetKind != y.TargetKind || x.TargetKey != y.TargetKey || !x.UpdatedAt.Equal(y.UpdatedAt) || !bytes.Equal(x.Receipt, y.Receipt) {
				return false
			}
		}
	}
	return true
}

// RetryRun resets failed steps/targets (or a specific stepId) to pending for re-execution,
// ALWAYS checking live external status via StepExecutor.Query BEFORE allowing retry so an
// in-flight external job is never duplicated (问题 26 / P5-15).
func (s *Service) RetryRun(ctx context.Context, envID, runID string, in ResolutionInput) (Run, error) {
	// Step 1: Read current run & check any targets with external_ref outside DB lock.
	cur, err := s.GetRun(ctx, envID, runID)
	if err != nil {
		return Run{}, err
	}
	if cur.Kind == KindOpsJob && isFileCollection(cur) {
		return Run{}, httpx.Rejection("文件收集请重新选择目标并确认授权后新建作业")
	}
	if cur.Status == StatusRunning || cur.Status == StatusPending {
		return Run{}, httpx.Rejection("执行尚在运行中，不能重复重试")
	}
	for _, st := range cur.Steps {
		if in.StepID != "" && st.ID != in.StepID && st.StepKey != in.StepID {
			continue
		}
		exec, ok := s.Registry.Get(st.ExecutorType)
		for _, tgt := range st.Targets {
			if tgt.Status == StatusUnconfirmed || tgt.Status == StatusManualIntervention {
				return Run{}, httpx.Rejection(fmt.Sprintf("目标 %s 处于待核对状态，先对待核对项做核对、确认成功或放弃", tgt.TargetKey))
			}
			if tgt.Status != StatusFailed && tgt.Status != StatusCancelled {
				continue
			}
			if st.ExecutorType == APICallType && tgt.ExternalRef != "" {
				return Run{}, httpx.Rejection("接口请求已有发送记录，不能重发，请先核对上游结果")
			}
			if tgt.ExternalRef != "" {
				if !ok {
					return Run{}, httpx.Rejection("无法核对上一次作业，请先确认执行器可用")
				}
				qRes, qErr := exec.Query(ctx, QueryRequest{
					EnvID:       envID,
					RunID:       runID,
					StepID:      st.ID,
					StepKey:     st.StepKey,
					TargetID:    tgt.ID,
					TargetKind:  tgt.TargetKind,
					TargetKey:   tgt.TargetKey,
					Actor:       cur.Actor,
					ExternalRef: tgt.ExternalRef,
					Receipt:     tgt.Receipt,
					StepInput:   st.Input,
				})
				if hoststep.Fields(st.ExecutorType) != nil && (qErr != nil || qRes.Status == StatusSucceeded) {
					return Run{}, httpx.Rejection("请核对主机操作原回执，不能重复执行")
				}
				if qErr != nil {
					return Run{}, httpx.Rejection("无法核对上一次作业，请确认原作业状态后再重试")
				}
				if !qRes.Done {
					return Run{}, httpx.Rejection(fmt.Sprintf("目标 %s 上一次关联作业（%s）仍在运行中，拒绝重复重试", tgt.TargetKey, tgt.ExternalRef))
				}
			}
		}
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Run{}, err
	}
	defer tx.Rollback()

	if err := LockRunTx(ctx, tx, envID, runID); err != nil {
		return Run{}, err
	}
	run, err := s.loadRunTx(ctx, tx, runID, true)
	if err != nil {
		return Run{}, err
	}

	if !sameRetryObservation(cur, run) {
		return Run{}, httpx.Rejection("核对期间执行状态已变化，请刷新后再重试")
	}
	if err := s.checkAPIRetry(ctx, tx, run, in.StepID); err != nil {
		return Run{}, err
	}
	// P-07: a step that finished with warnings can be run again too, when it is
	// the step asked for or when nothing failed.
	hasFailed := false
	for _, st := range run.Steps {
		if st.Status == StatusFailed || st.Status == StatusCancelled || st.Status == StatusManualIntervention {
			hasFailed = true
		}
	}
	retryWarnings := in.StepID != "" || !hasFailed
	retryable := func(status string) bool {
		return status == StatusFailed || status == StatusCancelled || status == StatusManualIntervention ||
			retryWarnings && status == StatusSucceededWithWarnings
	}
	// Re-acquire service-instance target locks for targets being retried!
	var lockKeys []TargetLockKey
	var retryStepIDs []string
	var retryTargetIDs []string
	for _, st := range run.Steps {
		if in.StepID != "" && st.ID != in.StepID && st.StepKey != in.StepID {
			continue
		}
		if !retryable(st.Status) {
			continue
		}
		retryStepIDs = append(retryStepIDs, st.ID)
		for _, tgt := range st.Targets {
			if retryable(tgt.Status) {
				retryTargetIDs = append(retryTargetIDs, tgt.ID)
				svc := tgt.ServiceName
				if svc == "" {
					svc = run.ServiceName
				}
				if svc != "" && (tgt.TargetKind == TargetHost || tgt.TargetKind == TargetContainer) {
					lockKeys = append(lockKeys, TargetLockKey{EnvID: envID, ServiceName: svc, TargetKey: tgt.TargetKey})
				}
			}
		}
	}
	if len(retryStepIDs) == 0 {
		return Run{}, httpx.Rejection("没有可重试的失败步骤")
	}
	if err := AcquireTargetLocksTx(ctx, tx, runID, run.Kind, lockKeys); err != nil {
		return Run{}, err
	}

	now := time.Now().UTC()
	for _, sid := range retryStepIDs {
		if _, err := tx.ExecContext(ctx, `UPDATE exec_steps SET status=$2, error_message='', finished_at=NULL, updated_at=$3 WHERE id=$1`, sid, StatusPending, now); err != nil {
			return Run{}, err
		}
	}
	for _, tid := range retryTargetIDs {
		if _, err := tx.ExecContext(ctx, `UPDATE exec_targets SET status=$2, max_attempts=GREATEST(max_attempts, attempt_count+1), external_ref='', error_message='', next_retry_at=NULL, finished_at=NULL, updated_at=$3 WHERE id=$1`, tid, StatusPending, now); err != nil {
			return Run{}, err
		}
	}
	// Also reset downstream cancelled steps that depended on retried steps.
	if _, err := tx.ExecContext(ctx, `UPDATE exec_steps SET status=$2, error_message='', finished_at=NULL, updated_at=$3 WHERE run_id=$1 AND status='cancelled'`, runID, StatusPending, now); err != nil {
		return Run{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE exec_targets SET status=$2, max_attempts=GREATEST(max_attempts, attempt_count+1), external_ref='', error_message='', finished_at=NULL, updated_at=$3 WHERE run_id=$1 AND status='cancelled'`, runID, StatusPending, now); err != nil {
		return Run{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE exec_runs SET status=$2, error_count=0, error_message='', manual_reason='', finished_at=NULL, due=$3, updated_at=$3 WHERE id=$1`,
		runID, StatusRunning, now); err != nil {
		return Run{}, err
	}
	if err := appendEventTx(ctx, tx, runID, envID, in.StepID, "", "run.retried", StatusRunning, "人工触发重试失败步骤", map[string]any{"actor": in.ActorID}); err != nil {
		return Run{}, err
	}
	updated, err := s.loadRunTx(ctx, tx, runID, true)
	if err != nil {
		return Run{}, err
	}
	if err := tx.Commit(); err != nil {
		return Run{}, err
	}
	s.recordAudit(ctx, envID, in.ActorID, in.ActorName, in.ActorType, "execution.retry", runID, map[string]any{"stepId": in.StepID})
	return updated, nil
}

// ReconcileTarget queries the live external state for unconfirmed/manual_intervention targets
// and writes back any terminal state found (action 1 of 3 audited manual actions).
func (s *Service) ReconcileTarget(ctx context.Context, envID, runID string, in ResolutionInput) (Run, error) {
	run, err := s.GetRun(ctx, envID, runID)
	if err != nil {
		return Run{}, err
	}
	type probe struct {
		step   Step
		target Target
		res    QueryResult
		ok     bool
	}
	var probes []probe
	for _, st := range run.Steps {
		exec, ok := s.Registry.Get(st.ExecutorType)
		if !ok {
			continue
		}
		for _, tgt := range st.Targets {
			if in.TargetID != "" && tgt.ID != in.TargetID {
				continue
			}
			if tgt.Status != StatusUnconfirmed && tgt.Status != StatusManualIntervention && tgt.Status != StatusRunning {
				continue
			}
			if tgt.ExternalRef == "" {
				continue
			}
			qRes, qErr := exec.Query(ctx, QueryRequest{
				EnvID:       envID,
				RunID:       runID,
				StepID:      st.ID,
				StepKey:     st.StepKey,
				TargetID:    tgt.ID,
				TargetKind:  tgt.TargetKind,
				TargetKey:   tgt.TargetKey,
				Actor:       run.Actor,
				ExternalRef: tgt.ExternalRef,
				Receipt:     tgt.Receipt,
				StepInput:   st.Input,
			})
			probes = append(probes, probe{step: st, target: tgt, res: qRes, ok: qErr == nil})
		}
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Run{}, err
	}
	defer tx.Rollback()
	if err := LockRunTx(ctx, tx, envID, runID); err != nil {
		return Run{}, err
	}
	now := time.Now().UTC()
	reconciled := 0
	var reconciledTargets []string
	for _, p := range probes {
		var curStatus string
		qErr := tx.QueryRowContext(ctx, `SELECT status FROM exec_targets WHERE id=$1 AND attempt_count=$2 AND external_ref=$3 FOR UPDATE`,
			p.target.ID, p.target.AttemptCount, p.target.ExternalRef).Scan(&curStatus)
		if errors.Is(qErr, sql.ErrNoRows) {
			continue
		}
		if qErr != nil {
			return Run{}, qErr
		}
		if curStatus != StatusRunning && curStatus != StatusUnconfirmed && curStatus != StatusManualIntervention {
			continue
		}
		if !p.ok || !p.res.Done {
			continue
		}
		st := p.res.Status
		if !ValidStatus(st) {
			rawStatus := strings.TrimSpace(st)
			if rawStatus == "" {
				rawStatus = "<空>"
			}
			msg := "核对结果不可识别：" + rawStatus
			if _, err := tx.ExecContext(ctx, `UPDATE exec_targets SET status=$2, error_message=$3, updated_at=$4 WHERE id=$1`,
				p.target.ID, StatusUnconfirmed, msg, now); err != nil {
				return Run{}, err
			}
			_ = appendEventTx(ctx, tx, runID, envID, p.step.ID, p.target.ID, "target.reconcile_unrecognized", StatusUnconfirmed, msg, map[string]any{"actor": in.ActorID, "rawStatus": st})
			continue
		}
		outJSON := defaultJSON(p.res.Output, "{}")
		if !IsTerminalStatus(st) {
			if _, err := tx.ExecContext(ctx, `UPDATE exec_attempts SET status=$3, external_ref=CASE WHEN $4<>'' THEN $4 ELSE external_ref END, message=$5, output_json=$6 WHERE target_id=$1 AND attempt_no=$2`,
				p.target.ID, p.target.AttemptCount, st, p.target.ExternalRef, p.res.Message, outJSON); err != nil {
				return Run{}, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE exec_targets SET status=$2, output_json=$3, error_message=$4, updated_at=$5 WHERE id=$1`,
				p.target.ID, st, outJSON, errMsgIfFailed(st, p.res.Message), now); err != nil {
				return Run{}, err
			}
			_ = appendEventTx(ctx, tx, runID, envID, p.step.ID, p.target.ID, "target.reconciled", st, "人工核对状态更新: "+p.res.Message, map[string]any{"actor": in.ActorID, "rationale": strings.TrimSpace(in.Rationale)})
			continue
		}
		if err := finishAttemptTx(ctx, tx, p.target.ID, p.target.AttemptCount, st, p.target.ExternalRef, p.res.Message, outJSON, now); err != nil {
			return Run{}, err
		}
		if st == StatusFailed && curStatus == StatusUnconfirmed {
			if _, err := tx.ExecContext(ctx, `UPDATE exec_targets SET status=$2, output_json=$3, error_message=$4, max_attempts=attempt_count, next_retry_at=NULL, finished_at=$5, updated_at=$5 WHERE id=$1`,
				p.target.ID, st, outJSON, errMsgIfFailed(st, p.res.Message), now); err != nil {
				return Run{}, err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `UPDATE exec_targets SET status=$2, output_json=$3, error_message=$4, finished_at=$5, updated_at=$5 WHERE id=$1`,
				p.target.ID, st, outJSON, errMsgIfFailed(st, p.res.Message), now); err != nil {
				return Run{}, err
			}
		}
		_ = appendEventTx(ctx, tx, runID, envID, p.step.ID, p.target.ID, "target.reconciled", st, "人工核对回写终态: "+p.res.Message, map[string]any{"actor": in.ActorID, "rationale": strings.TrimSpace(in.Rationale)})
		reconciledTargets = append(reconciledTargets, p.target.ID)
		reconciled++
	}
	if reconciled > 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE exec_runs SET status=$2, error_count=0, manual_reason='', updated_at=$3 WHERE id=$1 AND status='manual_intervention'`, runID, StatusRunning, now); err != nil {
			return Run{}, err
		}
	}
	if err := s.notifyTargetsTerminalTx(ctx, tx, runID, reconciledTargets); err != nil {
		return Run{}, err
	}
	if err := s.recomputeStepAndRunStatusTx(ctx, tx, runID, now); err != nil {
		return Run{}, err
	}
	updated, err := s.loadRunTx(ctx, tx, runID, true)
	if err != nil {
		return Run{}, err
	}
	if err := tx.Commit(); err != nil {
		return Run{}, err
	}
	s.recordAudit(ctx, envID, in.ActorID, in.ActorName, in.ActorType, "execution.reconcile", runID, map[string]any{
		"targetId":   in.TargetID,
		"rationale":  strings.TrimSpace(in.Rationale),
		"reconciled": reconciled,
	})
	return updated, nil
}

// ConfirmSucceeded marks unconfirmed/manual_intervention targets (or the run) as succeeded
// with an optional human rationale and resumes downstream DAG steps (action 2 of 3 audited manual actions).
func (s *Service) ConfirmSucceeded(ctx context.Context, envID, runID string, in ResolutionInput) (Run, error) {
	// A-18: the rationale is optional; an empty one is recorded as such.
	rationale := strings.TrimSpace(in.Rationale)
	if rationale == "" {
		rationale = "未填写依据"
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Run{}, err
	}
	defer tx.Rollback()
	if err := LockRunTx(ctx, tx, envID, runID); err != nil {
		return Run{}, err
	}
	run, err := s.loadRunTx(ctx, tx, runID, true)
	if err != nil {
		return Run{}, err
	}
	if run.EnvID != envID {
		return Run{}, sql.ErrNoRows
	}
	if run.Kind == KindOpsJob && isFileCollection(run) {
		return Run{}, httpx.Rejection("文件收集必须取得已核实的文件，不能人工确认成功")
	}
	var hasUnconfirmedTarget bool
	for _, st := range run.Steps {
		for _, tgt := range st.Targets {
			if (in.TargetID == "" || tgt.ID == in.TargetID) && (tgt.Status == StatusUnconfirmed || tgt.Status == StatusManualIntervention) {
				hasUnconfirmedTarget = true
				break
			}
		}
	}
	if !hasUnconfirmedTarget && run.Status != StatusUnconfirmed && run.Status != StatusManualIntervention && run.Status != StatusRunning {
		return Run{}, httpx.Rejection("仅待核对或需人工处理的执行允许确认成功")
	}

	now := time.Now().UTC()
	confirmed := 0
	var confirmedTargets []string
	for _, st := range run.Steps {
		if in.StepID != "" && st.ID != in.StepID && st.StepKey != in.StepID {
			continue
		}
		for _, tgt := range st.Targets {
			if in.TargetID != "" && tgt.ID != in.TargetID {
				continue
			}
			if tgt.Status == StatusUnconfirmed || tgt.Status == StatusManualIntervention {
				if hoststep.Fields(st.ExecutorType) != nil {
					return Run{}, httpx.Rejection("主机操作须取得对应节点回执，不能人工确认成功")
				}
				if _, err := tx.ExecContext(ctx, `UPDATE exec_targets SET status=$2, error_message='', finished_at=$3, updated_at=$3 WHERE id=$1`, tgt.ID, StatusSucceeded, now); err != nil {
					return Run{}, err
				}
				_ = appendEventTx(ctx, tx, runID, envID, st.ID, tgt.ID, "target.confirm_succeeded", StatusSucceeded, "人工确认成功："+rationale, map[string]any{"actor": in.ActorID, "rationale": rationale})
				confirmedTargets = append(confirmedTargets, tgt.ID)
				confirmed++
			}
		}
	}
	if confirmed == 0 && run.Status != StatusManualIntervention {
		return Run{}, httpx.Rejection("未找到待核对或需人工处理的目标")
	}
	if run.Status == StatusManualIntervention {
		if _, err := tx.ExecContext(ctx, `UPDATE exec_runs SET status=$2, error_count=0, error_message='', manual_reason=$3, due=$4, updated_at=$4 WHERE id=$1`,
			runID, StatusRunning, "人工确认成功："+rationale, now); err != nil {
			return Run{}, err
		}
		// Reset any manual_intervention steps without unconfirmed targets back to running so recompute derives cleanly.
		if _, err := tx.ExecContext(ctx, `UPDATE exec_steps SET status=$2, updated_at=$3 WHERE run_id=$1 AND status='manual_intervention'`, runID, StatusRunning, now); err != nil {
			return Run{}, err
		}
		if confirmed == 0 {
			for _, st := range run.Steps {
				for _, tgt := range st.Targets {
					if tgt.Status == StatusPending || tgt.Status == StatusRunning || tgt.Status == StatusUnconfirmed || tgt.Status == StatusManualIntervention {
						if hoststep.Fields(st.ExecutorType) != nil {
							return Run{}, httpx.Rejection("主机操作须取得对应节点回执，不能整次确认成功")
						}
						confirmedTargets = append(confirmedTargets, tgt.ID)
					}
				}
			}
			// Run-level manual_intervention (e.g. bad executor/internal error) confirmed succeeded.
			if _, err := tx.ExecContext(ctx, `UPDATE exec_targets SET status=$2, error_message='', finished_at=$3, updated_at=$3 WHERE run_id=$1 AND status IN ('pending','running','unconfirmed','manual_intervention')`, runID, StatusSucceeded, now); err != nil {
				return Run{}, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE exec_steps SET status=$2, finished_at=$3, updated_at=$3 WHERE run_id=$1 AND status IN ('pending','running','unconfirmed','manual_intervention')`, runID, StatusSucceeded, now); err != nil {
				return Run{}, err
			}
		}
		_ = appendEventTx(ctx, tx, runID, envID, "", "", "run.confirm_succeeded", StatusSucceeded, "人工确认成功："+rationale, map[string]any{"actor": in.ActorID, "rationale": rationale})
	}
	if err := s.notifyTargetsTerminalTx(ctx, tx, runID, confirmedTargets); err != nil {
		return Run{}, err
	}
	if err := s.recomputeStepAndRunStatusTx(ctx, tx, runID, now); err != nil {
		return Run{}, err
	}
	updated, err := s.loadRunTx(ctx, tx, runID, true)
	if err != nil {
		return Run{}, err
	}
	if err := tx.Commit(); err != nil {
		return Run{}, err
	}
	s.recordAudit(ctx, envID, in.ActorID, in.ActorName, in.ActorType, "execution.confirm_succeeded", runID, map[string]any{
		"targetId":  in.TargetID,
		"rationale": rationale,
		"confirmed": confirmed,
	})
	return updated, nil
}

// AbandonTarget abandons unconfirmed/manual_intervention targets (or the run) with an optional
// rationale, marks them failed, applies failure policy, releases target locks when terminal,
// and records audit evidence (action 3 of 3 audited manual actions).
func (s *Service) AbandonTarget(ctx context.Context, envID, runID string, in ResolutionInput) (Run, error) {
	// A-18: the rationale is optional; an empty one is recorded as such.
	rationale := strings.TrimSpace(in.Rationale)
	if rationale == "" {
		rationale = "未填写理由"
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Run{}, err
	}
	defer tx.Rollback()
	if err := LockRunTx(ctx, tx, envID, runID); err != nil {
		return Run{}, err
	}
	run, err := s.loadRunTx(ctx, tx, runID, true)
	if err != nil {
		return Run{}, err
	}
	if run.EnvID != envID {
		return Run{}, sql.ErrNoRows
	}
	var hasUnconfirmedTarget bool
	for _, st := range run.Steps {
		for _, tgt := range st.Targets {
			if (in.TargetID == "" || tgt.ID == in.TargetID) && (tgt.Status == StatusUnconfirmed || tgt.Status == StatusManualIntervention) {
				hasUnconfirmedTarget = true
				break
			}
		}
	}
	if !hasUnconfirmedTarget && run.Status != StatusUnconfirmed && run.Status != StatusManualIntervention && run.Status != StatusRunning {
		return Run{}, httpx.Rejection("仅待核对或需人工处理的执行允许放弃")
	}

	now := time.Now().UTC()
	abandoned := 0
	var abandonedTargets []string
	for _, st := range run.Steps {
		if in.StepID != "" && st.ID != in.StepID && st.StepKey != in.StepID {
			continue
		}
		for _, tgt := range st.Targets {
			if in.TargetID != "" && tgt.ID != in.TargetID {
				continue
			}
			if tgt.Status == StatusUnconfirmed || tgt.Status == StatusManualIntervention {
				if _, err := tx.ExecContext(ctx, `UPDATE exec_targets SET status=$2, max_attempts=attempt_count, error_message=$3, finished_at=$4, updated_at=$4 WHERE id=$1`,
					tgt.ID, StatusFailed, "人工放弃："+rationale, now); err != nil {
					return Run{}, err
				}
				_ = appendEventTx(ctx, tx, runID, envID, st.ID, tgt.ID, "target.abandoned", StatusFailed, "人工放弃："+rationale, map[string]any{"actor": in.ActorID, "rationale": rationale})
				abandonedTargets = append(abandonedTargets, tgt.ID)
				abandoned++
			}
		}
	}
	if abandoned == 0 && run.Status != StatusManualIntervention {
		return Run{}, httpx.Rejection("未找到待核对或需人工处理的目标")
	}
	if run.Status == StatusManualIntervention {
		for _, st := range run.Steps {
			for _, tgt := range st.Targets {
				if tgt.Status == StatusPending || tgt.Status == StatusRunning || tgt.Status == StatusUnconfirmed || tgt.Status == StatusManualIntervention {
					abandonedTargets = append(abandonedTargets, tgt.ID)
				}
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE exec_targets SET status=$2, max_attempts=attempt_count, error_message=$3, finished_at=$4, updated_at=$4 WHERE run_id=$1 AND status IN ('pending','running','unconfirmed','manual_intervention')`,
			runID, StatusFailed, "人工放弃："+rationale, now); err != nil {
			return Run{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE exec_steps SET status=$2, error_message=$3, finished_at=$4, updated_at=$4 WHERE run_id=$1 AND status IN ('pending','running','unconfirmed','manual_intervention')`,
			runID, StatusFailed, "人工放弃："+rationale, now); err != nil {
			return Run{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE exec_runs SET status=$2, error_message=$3, manual_reason=$3, finished_at=$4, updated_at=$4 WHERE id=$1`,
			runID, StatusFailed, "人工放弃："+rationale, now); err != nil {
			return Run{}, err
		}
		if err := ReleaseTargetLocksTx(ctx, tx, runID); err != nil {
			return Run{}, err
		}
		_ = appendEventTx(ctx, tx, runID, envID, "", "", "run.abandoned", StatusFailed, "人工放弃："+rationale, map[string]any{"actor": in.ActorID, "rationale": rationale})
		if err := s.notifyTargetsTerminalTx(ctx, tx, runID, abandonedTargets); err != nil {
			return Run{}, err
		}
	} else {
		if err := s.notifyTargetsTerminalTx(ctx, tx, runID, abandonedTargets); err != nil {
			return Run{}, err
		}
		if err := s.recomputeStepAndRunStatusTx(ctx, tx, runID, now); err != nil {
			return Run{}, err
		}
	}
	updated, err := s.loadRunTx(ctx, tx, runID, true)
	if err != nil {
		return Run{}, err
	}
	if run.Status == StatusManualIntervention && s.OnRunTerminal != nil {
		if err := s.OnRunTerminal(ctx, tx, updated); err != nil {
			return Run{}, err
		}
	}
	if err := tx.Commit(); err != nil {
		return Run{}, err
	}
	s.recordAudit(ctx, envID, in.ActorID, in.ActorName, in.ActorType, "execution.abandon", runID, map[string]any{
		"targetId":  in.TargetID,
		"rationale": rationale,
		"abandoned": abandoned,
	})
	return updated, nil
}

func isFileCollection(run Run) bool {
	for _, s := range run.Steps {
		if s.ExecutorType == OpsCollectType || s.StepKey == "file-collect" {
			return true
		}
	}
	return false
}
