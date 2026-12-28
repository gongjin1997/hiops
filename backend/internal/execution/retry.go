package execution

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/lib/pq"

	"hiops/internal/execution/hoststep"
	"hiops/internal/httpx"
)

const (
	ErrRetryExecutorMissing httpx.Rejection = "无法核对上一次作业，请先确认执行器可用"
	ErrRetryProbeFailed     httpx.Rejection = "无法核对上一次作业，请确认原作业状态后再重试"
	ErrRetryStateChanged    httpx.Rejection = "核对期间执行状态已变化，请刷新后再重试"
	ErrNoRetrySteps         httpx.Rejection = "没有可重试的失败步骤，请先核对前置步骤"
)

// RetryStepIDs is shared by deployment availability checks and the kernel.
// Whole-run retries prefer failed or cancelled work over warnings. A single
// step resumes only cancelled descendants whose other prerequisites are
// already successful or are themselves included in this retry.
func RetryStepIDs(run Run, selector string) map[string]bool {
	if run.Status == StatusRunning || run.Status == StatusPending {
		return nil
	}
	selected := make(map[string]bool)
	if selector == "" {
		for _, st := range run.Steps {
			if retryableState(st.Status, false) {
				selected[st.ID] = true
			}
		}
		if len(selected) == 0 {
			for _, st := range run.Steps {
				if st.Status == StatusSucceededWithWarnings {
					selected[st.ID] = true
				}
			}
		}
		return selected
	}

	var root *Step
	success := make(map[string]bool, len(run.Steps))
	for i := range run.Steps {
		st := &run.Steps[i]
		success[st.StepKey] = IsSuccessLikeStatus(st.Status)
		if st.ID == selector || root == nil && st.StepKey == selector {
			root = st
		}
	}
	if root == nil || !retryableState(root.Status, true) {
		return nil
	}
	for _, key := range root.DependsOn {
		if !success[key] {
			return nil
		}
	}
	selected[root.ID] = true

	// Steps are not necessarily persisted in topological order. Count
	// prerequisites once so a join cannot restart through only one parent.
	children := make(map[string][]int)
	waiting := make([]int, len(run.Steps))
	for i, st := range run.Steps {
		if st.Status != StatusCancelled || st.ID == root.ID {
			continue
		}
		for _, dep := range st.DependsOn {
			if !success[dep] || dep == root.StepKey {
				children[dep] = append(children[dep], i)
				waiting[i]++
			}
		}
	}
	queue := []string{root.StepKey}
	for len(queue) > 0 {
		key := queue[0]
		queue = queue[1:]
		for _, i := range children[key] {
			waiting[i]--
			if waiting[i] == 0 {
				st := &run.Steps[i]
				selected[st.ID] = true
				queue = append(queue, st.StepKey)
			}
		}
	}
	return selected
}

// CanRetry reports whether a whole-run retry has any candidates. Dispatch
// still checks the selected steps and live conditions under the write lock.
func (run *Run) CanRetry() bool {
	return retryableState(run.Status, true) && !run.hasUnresolvedTargets() &&
		slices.ContainsFunc(run.Steps, func(st Step) bool { return retryableState(st.Status, true) })
}

func retryableState(status string, warnings bool) bool {
	return status == StatusFailed || status == StatusCancelled || status == StatusManualIntervention ||
		warnings && status == StatusSucceededWithWarnings
}

func updateRetryMembers(ctx context.Context, tx *sql.Tx, runID string, ids []string, now time.Time, query string, extra ...any) error {
	if len(ids) == 0 {
		return nil
	}
	var idArg any
	if len(ids) == 1 {
		query += " WHERE id=$1 AND run_id=$4"
		idArg = ids[0]
	} else {
		query += " WHERE id=ANY($1) AND run_id=$4"
		idArg = pq.StringArray(ids)
	}
	args := append([]any{idArg, StatusPending, now, runID}, extra...)
	result, err := tx.ExecContext(ctx, query, args...)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n != int64(len(ids)) {
		return errors.New("未能重置全部重试步骤或目标")
	}
	return nil
}

