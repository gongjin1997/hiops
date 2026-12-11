package engineering

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/scheduler"
)

const (
	// KindEngineeringRun is the unified scheduler kind for advancing engineering runs.
	KindEngineeringRun = "engineering.run"
	// KindEngineeringTemplate is the unified scheduler kind for engineering template imports and validations.
	KindEngineeringTemplate = "engineering.template"
	// KindEngineeringCheck is the unified scheduler kind for running engineering service checks
	// (startup & test stages) without blocking the engineering queue or falling into reconcile.
	KindEngineeringCheck = "engineering.check"
)

// EngineeringCheckTaskPayload identifies one scheduled service check execution
// belonging to an engineering item.
type EngineeringCheckTaskPayload struct {
	Project    string   `json:"project"`
	RunID      string   `json:"runId"`
	Service    string   `json:"service"`
	Stage      string   `json:"stage"`
	CheckRunID string   `json:"checkRunId"`
	CheckIDs   []string `json:"checkIds"`
}

func isScheduledServiceCheckReceipt(receipt httpx.PortalInput) bool {
	if receipt == nil || httpx.PortalText(receipt, "provider") != "service_check" {
		return false
	}
	v, _ := receipt["scheduledCheck"].(bool)
	return v
}

// RunEngineeringCheckTask executes all service checks for one engineering item
// inside the unified scheduler with lease renewal, honoring startupDelaySeconds,
// attempts, intervalSeconds, and timeoutSeconds for both platform and node checks.
// Results, run finalization, engineering item advancement, and task completion
// commit atomically in one transaction.
func (s *Service) RunEngineeringCheckTask(ctx context.Context, task *scheduler.Task) error {
	var payload EngineeringCheckTaskPayload
	if err := json.Unmarshal(task.Payload, &payload); err != nil ||
		strings.TrimSpace(payload.RunID) == "" ||
		strings.TrimSpace(payload.Service) == "" ||
		strings.TrimSpace(payload.CheckRunID) == "" {
		return task.Fail(ctx, s.DB, errors.New("工程服务检查任务载荷不完整"))
	}

	item, defs, active, err := s.loadEngineeringCheckContext(ctx, payload)
	if err != nil {
		return err
	}
	if !active {
		return task.CompleteDB(ctx, s.DB)
	}

	project := s.LegacyProject()
	app := s.LegacyAppID()
	runner := observe.DefaultPlatformRunner()

	for _, def := range defs {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if stillActive, aErr := s.isEngineeringCheckItemActive(ctx, payload.RunID, payload.Service); aErr != nil {
			return aErr
		} else if !stillActive {
			return task.CompleteDB(ctx, s.DB)
		}

		if def.Executor == observe.ExecutorPlatform {
			if err := s.executePlatformEngineeringCheckDef(ctx, runner, payload.CheckRunID, def); err != nil {
				return err
			}
			continue
		}
		if err := s.executeNodeEngineeringCheckDef(ctx, project, app, payload.CheckRunID, item, def); err != nil {
			return err
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}

	return s.finalizeEngineeringCheckTask(ctx, task, payload, defs)
}

func (s *Service) loadEngineeringCheckContext(ctx context.Context, payload EngineeringCheckTaskPayload) (engineeringItem, []observe.CheckDefinition, bool, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return engineeringItem{}, nil, false, err
	}
	defer tx.Rollback()

	var item engineeringItem
	var inputs, receipt []byte
	var ended sql.NullTime
	err = tx.QueryRowContext(ctx, `SELECT r.id, r.project, r.actor, r.stage, r.level, r.state, r.ended,
 i.service, i.state, i.stop_after, i.inputs, i.receipt
FROM delivery_engineering_runs r
JOIN delivery_engineering_items i ON i.run_id=r.id
WHERE r.id=$1 AND i.service=$2`, payload.RunID, payload.Service).Scan(
		&item.run, &item.project, &item.actor, &item.stage, &item.level, &item.runState, &ended,
		&item.service, &item.state, &item.stop, &inputs, &receipt)
	if errors.Is(err, sql.ErrNoRows) {
		return engineeringItem{}, nil, false, nil
	}
	if err != nil {
		return engineeringItem{}, nil, false, err
	}
	if ended.Valid || item.state != "watch" || item.runState == "cancel" || item.runState == "cancelling" {
		return engineeringItem{}, nil, false, nil
	}
	if len(inputs) > 0 {
		_ = json.Unmarshal(inputs, &item.config)
	}
	if len(receipt) > 0 {
		_ = json.Unmarshal(receipt, &item.receipt)
	}
	defs, err := observe.ListChecksByIDsTx(ctx, tx, s.LegacyProject(), payload.CheckIDs)
	if err != nil {
		return engineeringItem{}, nil, false, err
	}
	return item, defs, true, nil
}

