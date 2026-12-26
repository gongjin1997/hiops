package execution

import (
	"context"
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
	var reconciledTargets []string
	for _, p := range probes {
		if !p.ok || !p.res.Done {
			continue
		}
		curStatus, current, err := currentQueryTx(ctx, tx, &p.target, true)
		if err != nil {
			return Run{}, err
		}
		if !current {
			continue
		}
		closed, err := writeResultTx(ctx, tx, envID, &p.step, &p.target, curStatus, p.res.observed(p.target.ExternalRef), now, &in)
		if err != nil {
			return Run{}, err
		}
		if closed {
			reconciledTargets = append(reconciledTargets, p.target.ID)
		}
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
		"reconciled": len(reconciledTargets),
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
