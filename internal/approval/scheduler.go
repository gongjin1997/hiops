package approval

import (
	"context"
	"time"

	"hiops/internal/scheduler"
)

// RegisterScheduledTasks registers approval webhook delivery workers with the unified scheduler.
func RegisterScheduledTasks(r *scheduler.Runner, deliver func(ctx context.Context, task *scheduler.Task) error) error {
	return r.Register(scheduler.Registration{
		Kind: scheduler.Kind{
			Name:               KindApprovalWebhook,
			PollInterval:       time.Second,
			Lease:              30 * time.Second,
			PerEnv:             4,
			Workers:            4,
			DefaultMaxAttempts: 5,
		},
		Produce: ProducePendingWebhookDeliveries,
		Handle:  deliver,
	})
}
