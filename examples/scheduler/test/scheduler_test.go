package scheduler_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hiops/examples/scheduler"
	"hiops/internal/testkit"
)

func setup(t *testing.T) *sql.DB {
	t.Helper()
	db := testkit.Postgres(t)
	if _, err := db.Exec(scheduler.Schema + `CREATE TABLE results (task bigint NOT NULL, worker text NOT NULL);`); err != nil {
		t.Fatal(err)
	}
	return db
}

func enqueue(t *testing.T, db *sql.DB, kind, env string) int64 {
	t.Helper()
	var id int64
	if err := db.QueryRow(`INSERT INTO scheduler_tasks (kind, env) VALUES ($1, $2) RETURNING id`, kind, env).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func claim(t *testing.T, db *sql.DB, kind scheduler.Kind, owner string) *scheduler.Task {
	t.Helper()
	task, err := scheduler.Claim(t.Context(), db, kind, owner)
	if err != nil {
		t.Fatal(err)
	}
	return task
}

// finish writes the result and completes the task in one transaction.
func finish(ctx context.Context, db *sql.DB, task *scheduler.Task, worker string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO results (task, worker) VALUES ($1, $2)`, task.ID, worker); err != nil {
		return err
	}
	if err := task.Complete(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func state(t *testing.T, db *sql.DB, id int64) (string, string) {
	t.Helper()
	var s string
	var ref sql.NullString
	if err := db.QueryRow(`SELECT state, external_ref FROM scheduler_tasks WHERE id=$1`, id).Scan(&s, &ref); err != nil {
		t.Fatal(err)
	}
	return s, ref.String
}

func TestEachTaskRunsOnceAcrossWorkers(t *testing.T) {
	db := setup(t)
	kind := scheduler.Kind{Name: "check", Lease: 10 * time.Second, PerEnv: 100}
	for i := range 40 {
		enqueue(t, db, kind.Name, fmt.Sprintf("env-%d", i%4))
	}
	var wg sync.WaitGroup
	for w := range 4 {
		worker := fmt.Sprintf("worker-%d", w)
		wg.Go(func() {
			for {
				task, err := scheduler.Claim(t.Context(), db, kind, worker)
				if err != nil {
					t.Error(err)
					return
				}
				if task == nil {
					return
				}
				if err := finish(t.Context(), db, task, worker); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	var done, results, distinct int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM scheduler_tasks WHERE state='done'),
 (SELECT count(*) FROM results), (SELECT count(DISTINCT task) FROM results)`).Scan(&done, &results, &distinct); err != nil {
		t.Fatal(err)
	}
	if done != 40 || results != 40 || distinct != 40 {
		t.Fatalf("done=%d results=%d distinct=%d, want 40 each: every task exactly once", done, results, distinct)
	}
}

func TestPerEnvironmentLimit(t *testing.T) {
	db := setup(t)
	kind := scheduler.Kind{Name: "deploy", Lease: 10 * time.Second, PerEnv: 1}
	prod1 := enqueue(t, db, kind.Name, "prod")
	prod2 := enqueue(t, db, kind.Name, "prod")
	dev := enqueue(t, db, kind.Name, "dev")

	first := claim(t, db, kind, "w1")
	second := claim(t, db, kind, "w2")
	if first == nil || second == nil || first.ID != prod1 || second.ID != dev {
		t.Fatalf("claims = %+v, %+v; want prod #1, then dev while prod is busy", first, second)
	}
	if extra := claim(t, db, kind, "w3"); extra != nil {
		t.Fatalf("claimed %d although prod already runs one task", extra.ID)
	}
	if err := finish(t.Context(), db, first, "w1"); err != nil {
		t.Fatal(err)
	}
	if next := claim(t, db, kind, "w3"); next == nil || next.ID != prod2 {
		t.Fatalf("after prod #1 finished, claim = %+v, want prod #2", next)
	}
}

// Claims race each other: without serializing them, two workers can both
// count zero running tasks and both start one in the same environment.
func TestPerEnvironmentLimitUnderConcurrentClaims(t *testing.T) {
	db := setup(t)
	db.SetMaxOpenConns(16)
	kind := scheduler.Kind{Name: "stack", Lease: 10 * time.Second, PerEnv: 1}
	for round := range 5 {
		env := fmt.Sprintf("prod-%d", round)
		for range 8 {
			enqueue(t, db, kind.Name, env)
		}
		start := make(chan struct{})
		var claimed atomic.Int32
		var wg sync.WaitGroup
		for w := range 8 {
			wg.Go(func() {
				<-start
				task, err := scheduler.Claim(t.Context(), db, kind, fmt.Sprintf("w%d", w))
				if err != nil {
					t.Error(err)
				}
				if task != nil {
					claimed.Add(1)
				}
			})
		}
		close(start)
		wg.Wait()
		if n := claimed.Load(); n != 1 {
			t.Fatalf("round %d: %d tasks started in one environment, want 1", round, n)
		}
	}
}

