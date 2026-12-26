package execution

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// ResolutionInput carries actor identity and optional target selector and rationale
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
	stepID, err := in.selectedStep(run)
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
		if stepID != "" && stepID != st.ID {
			continue
		}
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
	if err := s.resumeResolvedTx(ctx, tx, runID, now, reconciledTargets, ""); err != nil {
		return Run{}, err
	}
	updated, err := s.loadRunTx(ctx, tx, runID, runWithHistory)
	if err != nil {
		return Run{}, err
	}
	if err := tx.Commit(); err != nil {
		return Run{}, err
	}
	s.recordAudit(ctx, envID, in.ActorID, in.ActorName, in.ActorType, "execution.reconcile", runID, map[string]any{
		"stepId":     in.StepID,
		"targetId":   in.TargetID,
		"rationale":  strings.TrimSpace(in.Rationale),
		"reconciled": reconciled,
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
