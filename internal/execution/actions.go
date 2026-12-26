package execution

import (
	"context"
	"database/sql"
	"errors"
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
