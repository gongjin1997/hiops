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
	"hiops/internal/flow"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/observe"
	"hiops/internal/ops"
	"hiops/internal/ops/collect"
	"hiops/internal/release"
	"hiops/internal/retention"
	"hiops/internal/scheduler"
	"hiops/internal/software"
	"hiops/internal/store"
)

// environmentList shares one lookup of the environments among the producers
// of all queues.
type environmentList struct {
	db      *sql.DB
	mu      sync.Mutex
	ids     []string
	fetched time.Time
}

// get returns the environments that need background work. Deleted ones
// (P6-15) keep their data but get no more work. The last known list is used
// while the database does not answer.
func (l *environmentList) get(ctx context.Context) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if time.Since(l.fetched) < time.Second {
		return l.ids
	}
	lookup, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	ids, err := environmentIDs(lookup, l.db)
	if err != nil {
		log.Printf("scheduler list environments: %v", err)
		return l.ids
	}
	l.ids, l.fetched = ids, time.Now()
	return ids
}

func environmentIDs(ctx context.Context, q store.Queryer) ([]string, error) {
	return store.Rows(ctx, q, func(row *sql.Rows, id *string) error { return row.Scan(id) },
		`SELECT id FROM env_environments WHERE deleted_at IS NULL ORDER BY id`)
}

// RunSchedulers starts the unified database-backed scheduler (方案 3.8, P4-16)
// coordinating all background workers with lease renewal, per-environment
// concurrency control, and crash recovery.
func (s *Server) RunSchedulers(ctx context.Context) {
	r := s.SchedulerRunner()
	// Idle workers wait for new-work notices instead of querying every poll
	// interval.
	r.EnableNotify(s.options.DSN)
	r.Run(ctx)
}

// SchedulerRunner builds a unified scheduler runner with every platform and
// per-environment background task kind registered.
func (s *Server) SchedulerRunner() *scheduler.Runner {
	r := scheduler.NewRunner(s.DB)
	envs := &environmentList{db: s.DB}
	logReg := func(domain string, err error) {
		if err != nil {
			log.Printf("scheduler register %s: %v", domain, err)
		}
	}

	logReg("ops", ops.RegisterScheduledTasks(r, ops.ScheduledTasksDeps{ListEnvs: envs.get, OpenEnvDB: s.Envs.Open}))
	logReg("observe", observe.RegisterScheduledTasks(r, observe.ScheduledTasksDeps{
		DB: s.DB,
		ExecutePeriodicCheck: func(ctx context.Context, task *scheduler.Task) error {
			return s.ObserveService().ExecutePeriodicCheckTask(ctx, task)
		},
		SweepIncidents: func(ctx context.Context) error {
			return s.ObserveService().SweepIncidents(ctx)
		},
	}))
	logReg("flow", flow.RegisterScheduledTasks(r, flow.ScheduledTasksDeps{
		DB: s.DB,
		ExecuteDueSchedule: func(ctx context.Context, project, id string, at time.Time) error {
			return s.FlowService().ExecuteDueSchedule(ctx, project, id, at)
		},
		AdvanceFlow: func(ctx context.Context, project, id string) error {
			return s.FlowService().AdvanceFlow(ctx, project, id)
		},
	}))
	logReg("release", release.RegisterScheduledTasks(r, release.ScheduledTasksDeps{
		DB: s.DB,
		SweepReleaseProject: func(ctx context.Context, project string) error {
			return s.ReleaseService().SweepReleaseProject(ctx, project)
		},
	}))
	logReg("notification", s.NotificationService().RegisterScheduledTasks(r))
	logReg("retention", retention.RegisterScheduledTasks(r, retention.ScheduledTasksDeps{
		DB: s.DB,
		RunSweep: func(ctx context.Context) error {
			return s.runMaintenanceSweep(ctx, envs.get(ctx))
		},
	}))
	logReg("software", software.RegisterScheduledTasks(r, s.DB))
	logReg("execution", s.Execution.RegisterScheduledTasks(r))
	logReg("delivery", s.Workflows.RegisterScheduledTasks(r))

	return r
}

func (s *Server) runMaintenanceSweep(ctx context.Context, envs []string) error {
	var errs []error
	now := time.Now().UTC()
	// 1. Pre-create upcoming monthly audit partitions (current month + next 3 months >= 2 ahead).
	if err := auditpkg.EnsureUpcomingAuditPartitions(ctx, s.DB, now); err != nil {
		errs = append(errs, fmt.Errorf("审计分区预建: %w", err))
	}
	// 2. Enforce configurable data retention policies across control-plane and all environments (方案 3.6, P4-17).
	if _, err := s.runRetentionPurge(ctx, envs, now, retention.DefaultPurgeBatchSize); err != nil {
		errs = append(errs, fmt.Errorf("数据保留清理: %w", err))
	}
	// 3. Trim old completed scheduler_tasks rows in small batches.
	if _, err := scheduler.CleanupDoneTasks(ctx, s.DB, 7*24*time.Hour, 500); err != nil {
		errs = append(errs, fmt.Errorf("清理已完成调度任务: %w", err))
	}
	// 4. Drop expired request keys; each holds a full response body.
	if _, err := httpx.PurgeExpiredIdempotencyKeys(ctx, s.DB, 500); err != nil {
		errs = append(errs, fmt.Errorf("清理过期的防重复提交记录: %w", err))
	}
	return errors.Join(errs...)
}

// RunRetentionPurgeOnceForTest executes one full control-plane and per-environment data retention
// purge cycle using the active retention policy in system_settings (方案 3.6, P4-17).
func (s *Server) RunRetentionPurgeOnceForTest(ctx context.Context, now time.Time, batchSize int) (retention.PurgeReport, error) {
	envs, err := environmentIDs(ctx, s.DB)
	if err != nil {
		return retention.PurgeReport{}, err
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
		envDB, err := s.Envs.Open(ctx, envID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		recs, envErr := retention.PurgeEnvironment(ctx, s.DB, envDB, envID, policy, now, batchSize)
		report.Records = append(report.Records, recs...)
		if envErr != nil {
			errs = append(errs, envErr)
		}
	}
	return report, errors.Join(errs...)
}

func (s *Server) registerSchedulerRoutes(m *http.ServeMux) {
	httpx.RegisterAPI(m, s.Routes, httpx.RouteSpec{
		Method:  "GET",
		Pattern: "/system/scheduler/status", Summary: "查询调度器运行状态",
		Permission:  perm.PermSystemIntegrationRead,
		Scope:       httpx.ScopePlatform,
		OperationID: "getSystemSchedulerStatus",
		Response:    scheduler.StatusReport{},
	}, s.handleSchedulerStatus)
}

func (s *Server) handleSchedulerStatus(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.IAM.Actor(w, r); !ok {
		return
	}
	report, err := scheduler.QueryStatus(r.Context(), s.DB, s.SchedulerRunner().Kinds())
	if err != nil {
		httpx.InternalError(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, report)
}
