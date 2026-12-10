// Package scheduler shows the unified scheduler of 方案 3.8 and P4-16 in its
// smallest form.
//
//   - Tasks live in the database. A worker claims one with a lease; claims
//     of one kind are serialized, so the per-environment limit is exact,
//     and FOR UPDATE SKIP LOCKED keeps workers from waiting on each other.
//   - The attempt number is a fencing token: renewing, completing, retrying
//     and reconciling all check it, so a worker whose lease expired and was
//     taken over cannot write a result.
//   - The result is written in the same transaction that completes the task.
//   - Before calling an external system the task records the request's
//     reference. An attempt that finds a reference from an earlier attempt
//     looks the request up or marks the task for reconciliation ("待核对");
//     it does not send again. An attempt that died before any external
//     call is simply retried; that is not a case for reconciliation.
package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// Schema creates the task table.
const Schema = `
CREATE TABLE scheduler_tasks (
 id bigserial PRIMARY KEY,
 kind text NOT NULL,
 env text NOT NULL,
 payload jsonb NOT NULL DEFAULT '{}',
 state text NOT NULL DEFAULT 'queued' CHECK (state IN ('queued', 'running', 'done', 'reconcile')),
 run_after timestamptz NOT NULL DEFAULT now(),
 lease_owner text,
 lease_until timestamptz,
 attempts int NOT NULL DEFAULT 0,
 external_ref text,
 last_error text NOT NULL DEFAULT ''
);
CREATE INDEX scheduler_tasks_due ON scheduler_tasks (kind, run_after) WHERE state IN ('queued', 'running');
`

// ErrLeaseLost means another attempt owns the task now; the caller must
// roll back whatever it was about to write.
var ErrLeaseLost = errors.New("任务租约已失效，结果不能写入")

// Kind registers one kind of background task.
type Kind struct {
	Name   string
	Lease  time.Duration // how long a claim lasts without renewal
	PerEnv int           // tasks of this kind running at once in one environment
}

// Task is a claimed task.
type Task struct {
	ID      int64
	Env     string
	Payload []byte
	// Attempt numbers the claims of this task; it is the fencing token.
	Attempt int
	// ExternalRef is set when an earlier attempt started an external request.
	ExternalRef string

	kind Kind
}

func millis(d time.Duration) int64 { return d.Milliseconds() }

// Claim takes the next due task of a kind for owner, or returns nil.
func Claim(ctx context.Context, db *sql.DB, kind Kind, owner string) (*Task, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('scheduler:' || $1, 0))`, kind.Name); err != nil {
		return nil, err
	}
	t := &Task{kind: kind}
	err = tx.QueryRowContext(ctx, `UPDATE scheduler_tasks t
 SET state='running', lease_owner=$2, lease_until=now() + $3::bigint * interval '1 millisecond', attempts=t.attempts+1
 WHERE t.id = (
  SELECT c.id FROM scheduler_tasks c
  WHERE c.kind=$1 AND c.run_after <= now()
    AND (c.state='queued' OR (c.state='running' AND c.lease_until < now()))
    AND (SELECT count(*) FROM scheduler_tasks r
         WHERE r.kind=c.kind AND r.env=c.env AND r.state='running' AND r.lease_until >= now()) < $4
  ORDER BY c.run_after, c.id
  LIMIT 1
  FOR UPDATE SKIP LOCKED)
 RETURNING t.id, t.env, t.payload, t.attempts, coalesce(t.external_ref, '')`,
		kind.Name, owner, millis(kind.Lease), kind.PerEnv).Scan(&t.ID, &t.Env, &t.Payload, &t.Attempt, &t.ExternalRef)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return t, tx.Commit()
}

type execer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

// fenced runs an update that must hit this attempt's row.
func (t *Task) fenced(ctx context.Context, db execer, set string, args ...any) error {
	res, err := db.ExecContext(ctx, `UPDATE scheduler_tasks SET `+set+`
 WHERE id=$1 AND attempts=$2 AND state='running'`, append([]any{t.ID, t.Attempt}, args...)...)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		if err != nil {
			return err
		}
		return ErrLeaseLost
	}
	return nil
}

// Renew extends the lease.
func (t *Task) Renew(ctx context.Context, db *sql.DB) error {
	return t.fenced(ctx, db, `lease_until=now() + $3::bigint * interval '1 millisecond'`, millis(t.kind.Lease))
}

// Complete marks the task done inside tx, the transaction that writes the
// result. On ErrLeaseLost roll tx back.
func (t *Task) Complete(ctx context.Context, tx *sql.Tx) error {
	return t.fenced(ctx, tx, `state='done', lease_owner=NULL, lease_until=NULL`)
}

// Retry puts the task back in the queue after a delay.
func (t *Task) Retry(ctx context.Context, db *sql.DB, after time.Duration, cause error) error {
	return t.fenced(ctx, db, `state='queued', lease_owner=NULL, lease_until=NULL,
 run_after=now() + $3::bigint * interval '1 millisecond', last_error=$4`, millis(after), cause.Error())
}

// StartExternal records the reference of an external request; commit it
// before the request is sent. Derive the reference from the task, not the
// attempt, and send it as the idempotency key where the system takes one.
func (t *Task) StartExternal(ctx context.Context, db *sql.DB, ref string) error {
	if err := t.fenced(ctx, db, `external_ref=$3`, ref); err != nil {
		return err
	}
	t.ExternalRef = ref
	return nil
}

// Reconcile parks a task whose external result is unknown. The reference
// stays, so the reconciliation page can look the request up.
func (t *Task) Reconcile(ctx context.Context, db *sql.DB, reason string) error {
	return t.fenced(ctx, db, `state='reconcile', lease_owner=NULL, lease_until=NULL, last_error=$3`, reason)
}

// Work runs handle while renewing the lease every third of its length. If
// the lease is lost, handle's context is cancelled and Work returns
// ErrLeaseLost. Other renewal errors are retried at the next tick: the
// fencing token keeps a late renewal safe.
func Work(ctx context.Context, db *sql.DB, t *Task, handle func(context.Context, *Task) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	done := make(chan struct{})
	renewed := make(chan struct{})
	go func() {
		defer close(renewed)
		ticker := time.NewTicker(t.kind.Lease / 3)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if err := t.Renew(ctx, db); errors.Is(err, ErrLeaseLost) {
					cancel(err)
					return
				}
			}
		}
	}()
	err := handle(ctx, t)
	close(done)
	<-renewed
	if cause := context.Cause(ctx); errors.Is(cause, ErrLeaseLost) {
		return cause
	}
	return err
}
