package execution

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/lib/pq"

	"hiops/internal/execution/hoststep"
	"hiops/internal/httpx"
)

// Select once, before querying a node or updating rows. An ID takes
// precedence over a step key. Only an omitted selector means the whole run.
func (in ResolutionInput) selectedStep(run Run) (string, error) {
	var stepID string
	if in.StepID != "" {
		for _, st := range run.Steps {
			if st.ID == in.StepID {
				stepID = st.ID
				break
			}
			if st.StepKey == in.StepID {
				stepID = st.ID
			}
		}
		if stepID == "" {
			return "", httpx.Rejection("未找到指定的执行步骤")
		}
	}
	if in.TargetID == "" {
		return stepID, nil
	}
	for _, st := range run.Steps {
		if stepID != "" && stepID != st.ID {
			continue
		}
		for _, tgt := range st.Targets {
			if tgt.ID == in.TargetID {
				return st.ID, nil
			}
		}
	}
	return "", httpx.Rejection("未在指定范围内找到执行目标")
}

func (t *Target) needsResolution() bool {
	return t.Status == StatusUnconfirmed || t.Status == StatusManualIntervention
}

func (run *Run) hasUnresolvedTargets() bool {
	for i := range run.Steps {
		for j := range run.Steps[i].Targets {
			if run.Steps[i].Targets[j].needsResolution() {
				return true
			}
		}
	}
	return false
}

func (t *Target) canResolve(isolated, confirm bool) bool {
	if t.needsResolution() {
		return true
	}
	if !isolated {
		return false
	}
	if t.Status == StatusRunning {
		return true
	}
	return !confirm && (t.Status == StatusPending || t.Status == StatusFailed && t.hasAttemptsLeft())
}

type manualPlan struct {
	stepID              string
	isolated            bool
	ids                 []string
	attempts, openSteps int
}

// planResolution 是一次人工处理能覆盖的全部目标。详情和写入使用同一套判断，提交前在锁内重算。
func (run Run) planResolution(in ResolutionInput, confirm bool) (manualPlan, error) {
	var p manualPlan
	if confirm && run.Kind == KindOpsJob && isFileCollection(run) {
		return p, httpx.Rejection("文件收集必须取得已核实的文件，不能人工确认成功")
	}
	if IsTerminalStatus(run.Status) || run.Status == StatusPending {
		if confirm {
			return p, httpx.Rejection("仅待核对或需人工处理的执行允许确认成功")
		}
		return p, httpx.Rejection("仅待核对或需人工处理的执行允许放弃")
	}
	stepID, err := in.selectedStep(run)
	if err != nil {
		return p, err
	}
	p.stepID = stepID
	// A run isolated for internal errors can have only running targets, or
	// no dispatched work. Never turn an unsent target into a success.
	p.isolated = run.Status == StatusManualIntervention && stepID == "" && !run.hasUnresolvedTargets()
	for _, st := range run.Steps {
		if IsTerminalStatus(st.Status) || stepID != "" && stepID != st.ID {
			continue
		}
		p.openSteps++
		for _, tgt := range st.Targets {
			if in.TargetID != "" && in.TargetID != tgt.ID {
				continue
			}
			if !tgt.canResolve(p.isolated, confirm) {
				continue
			}
			if confirm && hoststep.Fields(st.ExecutorType) != nil {
				return p, httpx.Rejection("主机操作须取得对应节点回执，不能人工确认成功")
			}
			p.ids = append(p.ids, tgt.ID)
			if tgt.AttemptCount > 0 && (tgt.needsResolution() || tgt.Status == StatusRunning) {
				p.attempts++
			}
		}
	}
	if len(p.ids) == 0 {
		return p, httpx.Rejection("未找到待核对或需人工处理的目标")
	}
	return p, nil
}

// ResolutionOptions 只描述整次执行当前允许的操作，权限由调用方另行检查。
type ResolutionOptions struct {
	CanReconcile bool `json:"canReconcile" label:"可核对回执" required:"true"`
	CanConfirm   bool `json:"canConfirm" label:"可人工确认成功" required:"true"`
	CanAbandon   bool `json:"canAbandon" label:"可人工确认失败" required:"true"`
}

