package observe

import (
	"errors"
	"time"

	"hiops/internal/scheduler"
)

// KindObserveIncidents is the unified scheduler kind for periodic incident sweeps.
const KindObserveIncidents = "observe.incidents"

// RegisterScheduledTasks 注册周期检查和告警清理。
func (s *Service) RegisterScheduledTasks(r *scheduler.Runner) error {
	err1 := r.Register(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:         KindPeriodicCheck,
			PollInterval: 5 * time.Second,
			Lease:        120 * time.Second,
			PerEnv:       4,
			Workers:      4,
			MaxAttempts:  5,
		},
		Produce: ProduceDuePeriodicChecks,
		Handle:  s.ExecutePeriodicCheckTask,
	})
	err2 := r.RegisterSweep(scheduler.Sweep{
		Name: KindObserveIncidents, DedupeKey: "incidents-sweep",
		PollInterval: 45 * time.Second, Lease: time.Minute, Run: s.SweepIncidents,
	})
	return errors.Join(err1, err2)
}