func (s *Service) isEngineeringCheckItemActive(ctx context.Context, runID, service string) (bool, error) {
	var state, runState string
	var ended sql.NullTime
	err := s.DB.QueryRowContext(ctx, `SELECT i.state, r.state, r.ended
FROM delivery_engineering_items i
JOIN delivery_engineering_runs r ON r.id=i.run_id
WHERE r.id=$1 AND i.service=$2`, runID, service).Scan(&state, &runState, &ended)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return !ended.Valid && state == "watch" && runState != "cancel" && runState != "cancelling", nil
}

func (s *Service) hasAttemptRecorded(ctx context.Context, runID, executor, checkID string, attempt int) (bool, error) {
	var exists bool
	err := s.DB.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM observe_check_results
 WHERE run_id=$1 AND executor=$2 AND coalesce(check_id,'')=$3 AND attempt=$4)`,
		runID, executor, checkID, attempt).Scan(&exists)
	return exists, err
}

func (s *Service) appendCheckResultsDedup(ctx context.Context, runID string, results []observe.CheckResult) error {
	if len(results) == 0 {
		return nil
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := observe.AppendCheckResultsDedupTx(ctx, tx, runID, results); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Service) executePlatformEngineeringCheckDef(ctx context.Context, runner *observe.PlatformRunner, checkRunID string, def observe.CheckDefinition) error {
	attempts := def.Attempts
	if attempts < 1 {
		attempts = 1
	}
	// Check if first attempt already recorded (crash recovery); if not, honor startup delay.
	firstRecorded, err := s.hasAttemptRecorded(ctx, checkRunID, observe.ExecutorPlatform, def.ID, 1)
	if err != nil {
		return err
	}
	if !firstRecorded && def.StartupDelaySeconds > 0 {
		if err := sleepContext(ctx, time.Duration(def.StartupDelaySeconds)*time.Second); err != nil {
			return err
		}
	}
	for attempt := 1; attempt <= attempts; attempt++ {
		recorded, err := s.hasAttemptRecorded(ctx, checkRunID, observe.ExecutorPlatform, def.ID, attempt)
		if err != nil {
			return err
		}
		if recorded {
			continue
		}
		if attempt > 1 && def.IntervalSeconds > 0 {
			if err := sleepContext(ctx, time.Duration(def.IntervalSeconds)*time.Second); err != nil {
				return err
			}
		}
		res := runner.ExecuteAttempt(ctx, def, attempt)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := s.appendCheckResultsDedup(ctx, checkRunID, []observe.CheckResult{res}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) executeNodeEngineeringCheckDef(ctx context.Context, project, app, checkRunID string, item engineeringItem, def observe.CheckDefinition) error {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	targets, resolveErr := s.ResolveNodeCheckTargets(ctx, tx, project, def.Config.TargetHosts, item.config)
	var specErr error
	var specWork *agentproto.ServiceCheckWork
	var scriptContent string
	if resolveErr == nil && len(targets) > 0 {
		work, content, wErr := s.BuildServiceCheckWork(ctx, tx, app, def)
		if wErr != nil {
			specErr = wErr
		} else {
			specWork = work
			scriptContent = content
		}
	}
	_ = tx.Rollback()

	if resolveErr != nil || len(targets) == 0 {
		msg := "未找到可用的节点侧检查目标主机"
		if resolveErr != nil {
			msg = resolveErr.Error()
		}
		return s.appendCheckResultsDedup(ctx, checkRunID, []observe.CheckResult{{
			CheckID:   def.ID,
			CheckName: def.Name,
			CheckType: def.CheckType,
			Executor:  observe.ExecutorNode,
			Attempt:   1,
			Verdict:   observe.VerdictFailed,
			Message:   msg,
			CheckedAt: time.Now(),
		}})
	}
	if specErr != nil {
		return s.appendCheckResultsDedup(ctx, checkRunID, []observe.CheckResult{{
			CheckID:   def.ID,
			CheckName: def.Name,
			CheckType: def.CheckType,
			Executor:  observe.ExecutorNode,
			Attempt:   1,
			Verdict:   observe.VerdictFailed,
			Message:   specErr.Error(),
			CheckedAt: time.Now(),
		}})
	}

	attempts := def.Attempts
	if attempts < 1 {
		attempts = 1
	}
	firstRecorded, err := s.hasAttemptRecorded(ctx, checkRunID, observe.ExecutorNode, def.ID, 1)
	if err != nil {
		return err
	}
	if !firstRecorded && def.StartupDelaySeconds > 0 {
		if err := sleepContext(ctx, time.Duration(def.StartupDelaySeconds)*time.Second); err != nil {
			return err
		}
	}

	for attempt := 1; attempt <= attempts; attempt++ {
		recorded, err := s.hasAttemptRecorded(ctx, checkRunID, observe.ExecutorNode, def.ID, attempt)
		if err != nil {
			return err
		}
		if recorded {
			continue
		}
		if attempt > 1 && def.IntervalSeconds > 0 {
			if err := sleepContext(ctx, time.Duration(def.IntervalSeconds)*time.Second); err != nil {
				return err
			}
		}
		if stillActive, aErr := s.isEngineeringCheckItemActive(ctx, item.run, item.service); aErr != nil {
			return aErr
		} else if !stillActive {
			return nil
		}

		qTx, err := s.DB.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		dispatchedJobs, immediateResults, qErr := s.DispatchNodeServiceCheckTx(ctx, qTx, project, app, item.actor, checkRunID, def, specWork, scriptContent, targets, attempt)
		if qErr != nil {
			qTx.Rollback()
			if err := s.appendCheckResultsDedup(ctx, checkRunID, []observe.CheckResult{{
				CheckID:   def.ID,
				CheckName: def.Name,
				CheckType: def.CheckType,
				Executor:  observe.ExecutorNode,
				Attempt:   attempt,
				Verdict:   observe.VerdictFailed,
				Message:   "派发节点检查作业失败：" + qErr.Error(),
				CheckedAt: time.Now(),
			}}); err != nil {
				return err
			}
			continue
		}
		if err := qTx.Commit(); err != nil {
			return err
		}

		attemptResults := append([]observe.CheckResult{}, immediateResults...)
		if len(dispatchedJobs) > 0 {
			waitLimit := time.Duration(def.TimeoutSeconds+10) * time.Second
			if waitLimit < 15*time.Second {
				waitLimit = 15 * time.Second
			}
			deadline := time.Now().Add(waitLimit)
			doneByJob := make(map[string]bool, len(dispatchedJobs))
			for len(doneByJob) < len(dispatchedJobs) {
				for _, dj := range dispatchedJobs {
					if doneByJob[dj.JobID] {
						continue
					}
					pTx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
					if err != nil {
						return err
					}
					done, res, rErr := s.readNodeServiceCheckJob(ctx, pTx, dj.JobID, def.ID, def.Name, def.CheckType, attempt)
					pTx.Rollback()
					if rErr != nil {
						return rErr
					}
					if done {
						doneByJob[dj.JobID] = true
						attemptResults = append(attemptResults, res...)
					}
				}
				if len(doneByJob) == len(dispatchedJobs) {
					break
				}
				if time.Now().After(deadline) {
					for _, dj := range dispatchedJobs {
						if doneByJob[dj.JobID] {
							continue
						}
						for _, hName := range dj.TargetHosts {
							attemptResults = append(attemptResults, observe.CheckResult{
								CheckID:    def.ID,
								CheckName:  def.Name,
								CheckType:  def.CheckType,
								Executor:   observe.ExecutorNode,
								TargetHost: hName,
								Attempt:    attempt,
								Verdict:    observe.VerdictTimeout,
								Message:    "等待节点服务检查回执超时",
								CheckedAt:  time.Now(),
							})
						}
					}
					break
				}
				if err := sleepContext(ctx, 50*time.Millisecond); err != nil {
					return err
				}
			}
		}
		if err := s.appendCheckResultsDedup(ctx, checkRunID, attemptResults); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) finalizeEngineeringCheckTask(ctx context.Context, task *scheduler.Task, payload EngineeringCheckTaskPayload, defs []observe.CheckDefinition) error {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var item engineeringItem
	var inputs, receipt []byte
	var ended sql.NullTime
	err = tx.QueryRowContext(ctx, `SELECT r.id, r.project, r.actor, r.stage, r.level, r.state, r.ended,
 i.service, i.state, i.stop_after, i.inputs, i.receipt
