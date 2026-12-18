package scheduler

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"strings"
	"time"
)

// ErrLeaseLost indicates that another worker took over the task after its lease
// expired, so the caller must roll back any uncommitted work.
var ErrLeaseLost = errors.New("任务租约已失效，结果不能写入")

// Kind describes one registered class of background task.
// DefaultMaxAttempts sets a default retry ceiling for per-object task kinds when
// EnqueueInput.MaxAttempts is 0. Environment-wide polling kinds (poll:<env>) must
// leave DefaultMaxAttempts at 0 so errors are isolated to individual business objects
// instead of halting the environment queue (方案 3.8, 问题 20 & 27).
type Kind struct {
	Name               string
	PollInterval       time.Duration
	Lease              time.Duration
	PerEnv             int
	Workers            int
	DefaultMaxAttempts int
}

func (k Kind) normalized() (Kind, error) {
	k.Name = strings.TrimSpace(k.Name)
	if k.Name == "" {
		return k, errors.New("调度任务类别名称不能为空")
	}
	if k.PollInterval <= 0 {
		k.PollInterval = time.Second
	}
	if k.Lease <= 0 {
		k.Lease = 30 * time.Second
	}
	if k.PerEnv < 1 {
		k.PerEnv = 1
	}
	if k.Workers < 1 {
		k.Workers = 2
	}
	return k, nil
}

// Execer is satisfied by both *sql.DB and *sql.Tx.
type Execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// QueryRowExecer is satisfied by both *sql.DB and *sql.Tx.
type QueryRowExecer interface {
	Execer
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// EnqueueInput describes a task to insert into scheduler_tasks.
type EnqueueInput struct {
	Kind        string
	Env         string
	DedupeKey   string
	Payload     any
	RunAfter    time.Time
	MaxAttempts int
}

// Task represents one claimed scheduler task with its fencing attempt token.
type Task struct {
	ID          int64
	Kind        string
	Env         string
	DedupeKey   string
	Payload     []byte
	Attempt     int
	MaxAttempts int
	ExternalRef string
	LastError   string

	kind    Kind
	settled bool
}

// Settled reports whether the task has already transitioned out of running
// (completed, failed, retried, or parked for reconciliation).
func (t *Task) Settled() bool {
	return t != nil && t.settled
}

func millis(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	ms := d.Milliseconds()
	if ms < 1 {
		return 1
	}
	return ms
}

func encodePayload(v any) ([]byte, error) {
	if v == nil {
		return []byte("{}"), nil
	}
	switch x := v.(type) {
	case []byte:
		if len(x) == 0 {
			return []byte("{}"), nil
		}
		if !json.Valid(x) {
			return nil, errors.New("任务载荷不是合法 JSON")
		}
		return x, nil
	case json.RawMessage:
		if len(x) == 0 {
			return []byte("{}"), nil
		}
		if !json.Valid(x) {
			return nil, errors.New("任务载荷不是合法 JSON")
		}
		return x, nil
	case string:
		trimmed := strings.TrimSpace(x)
		if trimmed == "" {
			return []byte("{}"), nil
		}
		if !json.Valid([]byte(trimmed)) {
			return nil, errors.New("任务载荷不是合法 JSON")
		}
		return []byte(trimmed), nil
	default:
		raw, err := json.Marshal(v)
		if err != nil {
			return nil, err
		}
		return raw, nil
	}
}

// NotifyChannel is the PostgreSQL LISTEN/NOTIFY channel that announces newly
// queued work; the payload is the task kind.
const NotifyChannel = "hiops_scheduler"

// notifyInserted closes Enqueue's INSERT CTE: a notice goes out on commit only
// when a row was actually inserted, so runners can wait longer while idle.
const notifyInserted = `)
, n AS (SELECT pg_notify('` + NotifyChannel + `', $1::text) FROM ins)
SELECT ins.id FROM ins CROSS JOIN n`

// Notify tells listening runners that kind has work due now. Use it after an
// UPDATE that makes an existing queued task due early; Enqueue notifies by itself.
func Notify(ctx context.Context, db Execer, kind string) error {
	_, err := db.ExecContext(ctx, `SELECT pg_notify($1, $2)`, NotifyChannel, strings.TrimSpace(kind))
	return err
}

// Enqueue inserts a task into scheduler_tasks. When DedupeKey is non-empty and
// an active task (queued, running, or reconcile) with the same (kind, env, dedupe_key)
// already exists, Enqueue returns (0, false, nil) without inserting a duplicate.
func Enqueue(ctx context.Context, db QueryRowExecer, in EnqueueInput) (int64, bool, error) {
	kind := strings.TrimSpace(in.Kind)
	if kind == "" {
		return 0, false, errors.New("调度任务类别不能为空")
	}
	env := strings.TrimSpace(in.Env)
	if env == "" {
		env = PlatformEnv
	}
	payload, err := encodePayload(in.Payload)
	if err != nil {
		return 0, false, err
	}
	var dedupeArg any
	if dk := strings.TrimSpace(in.DedupeKey); dk != "" {
		dedupeArg = dk
	}
	var runAfterArg any
	if !in.RunAfter.IsZero() {
		runAfterArg = in.RunAfter
	}
	maxAttempts := in.MaxAttempts
	if maxAttempts < 0 {
		maxAttempts = 0
	}

	var id int64
	if dedupeArg != nil {
		err = db.QueryRowContext(ctx, `WITH ins AS (INSERT INTO scheduler_tasks
 (kind, env, dedupe_key, payload, state, run_after, max_attempts)
VALUES ($1, $2, $3, $4::jsonb, 'queued', COALESCE($5, clock_timestamp()), $6)
ON CONFLICT (kind, env, dedupe_key) WHERE dedupe_key IS NOT NULL AND state IN ('queued', 'running', 'reconcile')
DO NOTHING
RETURNING id`+notifyInserted, kind, env, dedupeArg, string(payload), runAfterArg, maxAttempts).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, false, nil
		}
		if err != nil {
			return 0, false, err
		}
		return id, true, nil
	}
	err = db.QueryRowContext(ctx, `WITH ins AS (INSERT INTO scheduler_tasks
 (kind, env, payload, state, run_after, max_attempts)
VALUES ($1, $2, $3::jsonb, 'queued', COALESCE($4, clock_timestamp()), $5)
RETURNING id`+notifyInserted, kind, env, string(payload), runAfterArg, maxAttempts).Scan(&id)
	if err != nil {
		return 0, false, err
	}
	return id, true, nil
}

