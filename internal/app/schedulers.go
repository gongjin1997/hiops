package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"hiops/internal/approval"
	auditpkg "hiops/internal/audit"

	"hiops/internal/delivery/engineering"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"

	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/wire"
	"hiops/internal/iam/perm"
	"hiops/internal/node/saltjob"
	"hiops/internal/observe"
	"hiops/internal/retention"
	"hiops/internal/scheduler"
	"hiops/internal/software"
)

const (
	kindEngineeringTemplate = "engineering.template"
	kindDeliveryPackage     = "delivery.package"
	kindDeliveryParamImport = "delivery.param_import"
	kindSaltFileJob         = "salt.file_job"
	kindOpsSaltJob          = "ops.salt_job"
	kindOpsSaltOp           = "ops.salt_op"
	kindSaltOriginalOp      = "salt.original_op"
	kindDeployReconcile     = "deploy.reconcile"
	kindFlowSchedule        = "flow.schedule"
	kindFlowReconcile       = "flow.reconcile"
	kindReleaseSweep        = "release.sweep"
	kindObserveIncidents    = "observe.incidents"
	kindSystemMaintenance   = "system.maintenance"
	kindStageCleanup        = "software.stage_cleanup"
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
	rows, err := s.DB.QueryContext(ctx, "SELECT environment_id FROM env_storages ORDER BY environment_id")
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
	s.SchedulerRunner().Run(ctx)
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

	mustReg := func(reg scheduler.Registration) {
		if err := r.Register(reg); err != nil {
			log.Printf("scheduler register %s: %v", reg.Kind.Name, err)
		}
	}

	// Register per-environment legacy & domain workers via shared directory scanner.
	registerEnvQueue := func(name string, poll, lease time.Duration, hasWork func(*Server, context.Context) bool, run func(*Server, context.Context) (bool, error)) {
		mustReg(scheduler.Registration{
			Kind: scheduler.Kind{
				Name:         name,
				PollInterval: poll,
				Lease:        lease,
				PerEnv:       1,
				Workers:      2,
			},
			Produce: func(ctx context.Context, db *sql.DB) error {
				for _, envID := range dir.list(ctx) {
					target, err := s.targetEnvironment(ctx, envID)
					if err != nil {
						continue
					}
					if hasWork != nil && !hasWork(target, ctx) {
						continue
					}
					if _, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{
						Kind:      name,
						Env:       envID,
						DedupeKey: "poll:" + envID,
					}); err != nil {
						return err
					}
				}
				return nil
			},
			Handle: func(ctx context.Context, task *scheduler.Task) error {
				target, err := s.targetEnvironment(ctx, task.Env)
				if err != nil {
					return err
				}
				const maxBurst = 16
				more := false
				for i := 0; i < maxBurst; i++ {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					did, err := run(target, ctx)
					if err != nil {
						return err
					}
					if !did {
						more = false
						break
					}
					more = true
				}
				if err := task.CompleteDB(ctx, s.DB); err != nil {
					return err
				}
				if more {
					_, _, _ = scheduler.Enqueue(ctx, s.DB, scheduler.EnqueueInput{
						Kind:      name,
						Env:       task.Env,
						DedupeKey: "poll:" + task.Env,
					})
				}
				return nil
			},
		})
	}

	registerEnvQueue(engineering.KindEngineeringRun, time.Second, 60*time.Second, hasPendingEngineeringWork, (*Server).ProcessEngineering)
	registerEnvQueue(kindEngineeringTemplate, time.Second, 60*time.Second, hasPendingTemplateWork, (*Server).ProcessEngineeringTemplates)
	registerEnvQueue(kindDeliveryPackage, time.Second, 120*time.Second, hasPendingPackageWork, (*Server).processPackageWork)
	registerEnvQueue(kindDeliveryParamImport, time.Second, 60*time.Second, hasPendingParamImportWork, (*Server).ProcessParameterImports)
	registerEnvQueue(kindSaltFileJob, time.Second, 60*time.Second, hasPendingSaltFileWork, (*Server).processSaltFileJob)
	registerEnvQueue(kindOpsSaltJob, time.Second, 60*time.Second, hasPendingOpsSaltJobWork, (*Server).processFoundationSaltJob)
	registerEnvQueue(kindOpsSaltOp, time.Second, 60*time.Second, hasPendingOpsSaltOpWork, (*Server).ProcessFoundationSaltOp)
	registerEnvQueue(kindSaltOriginalOp, time.Second, 60*time.Second, hasPendingOriginalSaltOpWork, (*Server).processOriginalSaltOp)
	registerEnvQueue(kindDeployReconcile, 2*time.Second, 60*time.Second, hasPendingDeployReconcileWork, func(env *Server, ctx context.Context) (bool, error) {
		return false, env.ReconcileLegacyAppDeploy(ctx)
	})

	// New P4-16 worker 1: delivery engineering check runner (independent of engineering.run queue).
	mustReg(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:               engineering.KindEngineeringCheck,
			PollInterval:       500 * time.Millisecond,
			Lease:              60 * time.Second,
			PerEnv:             8,
			Workers:            4,
			DefaultMaxAttempts: 5,
		},
		Handle: func(ctx context.Context, task *scheduler.Task) error {
			target, err := s.targetEnvironment(ctx, task.Env)
			if err != nil {
				return err
			}
			return target.EngineeringService().RunEngineeringCheckTask(ctx, task)
		},
	})

	// Cross-master Salt remote copy worker (replaces raw background goroutine, 问题 20).
	mustReg(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:               saltjob.KindSaltRemoteCopy,
			PollInterval:       500 * time.Millisecond,
			Lease:              120 * time.Second,
			PerEnv:             4,
			Workers:            2,
			DefaultMaxAttempts: 5,
		},
		Handle: func(ctx context.Context, task *scheduler.Task) error {
			target, err := s.targetEnvironment(ctx, task.Env)
			if err != nil {
				return err
			}
			return target.NodeService().RunSaltRemoteCopyTask(ctx, task)
		},
	})

	// New P4-16 worker 2: periodic service check runner (metrics + consecutive-failure incidents).
	mustReg(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:               observe.KindPeriodicCheck,
			PollInterval:       5 * time.Second,
			Lease:              120 * time.Second,
			PerEnv:             4,
			Workers:            4,
			DefaultMaxAttempts: 5,
		},
		Produce: observe.ProduceDuePeriodicChecks,
		Handle: func(ctx context.Context, task *scheduler.Task) error {
			target, err := s.targetEnvironment(ctx, task.Env)
			if err != nil {
				return err
			}
			return target.ObserveService().ExecutePeriodicCheckTask(ctx, task)
		},
	})

	// Scheduled workflow triggers.
	type schedulePayload struct {
		ScheduleID string `json:"scheduleId"`
	}
	mustReg(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:               kindFlowSchedule,
			PollInterval:       time.Second,
			Lease:              30 * time.Second,
			PerEnv:             1,
			Workers:            2,
			DefaultMaxAttempts: 5,
		},
		Produce: func(ctx context.Context, db *sql.DB) error {
			rows, err := db.QueryContext(ctx, `SELECT project_id, id FROM flow_schedules
WHERE state='active' AND next_run_at <= clock_timestamp()
ORDER BY next_run_at ASC, project_id ASC, id ASC LIMIT 200`)
			if err != nil {
				return err
			}
			var due [][2]string
			for rows.Next() {
				var pair [2]string
				if err := rows.Scan(&pair[0], &pair[1]); err != nil {
					rows.Close()
					return err
				}
				due = append(due, pair)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
			for _, pair := range due {
				if _, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{
					Kind:      kindFlowSchedule,
					Env:       pair[0],
					DedupeKey: "sched:" + pair[1],
					Payload:   schedulePayload{ScheduleID: pair[1]},
				}); err != nil {
					return err
				}
			}
			return nil
		},
		Handle: func(ctx context.Context, task *scheduler.Task) error {
			var p schedulePayload
			if err := json.Unmarshal(task.Payload, &p); err != nil || p.ScheduleID == "" {
				return task.Fail(ctx, s.DB, errors.New("定时触发任务缺少计划编号"))
			}
			if err := s.FlowService().ExecuteDueSchedule(ctx, task.Env, p.ScheduleID, time.Time{}); err != nil {
				return err
			}
			return task.CompleteDB(ctx, s.DB)
		},
	})

	// Workflow reconciliation.
	type flowRunPayload struct {
		RunID string `json:"runId"`
	}
	mustReg(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:         kindFlowReconcile,
			PollInterval: time.Second,
			Lease:        30 * time.Second,
			PerEnv:       2,
			Workers:      2,
		},
		Produce: func(ctx context.Context, db *sql.DB) error {
			rows, err := db.QueryContext(ctx, `SELECT project_id, id FROM flow_runs
WHERE state IN ('running', 'cancelling') ORDER BY project_id, id LIMIT 200`)
			if err != nil {
				return err
			}
			var active [][2]string
			for rows.Next() {
				var pair [2]string
				if err := rows.Scan(&pair[0], &pair[1]); err != nil {
					rows.Close()
					return err
				}
				active = append(active, pair)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
			for _, pair := range active {
				if _, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{
					Kind:      kindFlowReconcile,
					Env:       pair[0],
					DedupeKey: "flow:" + pair[1],
					Payload:   flowRunPayload{RunID: pair[1]},
				}); err != nil {
					return err
				}
			}
			return nil
		},
		Handle: func(ctx context.Context, task *scheduler.Task) error {
			var p flowRunPayload
			if err := json.Unmarshal(task.Payload, &p); err != nil || p.RunID == "" {
				return task.Fail(ctx, s.DB, errors.New("编排推进任务缺少运行编号"))
			}
			if err := s.FlowService().AdvanceFlow(ctx, task.Env, p.RunID); err != nil {
				return err
			}
			return task.CompleteDB(ctx, s.DB)
		},
	})

	// Release lease sweep.
	mustReg(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:         kindReleaseSweep,
			PollInterval: 5 * time.Second,
			Lease:        30 * time.Second,
			PerEnv:       1,
			Workers:      2,
		},
		Produce: func(ctx context.Context, db *sql.DB) error {
			rows, err := db.QueryContext(ctx, `SELECT DISTINCT r.project_id
FROM release_tasks t
JOIN release_records r ON r.id=t.release_id
JOIN node_agents n ON n.id=t.node_id
WHERE (t.status='running' AND t.lease_until <= clock_timestamp())
   OR (t.status='queued' AND ((NOT t.result_uncertain AND t.expires_at <= clock_timestamp()) OR n.environment <> r.environment))
ORDER BY r.project_id LIMIT 100`)
			if err != nil {
				return err
			}
			var projects []string
			for rows.Next() {
				var p string
				if err := rows.Scan(&p); err != nil {
					rows.Close()
					return err
				}
				projects = append(projects, p)
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
			for _, p := range projects {
				if _, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{
					Kind:      kindReleaseSweep,
					Env:       p,
					DedupeKey: "release-sweep:" + p,
				}); err != nil {
					return err
				}
			}
			return nil
		},
		Handle: func(ctx context.Context, task *scheduler.Task) error {
			if err := s.ReleaseService().SweepReleaseProject(ctx, task.Env); err != nil {
				return err
			}
			return task.CompleteDB(ctx, s.DB)
		},
	})

	// Observation & incident sweep.
	mustReg(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:         kindObserveIncidents,
			PollInterval: 45 * time.Second,
			Lease:        60 * time.Second,
			PerEnv:       1,
			Workers:      1,
		},
		Produce: func(ctx context.Context, db *sql.DB) error {
			_, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{
				Kind:      kindObserveIncidents,
				Env:       scheduler.PlatformEnv,
				DedupeKey: "incidents-sweep",
			})
			return err
		},
		Handle: func(ctx context.Context, task *scheduler.Task) error {
			if err := s.ObserveService().SweepIncidents(ctx); err != nil {
				return err
			}
			return task.CompleteDB(ctx, s.DB)
		},
	})

	// Approval webhook deliveries (external requests with StartExternal + Reconcile).
	mustReg(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:               approval.KindApprovalWebhook,
			PollInterval:       time.Second,
			Lease:              30 * time.Second,
			PerEnv:             4,
			Workers:            4,
			DefaultMaxAttempts: 5,
		},
		Produce: approval.ProducePendingWebhookDeliveries,
		Handle: func(ctx context.Context, task *scheduler.Task) error {
			return s.ApprovalService().DeliverWebhookTask(ctx, task)
		},
	})

	// New P4-16 worker 3: unified maintenance worker (audit monthly partition pre-creation,
	// legacy maintenance windows & expired audit purge, and completed scheduler task trimming).
	mustReg(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:         kindSystemMaintenance,
			PollInterval: time.Minute,
			Lease:        120 * time.Second,
			PerEnv:       1,
			Workers:      1,
		},
		Produce: func(ctx context.Context, db *sql.DB) error {
			_, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{
				Kind:      kindSystemMaintenance,
				Env:       scheduler.PlatformEnv,
				DedupeKey: "maintenance-tick",
			})
			return err
		},
		Handle: func(ctx context.Context, task *scheduler.Task) error {
			if err := s.runMaintenanceSweep(ctx, dir); err != nil {
				return err
			}
			return task.CompleteDB(ctx, s.DB)
		},
	})

	// Download staging directory cleanup (host-scoped).
	hostName, _ := os.Hostname()
	if strings.TrimSpace(hostName) == "" {
		hostName = "local"
	}
	hostEnv := "host:" + hostName
	mustReg(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:         kindStageCleanup,
			PollInterval: 15 * time.Minute,
			Lease:        60 * time.Second,
			PerEnv:       1,
			Workers:      1,
		},
		Produce: func(ctx context.Context, db *sql.DB) error {
			_, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{
				Kind:      kindStageCleanup,
				Env:       hostEnv,
				DedupeKey: "stage-cleanup:" + hostEnv,
			})
			return err
		},
		Handle: func(ctx context.Context, task *scheduler.Task) error {
			if task.Env != hostEnv {
				// Leave other host's local staging task for that host or complete cleanly.
				return task.CompleteDB(ctx, s.DB)
			}
			if _, err := software.SweepStageDir(ctx, software.StagingDirectory(), time.Now().Add(-software.Retention)); err != nil {
				return err
			}
			return task.CompleteDB(ctx, s.DB)
		},
	})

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
		_ = r.Register(scheduler.Registration{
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
				if more && runErr == nil && ctx.Err() == nil {
					_, _, _ = scheduler.Enqueue(ctx, s.DB, scheduler.EnqueueInput{
						Kind:      kindName,
						Env:       task.Env,
						DedupeKey: "tick:" + task.Env,
					})
				}
				return nil
			},
		})
	}
	r.Run(ctx)
}

