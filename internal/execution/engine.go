package execution

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/execution/hoststep"
	"hiops/internal/httpx"
	"hiops/internal/store"
)

// Options configures the unified execution kernel Service.
type Options struct {
	DB                *sql.DB
	Registry          *Registry
	Routes            *httpx.RouteRegistry
	LegacyAPIV1Prefix string
	ProjectAuth       func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	Advance           AdvanceConfig
	OnTargetTerminal  func(ctx context.Context, tx *sql.Tx, run Run, step Step, target Target) error
	OnRunTerminal     func(ctx context.Context, tx *sql.Tx, run Run) error
}

// Service owns the execution kernel state machine, scheduler advancement, manual
// resolution actions, and HTTP/SSE API surface.
type Service struct {
	DB                 *sql.DB
	Registry           *Registry
	Routes             *httpx.RouteRegistry
	LegacyAPIV1Prefix  string
	ProjectAuth        func(w http.ResponseWriter, r *http.Request, minRole string) (httpx.Actor, bool)
	AdvanceCfg         AdvanceConfig
	Metrics            *KernelMetrics
	OnTargetTerminal   func(ctx context.Context, tx *sql.Tx, run Run, step Step, target Target) error
	OnRunTerminal      func(ctx context.Context, tx *sql.Tx, run Run) error
	inflightDispatches sync.Map
}

// NewService constructs a configured execution kernel Service.
func NewService(opts Options) *Service {
	reg := opts.Registry
	if reg == nil {
		reg = NewRegistry()
		RegisterBuiltins(reg, TemplateStepAdapter{})
	}
	return &Service{
		DB:                opts.DB,
		Registry:          reg,
		Routes:            opts.Routes,
		LegacyAPIV1Prefix: opts.LegacyAPIV1Prefix,
		ProjectAuth:       opts.ProjectAuth,
		AdvanceCfg:        opts.Advance.Normalized(),
		Metrics:           &KernelMetrics{},
		OnTargetTerminal:  opts.OnTargetTerminal,
		OnRunTerminal:     opts.OnRunTerminal,
	}
}