// Claim atomically leases the next due task of kind for owner while enforcing
// kind.PerEnv running concurrency per environment. Returns (nil, nil) when no
// task is eligible.
func Claim(ctx context.Context, db *sql.DB, kind Kind, owner string) (*Task, error) {
	k, err := kind.normalized()
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(owner) == "" {
		owner = "worker"
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx,
		`SELECT pg_advisory_xact_lock(hashtextextended(current_schema() || ':hiops:scheduler:' || $1, 0))`,
		k.Name); err != nil {
		return nil, err
	}
	// Mark any per-object tasks that already exhausted max attempts (e.g. crashed
	// on their final attempt) as permanently failed so they never re-claim and
	// show up accurately in /api/v1/system/scheduler/status (问题 20 & 27).
	res, err := tx.ExecContext(ctx, `UPDATE scheduler_tasks
SET state='failed',
    lease_owner=NULL,
    lease_until=NULL,
    finished_at=clock_timestamp(),
    last_error=CASE WHEN last_error='' THEN '达到最大重试次数（需人工处理）' ELSE last_error END,
    updated_at=clock_timestamp()
WHERE kind=$1
  AND (CASE WHEN max_attempts > 0 THEN max_attempts ELSE $2 END) > 0
  AND attempts >= (CASE WHEN max_attempts > 0 THEN max_attempts ELSE $2 END)
  AND (state='queued' OR (state='running' AND lease_until < clock_timestamp()))`,
		k.Name, k.DefaultMaxAttempts)
	if err != nil {
		return nil, err
	}
	failedExhausted, _ := res.RowsAffected()
	t := &Task{Kind: k.Name, kind: k}
	var dedupe sql.NullString
	err = tx.QueryRowContext(ctx, `UPDATE scheduler_tasks t
SET state='running',
    lease_owner=$2,
    lease_until=clock_timestamp() + ($3::bigint * interval '1 millisecond'),
    attempts=t.attempts + 1,
    started_at=COALESCE(t.started_at, clock_timestamp()),
    updated_at=clock_timestamp()
WHERE t.id = (
  SELECT c.id FROM scheduler_tasks c
  WHERE c.kind=$1
    AND c.run_after <= clock_timestamp()
    AND (c.state='queued' OR (c.state='running' AND c.lease_until < clock_timestamp()))
    AND ((CASE WHEN c.max_attempts > 0 THEN c.max_attempts ELSE $5 END) <= 0
         OR c.attempts < (CASE WHEN c.max_attempts > 0 THEN c.max_attempts ELSE $5 END))
    AND (SELECT count(*) FROM scheduler_tasks r
         WHERE r.kind=c.kind AND r.env=c.env AND r.state='running' AND r.lease_until >= clock_timestamp()) < $4
  ORDER BY c.run_after ASC, c.id ASC
  LIMIT 1
  FOR UPDATE SKIP LOCKED
)
RETURNING t.id, t.env, t.dedupe_key, t.payload, t.attempts, CASE WHEN t.max_attempts > 0 THEN t.max_attempts ELSE $5 END, COALESCE(t.external_ref, ''), t.last_error`,
		k.Name, owner, millis(k.Lease), k.PerEnv, k.DefaultMaxAttempts).Scan(
		&t.ID, &t.Env, &dedupe, &t.Payload, &t.Attempt, &t.MaxAttempts, &t.ExternalRef, &t.LastError)
	if errors.Is(err, sql.ErrNoRows) {
		if failedExhausted > 0 {
			if cErr := tx.Commit(); cErr != nil {
				return nil, cErr
			}
		}
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t.DedupeKey = dedupe.String
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return t, nil
}

func (t *Task) fenced(ctx context.Context, db Execer, set string, args ...any) error {
	if t == nil {
		return errors.New("任务为空")
	}
	res, err := db.ExecContext(ctx, `UPDATE scheduler_tasks SET `+set+`, updated_at=clock_timestamp()
WHERE id=$1 AND attempts=$2 AND state='running'`, append([]any{t.ID, t.Attempt}, args...)...)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n != 1 {
		return ErrLeaseLost
	}
	return nil
}

// Renew extends the active lease for this attempt.
func (t *Task) Renew(ctx context.Context, db *sql.DB) error {
	return t.fenced(ctx, db, `lease_until=clock_timestamp() + ($3::bigint * interval '1 millisecond')`, millis(t.kind.Lease))
}

// Complete marks the task done inside tx, the transaction committing business
// results. On ErrLeaseLost the caller must roll tx back.
func (t *Task) Complete(ctx context.Context, tx *sql.Tx) error {
	if err := t.fenced(ctx, tx, `state='done', lease_owner=NULL, lease_until=NULL, finished_at=clock_timestamp()`); err != nil {
		return err
	}
	t.settled = true
	return nil
}

// CompleteDB marks the task done directly on db when no other tables participate.
func (t *Task) CompleteDB(ctx context.Context, db *sql.DB) error {
	if err := t.fenced(ctx, db, `state='done', lease_owner=NULL, lease_until=NULL, finished_at=clock_timestamp()`); err != nil {
		return err
	}
	t.settled = true
	return nil
}

// Fail marks the task permanently failed with cause.
func (t *Task) Fail(ctx context.Context, db Execer, cause error) error {
	msg := ""
	if cause != nil {
		msg = truncateErr(cause.Error())
	}
	if err := t.fenced(ctx, db, `state='failed', lease_owner=NULL, lease_until=NULL, last_error=$3, finished_at=clock_timestamp()`, msg); err != nil {
		return err
	}
	t.LastError = msg
	t.settled = true
	return nil
}

// Retry returns the task to the queue after delay while preserving any external_ref.
func (t *Task) Retry(ctx context.Context, db Execer, after time.Duration, cause error) error {
	msg := ""
	if cause != nil {
		msg = truncateErr(cause.Error())
	}
	if err := t.fenced(ctx, db, `state='queued', lease_owner=NULL, lease_until=NULL,
 run_after=clock_timestamp() + ($3::bigint * interval '1 millisecond'), last_error=$4`, millis(after), msg); err != nil {
		return err
	}
	t.LastError = msg
	t.settled = true
	return nil
}

// RetryClearExternal returns the task to the queue after delay and clears
// external_ref. Use ONLY when the external peer returned an explicit failure
// response confirming the previous attempt did not succeed, so retrying is safe.
func (t *Task) RetryClearExternal(ctx context.Context, db Execer, after time.Duration, cause error) error {
	msg := ""
	if cause != nil {
		msg = truncateErr(cause.Error())
	}
	if err := t.fenced(ctx, db, `state='queued', lease_owner=NULL, lease_until=NULL,
 external_ref=NULL, run_after=clock_timestamp() + ($3::bigint * interval '1 millisecond'), last_error=$4`, millis(after), msg); err != nil {
		return err
	}
	t.ExternalRef = ""
	t.LastError = msg
	t.settled = true
	return nil
}

// StartExternal durably records the correlation reference of an outbound request
// BEFORE sending it, so a crash mid-flight causes the next attempt to reconcile
// rather than send a duplicate request.
func (t *Task) StartExternal(ctx context.Context, db *sql.DB, ref string) error {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return errors.New("外部请求关联编号不能为空")
	}
	if err := t.fenced(ctx, db, `external_ref=$3`, ref); err != nil {
		return err
	}
	t.ExternalRef = ref
	return nil
}