func (s *Server) registerSchedulerRoutes(m *http.ServeMux) {
	s.registerDeclared(m, httpx.RouteSpec{
		Method:     "GET",
		Pattern:    "/system/scheduler/status",
		Permission: perm.PermSystemIntegrationRead,
		Scope:      httpx.ScopePlatform,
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

// Lightweight pending-work checks prevent idle per-environment queues from churning scheduler_tasks.
func queryExists(ctx context.Context, db *sql.DB, q string, args ...any) bool {
	var ok bool
	return db.QueryRowContext(ctx, "SELECT EXISTS("+q+")", args...).Scan(&ok) == nil && ok
}

func hasPendingEngineeringWork(env *Server, ctx context.Context) bool {
	return queryExists(ctx, env.DB, `SELECT 1 FROM delivery_engineering_items i
JOIN delivery_engineering_runs r ON r.id=i.run_id
WHERE r.ended IS NULL AND i.state IN ('waiting','dispatch','watch','unconfirmed') AND i.due <= clock_timestamp()`) ||
		queryExists(ctx, env.DB, `SELECT 1 FROM delivery_engineering_schedules`)
}

func hasPendingTemplateWork(env *Server, ctx context.Context) bool {
	return queryExists(ctx, env.DB, `SELECT 1 FROM delivery_template_works
WHERE state IN ('queued','snapshot_queued','running','snapshot_running')`)
}

func hasPendingPackageWork(env *Server, ctx context.Context) bool {
	return queryExists(ctx, env.DB, `SELECT 1 FROM delivery_package_works`)
}

func hasPendingParamImportWork(env *Server, ctx context.Context) bool {
	return queryExists(ctx, env.DB, `SELECT 1 FROM delivery_parameter_import_works
WHERE is_head AND (lease IS NULL OR expires <= clock_timestamp())`)
}

func hasPendingSaltFileWork(env *Server, ctx context.Context) bool {
	return queryExists(ctx, env.DB, `SELECT 1 FROM node_salt_file_targets
WHERE state IN ('ready','submitting','accepted','checking') AND next_attempt <= clock_timestamp()`)
}

func hasPendingOpsSaltJobWork(env *Server, ctx context.Context) bool {
	return queryExists(ctx, env.DB, `SELECT 1 FROM node_basic_salt_targets WHERE phase <> 'finished'`)
}

func hasPendingOpsSaltOpWork(env *Server, ctx context.Context) bool {
	return queryExists(ctx, env.DB, `SELECT 1 FROM node_basic_salt_ops WHERE phase <> 'finished'`)
}

func hasPendingOriginalSaltOpWork(env *Server, ctx context.Context) bool {
	return queryExists(ctx, env.DB, `SELECT 1 FROM node_salt_op_targets
WHERE state IN ('ready','submitting','accepted') AND next_attempt <= clock_timestamp()`)
}

func hasPendingDeployReconcileWork(env *Server, ctx context.Context) bool {
	return queryExists(ctx, env.DB, `SELECT 1 WHERE
 EXISTS(SELECT 1 FROM deploy_stacks WHERE family=$1 AND coalesce(payload->>'manualIntervention','')<>'true' AND lower(coalesce(payload->>'status', payload->>'state', '')) IN ('create','running','stop','dispatching','unconfirmed'))
 OR EXISTS(SELECT 1 FROM deploy_run_group_stacks WHERE coalesce(payload->>'manualIntervention','')<>'true' AND lower(coalesce(payload->>'status', payload->>'state', '')) IN ('create','running','stop','dispatching','unconfirmed'))
 OR EXISTS(SELECT 1 FROM deploy_stack_logs WHERE family=$2 AND coalesce(payload->>'manualIntervention','')<>'true' AND lower(coalesce(payload->>'status', payload->>'state', '')) IN ('create','running','stop','dispatching','unconfirmed'))
 OR EXISTS(SELECT 1 FROM deploy_stack_config_works WHERE lower(coalesce(payload->>'status', payload->>'state', '')) IN ('create','running','stop','dispatching','unconfirmed'))`,
		contract.ModelJobFamily, contract.StackLogFamily)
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
	return s.IAMService().AuthorizeDeploymentAction(ctx, tx, actor, parameter.ServiceParameterImportPath, stable)
}