func sameRunOrigin(a, b Run) bool {
	return a.ID == b.ID && a.EnvID == b.EnvID && a.Kind == b.Kind && a.SourceRef == b.SourceRef &&
		a.ParentRunID == b.ParentRunID && a.ServiceName == b.ServiceName && a.Actor == b.Actor && a.ActorType == b.ActorType
}

// Retry probes do not hold the run lock. A completed probe belongs only to
// the observed attempt. An intervening retry can finish before we take the
// lock, so checking just the terminal run status is insufficient.
func sameRetryObservation(before, locked Run) bool {
	if !sameRunOrigin(before, locked) || before.Status != locked.Status || before.Policy != locked.Policy ||
		!bytes.Equal(before.Inputs, locked.Inputs) || !before.UpdatedAt.Equal(locked.UpdatedAt) || len(before.Steps) != len(locked.Steps) {
		return false
	}
	for i := range before.Steps {
		a, b := &before.Steps[i], &locked.Steps[i]
		if a.ID != b.ID || a.StepKey != b.StepKey || a.Status != b.Status || a.ExecutorType != b.ExecutorType ||
			a.Position != b.Position || !reflect.DeepEqual(a.Policy, b.Policy) ||
			!a.UpdatedAt.Equal(b.UpdatedAt) || !slices.Equal(a.DependsOn, b.DependsOn) ||
			!bytes.Equal(a.Input, b.Input) || len(a.Targets) != len(b.Targets) {
			return false
		}
		for j := range a.Targets {
			x, y := &a.Targets[j], &b.Targets[j]
			if x.ID != y.ID || x.Status != y.Status || x.AttemptCount != y.AttemptCount || x.ExternalRef != y.ExternalRef ||
				x.TargetKind != y.TargetKind || x.TargetKey != y.TargetKey || x.ServiceName != y.ServiceName ||
				x.BatchIndex != y.BatchIndex || x.Ordinal != y.Ordinal || x.MaxAttempts != y.MaxAttempts || !x.UpdatedAt.Equal(y.UpdatedAt) || !bytes.Equal(x.Receipt, y.Receipt) {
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
	cur, err := s.GetRunProgress(ctx, envID, runID)
	if err != nil {
		return Run{}, err
	}
	return s.RetryObservedRun(ctx, cur, in)
}

// RetryObservedRun binds any deployment availability or ownership checks to
// the exact run they examined. Callers pass a GetRun or GetRunProgress snapshot,
// never a request body. Probe external jobs outside the run lock, then
// revalidate the same selection, inputs and attempts under the lock.
func (s *Service) RetryObservedRun(ctx context.Context, cur Run, in ResolutionInput) (Run, error) {
	retry, err := s.PrepareRetry(ctx, cur, in, nil)
	if err != nil {
		return Run{}, err
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Run{}, err
	}
	defer tx.Rollback()
	if err := LockRunTx(ctx, tx, cur.EnvID, cur.ID); err != nil {
		return Run{}, err
	}
	run, err := retry.observedRunTx(ctx, tx)
	if err != nil {
		return Run{}, err
	}
	updated, err := retry.applyLockedTx(ctx, tx, run, runWithHistory)
	if err != nil {
		return Run{}, err
	}
	if err := tx.Commit(); err != nil {
		return Run{}, err
	}
	return updated, nil
}

// PreparedRetry binds a single server-side observation to its live probes.
// The caller must keep the supplied run immutable until the write completes.
type PreparedRetry struct {
	service  *Service
	observed Run
	input    ResolutionInput
	selected map[string]bool
	partial  bool
}

// PrepareRetry queries the previous jobs before taking any database locks.
// Use a GetRun or GetRunProgress snapshot, never client-supplied state.
// Delivery can supply the exact target IDs still in its plan. A different
// whole-run selection requires a new, scoped run. Never revive an excluded
// target or ask an excluded executor to validate a job that won't be rerun.
func (s *Service) PrepareRetry(ctx context.Context, cur Run, in ResolutionInput, targets map[string]bool) (*PreparedRetry, error) {
	if targets != nil && (cur.Kind != KindDeliveryPlan || len(targets) == 0 || in.StepID != "" || !IsTerminalStatus(cur.Status)) {
		return nil, ErrRetryStateChanged
	}
	if in.TargetID != "" {
		return nil, httpx.Rejection("重试时只能指定步骤，不能指定单个目标")
	}
	envID, runID := cur.EnvID, cur.ID
	if cur.Kind == KindOpsJob && isFileCollection(cur) {
		return nil, httpx.Rejection("文件收集请重新选择目标并确认授权后新建作业")
	}
	if cur.Status == StatusRunning || cur.Status == StatusPending {
		return nil, httpx.Rejection("执行尚在运行中，不能重复重试")
	}
	selected := RetryStepIDs(cur, in.StepID)
	partial, matched := false, 0
	for _, st := range cur.Steps {
		if in.StepID != "" && !selected[st.ID] {
			continue
		}
		exec, ok := s.Registry.Get(st.ExecutorType)
		for _, tgt := range st.Targets {
			if tgt.Status == StatusUnconfirmed || tgt.Status == StatusManualIntervention {
				return nil, httpx.Rejection(fmt.Sprintf("目标 %s 处于待核对状态，先对待核对项做核对、确认成功或放弃", tgt.TargetKey))
			}
			reset := selected[st.ID] && retryableState(tgt.Status, true)
			if targets != nil {
				if tgt.Status == StatusRunning {
					return nil, ErrRetryStateChanged
				}
				wanted := targets[tgt.ID]
				partial = partial || wanted != reset
				if !wanted {
					continue
				}
				if tgt.Status != StatusFailed && tgt.Status != StatusCancelled && tgt.Status != StatusPending {
					return nil, ErrRetryStateChanged
				}
				matched++
			} else if !reset {
				continue
			}
			if st.ExecutorType == APICallType && tgt.ExternalRef != "" {
				return nil, httpx.Rejection("接口请求已有发送记录，不能重发，请先核对上游结果")
			}
			if tgt.ExternalRef != "" {
				if !ok {
					return nil, ErrRetryExecutorMissing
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
					return nil, httpx.Rejection("请核对主机操作原回执，不能重复执行")
				}
				if qErr != nil || (qRes.Done && !IsTerminalStatus(qRes.Status)) {
					return nil, ErrRetryProbeFailed
				}
				if !qRes.Done {
					return nil, httpx.Rejection(fmt.Sprintf("目标 %s 上一次关联作业（%s）仍在运行中，拒绝重复重试", tgt.TargetKey, tgt.ExternalRef))
				}
			}
		}
	}

	if targets != nil && matched != len(targets) {
		return nil, ErrRetryStateChanged
	}
	return &PreparedRetry{service: s, observed: cur, input: in, selected: selected, partial: partial}, nil
}

// RequiresNewRun means a whole-run retry would change the requested scope.
func (retry *PreparedRetry) RequiresNewRun() bool { return retry.partial }

// RecheckTx binds the probe to the current steps and targets while a
// project lock is held. Historical attempt outputs are not part of a probe.
// An owner replacing a run must also perform this check before dispatch.
func (retry *PreparedRetry) RecheckTx(ctx context.Context, tx *sql.Tx) (Run, error) {
	locked, err := tryLockRunTx(ctx, tx, retry.observed.EnvID, retry.observed.ID)
	if err != nil {
		return Run{}, err
	}
	if !locked {
		return Run{}, ErrRetryStateChanged
	}
	return retry.observedRunTx(ctx, tx)
}

func (retry *PreparedRetry) observedRunTx(ctx context.Context, tx *sql.Tx) (Run, error) {
	run, err := retry.service.loadRunTx(ctx, tx, retry.observed.ID, runWithTargets)
	if err != nil {
		return Run{}, err
	}
	if !sameRetryObservation(retry.observed, run) {
		return Run{}, ErrRetryStateChanged
	}
	return run, nil
}

// ApplyTx joins a business transaction that already holds its project lock
// and returns the updated run header. A business callback still gets the
// complete result. On any error roll back the transaction.
func (retry *PreparedRetry) ApplyTx(ctx context.Context, tx *sql.Tx) (Run, error) {
	run, err := retry.RecheckTx(ctx, tx)
	if err != nil {
		return Run{}, err
	}
	return retry.applyLockedTx(ctx, tx, run, runHeader)
}

func (retry *PreparedRetry) applyLockedTx(ctx context.Context, tx *sql.Tx, run Run, depth runReadDepth) (Run, error) {
	if retry.partial {
		return Run{}, ErrRetryStateChanged
	}
	in, selected := retry.input, retry.selected
	envID, runID := run.EnvID, run.ID
	if err := retry.service.checkAPIRetry(ctx, tx, run, selected); err != nil {
		return Run{}, err
	}
	// Re-acquire service-instance target locks for targets being retried!
	var lockKeys []TargetLockKey
	var retryStepIDs []string
	var retryTargetIDs []string
	var preserveReceipts pq.StringArray
	for _, st := range run.Steps {
		if !selected[st.ID] {
			continue
		}
		retryStepIDs = append(retryStepIDs, st.ID)
		// Keep the original batch receipt for local writes. A sendAPI
		// target also needs its not_sent proof if cancelled while pending.
		if st.ExecutorType == "updateConfig" || st.ExecutorType == APICallType {
			preserveReceipts = append(preserveReceipts, st.ID)
		}
		for _, tgt := range st.Targets {
			if retryableState(tgt.Status, true) {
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
		return Run{}, ErrNoRetrySteps
	}
	if err := AcquireTargetLocksTx(ctx, tx, runID, run.Kind, lockKeys); err != nil {
		return Run{}, err
	}

	now := time.Now().UTC()
	if err := updateRetryMembers(ctx, tx, runID, retryStepIDs, now, `UPDATE exec_steps SET status=$2,
 error_message='',started_at=NULL,finished_at=NULL,summary_json='{}',updated_at=$3`); err != nil {
		return Run{}, err
	}
	if err := updateRetryMembers(ctx, tx, runID, retryTargetIDs, now, `UPDATE exec_targets SET status=$2,
 max_attempts=GREATEST(max_attempts,attempt_count+1),external_ref='',error_message='',output_json='{}',
 receipt_json=CASE WHEN step_id=ANY($5) THEN receipt_json ELSE '{}'::jsonb END,
 next_retry_at=NULL,deadline=NULL,started_at=NULL,finished_at=NULL,updated_at=$3`, preserveReceipts); err != nil {
		return Run{}, err
	}
	updated, err := scanRun(tx.QueryRowContext(ctx, `UPDATE exec_runs SET status=$2,error_count=0,error_message='',manual_reason='',
 summary_json='{}',finished_at=NULL,due=$3,updated_at=$3,deadline=$6 WHERE id=$1 AND environment_id=$4 AND status=$5
 RETURNING `+runColumns, runID, StatusRunning, now, envID, run.Status, deadlineAfter(now, run.Policy.OverallTimeoutSeconds)))
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, errors.New("未能重置重试任务")
	}
	if err != nil {
		return Run{}, err
	}
	if err := appendEventTx(ctx, tx, runID, envID, in.StepID, "", "run.retried", StatusRunning, "人工触发重试失败步骤", map[string]any{"actor": in.ActorID}); err != nil {
		return Run{}, err
	}
	if depth == runWithHistory || (in.Origin != nil && in.Origin.ApplyTx != nil) {
		updated, err = loadRunDetailsTx(ctx, tx, updated, runWithHistory)
		if err != nil {
			return Run{}, err
		}
	}
	detail := map[string]any{"stepId": in.StepID}
	if err := in.recordActionTx(ctx, tx, updated, "execution.retry", detail); err != nil {
		return Run{}, err
	}
	return updated, nil
}
