package app

import (
	"context"
	auditpkg "hiops/internal/audit"
	"log"
	"sync"
	"time"
)

// RunSchedulers binds the native and compatibility workers to the lifetime of
// one service. Each environment queue retains its own cadence and concurrency.
func (s *Server) RunSchedulers(ctx context.Context) {
	var workers sync.WaitGroup
	workers.Go(func() {
		s.runEnvironmentQueues(ctx,
			environmentQueue{time.Minute, (*Server).processLegacyMaintenance},
			environmentQueue{time.Second, (*Server).processEngineering},
			environmentQueue{time.Second, (*Server).processEngineeringTemplates},
			environmentQueue{time.Second, (*Server).processPackageWork},
			environmentQueue{time.Second, (*Server).processSaltFileJob},
			environmentQueue{time.Second, (*Server).processFoundationSaltJob},
			environmentQueue{time.Second, (*Server).processFoundationSaltOp},
			environmentQueue{time.Second, (*Server).processOriginalSaltOp},
			environmentQueue{time.Second, (*Server).processParameterImports},
			environmentQueue{time.Second, func(env *Server, ctx context.Context) (bool, error) {
				return false, env.ReconcileLegacyAppDeploy(ctx)
			}},
		)
	})
	for _, run := range []func(context.Context){s.RunSchedules, s.RunObservations, s.RunWorker} {
		workers.Go(func() { run(ctx) })
	}
	workers.Go(func() { s.runWorkflowReconciliation(ctx) })
	workers.Go(func() { s.approvalService().RunWebhookDeliveries(ctx) })
	workers.Go(func() { s.runAuditPartitionMaintenance(ctx) })
	workers.Wait()
}

// runAuditPartitionMaintenance independently pre-creates monthly audit partitions
// (current month + next 3 months) on a periodic schedule decoupled from retention purging.
func (s *Server) runAuditPartitionMaintenance(ctx context.Context) {
	ensure := func() {
		if err := auditpkg.EnsureUpcomingAuditPartitions(ctx, s.DB, time.Now().UTC()); err != nil && ctx.Err() == nil {
			log.Printf("audit partition pre-creation failed: %v", err)
		}
	}
	ensure()
	ticker := time.NewTicker(6 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ensure()
		}
	}
}