func TestExpiredLeaseIsTakenOverAndFenced(t *testing.T) {
	db := setup(t)
	ctx := t.Context()
	kind := scheduler.Kind{Name: "webhook", Lease: 400 * time.Millisecond, PerEnv: 1}
	id := enqueue(t, db, kind.Name, "prod")

	stalled := claim(t, db, kind, "w1")
	if again := claim(t, db, kind, "w2"); again != nil {
		t.Fatal("a task under a live lease was claimed again")
	}
	time.Sleep(600 * time.Millisecond) // w1 stalls past its lease
	takeover := claim(t, db, kind, "w2")
	if takeover == nil || takeover.ID != id || takeover.Attempt != stalled.Attempt+1 {
		t.Fatalf("takeover = %+v, want task %d at attempt %d", takeover, id, stalled.Attempt+1)
	}
	if err := stalled.Renew(ctx, db); !errors.Is(err, scheduler.ErrLeaseLost) {
		t.Fatalf("stalled Renew = %v, want ErrLeaseLost", err)
	}
	if err := finish(ctx, db, stalled, "w1"); !errors.Is(err, scheduler.ErrLeaseLost) {
		t.Fatalf("stalled Complete = %v, want ErrLeaseLost", err)
	}
	if err := finish(ctx, db, takeover, "w2"); err != nil {
		t.Fatal(err)
	}
	var workers string
	if err := db.QueryRow(`SELECT string_agg(worker, ',') FROM results`).Scan(&workers); err != nil || workers != "w2" {
		t.Fatalf("results written by %q, %v; want only w2", workers, err)
	}
}

func TestWorkRenewsTheLease(t *testing.T) {
	db := setup(t)
	kind := scheduler.Kind{Name: "transfer", Lease: 300 * time.Millisecond, PerEnv: 1}
	enqueue(t, db, kind.Name, "prod")
	task := claim(t, db, kind, "w1")
	var stolen atomic.Bool
	err := scheduler.Work(t.Context(), db, task, func(ctx context.Context, task *scheduler.Task) error {
		for range 4 { // runs three times longer than the lease
			time.Sleep(250 * time.Millisecond)
			if other, err := scheduler.Claim(ctx, db, kind, "w2"); err != nil || other != nil {
				stolen.Store(true)
			}
		}
		return finish(ctx, db, task, "w1")
	})
	if err != nil || stolen.Load() {
		t.Fatalf("Work = %v, stolen = %v; want the lease kept for the whole run", err, stolen.Load())
	}
}

func TestUnknownExternalResultIsReconciledNotResent(t *testing.T) {
	db := setup(t)
	ctx := t.Context()
	kind := scheduler.Kind{Name: "notify", Lease: 300 * time.Millisecond, PerEnv: 1}
	sent := 0
	send := func(ref string) { sent++ }

	// The external handler: look for an earlier request before sending.
	handle := func(task *scheduler.Task) error {
		if task.ExternalRef != "" {
			// The external system cannot be asked about the request:
			// park it instead of sending a second time.
			return task.Reconcile(ctx, db, "上次请求结果未知："+task.ExternalRef)
		}
		ref := fmt.Sprintf("task-%d", task.ID)
		if err := task.StartExternal(ctx, db, ref); err != nil {
			return err
		}
		send(ref)
		return nil // crash before the result is recorded
	}

	sentID := enqueue(t, db, kind.Name, "prod")
	if err := handle(claim(t, db, kind, "w1")); err != nil {
		t.Fatal(err)
	}
	time.Sleep(450 * time.Millisecond)
	if err := handle(claim(t, db, kind, "w2")); err != nil {
		t.Fatal(err)
	}
	if s, ref := state(t, db, sentID); s != "reconcile" || ref != fmt.Sprintf("task-%d", sentID) || sent != 1 {
		t.Fatalf("state=%s ref=%s sent=%d, want reconcile with the reference kept and one send", s, ref, sent)
	}

	// A worker that died before any external call: retried, not reconciled.
	quietID := enqueue(t, db, kind.Name, "dev")
	if first := claim(t, db, kind, "w1"); first == nil || first.ID != quietID {
		t.Fatalf("claim = %+v, want task %d", first, quietID)
	}
	time.Sleep(450 * time.Millisecond)
	retry := claim(t, db, kind, "w2")
	if retry == nil || retry.ExternalRef != "" {
		t.Fatalf("retry = %+v, want the task again with no external reference", retry)
	}
	if err := finish(ctx, db, retry, "w2"); err != nil {
		t.Fatal(err)
	}
	if s, _ := state(t, db, quietID); s != "done" {
		t.Fatalf("state = %s, want done", s)
	}
}

func TestRetryWaits(t *testing.T) {
	db := setup(t)
	kind := scheduler.Kind{Name: "collect", Lease: 10 * time.Second, PerEnv: 1}
	enqueue(t, db, kind.Name, "prod")
	task := claim(t, db, kind, "w1")
	if err := task.Retry(t.Context(), db, time.Hour, errors.New("target busy")); err != nil {
		t.Fatal(err)
	}
	if again := claim(t, db, kind, "w1"); again != nil {
		t.Fatal("a task retried in an hour was claimed now")
	}
}