FROM delivery_engineering_runs r
JOIN delivery_engineering_items i ON i.run_id=r.id
WHERE r.id=$1 AND i.service=$2
FOR UPDATE OF r, i`, payload.RunID, payload.Service).Scan(
		&item.run, &item.project, &item.actor, &item.stage, &item.level, &item.runState, &ended,
		&item.service, &item.state, &item.stop, &inputs, &receipt)
	if errors.Is(err, sql.ErrNoRows) {
		if err := task.Complete(ctx, tx); err != nil {
			return err
		}
		return tx.Commit()
	}
	if err != nil {
		return err
	}
	if len(inputs) > 0 {
		_ = json.Unmarshal(inputs, &item.config)
	}
	if len(receipt) > 0 {
		_ = json.Unmarshal(receipt, &item.receipt)
	}
	if item.receipt == nil {
		item.receipt = httpx.PortalInput{}
	}

	if !ended.Valid && item.state == "watch" && item.runState != "cancel" {
		finalRun, err := observe.FinalizeCheckRunTx(ctx, tx, s.LegacyProject(), payload.CheckRunID, defs)
		if err != nil {
			return err
		}
		populateServiceCheckReceipt(item.receipt, finalRun)
		state := "fail"
		if finalRun.Status == observe.VerdictPassed {
			state = "success"
		}
		if err := s.advanceEngineeringCheck(ctx, tx, item, state, finalRun.Summary); err != nil {
			return err
		}
	}
	if err := task.Complete(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

// ProcessEngineeringCheck claims and executes one due engineering.check task
// on the unified scheduler. Primarily used by deterministic integration tests.
func (s *Service) ProcessEngineeringCheck(ctx context.Context) (bool, error) {
	kind := scheduler.Kind{
		Name:         KindEngineeringCheck,
		PollInterval: 500 * time.Millisecond,
		Lease:        60 * time.Second,
		PerEnv:       8,
	}
	task, err := scheduler.Claim(ctx, s.DB, kind, "engineering-check-direct")
	if err != nil || task == nil {
		return false, err
	}
	err = scheduler.Work(ctx, s.DB, task, s.RunEngineeringCheckTask)
	return true, err
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// ScheduledTasksDeps injects per-environment DB and execution callbacks for engineering workers.
type ScheduledTasksDeps struct {
	ListEnvs       func(context.Context) []string
	OpenEnvDB      func(ctx context.Context, envID string) (*sql.DB, error)
	RunEngineering func(ctx context.Context, envID string) (bool, error)
	RunTemplates   func(ctx context.Context, envID string) (bool, error)
	RunCheckTask   func(ctx context.Context, task *scheduler.Task) error
}

// RegisterScheduledTasks registers engineering run, template, and service-check workers.
func RegisterScheduledTasks(r *scheduler.Runner, deps ScheduledTasksDeps) error {
	err1 := scheduler.RegisterEnvPoller(r, scheduler.EnvPollerConfig{
		Name:         KindEngineeringRun,
		PollInterval: time.Second,
		Lease:        60 * time.Second,
		ListEnvs:     deps.ListEnvs,
		HasWork: func(ctx context.Context, envID string) bool {
			db, err := deps.OpenEnvDB(ctx, envID)
			if err != nil {
				return false
			}
			return scheduler.QueryExists(ctx, db, `SELECT 1 FROM delivery_engineering_items i
