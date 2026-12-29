package retention

import (
	"context"
	"time"

	"hiops/internal/scheduler"
)

// KindSystemMaintenance is the unified scheduler kind for platform maintenance and retention sweeps.
const KindSystemMaintenance = "system.maintenance"

// RegisterScheduledTasks 定期清理超过保留期限的数据。
func RegisterScheduledTasks(r *scheduler.Runner, run func(context.Context) error) error {
	return r.RegisterSweep(scheduler.Sweep{
		Name: KindSystemMaintenance, DedupeKey: "maintenance-tick",
		PollInterval: time.Minute, Lease: 2 * time.Minute, Run: run,
	})
}