// AvailableResolutions 不向节点发起查询，也不修改执行记录。
func (s *Service) AvailableResolutions(run Run) ResolutionOptions {
	if run.Status != StatusManualIntervention && run.Status != StatusUnconfirmed && !run.hasUnresolvedTargets() {
		return ResolutionOptions{}
	}
	_, success := run.planResolution(ResolutionInput{}, true)
	_, failure := run.planResolution(ResolutionInput{}, false)
	out := ResolutionOptions{CanConfirm: success == nil, CanAbandon: failure == nil}
	for _, st := range run.Steps {
		for _, t := range st.Targets {
			if t.canReconcile() {
				if _, ok := s.Registry.Get(st.ExecutorType); ok {
					out.CanReconcile = true
					return out
				}
				break
			}
		}
	}
	return out
}

// ConfirmSucceeded records the operator's decision for the selected targets.
func (s *Service) ConfirmSucceeded(ctx context.Context, envID, runID string, in ResolutionInput) (Run, error) {
	return s.resolveManually(ctx, envID, runID, in, StatusSucceeded)
}

// AbandonTarget closes the selected attempts as failed and applies the step policy.
func (s *Service) AbandonTarget(ctx context.Context, envID, runID string, in ResolutionInput) (Run, error) {
	return s.resolveManually(ctx, envID, runID, in, StatusFailed)
}

func (s *Service) resolveManually(ctx context.Context, envID, runID string, in ResolutionInput, status string) (Run, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Run{}, err
	}
	defer tx.Rollback()
	if err := in.lockResolutionTx(ctx, tx, envID, runID); err != nil {
		return Run{}, err
	}
	run, err := s.loadRunTx(ctx, tx, runID, runWithTargets)
	if err != nil {
		return Run{}, err
	}
	if run.EnvID != envID {
		return Run{}, sql.ErrNoRows
	}
	confirm := status == StatusSucceeded
	plan, err := run.planResolution(in, confirm)
	if err != nil {
		return Run{}, err
	}
	// A-18: the rationale is optional and its absence is recorded explicitly.
	reason := strings.TrimSpace(in.Rationale)
	event, action, countKey, prefix := "abandoned", "execution.abandon", "abandoned", "人工放弃："
	if confirm {
		event, action, countKey, prefix = "confirm_succeeded", "execution.confirm_succeeded", "confirmed", "人工确认成功："
		if reason == "" {
			reason = "未填写依据"
		}
	} else if reason == "" {
		reason = "未填写理由"
	}
	message := prefix + reason
	now := time.Now().UTC()
	if err := writeResolutionsTx(ctx, tx, run, plan.ids, plan.attempts, now, status, event, message, reason, in.ActorID); err != nil {
		return Run{}, err
	}
	if plan.isolated && !confirm {
		// A run-level failure may have prevented even starting the first step.
		result, err := tx.ExecContext(ctx, `UPDATE exec_steps SET status='failed',error_message=$2,finished_at=$3,updated_at=$3
   WHERE run_id=$1 AND status IN ('pending','running','unconfirmed','manual_intervention')`, runID, message, now)
		if err != nil {
			return Run{}, err
		}
		if n, err := result.RowsAffected(); err != nil || n != int64(plan.openSteps) {
			return Run{}, errors.New("未能结束全部人工处理步骤")
		}
	}
	if run.Status == StatusManualIntervention && plan.stepID == "" {
		if err := appendEventTx(ctx, tx, runID, envID, "", "", "run."+event, status, message, map[string]any{"actor": in.ActorID, "rationale": reason}); err != nil {
			return Run{}, err
		}
	}
	if err := s.resumeResolvedTx(ctx, tx, runID, now, plan.ids, message); err != nil {
		return Run{}, err
	}
	updated, err := s.loadRunTx(ctx, tx, runID, runWithHistory)
	if err != nil {
		return Run{}, err
	}
	detail := map[string]any{
		"stepId": in.StepID, "targetId": in.TargetID, "rationale": reason, countKey: len(plan.ids),
	}
	if err := in.commitAction(ctx, tx, updated, action, detail); err != nil {
		return Run{}, err
	}
	return updated, nil
}

