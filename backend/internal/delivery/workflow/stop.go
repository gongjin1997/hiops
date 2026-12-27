package workflow

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strings"
	"time"

	"hiops/internal/execution"
	"hiops/internal/httpx"
)

// A manual retry can reuse the run ID. Bind a stop to the last retry
// visible when the operator requested it, while allowing normal progress.
type stopTarget struct {
	project     Project
	runID, kind string
	retrySeq    int64
}

func readStopTarget(ctx context.Context, q queryRunner, envID, projectID string, lock bool) (stopTarget, error) {
	query := `SELECT ` + projectColumns + `,
 coalesce((SELECT e.seq FROM exec_events e
 WHERE e.run_id=CASE WHEN p.status='verifying' THEN p.verify_run_id ELSE p.execution_run_id END
 AND e.environment_id=p.environment_id AND e.event_type='run.retried' ORDER BY e.seq DESC LIMIT 1),0)
 FROM delivery_v2_projects p WHERE environment_id=$1 AND id=$2`
	if lock {
		// We own the run lock. A project writer may itself be waiting
		// for this run, so don't create a lock cycle.
		query += " FOR UPDATE OF p NOWAIT"
	}
	var t stopTarget
	p, err := scanProjectRow(q.QueryRowContext(ctx, query, envID, projectID), &t.retrySeq)
	if err != nil {
		return t, err
	}
	t.project, t.runID, t.kind = p, p.ExecutionRunID, execution.KindDeliveryPlan
	if p.Status == StatusVerifying {
		t.runID, t.kind = p.VerifyRunID, execution.KindDeliveryVerify
	}
	return t, nil
}

func stopChanged() error {
	return &GateError{Status: http.StatusConflict, Message: "工程或关联执行已更新，请刷新后再停止"}
}

func (t stopTarget) sameAttempt(other stopTarget) bool {
	return t.project.Status == other.project.Status && t.project.ExecutionRunID == other.project.ExecutionRunID &&
		t.project.VerifyRunID == other.project.VerifyRunID && t.retrySeq == other.retrySeq
}

// StopExecution shares the kernel's transaction and its post-commit signal.
// D-15 allows the project alone to stop if its run has ended or vanished.
func (s *Service) StopExecution(ctx context.Context, envID, projectID, reason, actorID, actorName, actorType string) (Project, error) {
	target, err := readStopTarget(ctx, s.DB, envID, projectID, false)
	if err != nil {
		return Project{}, err
	}
	if err := ValidateProjectCommandState("stop", target.project.Status, target.project.PlanFrozen); err != nil {
		return Project{}, err
	}
	reason = strings.TrimSpace(reason)
	if reason == "" {
		reason = "操作员停止执行"
	}
	origin := &execution.ActionOrigin{
		Action: "delivery.project.stop", ResourceType: "delivery_project", ResourceID: projectID,
		Detail: map[string]any{"runId": target.runID, "reason": reason},
		ApplyTx: func(ctx context.Context, tx *sql.Tx, run execution.Run) error {
			return s.markStoppedTx(ctx, tx, target, &run, actorID, reason)
		},
	}
	if target.runID != "" && s.ExecutionService != nil {
		_, err = s.ExecutionService.CancelRun(ctx, envID, target.runID, execution.ResolutionInput{
			ActorID: actorID, ActorName: actorName, ActorType: actorType, Rationale: reason, Origin: origin,
		})
		if err == nil {
			return s.GetProject(ctx, envID, projectID)
		}
		var gate *GateError
		if errors.As(err, &gate) {
			return Project{}, gate
		}
		if !errors.Is(err, execution.ErrTerminalCancel) && !errors.Is(err, sql.ErrNoRows) {
			return Project{}, s.stopFailed(ctx, target, actorID, reason)
		}
	}

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Project{}, err
	}
	defer tx.Rollback()
	var run *execution.Run
	if target.runID != "" {
		if err := execution.LockRunTx(ctx, tx, envID, target.runID); err != nil {
			return Project{}, err
		}
		var r execution.Run
		err = tx.QueryRowContext(ctx, `SELECT id,environment_id,kind,source_ref,status FROM exec_runs WHERE id=$1 FOR SHARE`,
			target.runID).Scan(&r.ID, &r.EnvID, &r.Kind, &r.SourceRef, &r.Status)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Project{}, planWriteError()
		}
		if err == nil {
			if r.EnvID != envID || r.Kind != target.kind || r.SourceRef != projectID || !execution.IsTerminalStatus(r.Status) {
				return Project{}, stopChanged()
			}
			if s.ExecutionService != nil {
				r, err = s.ExecutionService.GetRunProgressTx(ctx, tx, envID, r.ID)
				if err != nil {
					return Project{}, planWriteError()
				}
			}
			run = &r
		}
	}
	if err := s.markStoppedTx(ctx, tx, target, run, actorID, reason); err != nil {
		return Project{}, err
	}
	if err := commitProjectAction(ctx, tx, envID, actorID, actorName, actorType, origin.Action, projectID, origin.Detail); err != nil {
		return Project{}, err
	}
	return s.GetProject(ctx, envID, projectID)
}

