package scheduler

import (
	"context"
	"database/sql"
	"log"
	"time"
)

// EnvPollerConfig describes a per-environment polling task kind backed by
// scheduler_tasks. Each completed poll task prunes older done rows for the
// same (kind, env, dedupe_key) so active poll loops never grow scheduler_tasks
// unboundedly while retaining the latest completion record for status queries.
type EnvPollerConfig struct {
	Name         string
	PollInterval time.Duration
	Lease        time.Duration
	MaxBurst     int
	ListEnvs     func(context.Context) []string
	HasWork      func(ctx context.Context, envID string) bool
	Run          func(ctx context.Context, envID string) (bool, error)
}

// RegisterEnvPoller registers a per-environment polling task kind on r.
func RegisterEnvPoller(r *Runner, cfg EnvPollerConfig) error {
	maxBurst := cfg.MaxBurst
	if maxBurst <= 0 {
		maxBurst = 16
	}
	return r.Register(Registration{
		Kind: Kind{
			Name:         cfg.Name,
			PollInterval: cfg.PollInterval,
			Lease:        cfg.Lease,
			PerEnv:       1,
			Workers:      2,
		},
		Produce: func(ctx context.Context, db *sql.DB) error {
			if cfg.ListEnvs == nil {
				return nil
			}
			for _, envID := range cfg.ListEnvs(ctx) {
				if cfg.HasWork != nil && !cfg.HasWork(ctx, envID) {
					continue
				}
				if _, _, err := Enqueue(ctx, db, EnqueueInput{
					Kind:      cfg.Name,
					Env:       envID,
					DedupeKey: "poll:" + envID,
				}); err != nil {
					return err
				}
			}
			return nil
		},
		Handle: func(ctx context.Context, task *Task) error {
			more := false
			for i := 0; i < maxBurst; i++ {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				did, err := cfg.Run(ctx, task.Env)
				if err != nil {
					return err
				}
				if !did {
					more = false
					break
				}
				more = true
			}
			if err := task.CompleteDB(ctx, r.db); err != nil {
				return err
			}
			PruneOlderDonePolls(ctx, r.db, task)
			if more {
				if _, _, err := Enqueue(ctx, r.db, EnqueueInput{
					Kind:      cfg.Name,
					Env:       task.Env,
					DedupeKey: "poll:" + task.Env,
				}); err != nil {
					log.Printf("scheduler %s env=%s re-enqueue: %v", cfg.Name, task.Env, err)
				}
			}
			return nil
		},
	})
}

// PruneOlderDonePolls removes previously completed rows sharing the same
// (kind, env, dedupe_key) while retaining task.ID as the latest completion row.
func PruneOlderDonePolls(ctx context.Context, db *sql.DB, task *Task) {
	if db == nil || task == nil || task.DedupeKey == "" {
		return
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM scheduler_tasks
WHERE kind=$1 AND environment_id=$2 AND dedupe_key=$3 AND state='done' AND id <> $4`,
		task.Kind, task.Env, task.DedupeKey, task.ID); err != nil {
		log.Printf("scheduler %s env=%s prune older done polls: %v", task.Kind, task.Env, err)
	}
}

// QueryExists runs SELECT EXISTS(q) and returns true if a matching row exists.
func QueryExists(ctx context.Context, db *sql.DB, q string, args ...any) bool {
	if db == nil {
		return false
	}
	var ok bool
	return db.QueryRowContext(ctx, "SELECT EXISTS("+q+")", args...).Scan(&ok) == nil && ok
}