// notifyTargetsTerminalTx invokes OnTargetTerminal for each target ID that is now in a terminal
// status inside the caller's transaction (B08). Any error rolls back the entire transaction.
func (s *Service) notifyTargetsTerminalTx(ctx context.Context, tx *sql.Tx, runID string, targetIDs []string) error {
	if s.OnTargetTerminal == nil || len(targetIDs) == 0 {
		return nil
	}
	want := make(map[string]bool, len(targetIDs))
	for _, id := range targetIDs {
		if id != "" {
			want[id] = true
		}
	}
	if len(want) == 0 {
		return nil
	}
	run, err := s.loadRunTx(ctx, tx, runID, true)
	if err != nil {
		return err
	}
	for _, st := range run.Steps {
		for _, tgt := range st.Targets {
			if want[tgt.ID] && IsTerminalStatus(tgt.Status) {
				if err := s.OnTargetTerminal(ctx, tx, run, st, tgt); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func validateDAG(steps []StepSpec) error {
	var fields httpx.FieldErrors
	if len(steps) == 0 {
		fields.Add("steps", "执行步骤不能为空")
		return &fields
	}
	seen := make(map[string]int, len(steps))
	for i, s := range steps {
		k := strings.TrimSpace(s.Key)
		if k == "" {
			fields.Add(fmt.Sprintf("steps[%d].stepKey", i), "请填写步骤键")
			continue
		}
		if _, dup := seen[k]; dup {
			fields.Add(fmt.Sprintf("steps[%d].stepKey", i), "步骤键重复")
			continue
		}
		seen[k] = i
	}
	if fields.Any() {
		return &fields
	}
	// Kahn's algorithm for deterministic cycle detection and dependency validation.
	inDeg := make(map[string]int, len(steps))
	adj := make(map[string][]string, len(steps))
	for i, s := range steps {
		k := strings.TrimSpace(s.Key)
		if _, ok := inDeg[k]; !ok {
			inDeg[k] = 0
		}
		depSeen := make(map[string]struct{}, len(s.DependsOn))
		for j, dep := range s.DependsOn {
			dep = strings.TrimSpace(dep)
			if dep == "" {
				continue
			}
			if dep == k {
				fields.Add(fmt.Sprintf("steps[%d].dependsOn[%d]", i, j), "步骤不能依赖自身")
				continue
			}
			if _, exists := seen[dep]; !exists {
				fields.Add(fmt.Sprintf("steps[%d].dependsOn[%d]", i, j), "依赖的步骤不存在")
				continue
			}
			if _, dup := depSeen[dep]; dup {
				continue
			}
			depSeen[dep] = struct{}{}
			adj[dep] = append(adj[dep], k)
			inDeg[k]++
		}
	}
	if fields.Any() {
		return &fields
	}
	queue := make([]string, 0, len(steps))
	for _, s := range steps {
		k := strings.TrimSpace(s.Key)
		if inDeg[k] == 0 {
			queue = append(queue, k)
		}
	}
	visited := 0
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		visited++
		for _, nxt := range adj[cur] {
			inDeg[nxt]--
			if inDeg[nxt] == 0 {
				queue = append(queue, nxt)
			}
		}
	}
	if visited != len(steps) {
		for i, s := range steps {
			if inDeg[strings.TrimSpace(s.Key)] > 0 {
				fields.Add(fmt.Sprintf("steps[%d].dependsOn", i), "执行步骤依赖图存在环，请核对依赖")
			}
		}
		return &fields
	}
	return nil
}

func defaultJSON(raw json.RawMessage, fallback string) []byte {
	if len(raw) == 0 {
		return []byte(fallback)
	}
	return raw
}

// CreateRun creates a new execution run in its own database transaction.
func (s *Service) CreateRun(ctx context.Context, req CreateRunRequest) (Run, error) {
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return Run{}, err
	}
	defer tx.Rollback()
	run, err := s.CreateRunTx(ctx, tx, req)
	if err != nil {
		return Run{}, err
	}
	if err := tx.Commit(); err != nil {
		return Run{}, err
	}
	return run, nil
}

// CreateRunTx validates the DAG and step inputs, expands targets, acquires Level-2
// service-instance target locks inside the admission transaction, and persists the run.
func (s *Service) CreateRunTx(ctx context.Context, tx *sql.Tx, req CreateRunRequest) (Run, error) {
	req.EnvID = strings.TrimSpace(req.EnvID)
	req.Kind = strings.TrimSpace(req.Kind)
	req.Name = strings.TrimSpace(req.Name)
	req.ServiceName = strings.TrimSpace(req.ServiceName)
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)
	if req.EnvID == "" {
		return Run{}, runRejection{errors.New("缺少环境标识 envId")}
	}
	if req.Kind == "" {
		var fields httpx.FieldErrors
		fields.Add("kind", "缺少执行类型 kind")
		if err := validateDAG(req.Steps); err != nil {
			if dag, ok := httpx.AsFieldErrors(err); ok {
				for _, f := range dag.List() {
					fields.Add(f.Field, f.Message)
				}
			}
		}
		return Run{}, runRejection{&fields}
	}
	if req.ActorType == "" {
		req.ActorType = "user"
	}

	for _, st := range req.Steps {
		kind := strings.TrimSpace(st.ExecutorType)
		if hoststep.Fields(kind) != nil {
			p, err := hoststep.Read(st.Input, kind)
			if !st.PreparedHostAction || req.Kind != KindTemplate || req.SourceRef == "" || err != nil || p.Actor != req.Actor || p.Env != req.EnvID || p.Step != st.Key || (req.ActorType != "user" && req.ActorType != "personal_token") {
				return Run{}, hoststep.ErrPlan
			}
		}
	}
	if err := checkAPIAdmission(req); err != nil {
		return Run{}, err
	}
	// Idempotent deduplication inside admission tx.
	if req.IdempotencyKey != "" {
		var existingID string
		err := tx.QueryRowContext(ctx, `SELECT id FROM exec_runs WHERE env_id=$1 AND idempotency_key=$2`, req.EnvID, req.IdempotencyKey).Scan(&existingID)
		if err == nil && existingID != "" {
			// Normal replays are handled by the actor-scoped HTTP cache.
			// A cache miss after a committed API operation must not start
			// the same action or associate a new stack with an old run.
			if strings.HasPrefix(req.IdempotencyKey, "api-run:") {
				return Run{}, runRejection{errors.New("接口部署已受理，请先核对原执行记录")}
			}
			return s.loadRunTx(ctx, tx, existingID, true)
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Run{}, err
		}
	}

	if err := validateDAG(req.Steps); err != nil {
		return Run{}, runRejection{err}
	}

	runID := store.UID()
	// Validate every step and expand concrete targets before inserting anything.
	type preparedStep struct {
		id      string
		spec    StepSpec
		targets []TargetSpec
	}
	prepared := make([]preparedStep, 0, len(req.Steps))
	var lockKeys []TargetLockKey

	var fields httpx.FieldErrors
	for index, st := range req.Steps {
		field := func(name, msg string) { fields.Add(fmt.Sprintf("steps[%d].%s", index, name), msg) }
		st.Key = strings.TrimSpace(st.Key)
		st.ExecutorType = strings.TrimSpace(st.ExecutorType)
		if st.ExecutorType == "updateConfig" && (!st.PreparedConfig || req.Kind != KindTemplate || req.Actor == "" || req.SourceRef == "") {
			return Run{}, runRejection{errors.New("更新配置只接受部署模板预检后的输入")}
		}
		exec, ok := s.Registry.Get(st.ExecutorType)
		if !ok {
			field("executorType", "未注册的步骤执行器类型")
		} else if err := exec.Validate(ctx, st.Input); err != nil {
			// A plugin may include private input in its error. Only expose known
			// validation guidance. Expansion and storage errors remain internal.
			message := "步骤输入校验失败，请按执行器要求填写"
			if _, builtin := exec.(sleepStepExecutor); builtin {
				message = "请检查延时范围（0..86400 秒）与输入格式"
			}
			field("input", message)
		}
		if st.Policy.FailureTolerancePercent < 0 || st.Policy.FailureTolerancePercent > 100 {
			field("policy.failureTolerancePercent", "步骤的容错比例须在 0..100 之间")
		}
		if fields.Any() {
			continue
		}
		targets, err := exec.ExpandTargets(ctx, ExpandRequest{
			EnvID:       req.EnvID,
			RunID:       runID,
			StepKey:     st.Key,
			ServiceName: req.ServiceName,
			RunInputs:   req.Inputs,
			StepInput:   st.Input,
		})
		if err != nil {
			return Run{}, fmt.Errorf("步骤 %q 展开目标失败: %w", st.Key, err)
		}
		if len(targets) == 0 {
			targets = []TargetSpec{{Kind: TargetExternal, Key: st.ExecutorType + ":" + st.Key, ServiceName: req.ServiceName}}
		}
		stepID := store.UID()
		prepared = append(prepared, preparedStep{id: stepID, spec: st, targets: targets})
		for _, tgt := range targets {
			svc := strings.TrimSpace(tgt.ServiceName)
			if svc == "" {
				svc = req.ServiceName
			}
			if svc != "" && tgt.Key != "" && (tgt.Kind == TargetHost || tgt.Kind == TargetContainer) {
				lockKeys = append(lockKeys, TargetLockKey{
					EnvID:       req.EnvID,
					ServiceName: svc,
					TargetKey:   tgt.Key,
				})
			}
		}
	}

	if fields.Any() {
		return Run{}, runRejection{&fields}
	}
	// Lock order Level 1 -> Level 2.
	if err := LockRunTx(ctx, tx, req.EnvID, runID); err != nil {
		return Run{}, err
	}
	if err := AcquireTargetLocksTx(ctx, tx, runID, req.Kind, lockKeys); err != nil {
		return Run{}, err
	}

	policyJSON, _ := json.Marshal(req.Policy)
	var deadline any
	if req.Policy.OverallTimeoutSeconds > 0 {
		t := time.Now().UTC().Add(time.Duration(req.Policy.OverallTimeoutSeconds) * time.Second)
		deadline = t
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO exec_runs(
 id, env_id, kind, name, service_name, source_ref, parent_run_id,
 actor, actor_type, status, policy_json, inputs_json, idempotency_key, deadline, due
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,now())`,
		runID, req.EnvID, req.Kind, req.Name, req.ServiceName, req.SourceRef, req.ParentRunID,
		req.Actor, req.ActorType, StatusPending, policyJSON, defaultJSON(req.Inputs, "{}"), req.IdempotencyKey, deadline,
	); err != nil {
		return Run{}, err
	}

	for pos, ps := range prepared {
		depsJSON, _ := json.Marshal(ps.spec.DependsOn)
		if len(ps.spec.DependsOn) == 0 {
			depsJSON = []byte("[]")
		}
		stPolicyJSON, _ := json.Marshal(ps.spec.Policy)
		if _, err := tx.ExecContext(ctx, `INSERT INTO exec_steps(
 id, run_id, step_key, name, executor_type, position, depends_on, input_json, policy_json, status
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
			ps.id, runID, ps.spec.Key, ps.spec.Name, ps.spec.ExecutorType, pos, depsJSON,
			defaultJSON(ps.spec.Input, "{}"), stPolicyJSON, StatusPending,
		); err != nil {
			return Run{}, err
		}
		batchSize := ps.spec.Policy.BatchSize
		maxAttempts := 1 + ps.spec.Policy.RetryCount
		if maxAttempts < 1 {
			maxAttempts = 1
		}
		seenTarget := make(map[string]struct{}, len(ps.targets))
		for ord, tgt := range ps.targets {
			tk := strings.TrimSpace(tgt.Key)
			if tk == "" {
				tk = fmt.Sprintf("target-%d", ord)
			}
			if _, dup := seenTarget[tk]; dup {
				continue
			}
			seenTarget[tk] = struct{}{}
			kind := tgt.Kind
			if kind != TargetHost && kind != TargetContainer && kind != TargetExternal {
				kind = TargetExternal
			}
			svc := strings.TrimSpace(tgt.ServiceName)
			if svc == "" {
				svc = req.ServiceName
			}
			batchIdx := 0
			if batchSize > 0 {
				batchIdx = ord / batchSize
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO exec_targets(
 id, run_id, step_id, target_kind, target_key, service_name, batch_index, ordinal, status, max_attempts
) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`,
				store.UID(), runID, ps.id, kind, tk, svc, batchIdx, ord, StatusPending, maxAttempts,
			); err != nil {
				return Run{}, err
			}
		}
	}

	if err := appendEventTx(ctx, tx, runID, req.EnvID, "", "", "run.created", StatusPending, "执行任务已受理", nil); err != nil {
		return Run{}, err
	}
	return s.loadRunTx(ctx, tx, runID, true)
}

func appendEventTx(ctx context.Context, tx *sql.Tx, runID, envID, stepID, targetID, eventType, status, message string, payload any) error {
	var raw []byte
	if payload != nil {
		raw, _ = json.Marshal(payload)
	}
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO exec_events(run_id, env_id, step_id, target_id, event_type, status, message, payload_json)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, runID, envID, stepID, targetID, eventType, status, message, raw)
	return err
}

// AdvanceWithBurst runs up to AdvanceCfg.MaxBurst rounds of AdvanceBatch while backlog exists (问题 29).
func (s *Service) AdvanceWithBurst(ctx context.Context, envID string) (int, error) {
	cfg := s.AdvanceCfg.Normalized()
	total := 0
	for round := 0; round < cfg.MaxBurst; round++ {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		n, err := s.AdvanceBatch(ctx, envID, cfg)
		total += n
		if err != nil {
			return total, err
		}
		if n > 0 {
			s.Metrics.burstRoundsTotal.Add(1)
		}
		if n < cfg.BatchSize {
			break
		}
	}
	return total, nil
}

// AdvanceBatch claims up to cfg.BatchSize due runs (non-blocking SKIP LOCKED, NO env-wide lock!)
// and advances them concurrently under per-execution locks (问题 29).
func (s *Service) AdvanceBatch(ctx context.Context, envID string, cfg AdvanceConfig) (int, error) {
	cfg = cfg.Normalized()
	type claimedRun struct {
		id  string
		due time.Time
	}
	var claimed []claimedRun
	query := `SELECT id, due FROM exec_runs
 WHERE status IN ('pending','running','unconfirmed') AND due <= clock_timestamp()`
	var args []any
	if strings.TrimSpace(envID) != "" {
		query += ` AND env_id = $1 ORDER BY due ASC, created_at ASC LIMIT $2`
		args = []any{strings.TrimSpace(envID), cfg.BatchSize}
	} else {
		query += ` ORDER BY due ASC, created_at ASC LIMIT $1`
		args = []any{cfg.BatchSize}
	}
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return 0, err
	}
	for rows.Next() {
		var cr claimedRun
		if err := rows.Scan(&cr.id, &cr.due); err != nil {
			rows.Close()
			return 0, err
		}
		claimed = append(claimed, cr)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if len(claimed) == 0 {
		return 0, nil
	}

	now := time.Now()
	for _, cr := range claimed {
		s.Metrics.RecordWait(now.Sub(cr.due))
	}

	workers := cfg.Concurrency
	if workers > len(claimed) {
		workers = len(claimed)
	}
	ch := make(chan string, len(claimed))
	for _, cr := range claimed {
		ch <- cr.id
	}
	close(ch)

	var advanced atomicInt64
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for runID := range ch {
				if ctx.Err() != nil {
					return
				}
				worked, err := s.AdvanceRun(ctx, runID)
				if err != nil {
					log.Printf("execution advance run=%s: %v", runID, err)
					continue
				}
				if worked {
					advanced.Add(1)
				}
			}
		}()
	}
	wg.Wait()
	return int(advanced.Load()), nil
}

type atomicInt64 struct {
	mu sync.Mutex
	v  int64
}

func (a *atomicInt64) Add(n int64) {
	a.mu.Lock()
	a.v += n
	a.mu.Unlock()
}

func (a *atomicInt64) Load() int64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.v
}

// AdvanceRun progresses a single execution run one cycle under its per-execution lock.
// External StepExecutor Dispatch/Query calls run OUTSIDE database transactions so locks
// are never held across network/agent I/O.
func (s *Service) AdvanceRun(ctx context.Context, runID string) (bool, error) {
	// Phase 1: Under per-run lock, inspect run/steps/targets and determine actions to execute outside tx.
	type dispatchWork struct {
		step     Step
		target   Target
		exec     StepExecutor
		runInput json.RawMessage
		envID    string
		actor    string
		idemKey  string
		attempt  int
	}
	type queryWork struct {
		step   Step
		target Target
		exec   StepExecutor
		envID  string
		actor  string
	}

	var dispatches []dispatchWork
	var queries []queryWork
	var runEnvID string
	var stateChanged bool

	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	if err := tx.QueryRowContext(ctx, `SELECT env_id FROM exec_runs WHERE id=$1`, runID).Scan(&runEnvID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if err := LockRunTx(ctx, tx, runEnvID, runID); err != nil {
		return false, err
	}
	run, err := s.loadRunTx(ctx, tx, runID, true)
	if err != nil {
		return false, err
	}
	if IsTerminalStatus(run.Status) || run.Status == StatusManualIntervention {
		return false, nil
	}

	now := time.Now().UTC()
	if run.Status == StatusPending {
		if _, err := tx.ExecContext(ctx, `UPDATE exec_runs SET status=$2, started_at=COALESCE(started_at, $3), updated_at=$3 WHERE id=$1`, runID, StatusRunning, now); err != nil {
			return false, err
		}
		run.Status = StatusRunning
		stateChanged = true
		_ = appendEventTx(ctx, tx, runID, run.EnvID, "", "", "run.started", StatusRunning, "执行开始", nil)
	}

	// Build step lookup by key for DAG dependency checks.
	stepByKey := make(map[string]*Step, len(run.Steps))
	for i := range run.Steps {
		stepByKey[run.Steps[i].StepKey] = &run.Steps[i]
	}

	// Overall run deadline check: transition running targets to unconfirmed (never auto-cancel siblings silently).
	overallExpired := run.Deadline != nil && !now.Before(*run.Deadline)
	var phase1TerminalTargets []string

	for i := range run.Steps {
		st := &run.Steps[i]
		if IsTerminalStatus(st.Status) || st.Status == StatusManualIntervention {
			continue
		}
		// Check DAG dependencies.
		depsReady := true
		var blocker *Step
		for _, depKey := range st.DependsOn {
			dep, ok := stepByKey[depKey]
			if !ok {
				continue
			}
			if dep.Status == StatusFailed || dep.Status == StatusCancelled {
				blocker = dep
				break
			}
			if !IsSuccessLikeStatus(dep.Status) {
				depsReady = false
			}
		}
		if blocker != nil {
			if err := cancelDependentTx(ctx, tx, run.EnvID, st, blocker, now, &phase1TerminalTargets); err != nil {
				return false, err
			}
			stateChanged = true
			continue
		}
		if !depsReady {
			continue
		}

		exec, ok := s.Registry.Get(st.ExecutorType)
		if !ok {
			if err := s.recordRunInternalErrorTx(ctx, tx, &run, fmt.Errorf("未注册的执行器类型 %q", st.ExecutorType), now); err != nil {
				return false, err
			}
			if err := tx.Commit(); err != nil {
				return false, err
			}
			return true, nil
		}

		if st.Status == StatusPending {
			if _, err := tx.ExecContext(ctx, `UPDATE exec_steps SET status=$2, started_at=COALESCE(started_at,$3), updated_at=$3 WHERE id=$1`, st.ID, StatusRunning, now); err != nil {
				return false, err
			}
			st.Status = StatusRunning
			if st.StartedAt == nil {
				startedCopy := now
				st.StartedAt = &startedCopy
			}
			stateChanged = true
			_ = appendEventTx(ctx, tx, runID, run.EnvID, st.ID, "", "step.started", StatusRunning, "步骤开始执行: "+st.Name, nil)
		}

		// B17 #7: StartAfterSeconds delays target dispatch until step.StartedAt + StartAfterSeconds.
		if st.Policy.StartAfterSeconds > 0 && st.StartedAt != nil {
			readyAt := st.StartedAt.Add(time.Duration(st.Policy.StartAfterSeconds) * time.Second)
			if now.Before(readyAt) {
				continue
			}
		}

		// Determine active batch & target states within this step.
		// Only advance batch N+1 once all targets in batch N are terminal (or unconfirmed does NOT cancel siblings, Issue 25!).
		minIncompleteBatch := math.MaxInt
		runningCount := 0
		failedCount := 0
		totalTargets := len(st.Targets)
		for _, tgt := range st.Targets {
			switch tgt.Status {
			case StatusRunning:
				runningCount++
				if tgt.BatchIndex < minIncompleteBatch {
					minIncompleteBatch = tgt.BatchIndex
				}
			case StatusPending:
				if tgt.BatchIndex < minIncompleteBatch {
					minIncompleteBatch = tgt.BatchIndex
				}
			case StatusFailed:
				if tgt.AttemptCount < tgt.MaxAttempts {
					if tgt.BatchIndex < minIncompleteBatch {
						minIncompleteBatch = tgt.BatchIndex
					}
				} else {
					failedCount++
				}
			case StatusUnconfirmed, StatusManualIntervention:
				// Unconfirmed does NOT block unrelated siblings within the same batch,
				// but step itself remains unconfirmed/running until resolved.
			}
		}

		// Check whether failure tolerance has been exceeded.
		toleranceExceeded := false
		if totalTargets > 0 && failedCount > 0 {
			failPct := (failedCount * 100) / totalTargets
			if failPct > st.Policy.FailureTolerancePercent || (st.Policy.FailureTolerancePercent == 0 && failedCount > 0) {
				toleranceExceeded = true
			}
		}
		if toleranceExceeded && st.Policy.EffectiveCancelOthers() {
			// Cancel remaining pending targets in this step when fail-fast tolerance exceeded.
			cancelReason := "同步骤失败数超过容错阈值，取消后续目标"
			if st.Policy.BatchSize > 0 {
				cancelReason = "因前批失败未执行"
			}
			res, err := tx.ExecContext(ctx, `UPDATE exec_targets SET status=$2, error_message=$4, finished_at=$3, updated_at=$3
 WHERE step_id=$1 AND status='pending'`, st.ID, StatusCancelled, now, cancelReason)
			if err != nil {
				return false, err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				stateChanged = true
				for ti := range st.Targets {
					if st.Targets[ti].Status == StatusPending {
						st.Targets[ti].Status = StatusCancelled
						st.Targets[ti].ErrorMessage = cancelReason
						finished := now
						st.Targets[ti].FinishedAt = &finished
						phase1TerminalTargets = append(phase1TerminalTargets, st.Targets[ti].ID)
					}
				}
			}
		}

		maxConc := st.Policy.MaxConcurrency
		if maxConc <= 0 {
			maxConc = len(st.Targets)
			if maxConc < 1 {
				maxConc = 1
			}
		}

		for ti := range st.Targets {
			tgt := &st.Targets[ti]
			switch tgt.Status {
			case StatusRunning:
				if activeAttempt, dispatching := s.inflightDispatches.Load(tgt.ID); dispatching && activeAttempt == tgt.AttemptCount {
					continue
				}
				// Timeout check -> transition to unconfirmed (Issue 25: do NOT cancel siblings!).
				if overallExpired || (tgt.Deadline != nil && !now.Before(*tgt.Deadline)) {
					if _, err := tx.ExecContext(ctx, `UPDATE exec_targets SET status=$2, error_message='等待执行结果超时，已转待核对', updated_at=$3 WHERE id=$1`, tgt.ID, StatusUnconfirmed, now); err != nil {
						return false, err
					}
					tgt.Status = StatusUnconfirmed
					stateChanged = true
					_ = appendEventTx(ctx, tx, runID, run.EnvID, st.ID, tgt.ID, "target.unconfirmed", StatusUnconfirmed, "等待超时转待核对（不取消其他目标）", nil)
					queries = append(queries, queryWork{step: *st, target: *tgt, exec: exec, envID: run.EnvID, actor: run.Actor})
					continue
				}
				queries = append(queries, queryWork{step: *st, target: *tgt, exec: exec, envID: run.EnvID, actor: run.Actor})

			case StatusUnconfirmed:
				if tgt.ExternalRef != "" {
					queries = append(queries, queryWork{step: *st, target: *tgt, exec: exec, envID: run.EnvID, actor: run.Actor})
				}

			case StatusPending:
				if toleranceExceeded && st.Policy.EffectiveCancelOthers() {
					continue
				}
				if tgt.BatchIndex > minIncompleteBatch {
					continue
				}
				if runningCount >= maxConc {
					continue
				}
				attemptNo := tgt.AttemptCount + 1
				dReq := DispatchRequest{
					EnvID:       run.EnvID,
					RunID:       runID,
					StepID:      st.ID,
					StepKey:     st.StepKey,
					TargetID:    tgt.ID,
					TargetKind:  tgt.TargetKind,
					TargetKey:   tgt.TargetKey,
					ServiceName: tgt.ServiceName,
					Actor:       run.Actor,
					AttemptNo:   attemptNo,
					RunInputs:   run.Inputs,
					StepInput:   st.Input,
				}
				idem := exec.IdempotencyKey(dReq)
				if idem == "" {
					idem = DefaultIdempotencyKey(dReq)
				}
				var tgtDeadline any
				if st.Policy.TimeoutSeconds > 0 {
					t := now.Add(time.Duration(st.Policy.TimeoutSeconds) * time.Second)
					tgtDeadline = t
				}
				if _, err := tx.ExecContext(ctx, `UPDATE exec_targets
 SET status=$2, attempt_count=$3, started_at=COALESCE(started_at,$4), deadline=$5, next_retry_at=NULL, updated_at=$4
 WHERE id=$1`, tgt.ID, StatusRunning, attemptNo, now, tgtDeadline); err != nil {
					return false, err
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO exec_attempts(id, run_id, step_id, target_id, attempt_no, idempotency_key, status, started_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, store.UID(), runID, st.ID, tgt.ID, attemptNo, idem, StatusRunning, now); err != nil {
					return false, err
				}
				tgt.Status = StatusRunning
				tgt.AttemptCount = attemptNo
				runningCount++
				stateChanged = true
				dispatches = append(dispatches, dispatchWork{
					step: *st, target: *tgt, exec: exec, runInput: run.Inputs,
					envID: run.EnvID, actor: run.Actor, idemKey: idem, attempt: attemptNo,
				})

			case StatusFailed:
				// Retryable failed target once next_retry_at is due!
				if tgt.AttemptCount < tgt.MaxAttempts && (tgt.NextRetryAt == nil || !now.Before(*tgt.NextRetryAt)) {
					if runningCount >= maxConc {
						continue
					}
					attemptNo := tgt.AttemptCount + 1
					dReq := DispatchRequest{
						EnvID:       run.EnvID,
						RunID:       runID,
						StepID:      st.ID,
						StepKey:     st.StepKey,
						TargetID:    tgt.ID,
						TargetKind:  tgt.TargetKind,
						TargetKey:   tgt.TargetKey,
						ServiceName: tgt.ServiceName,
						Actor:       run.Actor,
						AttemptNo:   attemptNo,
						RunInputs:   run.Inputs,
						StepInput:   st.Input,
					}
					idem := exec.IdempotencyKey(dReq)
					if idem == "" {
						idem = DefaultIdempotencyKey(dReq)
					}
					var tgtDeadline any
					if st.Policy.TimeoutSeconds > 0 {
						t := now.Add(time.Duration(st.Policy.TimeoutSeconds) * time.Second)
						tgtDeadline = t
					}
					if _, err := tx.ExecContext(ctx, `UPDATE exec_targets
 SET status=$2, attempt_count=$3, error_message='', deadline=$4, next_retry_at=NULL, finished_at=NULL, updated_at=$5
 WHERE id=$1`, tgt.ID, StatusRunning, attemptNo, tgtDeadline, now); err != nil {
						return false, err
					}
					if _, err := tx.ExecContext(ctx, `INSERT INTO exec_attempts(id, run_id, step_id, target_id, attempt_no, idempotency_key, status, started_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, store.UID(), runID, st.ID, tgt.ID, attemptNo, idem, StatusRunning, now); err != nil {
						return false, err
					}
					tgt.Status = StatusRunning
					tgt.AttemptCount = attemptNo
					runningCount++
					stateChanged = true
					_ = appendEventTx(ctx, tx, runID, run.EnvID, st.ID, tgt.ID, "target.retry", StatusRunning, fmt.Sprintf("开始第 %d 次重试", attemptNo), nil)
					dispatches = append(dispatches, dispatchWork{
						step: *st, target: *tgt, exec: exec, runInput: run.Inputs,
						envID: run.EnvID, actor: run.Actor, idemKey: idem, attempt: attemptNo,
					})
				}
			}
		}
	}

	// Complete local configuration writes before handing external work to phase 2.
	pending := dispatches[:0]
	for _, d := range dispatches {
		if cfg, ok := d.exec.(configUpdateExecutor); ok {
			if err := cfg.apply(ctx, tx, run, d.step, d.target, d.idemKey, d.attempt, now); err != nil {
				return false, err
			}
			phase1TerminalTargets = append(phase1TerminalTargets, d.target.ID)
			continue
		}
		pending = append(pending, d)
	}
	dispatches = pending
	if err := s.notifyTargetsTerminalTx(ctx, tx, runID, phase1TerminalTargets); err != nil {
		return false, err
	}
	if err := s.recomputeStepAndRunStatusTx(ctx, tx, runID, now); err != nil {
		return false, err
	}
	for _, d := range dispatches {
		s.inflightDispatches.Store(d.target.ID, d.attempt)
	}
	defer func() {
		for _, d := range dispatches {
			s.inflightDispatches.CompareAndDelete(d.target.ID, d.attempt)
		}
	}()
	if err := tx.Commit(); err != nil {
		return false, err
	}

	// Phase 2: Perform StepExecutor Dispatch and Query OUTSIDE any DB transaction (no locks held!).
	type dispatchOutcome struct {
		work dispatchWork
		res  DispatchResult
		err  error
	}
	type queryOutcome struct {
		work queryWork
		res  QueryResult
		err  error
	}

	var dOutcomes []dispatchOutcome
	for _, w := range dispatches {
		s.Metrics.stepsDispatched.Add(1)
		res, err := w.exec.Dispatch(ctx, DispatchRequest{
			EnvID:          w.envID,
			RunID:          runID,
			StepID:         w.step.ID,
			StepKey:        w.step.StepKey,
			TargetID:       w.target.ID,
			TargetKind:     w.target.TargetKind,
			TargetKey:      w.target.TargetKey,
			ServiceName:    w.target.ServiceName,
			Actor:          w.actor,
			AttemptNo:      w.attempt,
			IdempotencyKey: w.idemKey,
			RunInputs:      w.runInput,
			StepInput:      w.step.Input,
		})
		dOutcomes = append(dOutcomes, dispatchOutcome{work: w, res: res, err: err})
	}

	var qOutcomes []queryOutcome
	for _, w := range queries {
		res, err := w.exec.Query(ctx, QueryRequest{
			EnvID:       w.envID,
			RunID:       runID,
			StepID:      w.step.ID,
			StepKey:     w.step.StepKey,
			TargetID:    w.target.ID,
			TargetKind:  w.target.TargetKind,
			TargetKey:   w.target.TargetKey,
			ServiceName: w.target.ServiceName,
			Actor:       w.actor,
			ExternalRef: w.target.ExternalRef,
			Receipt:     w.target.Receipt,
			StepInput:   w.step.Input,
		})
		qOutcomes = append(qOutcomes, queryOutcome{work: w, res: res, err: err})
	}

	if len(dOutcomes) == 0 && len(qOutcomes) == 0 {
		if stateChanged {
			s.Metrics.runsAdvanced.Add(1)
		}
		return stateChanged, nil
	}

	// Phase 3: Commit executor outcomes under Level-1 per-execution lock & recompute DAG/run status.
	tx2, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		return true, err
	}
	defer tx2.Rollback()
	if err := LockRunTx(ctx, tx2, runEnvID, runID); err != nil {
		return true, err
	}
	now2 := time.Now().UTC()
	var internalErr error
	var phase3TerminalTargets []string

	// P-04: a cancel can land between phase 1 and phase 3. Every executor type checks that
	// the target still belongs to this attempt and is still in flight before its outcome is
	// written, so a late result never overwrites a cancelled target. Work that was started on a
	// target the user stopped gets a Cancel after commit, so the node is told to stop.
	type lateCancel struct {
		exec StepExecutor
		req  CancelRequest
	}
	var lateCancels []lateCancel
	for _, o := range dOutcomes {
		curStatus, curExternalRef, current, err := inFlightAttemptStatus(ctx, tx2, o.work.target.ID, o.work.attempt)
		if err != nil {
			return true, err
		}
		cancelRequested := false
		if curStatus == StatusUnconfirmed {
			cancelRequested, err = isAttemptCancelRequestedTx(ctx, tx2, runID, o.work.target.ID, o.work.attempt)
			if err != nil {
				return true, err
			}
		}
		started := o.err == nil && !o.res.Done && o.res.ExternalRef != ""
		// Send late Cancel ONLY when this exact attempt was explicitly cancelled or superseded;
		// non-cancel unconfirmed states (e.g., timeout) must never trigger spurious cancellation.
		if started && (curStatus == StatusCancelled || curStatus == "" || (curStatus == StatusUnconfirmed && cancelRequested)) {
			lateCancels = append(lateCancels, lateCancel{exec: o.work.exec, req: CancelRequest{
				EnvID: o.work.envID, RunID: runID, StepID: o.work.step.ID, TargetID: o.work.target.ID,
				TargetKey: o.work.target.TargetKey, Actor: o.work.actor, ExternalRef: o.res.ExternalRef,
				Receipt: o.res.Receipt, Reason: "执行已取消",
			}})
		}
		if !current {
			if started {
				msg := "下发完成时目标已取消，已通知节点停止"
				evtStatus := StatusCancelled
				if curStatus != StatusCancelled {
					msg = "下发完成时目标尝试已变更，已通知节点停止旧任务"
					if curStatus != "" {
						evtStatus = curStatus
					}
				}
				if _, err := tx2.ExecContext(ctx, `UPDATE exec_attempts SET external_ref=$3, message=$4 WHERE target_id=$1 AND attempt_no=$2`,
					o.work.target.ID, o.work.attempt, o.res.ExternalRef, msg); err != nil {
					return true, err
				}
				_ = appendEventTx(ctx, tx2, runID, runEnvID, o.work.step.ID, o.work.target.ID, "target.dispatched_after_cancel", evtStatus, msg, map[string]any{"externalRef": o.res.ExternalRef, "attempt": o.work.attempt})
			}
			continue
		}
		// sendAPI (APICallType) while unconfirmed: preserve reserved/unknown external_ref & receipt
		// and stay unconfirmed so already-sent or unknown calls are never rewritten to cancelled
		// or replayed. Only a proven not-sent preflight refusal may settle cancelled on cancel.
		if o.work.step.ExecutorType == APICallType && curStatus == StatusUnconfirmed {
			ref := curExternalRef
			if ref == "" {
				ref = o.res.ExternalRef
			}
			if ref != "" {
				if curExternalRef == "" {
					recJSON := defaultJSON(o.res.Receipt, `{"state":"unconfirmed"}`)
					if _, err := tx2.ExecContext(ctx, `UPDATE exec_targets
 SET status=$2, external_ref=CASE WHEN external_ref<>'' THEN external_ref ELSE $3 END,
     receipt_json=CASE WHEN receipt_json<>'{}'::jsonb THEN receipt_json ELSE $4::jsonb END,
     updated_at=$5
 WHERE id=$1`, o.work.target.ID, StatusUnconfirmed, ref, recJSON, now2); err != nil {
						return true, err
					}
					if _, err := tx2.ExecContext(ctx, `UPDATE exec_attempts
 SET external_ref=CASE WHEN external_ref<>'' THEN external_ref ELSE $3 END
 WHERE target_id=$1 AND attempt_no=$2`, o.work.target.ID, o.work.attempt, ref); err != nil {
						return true, err
					}
				}
				continue
			}
			if cancelRequested {
				msg := "执行已取消，接口调用未发送"
				recJSON := defaultJSON(o.res.Receipt, `{"state":"not_sent"}`)
				outJSON := defaultJSON(o.res.Output, string(recJSON))
				if err := finishAttemptTx(ctx, tx2, o.work.target.ID, o.work.attempt, StatusCancelled, "", msg, outJSON, now2); err != nil {
					return true, err
				}
				if _, err := tx2.ExecContext(ctx, `UPDATE exec_targets SET status=$2, receipt_json=$3, output_json=$4, error_message=$5, max_attempts=attempt_count, next_retry_at=NULL, finished_at=$6, updated_at=$6 WHERE id=$1`,
					o.work.target.ID, StatusCancelled, recJSON, outJSON, msg, now2); err != nil {
					return true, err
				}
				_ = appendEventTx(ctx, tx2, runID, runEnvID, o.work.step.ID, o.work.target.ID, "target.cancelled", StatusCancelled, msg, nil)
				phase3TerminalTargets = append(phase3TerminalTargets, o.work.target.ID)
			}
			continue
		}
		if o.err != nil {
			if curStatus == StatusUnconfirmed && !cancelRequested {
				// Non-cancel unconfirmed (e.g., timeout): keep unconfirmed for reconciliation; never auto-retry.
				continue
			}
			// Check if executor returned a permanent/domain failure vs internal error.
			// Never schedule automatic retries after cancellation or unconfirmed transition.
			if curStatus == StatusRunning && isRetryableFailure(o.work.target, o.work.step.Policy) {
				nextAt := now2.Add(o.work.step.Policy.EffectiveRetryInterval())
				if err := finishAttemptTx(ctx, tx2, o.work.target.ID, o.work.attempt, StatusFailed, "", o.err.Error(), nil, now2); err != nil {
					return true, err
				}
				if _, err := tx2.ExecContext(ctx, `UPDATE exec_targets SET status=$2, error_message=$3, next_retry_at=$4, updated_at=$5 WHERE id=$1`,
					o.work.target.ID, StatusFailed, o.err.Error(), nextAt, now2); err != nil {
					return true, err
				}
				_ = appendEventTx(ctx, tx2, runID, runEnvID, o.work.step.ID, o.work.target.ID, "target.retry_scheduled", StatusFailed, o.err.Error(), nil)
			} else {
				termStatus := StatusFailed
				termMsg := o.err.Error()
				if curStatus == StatusUnconfirmed && cancelRequested && errors.Is(o.err, context.Canceled) {
					termStatus = StatusCancelled
					termMsg = "执行已取消，下发已中止"
				}
				if err := finishAttemptTx(ctx, tx2, o.work.target.ID, o.work.attempt, termStatus, "", termMsg, nil, now2); err != nil {
					return true, err
				}
				if _, err := tx2.ExecContext(ctx, `UPDATE exec_targets SET status=$2, error_message=$3, max_attempts=attempt_count, next_retry_at=NULL, finished_at=$4, updated_at=$4 WHERE id=$1`,
					o.work.target.ID, termStatus, termMsg, now2); err != nil {
					return true, err
				}
				evt := "target." + termStatus
				if curStatus == StatusUnconfirmed {
					evt = "target.late_writeback"
				}
				_ = appendEventTx(ctx, tx2, runID, runEnvID, o.work.step.ID, o.work.target.ID, evt, termStatus, termMsg, nil)
				phase3TerminalTargets = append(phase3TerminalTargets, o.work.target.ID)
			}
			continue
		}
		recJSON := defaultJSON(o.res.Receipt, "{}")
		outJSON := defaultJSON(o.res.Output, "{}")
		if !o.res.Done {
			if _, err := tx2.ExecContext(ctx, `UPDATE exec_attempts SET external_ref=$3, message=$4 WHERE target_id=$1 AND attempt_no=$2`,
				o.work.target.ID, o.work.attempt, o.res.ExternalRef, o.res.Message); err != nil {
				return true, err
			}
			if _, err := tx2.ExecContext(ctx, `UPDATE exec_targets SET external_ref=$2, receipt_json=$3, updated_at=$4 WHERE id=$1`,
				o.work.target.ID, o.res.ExternalRef, recJSON, now2); err != nil {
				return true, err
			}
			_ = appendEventTx(ctx, tx2, runID, runEnvID, o.work.step.ID, o.work.target.ID, "target.dispatched", StatusRunning, o.res.Message, map[string]any{"externalRef": o.res.ExternalRef})
			continue
		}
		st := o.res.Status
		if !ValidStatus(st) {
			rawStatus := strings.TrimSpace(st)
			if rawStatus == "" {
				rawStatus = "<空>"
			}
			msg := "核对结果不可识别：" + rawStatus
			if _, err := tx2.ExecContext(ctx, `UPDATE exec_targets SET status=$2, external_ref=$3, receipt_json=$4, output_json=$5, error_message=$6, updated_at=$7 WHERE id=$1`,
				o.work.target.ID, StatusUnconfirmed, o.res.ExternalRef, recJSON, outJSON, msg, now2); err != nil {
				return true, err
			}
			_ = appendEventTx(ctx, tx2, runID, runEnvID, o.work.step.ID, o.work.target.ID, "target.unrecognized_status", StatusUnconfirmed, msg, map[string]any{"rawStatus": st})
			continue
		}
		if st == StatusFailed && curStatus == StatusRunning && !cancelRequested && isRetryableFailure(o.work.target, o.work.step.Policy) {
			nextAt := now2.Add(o.work.step.Policy.EffectiveRetryInterval())
			if err := finishAttemptTx(ctx, tx2, o.work.target.ID, o.work.attempt, StatusFailed, o.res.ExternalRef, o.res.Message, outJSON, now2); err != nil {
				return true, err
			}
			if _, err := tx2.ExecContext(ctx, `UPDATE exec_targets SET status=$2, external_ref=$3, receipt_json=$4, output_json=$5, error_message=$6, next_retry_at=$7, updated_at=$8 WHERE id=$1`,
				o.work.target.ID, StatusFailed, o.res.ExternalRef, recJSON, outJSON, o.res.Message, nextAt, now2); err != nil {
				return true, err
			}
			_ = appendEventTx(ctx, tx2, runID, runEnvID, o.work.step.ID, o.work.target.ID, "target.retry_scheduled", StatusFailed, o.res.Message, nil)
			continue
		}
		if !IsTerminalStatus(st) {
			if _, err := tx2.ExecContext(ctx, `UPDATE exec_attempts SET status=$3, external_ref=CASE WHEN $4<>'' THEN $4 ELSE external_ref END, message=$5, output_json=$6 WHERE target_id=$1 AND attempt_no=$2`,
				o.work.target.ID, o.work.attempt, st, o.res.ExternalRef, o.res.Message, outJSON); err != nil {
				return true, err
			}
			if _, err := tx2.ExecContext(ctx, `UPDATE exec_targets SET status=$2, external_ref=CASE WHEN $3<>'' THEN $3 ELSE external_ref END, receipt_json=$4, output_json=$5, error_message=$6, updated_at=$7 WHERE id=$1`,
				o.work.target.ID, st, o.res.ExternalRef, recJSON, outJSON, errMsgIfFailed(st, o.res.Message), now2); err != nil {
				return true, err
			}
			_ = appendEventTx(ctx, tx2, runID, runEnvID, o.work.step.ID, o.work.target.ID, "target."+st, st, o.res.Message, nil)
			continue
		}
		if err := finishAttemptTx(ctx, tx2, o.work.target.ID, o.work.attempt, st, o.res.ExternalRef, o.res.Message, outJSON, now2); err != nil {
			return true, err
		}
		if curStatus == StatusUnconfirmed && st == StatusFailed {
			if _, err := tx2.ExecContext(ctx, `UPDATE exec_targets SET status=$2, external_ref=CASE WHEN $3<>'' THEN $3 ELSE external_ref END, receipt_json=$4, output_json=$5, error_message=$6, max_attempts=attempt_count, next_retry_at=NULL, finished_at=$7, updated_at=$7 WHERE id=$1`,
				o.work.target.ID, st, o.res.ExternalRef, recJSON, outJSON, errMsgIfFailed(st, o.res.Message), now2); err != nil {
				return true, err
			}
		} else {
			if _, err := tx2.ExecContext(ctx, `UPDATE exec_targets SET status=$2, external_ref=CASE WHEN $3<>'' THEN $3 ELSE external_ref END, receipt_json=$4, output_json=$5, error_message=$6, finished_at=$7, updated_at=$7 WHERE id=$1`,
				o.work.target.ID, st, o.res.ExternalRef, recJSON, outJSON, errMsgIfFailed(st, o.res.Message), now2); err != nil {
				return true, err
			}
		}
		evt := "target." + st
		if curStatus == StatusUnconfirmed {
			evt = "target.late_writeback"
		}
		_ = appendEventTx(ctx, tx2, runID, runEnvID, o.work.step.ID, o.work.target.ID, evt, st, o.res.Message, nil)
		phase3TerminalTargets = append(phase3TerminalTargets, o.work.target.ID)
	}

	for _, o := range qOutcomes {
		var curStatus string
		qErr := tx2.QueryRowContext(ctx, `SELECT status FROM exec_targets WHERE id=$1 AND attempt_count=$2 AND external_ref=$3 FOR UPDATE`,
			o.work.target.ID, o.work.target.AttemptCount, o.work.target.ExternalRef).Scan(&curStatus)
		if errors.Is(qErr, sql.ErrNoRows) {
			continue
		}
		if qErr != nil {
			return true, qErr
		}
		if curStatus != StatusRunning && curStatus != StatusUnconfirmed {
			continue
		}
		if o.err != nil {
			internalErr = o.err
			continue
		}
		if !o.res.Done {
			continue
		}
		st := o.res.Status
		if !ValidStatus(st) {
			rawStatus := strings.TrimSpace(st)
			if rawStatus == "" {
				rawStatus = "<空>"
			}
			msg := "核对结果不可识别：" + rawStatus
			if _, err := tx2.ExecContext(ctx, `UPDATE exec_targets SET status=$2, error_message=$3, updated_at=$4 WHERE id=$1`,
				o.work.target.ID, StatusUnconfirmed, msg, now2); err != nil {
				return true, err
			}
			_ = appendEventTx(ctx, tx2, runID, runEnvID, o.work.step.ID, o.work.target.ID, "target.unrecognized_status", StatusUnconfirmed, msg, map[string]any{"rawStatus": st})
			continue
		}
		outJSON := defaultJSON(o.res.Output, "{}")
		if st == StatusFailed && curStatus == StatusRunning && isRetryableFailure(o.work.target, o.work.step.Policy) {
			nextAt := now2.Add(o.work.step.Policy.EffectiveRetryInterval())
			if err := finishAttemptTx(ctx, tx2, o.work.target.ID, o.work.target.AttemptCount, StatusFailed, o.work.target.ExternalRef, o.res.Message, outJSON, now2); err != nil {
				return true, err
			}
			if _, err := tx2.ExecContext(ctx, `UPDATE exec_targets SET status=$2, output_json=$3, error_message=$4, next_retry_at=$5, updated_at=$6 WHERE id=$1`,
				o.work.target.ID, StatusFailed, outJSON, o.res.Message, nextAt, now2); err != nil {
				return true, err
			}
			_ = appendEventTx(ctx, tx2, runID, runEnvID, o.work.step.ID, o.work.target.ID, "target.retry_scheduled", StatusFailed, o.res.Message, nil)
			continue
		}
		if !IsTerminalStatus(st) {
			if _, err := tx2.ExecContext(ctx, `UPDATE exec_attempts SET status=$3, external_ref=CASE WHEN $4<>'' THEN $4 ELSE external_ref END, message=$5, output_json=$6 WHERE target_id=$1 AND attempt_no=$2`,
				o.work.target.ID, o.work.target.AttemptCount, st, o.work.target.ExternalRef, o.res.Message, outJSON); err != nil {
				return true, err
			}
			if _, err := tx2.ExecContext(ctx, `UPDATE exec_targets SET status=$2, output_json=$3, error_message=$4, updated_at=$5 WHERE id=$1`,
				o.work.target.ID, st, outJSON, errMsgIfFailed(st, o.res.Message), now2); err != nil {
				return true, err
			}
			_ = appendEventTx(ctx, tx2, runID, runEnvID, o.work.step.ID, o.work.target.ID, "target."+st, st, o.res.Message, nil)
			continue
		}
		if err := finishAttemptTx(ctx, tx2, o.work.target.ID, o.work.target.AttemptCount, st, o.work.target.ExternalRef, o.res.Message, outJSON, now2); err != nil {
			return true, err
		}
		if curStatus == StatusUnconfirmed && st == StatusFailed {
			if _, err := tx2.ExecContext(ctx, `UPDATE exec_targets SET status=$2, output_json=$3, error_message=$4, max_attempts=attempt_count, next_retry_at=NULL, finished_at=$5, updated_at=$5 WHERE id=$1`,
				o.work.target.ID, st, outJSON, errMsgIfFailed(st, o.res.Message), now2); err != nil {
				return true, err
			}
		} else {
			if _, err := tx2.ExecContext(ctx, `UPDATE exec_targets SET status=$2, output_json=$3, error_message=$4, finished_at=$5, updated_at=$5 WHERE id=$1`,
				o.work.target.ID, st, outJSON, errMsgIfFailed(st, o.res.Message), now2); err != nil {
				return true, err
			}
		}
		evt := "target." + st
		if curStatus == StatusUnconfirmed {
			evt = "target.late_writeback"
		}
		_ = appendEventTx(ctx, tx2, runID, runEnvID, o.work.step.ID, o.work.target.ID, evt, st, o.res.Message, nil)
		phase3TerminalTargets = append(phase3TerminalTargets, o.work.target.ID)
	}

	if err := s.notifyTargetsTerminalTx(ctx, tx2, runID, phase3TerminalTargets); err != nil {
		return true, err
	}

	if internalErr != nil {
		loaded, lerr := s.loadRunTx(ctx, tx2, runID, false)
		if lerr == nil {
			if err := s.recordRunInternalErrorTx(ctx, tx2, &loaded, internalErr, now2); err != nil {
				return true, err
			}
		}
	} else {
		// P-09: internal errors count only while they come one after another; a
		// clean pass starts the count again instead of freezing the run after five
		// errors spread over its whole life.
		if _, err := tx2.ExecContext(ctx, `UPDATE exec_runs SET error_count=0 WHERE id=$1 AND error_count>0`, runID); err != nil {
			return true, err
		}
		if err := s.recomputeStepAndRunStatusTx(ctx, tx2, runID, now2); err != nil {
			return true, err
		}
	}
	if err := tx2.Commit(); err != nil {
		return true, err
	}
	// Sent outside the DB lock, like CancelRun does.
	for _, lc := range lateCancels {
		_ = lc.exec.Cancel(ctx, lc.req)
	}
	s.Metrics.runsAdvanced.Add(1)
	return true, nil
}