func (s *Service) markStoppedTx(ctx context.Context, tx *sql.Tx, before stopTarget, run *execution.Run, actor, reason string) error {
	if run != nil && (run.ID != before.runID || run.EnvID != before.project.EnvID ||
		run.Kind != before.kind || run.SourceRef != before.project.ID) {
		return stopChanged()
	}
	target, err := readStopTarget(ctx, tx, before.project.EnvID, before.project.ID, true)
	var state interface{ SQLState() string }
	if errors.Is(err, sql.ErrNoRows) || (errors.As(err, &state) && state.SQLState() == "55P03") {
		return stopChanged()
	}
	if err != nil {
		return planWriteError()
	}
	p := target.project
	if !target.sameAttempt(before) {
		return stopChanged()
	}
	// A missing or stale reference is harmless only when the project has
	// no other live work. Never guess which execution to cancel.
	if run == nil || execution.IsTerminalStatus(run.Status) {
		var active bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM exec_runs
 WHERE environment_id=$1 AND source_ref=$2 AND kind IN ('delivery_plan','delivery_verify')
 AND status NOT IN ('succeeded','succeeded_with_warnings','failed','cancelled','skipped'))`,
			p.EnvID, p.ID).Scan(&active); err != nil {
			return planWriteError()
		}
		if active {
			return stopChanged()
		}
	}
	if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_projects SET status='stopped',updated_at=now()
 WHERE environment_id=$1 AND id=$2 AND status=$3`, p.EnvID, p.ID, p.Status); err != nil {
		return planWriteError()
	}
	p.Status = StatusStopped
	if run != nil && run.Kind == execution.KindDeliveryPlan {
		items, err := openReceiptItemsTx(ctx, tx, p)
		if err != nil {
			return planWriteError()
		}
		if _, err := s.syncPlanReceipts(ctx, tx, p, run, items, true); err != nil {
			return planWriteError()
		}
	}
	if err := s.appendEventTx(ctx, tx, p.ID, p.EnvID, "project.stopped", p.CurrentStep, p.Status,
		"已请求停止执行："+reason, actor, map[string]any{"runId": target.runID, "reason": reason}); err != nil {
		return planWriteError()
	}
	return nil
}

// The command may have timed out waiting for the kernel. Only log the
// failure against the original request. Never restore over a newer action.
func (s *Service) stopFailed(ctx context.Context, target stopTarget, actorID, reason string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return planWriteError()
	}
	defer tx.Rollback()
	p := target.project
	current, err := readStopTarget(ctx, tx, p.EnvID, p.ID, true)
	if err != nil || !current.sameAttempt(target) {
		return planWriteError()
	}
	if err := s.appendEventTx(ctx, tx, p.ID, p.EnvID, "project.stop_failed", p.CurrentStep, p.Status,
		"停止请求没有送达执行内核，工程保持原状态", actorID, map[string]any{"runId": target.runID, "reason": reason}); err != nil {
		return planWriteError()
	}
	if err := tx.Commit(); err != nil {
		return planWriteError()
	}
	return &GateError{
		Status: http.StatusConflict, Message: "停止请求没有送达执行内核，执行可能仍在进行，工程保持原状态，请稍后重试",
		Violations: []httpx.GateViolation{{Code: "stop_not_delivered", Message: "执行内核没有接受取消请求"}},
	}
}
