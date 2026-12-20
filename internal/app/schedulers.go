package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/delivery/engineering"
	"hiops/internal/delivery/kitting"
	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/wire"
	"hiops/internal/deploy/group"
	"hiops/internal/flow"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/node/saltjob"
	"hiops/internal/observe"
	"hiops/internal/ops"
	"hiops/internal/ops/collect"
	"hiops/internal/release"
	"hiops/internal/retention"
	"hiops/internal/scheduler"
	"hiops/internal/software"
)

type EnvironmentQueue struct {
	interval time.Duration
	run      func(*Server, context.Context) (bool, error)
}

func NewEnvironmentQueue(interval time.Duration, run func(*Server, context.Context) (bool, error)) EnvironmentQueue {
	return EnvironmentQueue{interval: interval, run: run}
}

// envDirectoryCache shares one periodic lookup of initialized environment IDs
// across all per-environment task producers so N queues perform 1 catalog read.
type envDirectoryCache struct {
	srv      *Server
	interval time.Duration

	mu      sync.Mutex
	ids     []string
	fetched time.Time
}

func newEnvDirectoryCache(srv *Server, interval time.Duration) *envDirectoryCache {
	if interval <= 0 {
		interval = time.Second
	}
	return &envDirectoryCache{
		srv:      srv,
		interval: interval,
		ids:      []string{srv.LegacyProject()},
	}
}

func (c *envDirectoryCache) list(ctx context.Context) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if !c.fetched.IsZero() && now.Sub(c.fetched) < c.interval {
		return c.ids
	}
	if c.srv.options.EnvironmentDSN == "" {
		c.ids = []string{c.srv.LegacyProject()}
		c.fetched = now
		return c.ids
	}
	timeout := c.interval
	if timeout < time.Second {
		timeout = time.Second
	}
	if timeout > 5*time.Second {
		timeout = 5 * time.Second
	}
	lookup, cancel := context.WithTimeout(ctx, timeout)
	found, err := c.srv.initializedEnvironmentIDs(lookup)
	cancel()
	if err == nil && len(found) > 0 {
		c.ids = found
		c.fetched = now
	}
	return c.ids
}

