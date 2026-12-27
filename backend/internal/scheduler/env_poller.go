package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"strings"
	"time"
)

// EnvPollerConfig describes a per-environment polling task kind backed by
// scheduler_tasks. Each completed poll task prunes older done rows for the
// same (kind, environment_id, dedupe_key) so active poll loops never grow scheduler_tasks
// unboundedly while retaining the latest completion record for status queries.
type EnvPollerConfig struct {
	Name         string
	PollInterval time.Duration
	Lease        time.Duration
	MaxBurst     int
	// ReadyQuery is a constant, parameter-free SELECT of environment IDs
	// in the scheduler database. Use ListEnvs/HasWork for separate stores.
	ReadyQuery string
	ListEnvs   func(context.Context) []string
	HasWork    func(ctx context.Context, envID string) bool
	Run        func(ctx context.Context, envID string) (bool, error)
}

// RegisterEnvPoller registers a per-environment polling task kind on r.
func RegisterEnvPoller(r *Runner, cfg EnvPollerConfig) error {
	cfg.Name = strings.TrimSpace(cfg.Name)
	if cfg.ReadyQuery != "" && (cfg.ListEnvs != nil || cfg.HasWork != nil) {
		return errors.New("环境调度只能设置一种待处理环境来源")
	}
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
			if cfg.ReadyQuery != "" {
				return enqueueReadyPolls(ctx, db, cfg.Name, cfg.ReadyQuery)
			}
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

// enqueueReadyPolls uses one snapshot for discovery and enqueue. Never
// truncate the environment list before deduplication. Stable insertion
// order and the active-task unique index handle concurrent producers.
// Only a successful insert needs a wake-up, delivered on commit.
func enqueueReadyPolls(ctx context.Context, db *sql.DB, kind, readyQuery string) error {
	_, err := db.ExecContext(ctx, `WITH ready(environment_id) AS (`+readyQuery+`),
 candidates AS (SELECT DISTINCT btrim(environment_id) AS environment_id FROM ready WHERE btrim(environment_id)<>''),
 ins AS (
 INSERT INTO scheduler_tasks(kind,environment_id,dedupe_key,state,run_after)
 SELECT $1,c.environment_id,'poll:'||c.environment_id,'queued',statement_timestamp()
 FROM candidates c
 WHERE NOT EXISTS (SELECT 1 FROM scheduler_tasks active
   WHERE active.kind=$1 AND active.environment_id=c.environment_id AND active.dedupe_key='poll:'||c.environment_id
    AND active.state IN ('queued','running','reconcile'))
 ORDER BY c.environment_id
 ON CONFLICT (kind,environment_id,dedupe_key) WHERE dedupe_key IS NOT NULL AND state IN ('queued','running','reconcile')
 DO NOTHING RETURNING id
 )
 SELECT pg_notify('`+NotifyChannel+`',$1::text) FROM ins LIMIT 1`, kind)
	return err
}

// PruneOlderDonePolls removes previously completed rows sharing the same
// (kind, environment_id, dedupe_key) while retaining task.ID as the latest completion row.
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