func isRetryableFailure(tgt Target, pol StepPolicy) bool {
	maxAttempts := tgt.MaxAttempts
	if maxAttempts < 1+pol.RetryCount {
		maxAttempts = 1 + pol.RetryCount
	}
	return tgt.AttemptCount < maxAttempts
}

func errMsgIfFailed(st, msg string) string {
	if st == StatusFailed || st == StatusUnconfirmed || st == StatusManualIntervention {
		return msg
	}
	return ""
}

func finishAttemptTx(ctx context.Context, tx *sql.Tx, targetID string, attemptNo int, status, externalRef, message string, output []byte, now time.Time) error {
	if len(output) == 0 {
		output = []byte("{}")
	}
	_, err := tx.ExecContext(ctx, `UPDATE exec_attempts
 SET status=$3, external_ref=CASE WHEN $4<>'' THEN $4 ELSE external_ref END, message=$5, output_json=$6, finished_at=$7
 WHERE target_id=$1 AND attempt_no=$2`, targetID, attemptNo, status, externalRef, message, output, now)
	return err
}

func (s *Service) recordRunInternalErrorTx(ctx context.Context, tx *sql.Tx, run *Run, cause error, now time.Time) error {
	newCount := run.ErrorCount + 1
	maxErr := run.Policy.EffectiveMaxErrors()
	msg := cause.Error()
	if len(msg) > 1000 {
		msg = msg[:997] + "..."
	}
	if newCount >= maxErr {
		s.Metrics.errorsIsolated.Add(1)
		reason := fmt.Sprintf("连续内部异常 %d 次，已隔离转需人工处理：%s", newCount, msg)
		if _, err := tx.ExecContext(ctx, `UPDATE exec_runs
 SET status=$2, error_count=$3, error_message=$4, manual_reason=$5, due=$6, updated_at=$7
 WHERE id=$1`, run.ID, StatusManualIntervention, newCount, msg, reason, now.Add(time.Hour), now); err != nil {
			return err
		}
		return appendEventTx(ctx, tx, run.ID, run.EnvID, "", "", "run.manual_intervention", StatusManualIntervention, reason, nil)
	}
	backoff := time.Duration(1<<min(newCount, 5)) * time.Second
	_, err := tx.ExecContext(ctx, `UPDATE exec_runs SET error_count=$2, error_message=$3, due=$4, updated_at=$5 WHERE id=$1`,
		run.ID, newCount, msg, now.Add(backoff), now)
	return err
}

