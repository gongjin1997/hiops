package execution

import (
	"context"
	"time"

	"hiops/internal/scheduler"
)

// KindExecutionAdvance is the unified scheduler task kind driving the execution kernel.
const KindExecutionAdvance = "execution.advance"

// RegisterScheduledTasks wires the execution kernel's burst-capable advancement loop
// into the unified database-backed scheduler (方案 3.8 & 6.7, P5-15).
func (s *Service) RegisterScheduledTasks(r *scheduler.Runner) error {
	if r == nil || s == nil || s.DB == nil {
		return nil
	}
	cfg := s.AdvanceCfg.Normalized()
	return scheduler.RegisterEnvPoller(r, scheduler.EnvPollerConfig{
		Name:         KindExecutionAdvance,
		PollInterval: cfg.PollInterval,
		Lease:        30 * time.Second,
		ListEnvs: func(ctx context.Context) []string {
			rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT environment_id FROM exec_runs
 WHERE status IN ('pending','running','unconfirmed') AND due <= clock_timestamp()
 ORDER BY environment_id LIMIT 128`)
			if err != nil {
				return nil
			}
			defer rows.Close()
			var envs []string
			for rows.Next() {
				var e string
				if err := rows.Scan(&e); err == nil && e != "" {
					envs = append(envs, e)
				}
			}
			if err := rows.Err(); err != nil {
				return nil
			}
			return envs
		},
		HasWork: func(ctx context.Context, envID string) bool {
			return scheduler.QueryExists(ctx, s.DB,
				`SELECT 1 FROM exec_runs WHERE environment_id=$1 AND status IN ('pending','running','unconfirmed') AND due <= clock_timestamp()`,
				envID)
		},
		Run: func(ctx context.Context, envID string) (bool, error) {
			n, err := s.AdvanceWithBurst(ctx, envID)
			return n > 0, err
		},
	})
}