func (s *Server) initializedEnvironmentIDs(ctx context.Context) ([]string, error) {
	// Deleted environments (P6-15) get no more background work; their data stays as it is.
	rows, err := s.DB.QueryContext(ctx, `SELECT s.environment_id FROM env_storages s
 JOIN env_environments e ON e.id=s.environment_id AND e.deleted_at IS NULL ORDER BY s.environment_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []string{s.LegacyProject()}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if id != ids[0] {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

func (s *Server) targetEnvironment(ctx context.Context, envID string) (*Server, error) {
	if envID == "" || envID == scheduler.PlatformEnv {
		return s, nil
	}
	if envID == s.LegacyProject() && s.options.EnvironmentDSN == "" {
		return s, nil
	}
	scope, err := s.legacyEnvironment(ctx, envID)
	if err != nil {
		return nil, err
	}
	return scope.server, nil
}

// RunSchedulers starts the unified database-backed scheduler (方案 3.8, P4-16)
// coordinating all background workers with lease renewal, per-environment
// concurrency control, and crash recovery.
func (s *Server) RunSchedulers(ctx context.Context) {
	r := s.SchedulerRunner()
	if s.options.EnvironmentDSN != "" {
		// The control database's DSN: idle workers wait for new-work notices
		// instead of querying every poll interval.
		r.EnableNotify(s.options.EnvironmentDSN)
	}
	r.Run(ctx)
}

// SchedulerRunner builds a unified scheduler runner with every platform and
// per-environment background task kind registered.
func (s *Server) SchedulerRunner() *scheduler.Runner {
	return s.SchedulerRunnerWithOwner("")
}

// SchedulerRunnerWithOwner builds a unified scheduler runner with an explicit
// lease owner identifier (useful for multi-worker integration tests).
func (s *Server) SchedulerRunnerWithOwner(owner string) *scheduler.Runner {
	r := scheduler.NewRunner(s.DB, owner)
	dir := newEnvDirectoryCache(s, time.Second)
	openEnvDB := func(ctx context.Context, envID string) (*sql.DB, error) {
		target, err := s.targetEnvironment(ctx, envID)
		if err != nil {
			return nil, err
		}
		return target.DB, nil
	}
	runOnEnv := func(fn func(*Server, context.Context) (bool, error)) func(context.Context, string) (bool, error) {
		return func(ctx context.Context, envID string) (bool, error) {
			target, err := s.targetEnvironment(ctx, envID)
			if err != nil {
				return false, err
			}
			return fn(target, ctx)
		}
	}
	logReg := func(domain string, err error) {
		if err != nil {
			log.Printf("scheduler register %s: %v", domain, err)
		}
	}

	logReg("engineering", engineering.RegisterScheduledTasks(r, engineering.ScheduledTasksDeps{
		ListEnvs:       dir.list,
		OpenEnvDB:      openEnvDB,
		RunEngineering: runOnEnv((*Server).ProcessEngineering),
		RunTemplates:   runOnEnv((*Server).ProcessEngineeringTemplates),
		RunCheckTask: func(ctx context.Context, task *scheduler.Task) error {
			target, err := s.targetEnvironment(ctx, task.Env)
			if err != nil {
				return err
			}
			return target.EngineeringService().RunEngineeringCheckTask(ctx, task)
		},
	}))
	logReg("kitting", kitting.RegisterScheduledTasks(r, kitting.ScheduledTasksDeps{
		ListEnvs:   dir.list,
		OpenEnvDB:  openEnvDB,
		RunPackage: runOnEnv((*Server).processPackageWork),
	}))
	logReg("parameter", parameter.RegisterScheduledTasks(r, parameter.ScheduledTasksDeps{
		ListEnvs:       dir.list,
		OpenEnvDB:      openEnvDB,
		RunParamImport: runOnEnv((*Server).ProcessParameterImports),
	}))
	logReg("saltjob", saltjob.RegisterScheduledTasks(r, saltjob.ScheduledTasksDeps{
		ListEnvs:      dir.list,
		OpenEnvDB:     openEnvDB,
		RunFileJob:    runOnEnv((*Server).processSaltFileJob),
		RunOriginalOp: runOnEnv((*Server).processOriginalSaltOp),
		RunRemoteCopy: func(ctx context.Context, task *scheduler.Task) error {
			target, err := s.targetEnvironment(ctx, task.Env)
			if err != nil {
				return err
			}
			return target.NodeService().RunSaltRemoteCopyTask(ctx, task)
		},
	}))
	logReg("ops", ops.RegisterScheduledTasks(r, ops.ScheduledTasksDeps{
		ListEnvs:   dir.list,
		OpenEnvDB:  openEnvDB,
		RunSaltJob: runOnEnv((*Server).processFoundationSaltJob),
		RunSaltOp:  runOnEnv((*Server).ProcessFoundationSaltOp),
	}))
	logReg("deploy", group.RegisterScheduledTasks(r, group.ScheduledTasksDeps{
		ListEnvs:  dir.list,
		OpenEnvDB: openEnvDB,
		RunReconcile: func(ctx context.Context, envID string) (bool, error) {
			target, err := s.targetEnvironment(ctx, envID)
			if err != nil {
				return false, err
			}
			return false, target.ReconcileLegacyAppDeploy(ctx)
		},
	}))
	logReg("observe", observe.RegisterScheduledTasks(r, observe.ScheduledTasksDeps{
		ControlDB: s.DB,
		ExecutePeriodicCheck: func(ctx context.Context, task *scheduler.Task) error {
			target, err := s.targetEnvironment(ctx, task.Env)
			if err != nil {
				return err
			}
			return target.ObserveService().ExecutePeriodicCheckTask(ctx, task)
		},
		SweepIncidents: func(ctx context.Context) error {
			return s.ObserveService().SweepIncidents(ctx)
		},
	}))
	logReg("flow", flow.RegisterScheduledTasks(r, flow.ScheduledTasksDeps{
		ControlDB: s.DB,
		ExecuteDueSchedule: func(ctx context.Context, project, id string, at time.Time) error {
			return s.FlowService().ExecuteDueSchedule(ctx, project, id, at)
		},
		AdvanceFlow: func(ctx context.Context, project, id string) error {
			return s.FlowService().AdvanceFlow(ctx, project, id)
		},
	}))
	logReg("release", release.RegisterScheduledTasks(r, release.ScheduledTasksDeps{
		ControlDB: s.DB,
		SweepReleaseProject: func(ctx context.Context, project string) error {
			return s.ReleaseService().SweepReleaseProject(ctx, project)
		},
	}))
	logReg("notification", s.NotificationService().RegisterScheduledTasks(r))
	logReg("retention", retention.RegisterScheduledTasks(r, retention.ScheduledTasksDeps{
		ControlDB: s.DB,
		RunSweep: func(ctx context.Context) error {
			return s.runMaintenanceSweep(ctx, dir)
		},
	}))
	logReg("software", software.RegisterScheduledTasks(r, s.DB))
	logReg("execution", s.ExecutionService().RegisterScheduledTasks(r))
	logReg("delivery", s.WorkflowService().RegisterScheduledTasks(r))

	return r
}

func (s *Server) runMaintenanceSweep(ctx context.Context, dir *envDirectoryCache) error {
	var errs []error
	now := time.Now().UTC()
	// 1. Pre-create upcoming monthly audit partitions (current month + next 3 months >= 2 ahead).
	if err := auditpkg.EnsureUpcomingAuditPartitions(ctx, s.DB, now); err != nil {
		errs = append(errs, fmt.Errorf("审计分区预建: %w", err))
	}
	// 2. Run per-environment maintenance windows (operation-log & parameter archives).
	var envs []string
	if dir != nil {
		envs = dir.list(ctx)
	} else {
		envs = []string{s.LegacyProject()}
	}
	for _, envID := range envs {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		target, err := s.targetEnvironment(ctx, envID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if _, err := target.EnvironmentService().ProcessLegacyMaintenance(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	// 3. Enforce configurable data retention policies across control-plane and all environments (方案 3.6, P4-17).
	if _, err := s.runRetentionPurge(ctx, envs, now, retention.DefaultPurgeBatchSize); err != nil {
		errs = append(errs, fmt.Errorf("数据保留清理: %w", err))
	}
	// 4. Trim old completed scheduler_tasks rows in small batches.
	if _, err := scheduler.CleanupDoneTasks(ctx, s.DB, 7*24*time.Hour, 500); err != nil {
		errs = append(errs, fmt.Errorf("清理已完成调度任务: %w", err))
	}
	return errors.Join(errs...)
}

// RunRetentionPurgeOnce executes one full control-plane and per-environment data retention
// purge cycle using the active retention policy in system_settings (方案 3.6, P4-17).
func (s *Server) RunRetentionPurgeOnce(ctx context.Context, now time.Time, batchSize int) (retention.PurgeReport, error) {
	envs, err := s.initializedEnvironmentIDs(ctx)
	if err != nil {
		envs = []string{s.LegacyProject()}
	}
	return s.runRetentionPurge(ctx, envs, now, batchSize)
}

func (s *Server) runRetentionPurge(ctx context.Context, envs []string, now time.Time, batchSize int) (retention.PurgeReport, error) {
	policy, err := retention.LoadPolicy(ctx, s.DB)
	if err != nil {
		return retention.PurgeReport{}, err
	}
	report, pErr := retention.PurgePlatform(ctx, s.DB, policy, now, batchSize)
	var errs []error
	if pErr != nil {
		errs = append(errs, pErr)
	}
	if err := collect.PurgeExpired(ctx, s.DB, s.options.Delivery.CredentialKey, now, batchSize); err != nil {
		errs = append(errs, err)
	}
	for _, envID := range envs {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		target, err := s.targetEnvironment(ctx, envID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		recs, envErr := retention.PurgeEnvironment(ctx, s.DB, target.DB, envID, policy, now, batchSize)
		report.Records = append(report.Records, recs...)
		if envErr != nil {
			errs = append(errs, envErr)
		}
	}
	return report, errors.Join(errs...)
}

// RunEnvironmentQueues executes custom environment queues on the unified scheduler
// using one shared environment directory cache.
func (s *Server) RunEnvironmentQueues(ctx context.Context, queues ...EnvironmentQueue) {
	if len(queues) == 0 {
		return
	}
	minInterval := queues[0].interval
	for _, q := range queues[1:] {
		if q.interval > 0 && q.interval < minInterval {
			minInterval = q.interval
		}
	}
	if minInterval <= 0 {
		minInterval = time.Second
	}
	dir := newEnvDirectoryCache(s, minInterval)
	r := scheduler.NewRunner(s.DB, "")
	for idx, q := range queues {
		q := q
		kindName := fmt.Sprintf("env.queue.%d", idx)
		poll := q.interval
		if poll <= 0 {
			poll = time.Second
		}
		if err := r.Register(scheduler.Registration{
			Kind: scheduler.Kind{
				Name:         kindName,
				PollInterval: poll,
				Lease:        30 * time.Second,
				PerEnv:       1,
				Workers:      4,
			},
			Produce: func(ctx context.Context, db *sql.DB) error {
				for _, envID := range dir.list(ctx) {
					if _, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{
						Kind:      kindName,
						Env:       envID,
						DedupeKey: "tick:" + envID,
					}); err != nil {
						return err
					}
				}
				return nil
			},
			Handle: func(ctx context.Context, task *scheduler.Task) error {
				target, err := s.targetEnvironment(ctx, task.Env)
				if err != nil {
					return task.CompleteDB(ctx, s.DB)
				}
				more, runErr := q.run(target, ctx)
				if err := task.CompleteDB(ctx, s.DB); err != nil {
					return err
				}
				scheduler.PruneOlderDonePolls(ctx, s.DB, task)
				if more && runErr == nil && ctx.Err() == nil {
					if _, _, err := scheduler.Enqueue(ctx, s.DB, scheduler.EnqueueInput{
						Kind:      kindName,
						Env:       task.Env,
						DedupeKey: "tick:" + task.Env,
					}); err != nil {
						log.Printf("scheduler %s env=%s re-enqueue: %v", kindName, task.Env, err)
					}
				}
				return nil
			},
		}); err != nil {
			log.Printf("scheduler register %s: %v", kindName, err)
		}
	}
	r.Run(ctx)
}

func (s *Server) registerSchedulerRoutes(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{
		Method:  "GET",
		Pattern: "/system/scheduler/status", Summary: "查询调度器运行状态",
		Permission:  perm.PermSystemIntegrationRead,
		Scope:       httpx.ScopePlatform,
		OperationID: "getSystemSchedulerStatus",
		Response:    scheduler.StatusReport{},
	}, s.handleSchedulerStatus)
}

func (s *Server) handleSchedulerStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAMService().Actor(w, r); !ok {
		return
	}
	report, err := scheduler.QueryStatus(r.Context(), s.DB, s.SchedulerRunner().Kinds())
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, report)
}

func (s *Server) ProcessParameterImports(ctx context.Context) (bool, error) {
	target, err := s.installedServer(ctx)
	if err != nil {
		return false, err
	}
	if target != s {
		return target.ProcessParameterImports(ctx)
	}
	opts := s.options.Delivery
	opts.ParameterImport = s.parameterImportScope()
	return parameter.ProcessParameterImport(ctx, s.DB, opts)
}

func (s *Server) parameterImportScope() wire.ParameterImportScope {
	return wire.ParameterImportScope{
		Environment: s.LegacyProject(), Application: s.LegacyAppID(), Authorize: s.authorizeParameterImport,
	}
}

func (s *Server) authorizeParameterImport(ctx context.Context, tx *sql.Tx, actor string, stable bool) (bool, error) {
	return s.authorizeDeploymentAction(ctx, tx, actor, parameter.ServiceParameterImportPath, stable)
}
