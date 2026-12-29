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
				return EnqueueReady(ctx, db, cfg.Name, `WITH envs(env) AS (`+cfg.ReadyQuery+`)
 SELECT DISTINCT btrim(env),'poll:'||btrim(env),'{}'::jsonb,NULL::timestamptz
 FROM envs WHERE btrim(env)<>''`)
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
			if err := task.CompletePoll(ctx, r.db); err != nil {
				return err
			}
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

// EnqueueReady 在一个数据库快照里找出并加入全部待办。query 是各类任务写死的查询，
// 按顺序返回环境、去重键、JSON 载荷和排序时间。不能先截取前几条再去重，否则等待重试
// 的任务可能一直挡住后面的任务。并发写入由活跃任务唯一索引兜底，提交时只通知一次。
func EnqueueReady(ctx context.Context, db *sql.DB, kind, query string) error {
	_, err := db.ExecContext(ctx, `WITH ready(environment_id,dedupe_key,payload,due) AS (`+query+`),
 ins AS (
 INSERT INTO scheduler_tasks(kind,environment_id,dedupe_key,payload,state,run_after)
 SELECT $1,c.environment_id,c.dedupe_key,c.payload,'queued',statement_timestamp()
 FROM ready c
 WHERE NOT EXISTS (SELECT 1 FROM scheduler_tasks active
   WHERE active.kind=$1 AND active.environment_id=c.environment_id AND active.dedupe_key=c.dedupe_key
    AND active.state IN ('queued','running','reconcile'))
 ORDER BY c.due NULLS FIRST,c.environment_id,c.dedupe_key
 ON CONFLICT (kind,environment_id,dedupe_key) WHERE dedupe_key IS NOT NULL AND state IN ('queued','running','reconcile')
 DO NOTHING RETURNING id
 )
 SELECT pg_notify('`+NotifyChannel+`',$1::text) FROM ins LIMIT 1`, kind)
	return err
}

// CompletePoll 完成周期任务后再清理同一对象的历史成功记录。
func (t *Task) CompletePoll(ctx context.Context, db *sql.DB) error {
	if err := t.Complete(ctx, db); err != nil {
		return err
	}
	PruneOlderDonePolls(ctx, db, t)
	return nil
}

// PruneOlderDonePolls 只删旧结果。较早一轮的清理迟到时，更新的完成记录必须保留。
func PruneOlderDonePolls(ctx context.Context, db *sql.DB, task *Task) {
	if db == nil || task == nil || task.DedupeKey == "" {
		return
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM scheduler_tasks
WHERE kind=$1 AND environment_id=$2 AND dedupe_key=$3 AND state='done' AND id < $4`,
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

// Sweep 在一个固定范围里定期执行一次清理。空环境表示平台，主机目录使用各自的主机标识。
type Sweep struct {
	Name         string
	Env          string
	DedupeKey    string
	PollInterval time.Duration
	Lease        time.Duration
	Run          func(context.Context) error
}

// RegisterSweep 将领取范围限制到入队范围，避免其他主机领取后直接完成。
func (r *Runner) RegisterSweep(s Sweep) error {
	if s.Run == nil || strings.TrimSpace(s.DedupeKey) == "" {
		return errors.New("清理任务须提供处理函数和去重键")
	}
	env := strings.TrimSpace(s.Env)
	if env == "" {
		env = PlatformEnv
	}
	return r.Register(Registration{
		Kind: Kind{Name: s.Name, PollInterval: s.PollInterval, Lease: s.Lease, PerEnv: 1, Workers: 1, onlyEnv: env},
		Produce: func(ctx context.Context, db *sql.DB) error {
			_, _, err := Enqueue(ctx, db, EnqueueInput{Kind: s.Name, Env: env, DedupeKey: s.DedupeKey})
			return err
		},
		Handle: func(ctx context.Context, t *Task) error {
			if err := s.Run(ctx); err != nil {
				return err
			}
			return t.CompletePoll(ctx, r.db)
		},
	})
}