JOIN delivery_engineering_runs r ON r.id=i.run_id
WHERE r.ended IS NULL AND i.state IN ('waiting','dispatch','watch','unconfirmed') AND i.due <= clock_timestamp()`) ||
				scheduler.QueryExists(ctx, db, `SELECT 1 FROM delivery_engineering_schedules`)
		},
		Run: deps.RunEngineering,
	})
	err2 := scheduler.RegisterEnvPoller(r, scheduler.EnvPollerConfig{
		Name:         KindEngineeringTemplate,
		PollInterval: time.Second,
		Lease:        60 * time.Second,
		ListEnvs:     deps.ListEnvs,
		HasWork: func(ctx context.Context, envID string) bool {
			db, err := deps.OpenEnvDB(ctx, envID)
			if err != nil {
				return false
			}
			return scheduler.QueryExists(ctx, db, `SELECT 1 FROM delivery_template_works
WHERE state IN ('queued','snapshot_queued','running','snapshot_running')`)
		},
		Run: deps.RunTemplates,
	})
	err3 := r.Register(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:               KindEngineeringCheck,
			PollInterval:       500 * time.Millisecond,
			Lease:              60 * time.Second,
			PerEnv:             8,
			Workers:            4,
			DefaultMaxAttempts: 5,
		},
		Handle: deps.RunCheckTask,
	})
	return errors.Join(err1, err2, err3)
}
