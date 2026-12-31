package workflow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"hiops/internal/execution"
	"hiops/internal/scheduler"
	"hiops/internal/store"
)

// KindDeliverySync 在执行回调未完成时补查交付结果。
const KindDeliverySync = "delivery.sync"

const activeProjects = ` FROM delivery_v2_projects
 WHERE status IN ('running','verifying') AND (execution_run_id<>'' OR verify_run_id<>'')`

func (s *Service) RegisterScheduledTasks(r *scheduler.Runner) error {
	if r == nil || s == nil || s.DB == nil {
		return nil
	}
	return scheduler.RegisterEnvPoller(r, scheduler.EnvPollerConfig{
		Name:         KindDeliverySync,
		PollInterval: 5 * time.Second,
		Lease:        30 * time.Second,
		ReadyQuery:   "SELECT environment_id" + activeProjects,
		Run: func(ctx context.Context, envID string) (bool, error) {
			// 每个调度周期只扫描一遍，运行中不等于马上需要重跑。
			return false, s.SyncActiveProjects(ctx, envID)
		},
	})
}

// SyncActiveProjects 按编号翻页，遭遇行锁时留到下一轮，不挡住后续工程。
func (s *Service) SyncActiveProjects(ctx context.Context, envID string) error {
	const pageSize = 64
	var after string
	var lastErr error
	for {
		ids, err := store.Rows(ctx, s.DB, func(row *sql.Rows, id *string) error { return row.Scan(id) },
			"SELECT id"+activeProjects+` AND environment_id=$1 AND id>$2 ORDER BY id LIMIT $3`, envID, after, pageSize)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := s.syncExecution(ctx, envID, id, false); err != nil {
				lastErr = err
			}
		}
		if len(ids) < pageSize {
			return lastErr
		}
		after = ids[pageSize-1]
	}
}

// SyncExecution reconciles the active kernel run's persisted state into delivery_v2_plan_items
// and delivery_v2_projects without synchronously advancing the execution kernel (B07 / B08).
// Locks delivery_v2_projects and delivery_v2_plan_items BEFORE reading the kernel run in the
// same transaction so stale pre-lock snapshots can never overwrite kernel terminal writes,
// retries, or stop transitions.
func (s *Service) SyncExecution(ctx context.Context, envID, projectID string) error {
	return s.syncExecution(ctx, envID, projectID, true)
}

