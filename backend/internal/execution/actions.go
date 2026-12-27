package execution

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"strings"
	"time"

	"hiops/internal/audit"
	"hiops/internal/store"
)

// ResolutionInput carries actor identity and optional target selector and rationale
// for audited manual intervention actions (方案 6.7 / P5-15).
type ResolutionInput struct {
	ConfirmEnvironment string        `json:"confirmEnvironment,omitempty" label:"生产环境确认名称" desc:"生产环境重试执行时须填写当前环境名称"`
	TargetID           string        `json:"targetId,omitempty" label:"目标编号"`
	StepID             string        `json:"stepId,omitempty" label:"步骤编号"`
	Rationale          string        `json:"rationale,omitempty" label:"处理依据"`
	ActorID            string        `json:"-"`
	ActorName          string        `json:"-"`
	ActorType          string        `json:"-"`
	Origin             *ActionOrigin `json:"-"`
}

// ActionOrigin names the business record that initiated a kernel command.
// The server supplies it. Its audit shares the execution actor, environment
// and transaction, and refers to the exact run affected by this action.
type ActionOrigin struct {
	Action       string
	ResourceType string
	ResourceID   string
	Detail       map[string]any
	// BeforeResolveTx validates the selected business item after locking
	// the run, before reconciliation or a manual result can trigger callbacks.
	BeforeResolveTx func(context.Context, *sql.Tx) error
	// ApplyTx records the owning business transition from the updated run,
	// before either audit becomes visible. Do not commit or do external I/O.
	ApplyTx func(context.Context, *sql.Tx, Run) error
}

// commitAction makes the decision, target locks, events and environment
// audit visible together. External cancellation waits until this succeeds.
func (in ResolutionInput) commitAction(ctx context.Context, tx *sql.Tx, run Run, action string, detail map[string]any) error {
	if err := in.recordActionTx(ctx, tx, run, action, detail); err != nil {
		return err
	}
	return tx.Commit()
}

func (in ResolutionInput) recordActionTx(ctx context.Context, tx *sql.Tx, run Run, action string, detail map[string]any) error {
	actorType := in.ActorType
	if actorType == "" {
		actorType = "user"
	}
	if actorType == store.SubjectTypePersonalToken {
		actorType = "user"
		if detail == nil {
			detail = map[string]any{}
		}
		detail["authSubjectType"] = store.SubjectTypePersonalToken
	}
	event := audit.Event{
		ProjectID: run.EnvID, ActorID: in.ActorID, ActorName: in.ActorName, ActorType: actorType,
		ResourceType: "execution", ResourceID: run.ID, Action: action, Outcome: "success", Detail: detail,
	}
	if err := audit.RecordEnv(ctx, tx, event); err != nil {
		return fmt.Errorf("未能登记执行审计: %w", err)
	}
	if origin := in.Origin; origin != nil {
		if origin.ApplyTx != nil {
			if err := origin.ApplyTx(ctx, tx, run); err != nil {
				return err
			}
		}
		event.Action = origin.Action
		event.ResourceType = origin.ResourceType
		event.ResourceID = origin.ResourceID
		business := maps.Clone(origin.Detail)
		if business == nil {
			business = make(map[string]any)
		}
		business["executionRunId"] = run.ID
		if in.ActorType == store.SubjectTypePersonalToken {
			business["authSubjectType"] = in.ActorType
		}
		event.Detail = business
		if err := audit.RecordEnv(ctx, tx, event); err != nil {
			return fmt.Errorf("未能登记关联业务审计: %w", err)
		}
	}
	return nil
}

func (in ResolutionInput) lockResolutionTx(ctx context.Context, tx *sql.Tx, envID, runID string) error {
	if err := LockRunTx(ctx, tx, envID, runID); err != nil {
		return err
	}
	if origin := in.Origin; origin != nil && origin.BeforeResolveTx != nil {
		return origin.BeforeResolveTx(ctx, tx)
	}
	return nil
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
	if err := in.lockResolutionTx(ctx, tx, envID, runID); err != nil {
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
	detail := map[string]any{
		"stepId":     in.StepID,
		"targetId":   in.TargetID,
		"rationale":  strings.TrimSpace(in.Rationale),
		"reconciled": len(reconciledTargets),
	}
	if err := in.commitAction(ctx, tx, updated, "execution.reconcile", detail); err != nil {
		return Run{}, err
	}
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