// Reconcile parks the task in "reconcile" ("待核对") state while preserving
// external_ref so operators or reconciliation flows can inspect the outcome
// without ever sending a duplicate external request.
func (t *Task) Reconcile(ctx context.Context, db Execer, reason string) error {
	reason = truncateErr(strings.TrimSpace(reason))
	if reason == "" {
		reason = "外部请求结果待核对，未重复发送"
	}
	if err := t.fenced(ctx, db, `state='reconcile', lease_owner=NULL, lease_until=NULL, last_error=$3`, reason); err != nil {
		return err
	}
	t.LastError = reason
	t.settled = true
	return nil
}

// Work executes handle while renewing t's lease every third of its duration.
// If renewal returns ErrLeaseLost, handle's context is cancelled immediately
// and Work returns ErrLeaseLost.
func Work(ctx context.Context, db *sql.DB, t *Task, handle func(context.Context, *Task) error) error {
	if t == nil {
		return errors.New("任务为空")
	}
	if handle == nil {
		return errors.New("任务处理器为空")
	}
	workCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	interval := t.kind.Lease / 3
	if interval < 50*time.Millisecond {
		interval = 50 * time.Millisecond
	}
	done := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				renewCtx, rCancel := context.WithTimeout(workCtx, max(time.Second, t.kind.Lease/2))
				err := t.Renew(renewCtx, db)
				if errors.Is(err, ErrLeaseLost) {
					// Distinguish a genuine lease takeover (attempts changed or expired)
					// from our own handler committing done/reconcile just before close(done).
					var curState string
					var curAttempt int
					qErr := db.QueryRowContext(renewCtx,
						`SELECT state, attempts FROM scheduler_tasks WHERE id=$1`, t.ID).Scan(&curState, &curAttempt)
					rCancel()
					if qErr == nil && curAttempt == t.Attempt && (curState == "done" || curState == "reconcile") {
						return
					}
					cancel(err)
					return
				}
				rCancel()
			}
		}
	}()

	err := func() (runErr error) {
		defer func() {
			close(done)
			<-stopped
		}()
		defer func() {
			if rec := recover(); rec != nil {
				log.Printf("scheduler panic kind=%s env=%s task=%d attempt=%d panic=%v\n%s",
					t.Kind, t.Env, t.ID, t.Attempt, rec, debug.Stack())
				runErr = fmt.Errorf("任务执行 panic（task=%d kind=%s env=%s）: %v", t.ID, t.Kind, t.Env, rec)
			}
		}()
		return handle(workCtx, t)
	}()

	if cause := context.Cause(workCtx); errors.Is(cause, ErrLeaseLost) {
		return cause
	}
	return err
}

// CleanupDoneTasks removes completed scheduler_tasks rows older than olderThan
// in small non-blocking batches so the table stays bounded without long locks.
func CleanupDoneTasks(ctx context.Context, db *sql.DB, olderThan time.Duration, batch int) (int64, error) {
	if olderThan <= 0 {
		olderThan = 7 * 24 * time.Hour
	}
	if batch <= 0 || batch > 5000 {
		batch = 500
	}
	cutoff := time.Now().Add(-olderThan)
	var total int64
	for {
		if ctx.Err() != nil {
			return total, ctx.Err()
		}
		res, err := db.ExecContext(ctx, `DELETE FROM scheduler_tasks
WHERE id IN (
  SELECT id FROM scheduler_tasks
  WHERE state='done' AND finished_at < $1
  ORDER BY finished_at ASC, id ASC
  LIMIT $2
  FOR UPDATE SKIP LOCKED
)`, cutoff, batch)
		if err != nil {
			return total, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return total, err
		}
		total += n
		if n < int64(batch) {
			return total, nil
		}
	}
}

func truncateErr(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 1000 {
		return s
	}
	return fmt.Sprintf("%s...", s[:997])
}