// Keep the original receipt, external reference and output. Only the open
// attempt belongs to this decision. Previous failures are historical facts.
func writeResolutionsTx(ctx context.Context, tx *sql.Tx, run Run, ids []string, attempts int, now time.Time, status, event, message, reason, actor string) error {
	var targets, finished, events int
	err := tx.QueryRowContext(ctx, `WITH resolved AS (
 UPDATE exec_targets SET status=$3, next_retry_at=NULL,
  max_attempts=CASE WHEN $3='failed' THEN attempt_count ELSE max_attempts END,
  error_message=CASE WHEN $3='succeeded' THEN '' WHEN status='failed' THEN error_message ELSE $4 END,
  finished_at=$5,updated_at=$5
 WHERE run_id=$1 AND id=ANY($2::text[]) AND (status IN ('unconfirmed','manual_intervention','running','pending')
  OR (status='failed' AND attempt_count<max_attempts))
 RETURNING id,step_id,attempt_count,external_ref
 ), finished AS (
 UPDATE exec_attempts a SET status=$3,message=$4,finished_at=$5,
 external_ref=COALESCE(NULLIF(t.external_ref,''),a.external_ref)
 FROM resolved t WHERE a.target_id=t.id AND a.attempt_no=t.attempt_count
  AND a.status IN ('running','unconfirmed','manual_intervention') AND a.finished_at IS NULL
 RETURNING a.id
 ), events AS (
 INSERT INTO exec_events(run_id,environment_id,step_id,target_id,event_type,status,message,payload_json)
 SELECT $1,$6,t.step_id,t.id,$7,$3,$4,jsonb_build_object('actor',$8::text,'rationale',$9::text,'attempt',t.attempt_count)
 FROM resolved t JOIN unnest($2::text[]) WITH ORDINALITY ids(id,ord) ON ids.id=t.id ORDER BY ids.ord
 RETURNING 1
 ) SELECT (SELECT count(*) FROM resolved),(SELECT count(*) FROM finished),(SELECT count(*) FROM events)`,
		run.ID, pq.StringArray(ids), status, message, now, run.EnvID, "target."+event, actor, reason).Scan(&targets, &finished, &events)
	if err != nil {
		return err
	}
	if targets != len(ids) || events != len(ids) || finished != attempts {
		return errors.New("未能完整登记人工处理结果")
	}
	return nil
}

// Reactivate only steps reached by the selected targets. Recomputing a
// still-isolated step would leave a resolved target stuck indefinitely.
func (s *Service) resumeResolvedTx(ctx context.Context, tx *sql.Tx, runID string, now time.Time, ids []string, reason string) error {
	if len(ids) > 0 {
		var complete bool
		err := tx.QueryRowContext(ctx, `WITH selected AS (
  SELECT id FROM exec_steps WHERE run_id=$1 AND status='manual_intervention'
   AND id IN (SELECT step_id FROM exec_targets WHERE run_id=$1 AND id=ANY($2))
 ), steps AS (
  UPDATE exec_steps SET status='running',updated_at=$3
   WHERE id IN (SELECT id FROM selected) RETURNING id
 ), resumed AS (
  UPDATE exec_runs SET status='running',error_count=0,error_message='',manual_reason=$4,due=$3,updated_at=$3
   WHERE id=$1 AND status='manual_intervention' RETURNING id
 ) SELECT (SELECT count(*) FROM selected)=(SELECT count(*) FROM steps)
   AND (NOT EXISTS(SELECT 1 FROM exec_runs WHERE id=$1 AND status='manual_intervention')
        OR EXISTS(SELECT 1 FROM resumed))`, runID, pq.StringArray(ids), now, reason).Scan(&complete)
		if err != nil {
			return err
		}
		if !complete {
			return errors.New("未能恢复人工处理的步骤或运行")
		}
	}
	return s.recomputeStepAndRunStatusTx(ctx, tx, runID, now, ids)
}