// cancelDependentTx persists the same explanation on the step and on each
// newly cancelled target. Delivery reads the target, including in the pass
// where the prerequisite itself first becomes terminal.
func cancelDependentTx(ctx context.Context, tx *sql.Tx, envID string, st, dep *Step, now time.Time, terminal *[]string) error {
	name := strings.TrimSpace(dep.Name)
	if name == "" {
		name = dep.StepKey
	}
	cause := "失败"
	if dep.Status == StatusCancelled {
		cause = "已取消"
	}
	reason := fmt.Sprintf("前置步骤『%s』%s，未执行", name, cause)
	if _, err := tx.ExecContext(ctx, `UPDATE exec_steps SET status=$2, error_message=$4, finished_at=$3, updated_at=$3 WHERE id=$1`, st.ID, StatusCancelled, now, reason); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE exec_targets SET status=$2, error_message=$4, finished_at=$3, updated_at=$3 WHERE step_id=$1 AND status='pending'`, st.ID, StatusCancelled, now, reason); err != nil {
		return err
	}
	st.Status, st.ErrorMessage = StatusCancelled, reason
	for i := range st.Targets {
		t := &st.Targets[i]
		if t.Status != StatusPending {
			continue
		}
		t.Status, t.ErrorMessage = StatusCancelled, reason
		*terminal = append(*terminal, t.ID)
	}
	return appendEventTx(ctx, tx, st.RunID, envID, st.ID, "", "step.cancelled", StatusCancelled, reason, nil)
}

// recomputeStepAndRunStatusTx derives step statuses from their targets and run status
// from all steps, releasing exec_target_locks atomically upon reaching any terminal status.
func (s *Service) recomputeStepAndRunStatusTx(ctx context.Context, tx *sql.Tx, runID string, now time.Time) error {
	run, err := s.loadRunTx(ctx, tx, runID, true)
	if err != nil {
		return err
	}
	if IsTerminalStatus(run.Status) || run.Status == StatusManualIntervention {
		return nil
	}

	var nextDue *time.Time
	considerDue := func(t time.Time) {
		if nextDue == nil || t.Before(*nextDue) {
			cp := t
			nextDue = &cp
		}
	}

	for i := range run.Steps {
		st := &run.Steps[i]
		if IsTerminalStatus(st.Status) || st.Status == StatusManualIntervention {
			continue
		}
		if st.Status == StatusPending {
			continue
		}
		var nPending, nRunning, nSucc, nWarn, nFailExhausted, nFailRetry, nUnconf, nManual, nSkip, nCancel int
		for _, tgt := range st.Targets {
			switch tgt.Status {
			case StatusPending:
				nPending++
			case StatusRunning:
				nRunning++
			case StatusSucceeded:
				nSucc++
			case StatusSucceededWithWarnings:
				nWarn++
			case StatusFailed:
				if tgt.AttemptCount < tgt.MaxAttempts {
					nFailRetry++
					if tgt.NextRetryAt != nil {
						considerDue(*tgt.NextRetryAt)
					} else {
						considerDue(now)
					}
				} else {
					nFailExhausted++
				}
			case StatusUnconfirmed:
				nUnconf++
			case StatusManualIntervention:
				nManual++
			case StatusSkipped:
				nSkip++
			case StatusCancelled:
				nCancel++
			}
		}

		// Step still has active/retryable work.
		if nPending > 0 || nRunning > 0 || nFailRetry > 0 {
			if nRunning > 0 {
				considerDue(now)
			} else if nPending > 0 {
				if st.Policy.StartAfterSeconds > 0 && st.StartedAt != nil {
					readyAt := st.StartedAt.Add(time.Duration(st.Policy.StartAfterSeconds) * time.Second)
					if now.Before(readyAt) {
						considerDue(readyAt)
						continue
					}
				}
				considerDue(now)
			}
			continue
		}
		if nManual > 0 {
			if st.Status != StatusManualIntervention {
				if _, err := tx.ExecContext(ctx, `UPDATE exec_steps SET status=$2, updated_at=$3 WHERE id=$1`, st.ID, StatusManualIntervention, now); err != nil {
					return err
				}
				st.Status = StatusManualIntervention
				_ = appendEventTx(ctx, tx, runID, run.EnvID, st.ID, "", "step.manual_intervention", StatusManualIntervention, "步骤存在需人工处理的目标", nil)
			}
			continue
		}
		if nUnconf > 0 {
			if st.Status != StatusUnconfirmed {
				if _, err := tx.ExecContext(ctx, `UPDATE exec_steps SET status=$2, updated_at=$3 WHERE id=$1`, st.ID, StatusUnconfirmed, now); err != nil {
					return err
				}
				st.Status = StatusUnconfirmed
				_ = appendEventTx(ctx, tx, runID, run.EnvID, st.ID, "", "step.unconfirmed", StatusUnconfirmed, "步骤存在待核对目标", nil)
			}
			considerDue(now.Add(500 * time.Millisecond))
			continue
		}

		// All targets in this step have finalized! Derive step status via policy.
		total := len(st.Targets)
		var derived string
		if nFailExhausted == 0 && nCancel == 0 {
			if nWarn > 0 {
				derived = StatusSucceededWithWarnings
			} else if nSucc == 0 && nSkip == total {
				derived = StatusSkipped
			} else {
				derived = StatusSucceeded
			}
		} else {
			failPct := 0
			if total > 0 {
				failPct = (nFailExhausted * 100) / total
			}
			withinTolerance := nFailExhausted > 0 && st.Policy.FailureTolerancePercent > 0 && failPct <= st.Policy.FailureTolerancePercent
			if withinTolerance || (nFailExhausted > 0 && st.Policy.EffectiveOnFailure() == OnFailureContinue) {
				derived = StatusSucceededWithWarnings
			} else if nFailExhausted > 0 {
				derived = StatusFailed
			} else {
				derived = StatusCancelled
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE exec_steps SET status=$2, finished_at=$3, updated_at=$3 WHERE id=$1`, st.ID, derived, now); err != nil {
			return err
		}
		st.Status = derived
		_ = appendEventTx(ctx, tx, runID, run.EnvID, st.ID, "", "step."+derived, derived, "步骤结束: "+st.Name, nil)
		// Re-trigger immediately so dependent DAG steps start on the next pass without poll lag.
		considerDue(now)
	}

	// Derive run-level status across all steps.
	var rPending, rRunning, rSucc, rWarn, rFail, rUnconf, rManual, rSkip, rCancel int
	for _, st := range run.Steps {
		switch st.Status {
		case StatusPending:
			rPending++
		case StatusRunning:
			rRunning++
		case StatusSucceeded:
			rSucc++
		case StatusSucceededWithWarnings:
			rWarn++
		case StatusFailed:
			rFail++
		case StatusUnconfirmed:
			rUnconf++
		case StatusManualIntervention:
			rManual++
		case StatusSkipped:
			rSkip++
		case StatusCancelled:
			rCancel++
		}
	}

	if rPending > 0 {
		stepByKey := make(map[string]*Step, len(run.Steps))
		for i := range run.Steps {
			stepByKey[run.Steps[i].StepKey] = &run.Steps[i]
		}
		var cancelled []string
		for i := range run.Steps {
			st := &run.Steps[i]
			if st.Status != StatusPending {
				continue
			}
			for _, key := range st.DependsOn {
				dep := stepByKey[key]
				if dep == nil || (dep.Status != StatusFailed && dep.Status != StatusCancelled) {
					continue
				}
				if err := cancelDependentTx(ctx, tx, run.EnvID, st, dep, now, &cancelled); err != nil {
					return err
				}
				rPending--
				rCancel++
				break
			}
		}
		if err := s.notifyTargetsTerminalTx(ctx, tx, runID, cancelled); err != nil {
			return err
		}
		if rPending > 0 {
			considerDue(now)
		}
	}

	if rPending > 0 || rRunning > 0 {
		dueVal := now
		if nextDue != nil {
			dueVal = *nextDue
		}
		_, err = tx.ExecContext(ctx, `UPDATE exec_runs SET status=$2, due=$3, updated_at=$4 WHERE id=$1`, runID, StatusRunning, dueVal, now)
		return err
	}
	if rManual > 0 {
		_, err = tx.ExecContext(ctx, `UPDATE exec_runs SET status=$2, due=$3, updated_at=$4 WHERE id=$1`, runID, StatusManualIntervention, now.Add(time.Hour), now)
		return err
	}
	if rUnconf > 0 {
		dueVal := now.Add(500 * time.Millisecond)
		if nextDue != nil {
			dueVal = *nextDue
		}
		_, err = tx.ExecContext(ctx, `UPDATE exec_runs SET status=$2, due=$3, updated_at=$4 WHERE id=$1`, runID, StatusUnconfirmed, dueVal, now)
		return err
	}

	var finalRunStatus string
	switch {
	case rFail > 0:
		finalRunStatus = StatusFailed
	case rWarn > 0:
		finalRunStatus = StatusSucceededWithWarnings
	case rCancel > 0:
		finalRunStatus = StatusCancelled
	case rSucc == 0 && rSkip == len(run.Steps):
		finalRunStatus = StatusSkipped
	default:
		finalRunStatus = StatusSucceeded
	}
	if _, err := tx.ExecContext(ctx, `UPDATE exec_runs SET status=$2, finished_at=$3, updated_at=$3 WHERE id=$1`, runID, finalRunStatus, now); err != nil {
		return err
	}
	// Release all service-instance target locks atomically on terminal state!
	if err := ReleaseTargetLocksTx(ctx, tx, runID); err != nil {
		return err
	}
	if err := appendEventTx(ctx, tx, runID, run.EnvID, "", "", "run."+finalRunStatus, finalRunStatus, "执行已结束", nil); err != nil {
		return err
	}
	if s.OnRunTerminal != nil {
		run.Status = finalRunStatus
		run.FinishedAt = &now
		if err := s.OnRunTerminal(ctx, tx, run); err != nil {
			return err
		}
	}
	return nil
}

