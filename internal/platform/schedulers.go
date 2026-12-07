package platform

import (
	"context"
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
			environmentQueue{time.Second, (*Server).deliverNativeCMDB},
			environmentQueue{time.Second, (*Server).deliverAgentCMDBReport},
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
	workers.Wait()
}