// syncExecution with wait=false skips the sync when another writer holds the
// project row, so reading project details never queues behind a write (D-08).
// The background scheduler and the writer itself keep the project in step.
func (s *Service) syncExecution(ctx context.Context, envID, projectID string, wait bool) error {
	if s.ExecutionService == nil {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	lock := "FOR UPDATE"
	if !wait {
		lock = "FOR UPDATE SKIP LOCKED"
	}
	proj, err := scanProjectRow(tx.QueryRowContext(ctx, selectProject+" "+lock, envID, projectID))
	if !wait && errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if proj.Status == StatusVerifying && proj.VerifyRunID != "" {
		return s.syncVerifyRunTx(ctx, tx, envID, proj)
	}
	if proj.ExecutionRunID == "" || proj.closed() {
		return nil
	}
	run, err := s.ExecutionService.GetRunProgressTx(ctx, tx, envID, proj.ExecutionRunID)
	if err != nil {
		return err
	}
	// 只有计划执行和工程双向匹配才读取、锁定和推进计划项。
	if run.Kind != execution.KindDeliveryPlan || run.SourceRef != projectID {
		return nil
	}
	items, err := openReceiptItemsTx(ctx, tx, proj)
	if err != nil {
		return err
	}

	itemsChanged, err := s.syncPlanReceipts(ctx, tx, proj, &run, items, false)
	if err != nil {
		return err
	}

	// Derive project status purely from evidence (never direct client override!).
	if proj.Status == StatusRunning {
		nextStatus, nextStep, err := deploymentOutcomeTx(ctx, tx, run)
		if err != nil {
			return err
		}
		// The clock on an idle project must reflect a real change, not a
		// dashboard refresh or the periodic safety-net poll.
		if !itemsChanged && nextStatus == proj.Status && nextStep == proj.CurrentStep {
			return tx.Commit()
		}
		if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_projects
 SET status=$3, current_step=$4, updated_at=now()
 WHERE environment_id=$1 AND id=$2 AND status='running' AND execution_run_id=$5`,
			envID, projectID, nextStatus, nextStep, run.ID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ApplyRunTerminalTx atomically updates the owning delivery project's status when its
// kernel run reaches a terminal status (B08) and emits an SSE terminal event (B07).
func (s *Service) ApplyRunTerminalTx(ctx context.Context, tx *sql.Tx, run execution.Run) error {
	if run.Kind == execution.KindDeliveryVerify && run.SourceRef != "" {
		return s.applyVerifyRunTerminalTx(ctx, tx, run)
	}
	if run.Kind != execution.KindDeliveryPlan || run.SourceRef == "" {
		return nil
	}
	proj, err := s.lockProjectRowTx(ctx, tx, run.EnvID, run.SourceRef)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	// Stop still permits the individual cancellation receipts. Once the
	// project is stopped or has advanced to verification, a delayed run
	// callback no longer owns its status or its event stream. Failed runs
	// can still receive a definitive result after an unconfirmed receipt.
	if proj.ExecutionRunID != run.ID || (proj.Status != StatusRunning && proj.Status != StatusFailed) {
		return nil
	}
	if !execution.IsTerminalStatus(run.Status) && run.Status != execution.StatusManualIntervention && run.Status != execution.StatusUnconfirmed {
		return nil
	}
	nextStatus, nextStep, err := deploymentOutcomeTx(ctx, tx, run)
	if err != nil {
		return err
	}
	if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_projects
 SET status=$3, current_step=$4, updated_at=now()
 WHERE environment_id=$1 AND id=$2 AND execution_run_id=$5 AND status=$6`,
		run.EnvID, run.SourceRef, nextStatus, nextStep, run.ID, proj.Status); err != nil {
		return err
	}
	return s.appendEventTx(ctx, tx, run.SourceRef, run.EnvID, "execution.terminal", nextStep, nextStatus,
		fmt.Sprintf("交付执行已结束（内核状态 %s）", run.Status), "",
		map[string]any{"runId": run.ID, "runStatus": run.Status, "projectStatus": nextStatus})
}

func (s *Service) applyVerifyRunTerminalTx(ctx context.Context, tx *sql.Tx, run execution.Run) error {
	projectID := run.SourceRef
	if projectID == "" || run.EnvID == "" || run.ID == "" ||
		(!execution.IsTerminalStatus(run.Status) && run.Status != execution.StatusManualIntervention) {
		return nil
	}
	proj, err := s.lockProjectRowTx(ctx, tx, run.EnvID, projectID)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	return s.finishVerifyRunTx(ctx, tx, proj, run)
}

// The caller holds the project lock for both receipt and status updates.
func (s *Service) finishVerifyRunTx(ctx context.Context, tx *sql.Tx, proj Project, run execution.Run) error {
	projectID := proj.ID
	if proj.VerifyRunID != run.ID || (proj.Status != StatusVerifying && proj.Status != StatusVerifyFailed) {
		return nil
	}
	// Once the run ends, an unfinished check is a missing result, even if
	// the kernel reports success. Match computeProjectSummary for exemptions.
	summary, err := projectSummaryTx(ctx, tx, run.EnvID, projectID)
	if err != nil {
		return err
	}
	nextStatus := StatusPendingAcceptance
	nextStep := "accept"
	if summary.TotalItems == summary.ChecksSkipped || summary.ChecksFailed > 0 || summary.ChecksPending > 0 || !receiptSucceeded(run.Status) {
		nextStatus = StatusVerifyFailed
		nextStep = proj.verificationStep()
	}
	// Reconciliation may replay the same terminal callback. Keep the
	// previous failure, but allow a late completed check to resolve it.
	if proj.Status == nextStatus {
		return nil
	}
	if err := writePlanRows(ctx, tx, 1, `UPDATE delivery_v2_projects
 SET status=$3, current_step=$4, updated_at=now()
 WHERE environment_id=$1 AND id=$2 AND verify_run_id=$5 AND status=$6`,
		run.EnvID, projectID, nextStatus, nextStep, run.ID, proj.Status); err != nil {
		return err
	}
	message, detail := summary.verificationResult()
	detail["runId"], detail["runStatus"], detail["projectStatus"] = run.ID, run.Status, nextStatus
	return s.appendEventTx(ctx, tx, projectID, run.EnvID, "verify.completed", nextStep, nextStatus, message, "", detail)
}

func (s *Service) syncVerifyRunTx(ctx context.Context, tx *sql.Tx, envID string, proj Project) error {
	if s.ExecutionService == nil || proj.VerifyRunID == "" {
		return nil
	}
	run, err := s.ExecutionService.GetRunProgressTx(ctx, tx, envID, proj.VerifyRunID)
	if err != nil {
		return err
	}
	if run.Kind != execution.KindDeliveryVerify || run.SourceRef != proj.ID {
		return nil
	}
	if !execution.IsTerminalStatus(run.Status) && run.Status != execution.StatusManualIntervention {
		return nil
	}
	var items []execution.TerminalTarget
	for i := range run.Steps {
		st := &run.Steps[i]
		for j := range st.Targets {
			tgt := &st.Targets[j]
			if execution.IsTerminalStatus(tgt.Status) {
				items = append(items, execution.TerminalTarget{Step: st, Target: tgt})
			}
		}
	}
	if err := verifyTargetResultsTx(ctx, tx, proj, run, items); err != nil {
		return err
	}
	if err := s.finishVerifyRunTx(ctx, tx, proj, run); err != nil {
		return err
	}
	return tx.Commit()
}