// GetRun loads a complete execution run with steps, targets, and attempts.
func (s *Service) GetRun(ctx context.Context, envID, runID string) (Run, error) {
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return Run{}, err
	}
	defer tx.Rollback()
	return s.GetRunTx(ctx, tx, envID, runID)
}

// GetRunTx loads a complete execution run using an existing transaction so callers
// holding workflow row locks read the fresh committed run state on the same connection.
func (s *Service) GetRunTx(ctx context.Context, tx *sql.Tx, envID, runID string) (Run, error) {
	run, err := s.loadRunTx(ctx, tx, runID, true)
	if err != nil {
		return Run{}, err
	}
	if envID != "" && run.EnvID != envID {
		return Run{}, sql.ErrNoRows
	}
	return run, nil
}

func (s *Service) loadRunTx(ctx context.Context, tx *sql.Tx, runID string, withDetails bool) (Run, error) {
	var run Run
	var policyRaw, inputsRaw, summaryRaw []byte
	var deadline, startedAt, finishedAt sql.NullTime
	err := tx.QueryRowContext(ctx, `SELECT
 id, env_id, kind, name, service_name, source_ref, parent_run_id,
 actor, actor_type, status, policy_json, inputs_json, summary_json,
 error_message, error_count, manual_reason, idempotency_key,
 deadline, created_at, started_at, finished_at, updated_at
FROM exec_runs WHERE id=$1`, runID).Scan(
		&run.ID, &run.EnvID, &run.Kind, &run.Name, &run.ServiceName, &run.SourceRef, &run.ParentRunID,
		&run.Actor, &run.ActorType, &run.Status, &policyRaw, &inputsRaw, &summaryRaw,
		&run.ErrorMessage, &run.ErrorCount, &run.ManualReason, &run.IdempotencyKey,
		&deadline, &run.CreatedAt, &startedAt, &finishedAt, &run.UpdatedAt,
	)
	if err != nil {
		return Run{}, err
	}
	_ = json.Unmarshal(policyRaw, &run.Policy)
	run.Inputs = inputsRaw
	run.Summary = summaryRaw
	if deadline.Valid {
		t := deadline.Time
		run.Deadline = &t
	}
	if startedAt.Valid {
		t := startedAt.Time
		run.StartedAt = &t
	}
	if finishedAt.Valid {
		t := finishedAt.Time
		run.FinishedAt = &t
	}
	if !withDetails {
		return run, nil
	}

	stepRows, err := tx.QueryContext(ctx, `SELECT
 id, run_id, step_key, name, executor_type, position, depends_on, input_json, policy_json,
 status, summary_json, error_message, started_at, finished_at, updated_at
FROM exec_steps WHERE run_id=$1 ORDER BY position ASC, id ASC`, runID)
	if err != nil {
		return Run{}, err
	}
	stepIndex := make(map[string]int)
	for stepRows.Next() {
		var st Step
		var depsRaw, inRaw, polRaw, sumRaw []byte
		var sAt, fAt sql.NullTime
		if err := stepRows.Scan(
			&st.ID, &st.RunID, &st.StepKey, &st.Name, &st.ExecutorType, &st.Position, &depsRaw, &inRaw, &polRaw,
			&st.Status, &sumRaw, &st.ErrorMessage, &sAt, &fAt, &st.UpdatedAt,
		); err != nil {
			stepRows.Close()
			return Run{}, err
		}
		_ = json.Unmarshal(depsRaw, &st.DependsOn)
		st.Input = inRaw
		_ = json.Unmarshal(polRaw, &st.Policy)
		st.Summary = sumRaw
		if sAt.Valid {
			t := sAt.Time
			st.StartedAt = &t
		}
		if fAt.Valid {
			t := fAt.Time
			st.FinishedAt = &t
		}
		stepIndex[st.ID] = len(run.Steps)
		run.Steps = append(run.Steps, st)
	}
	if err := stepRows.Close(); err != nil {
		return Run{}, err
	}
	if err := stepRows.Err(); err != nil {
		return Run{}, err
	}

	tgtRows, err := tx.QueryContext(ctx, `SELECT
 id, run_id, step_id, target_kind, target_key, service_name, batch_index, ordinal,
 status, attempt_count, max_attempts, external_ref, receipt_json, output_json,
 error_message, next_retry_at, deadline, started_at, finished_at, updated_at
FROM exec_targets WHERE run_id=$1 ORDER BY batch_index ASC, ordinal ASC, id ASC`, runID)
	if err != nil {
		return Run{}, err
	}
	targetStepIdx := make(map[string][2]int)
	for tgtRows.Next() {
		var tgt Target
		var recRaw, outRaw []byte
		var nr, dl, sAt, fAt sql.NullTime
		if err := tgtRows.Scan(
			&tgt.ID, &tgt.RunID, &tgt.StepID, &tgt.TargetKind, &tgt.TargetKey, &tgt.ServiceName, &tgt.BatchIndex, &tgt.Ordinal,
			&tgt.Status, &tgt.AttemptCount, &tgt.MaxAttempts, &tgt.ExternalRef, &recRaw, &outRaw,
			&tgt.ErrorMessage, &nr, &dl, &sAt, &fAt, &tgt.UpdatedAt,
		); err != nil {
			tgtRows.Close()
			return Run{}, err
		}
		tgt.Receipt = recRaw
		tgt.Output = outRaw
		if nr.Valid {
			t := nr.Time
			tgt.NextRetryAt = &t
		}
		if dl.Valid {
			t := dl.Time
			tgt.Deadline = &t
		}
		if sAt.Valid {
			t := sAt.Time
			tgt.StartedAt = &t
		}
		if fAt.Valid {
			t := fAt.Time
			tgt.FinishedAt = &t
		}
		if sIdx, ok := stepIndex[tgt.StepID]; ok {
			tIdx := len(run.Steps[sIdx].Targets)
			run.Steps[sIdx].Targets = append(run.Steps[sIdx].Targets, tgt)
			targetStepIdx[tgt.ID] = [2]int{sIdx, tIdx}
		}
	}
	if err := tgtRows.Close(); err != nil {
		return Run{}, err
	}
	if err := tgtRows.Err(); err != nil {
		return Run{}, err
	}

	attRows, err := tx.QueryContext(ctx, `SELECT
 id, run_id, step_id, target_id, attempt_no, idempotency_key, status, external_ref, message, output_json, started_at, finished_at
FROM exec_attempts WHERE run_id=$1 ORDER BY attempt_no ASC`, runID)
	if err != nil {
		return Run{}, err
	}
	for attRows.Next() {
		var att Attempt
		var outRaw []byte
		var fAt sql.NullTime
		if err := attRows.Scan(
			&att.ID, &att.RunID, &att.StepID, &att.TargetID, &att.AttemptNo, &att.IdempotencyKey,
			&att.Status, &att.ExternalRef, &att.Message, &outRaw, &att.StartedAt, &fAt,
		); err != nil {
			attRows.Close()
			return Run{}, err
		}
		att.Output = outRaw
		if fAt.Valid {
			t := fAt.Time
			att.FinishedAt = &t
		}
		if pos, ok := targetStepIdx[att.TargetID]; ok {
			run.Steps[pos[0]].Targets[pos[1]].Attempts = append(run.Steps[pos[0]].Targets[pos[1]].Attempts, att)
		}
	}
	if err := attRows.Close(); err != nil {
		return Run{}, err
	}
	return run, attRows.Err()
}

