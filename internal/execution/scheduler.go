package execution

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lib/pq"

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
			rows, err := s.DB.QueryContext(ctx, `SELECT DISTINCT env_id FROM exec_runs
 WHERE status IN ('pending','running','unconfirmed') AND due <= statement_timestamp()
 ORDER BY env_id LIMIT 128`)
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
				`SELECT 1 FROM exec_runs WHERE env_id=$1 AND status IN ('pending','running','unconfirmed') AND due <= statement_timestamp()`,
				envID)
		},
		Run: func(ctx context.Context, envID string) (bool, error) {
			n, err := s.AdvanceWithBurst(ctx, envID)
			return n > 0, err
		},
	})
}

// AdvanceWithBurst runs up to AdvanceCfg.MaxBurst rounds of AdvanceBatch while backlog exists (问题 29).
func (s *Service) AdvanceWithBurst(ctx context.Context, envID string) (int, error) {
	cfg := s.AdvanceCfg.Normalized()
	total := 0
	for round := 0; round < cfg.MaxBurst; round++ {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		n, err := s.AdvanceBatch(ctx, envID, cfg)
		total += n
		if err != nil {
			return total, err
		}
		if n < cfg.BatchSize {
			break
		}
	}
	return total, nil
}

type dueRun struct{ id, envID string }

// Listing returns candidates, not a lease. Do not hold a database
// connection while workers start, especially on small connection pools.
func (s *Service) dueRuns(ctx context.Context, envID string, limit int, seen []string) ([]dueRun, error) {
	query := `SELECT id, env_id FROM exec_runs
 WHERE status IN ('pending','running','unconfirmed') AND due <= statement_timestamp()`
	args := []any{limit}
	if envID != "" {
		args = append(args, envID)
		query += " AND env_id=$2"
	}
	if len(seen) > 0 {
		args = append(args, pq.StringArray(seen))
		query += fmt.Sprintf(" AND id <> ALL($%d::text[])", len(args))
	}
	query += " ORDER BY due, created_at, id LIMIT $1"
	rows, err := s.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var candidates []dueRun
	for rows.Next() {
		var r dueRun
		if err := rows.Scan(&r.id, &r.envID); err != nil {
			return nil, err
		}
		candidates = append(candidates, r)
	}
	return candidates, rows.Err()
}

// AdvanceBatch tries per-execution locks without waiting. A busy, deleted
// or rescheduled entry does not consume a slot. Exclude all previously
// considered IDs on refill, including successful runs that are due again.
func (s *Service) AdvanceBatch(ctx context.Context, envID string, cfg AdvanceConfig) (int, error) {
	cfg = cfg.Normalized()
	envID = strings.TrimSpace(envID)
	var seen []string
	var advanced atomic.Int64
	for remaining := cfg.BatchSize; remaining > 0; {
		candidates, err := s.dueRuns(ctx, envID, remaining, seen)
		if err != nil {
			return int(advanced.Load()), err
		}
		if len(candidates) == 0 {
			break
		}
		var skipped atomic.Int64
		queue := make(chan dueRun, len(candidates))
		for _, candidate := range candidates {
			queue <- candidate
		}
		close(queue)
		var wg sync.WaitGroup
		for range min(len(candidates), cfg.Concurrency) {
			wg.Go(func() {
				for candidate := range queue {
					if ctx.Err() != nil {
						return
					}
					worked, err := s.advanceRun(ctx, candidate.id, candidate.envID)
					switch {
					case errors.Is(err, errRunNotClaimed):
						skipped.Add(1)
					case err != nil:
						if ctx.Err() == nil {
							log.Printf("execution advance run=%s (type=%T)", candidate.id, err)
						}
					case worked:
						advanced.Add(1)
					}
				}
			})
		}
		wg.Wait()
		if err := ctx.Err(); err != nil {
			return int(advanced.Load()), err
		}
		if len(candidates) < remaining || skipped.Load() == 0 {
			break
		}
		for _, candidate := range candidates {
			seen = append(seen, candidate.id)
		}
		remaining = int(skipped.Load())
	}
	return int(advanced.Load()), nil
}

var errRunNotClaimed = errors.New("执行正忙或已不在本轮调度范围")

// A non-blocking Level-1 advisory lock excludes other kernel commands.
// Recheck due time and take the row lock in that same transaction so a
// reschedule or a concurrent business write cannot stall another run.
func claimDueRunTx(ctx context.Context, tx *sql.Tx, envID, runID string) (Run, error) {
	var locked bool
	if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1, 0))`, runLockName(envID, runID)).Scan(&locked); err != nil {
		return Run{}, err
	}
	if !locked {
		return Run{}, errRunNotClaimed
	}
	run, err := scanRun(tx.QueryRowContext(ctx, `SELECT `+runColumns+` FROM exec_runs
 WHERE id=$1 AND env_id=$2 AND status IN ('pending','running','unconfirmed')
 AND due <= statement_timestamp() FOR UPDATE SKIP LOCKED`, runID, envID))
	if errors.Is(err, sql.ErrNoRows) {
		return Run{}, errRunNotClaimed
	}
	if err != nil {
		return Run{}, err
	}
	return loadRunDetailsTx(ctx, tx, run, runWithTargets)
}
