package software

import (
	"context"
	"os"
	"strings"
	"time"

	"hiops/internal/scheduler"
)

// KindStageCleanup is the unified scheduler kind for host-scoped download staging cleanup.
const KindStageCleanup = "software.stage_cleanup"

// RegisterScheduledTasks 只清理本机的过期暂存目录。
func RegisterScheduledTasks(r *scheduler.Runner) error {
	host, _ := os.Hostname()
	if host = strings.TrimSpace(host); host == "" {
		host = "local"
	}
	env := "host:" + host
	return r.RegisterSweep(scheduler.Sweep{
		Name: KindStageCleanup, Env: env, DedupeKey: "stage-cleanup:" + env,
		PollInterval: sweepPeriod, Lease: time.Minute,
		Run: func(ctx context.Context) error {
			_, err := SweepStageDir(ctx, StagingDirectory(), time.Now().Add(-Retention))
			return err
		},
	})
}