// ListEventsAfter reads append-only execution events strictly after afterSeq (for SSE & Last-Event-ID resume).
func (s *Service) ListEventsAfter(ctx context.Context, envID, runID string, afterSeq int64, limit int) ([]Event, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT seq, run_id, env_id, step_id, target_id, event_type, status, message, payload_json, created_at
FROM exec_events WHERE run_id=$1 AND env_id=$2 AND seq>$3 ORDER BY seq ASC LIMIT $4`, runID, envID, afterSeq, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Event
	for rows.Next() {
		var e Event
		var raw []byte
		if err := rows.Scan(&e.Seq, &e.RunID, &e.EnvID, &e.StepID, &e.TargetID, &e.EventType, &e.Status, &e.Message, &raw, &e.CreatedAt); err != nil {
			return nil, err
		}
		e.Payload = raw
		out = append(out, e)
	}
	return out, rows.Err()
}

func (s *Service) recordAudit(ctx context.Context, envID, actorID, actorName, actorType, action, runID string, detail map[string]any) {
	if s.DB == nil {
		return
	}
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
	_ = auditpkg.RecordEnv(ctx, s.DB, auditpkg.Event{
		ProjectID:    envID,
		ActorType:    actorType,
		ActorID:      actorID,
		ActorName:    actorName,
		Action:       action,
		ResourceType: "execution",
		ResourceID:   runID,
		Outcome:      "success",
		Detail:       detail,
	})
}
