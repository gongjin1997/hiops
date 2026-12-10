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

	"hiops/internal/scheduler"
	"hiops/internal/testkit"
)

func setupSchedulerDB(t *testing.T) *sql.DB {
	t.Helper()
	db := testkit.Postgres(t)
	if _, err := db.Exec(scheduler.Schema + `CREATE TABLE test_results (task bigint NOT NULL, worker text NOT NULL);`); err != nil {
		t.Fatal(err)
	}
	return db
}

func finishTask(ctx context.Context, db *sql.DB, task *scheduler.Task, worker string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO test_results (task, worker) VALUES ($1, $2)`, task.ID, worker); err != nil {
		return err
	}
	if err := task.Complete(ctx, tx); err != nil {
		return err
	}
	return tx.Commit()
}

func TestTwoRunnersExecuteEachTaskExactlyOnce(t *testing.T) {
	db := setupSchedulerDB(t)
	db.SetMaxOpenConns(24)

	const total = 48
	for i := range total {
		_, created, err := scheduler.Enqueue(t.Context(), db, scheduler.EnqueueInput{
			Kind:    "sample.work",
			Env:     fmt.Sprintf("env-%d", i%4),
			Payload: map[string]any{"idx": i},
		})
		if err != nil || !created {
			t.Fatalf("enqueue %d: created=%v err=%v", i, created, err)
		}
	}

	var executed atomic.Int32
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	makeRunner := func(name string) *scheduler.Runner {
		r := scheduler.NewRunner(db, name)
		if err := r.Register(scheduler.Registration{
			Kind: scheduler.Kind{
				Name:         "sample.work",
				PollInterval: 30 * time.Millisecond,
				Lease:        5 * time.Second,
				PerEnv:       4,
				Workers:      2,
			},
			Handle: func(ctx context.Context, task *scheduler.Task) error {
				if err := finishTask(ctx, db, task, name); err != nil {
					return err
				}
				if executed.Add(1) == total {
					cancel()
				}
				return nil
			},
		}); err != nil {
			t.Fatal(err)
		}
		return r
	}

	r1 := makeRunner("runner-1")
	r2 := makeRunner("runner-2")
	var wg sync.WaitGroup
	wg.Go(func() { r1.Run(ctx) })
	wg.Go(func() { r2.Run(ctx) })

	doneCh := make(chan struct{})
	go func() {
		wg.Wait()
		close(doneCh)
	}()
	select {
	case <-doneCh:
	case <-time.After(15 * time.Second):
		cancel()
		t.Fatalf("timed out waiting for two runners: executed=%d/%d", executed.Load(), total)
	}

	var done, rows, distinct int
	if err := db.QueryRow(`SELECT
 (SELECT count(*) FROM scheduler_tasks WHERE state='done'),
 (SELECT count(*) FROM test_results),
 (SELECT count(DISTINCT task) FROM test_results)`).Scan(&done, &rows, &distinct); err != nil {
		t.Fatal(err)
	}
	if done != total || rows != total || distinct != total {
		t.Fatalf("done=%d rows=%d distinct=%d; want %d each", done, rows, distinct, total)
	}
}

func TestPerEnvLimitUnderConcurrentClaimsAndDedupe(t *testing.T) {
	db := setupSchedulerDB(t)
	db.SetMaxOpenConns(20)
	kind := scheduler.Kind{Name: "deploy.stack", PollInterval: time.Second, Lease: 10 * time.Second, PerEnv: 1}

	// Dedupe key prevents duplicate active tasks.
	id1, created1, err := scheduler.Enqueue(t.Context(), db, scheduler.EnqueueInput{
		Kind: kind.Name, Env: "prod", DedupeKey: "stack-1",
	})
	if err != nil || !created1 || id1 <= 0 {
		t.Fatalf("first deduped enqueue: id=%d created=%v err=%v", id1, created1, err)
	}
	idDup, createdDup, err := scheduler.Enqueue(t.Context(), db, scheduler.EnqueueInput{
		Kind: kind.Name, Env: "prod", DedupeKey: "stack-1",
	})
	if err != nil || createdDup || idDup != 0 {
		t.Fatalf("duplicate active enqueue must be ignored: id=%d created=%v err=%v", idDup, createdDup, err)
	}

	// Concurrent claims in one environment strictly respect PerEnv=1.
	for i := range 6 {
		if _, _, err := scheduler.Enqueue(t.Context(), db, scheduler.EnqueueInput{
			Kind: kind.Name, Env: "prod", Payload: map[string]any{"n": i},
		}); err != nil {
			t.Fatal(err)
		}
	}
	start := make(chan struct{})
	var claimed atomic.Int32
	var claimedTask atomic.Pointer[scheduler.Task]
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			<-start
			task, err := scheduler.Claim(t.Context(), db, kind, fmt.Sprintf("w-%d", w))
			if err != nil {
				t.Error(err)
				return
			}
			if task != nil {
				claimed.Add(1)
				claimedTask.Store(task)
			}
		})
	}
	close(start)
	wg.Wait()
	if n := claimed.Load(); n != 1 {
		t.Fatalf("claimed %d tasks in same env with PerEnv=1, want 1", n)
	}

	// After completing stack-1, dedupe key can be enqueued again.
	first := claimedTask.Load()
	if first == nil || first.ID != id1 {
		t.Fatalf("expected stack-1 (%d) claimed first, got %+v", id1, first)
	}
	if err := finishTask(t.Context(), db, first, "w-first"); err != nil {
		t.Fatal(err)
	}
	idAgain, createdAgain, err := scheduler.Enqueue(t.Context(), db, scheduler.EnqueueInput{
		Kind: kind.Name, Env: "prod", DedupeKey: "stack-1",
	})
	if err != nil || !createdAgain || idAgain == id1 {
		t.Fatalf("re-enqueue after done failed: id=%d created=%v err=%v", idAgain, createdAgain, err)
	}
}

func TestLeaseRenewalExpiredTakeoverFencingAndExternalReconcile(t *testing.T) {
	db := setupSchedulerDB(t)
	ctx := t.Context()

	// 1. Work renews lease across multiple lease intervals.
	longKind := scheduler.Kind{Name: "long.job", PollInterval: time.Second, Lease: 300 * time.Millisecond, PerEnv: 1}
	if _, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{Kind: longKind.Name, Env: "prod"}); err != nil {
		t.Fatal(err)
	}
	task, err := scheduler.Claim(ctx, db, longKind, "w1")
	if err != nil || task == nil {
		t.Fatalf("claim long task: %+v %v", task, err)
	}
	var stolen atomic.Bool
	if err := scheduler.Work(ctx, db, task, func(ctx context.Context, tk *scheduler.Task) error {
		for range 4 {
			time.Sleep(180 * time.Millisecond)
			other, err := scheduler.Claim(ctx, db, longKind, "w2")
			if err != nil || other != nil {
				stolen.Store(true)
			}
		}
		return finishTask(ctx, db, tk, "w1")
	}); err != nil || stolen.Load() {
		t.Fatalf("Work failed or lease stolen: err=%v stolen=%v", err, stolen.Load())
	}

	// 2. Crash after StartExternal -> lease expires -> next worker reconciles WITHOUT resending.
	extKind := scheduler.Kind{Name: "ext.notify", PollInterval: time.Second, Lease: 250 * time.Millisecond, PerEnv: 1}
	extID, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{Kind: extKind.Name, Env: "prod"})
	if err != nil {
		t.Fatal(err)
	}
	var externalCalls atomic.Int32
	runExt := func(tk *scheduler.Task, crashAfterSend bool) error {
		if tk.ExternalRef != "" {
			return tk.Reconcile(ctx, db, "上次外部调用结果未知："+tk.ExternalRef)
		}
		ref := fmt.Sprintf("ext-req-%d", tk.ID)
		if err := tk.StartExternal(ctx, db, ref); err != nil {
			return err
		}
		externalCalls.Add(1)
		if crashAfterSend {
			return nil // simulate process crash before committing result
		}
		return finishTask(ctx, db, tk, "worker")
	}

	stalled, err := scheduler.Claim(ctx, db, extKind, "dead-worker")
	if err != nil || stalled == nil {
		t.Fatalf("claim ext: %+v %v", stalled, err)
	}
	if err := runExt(stalled, true); err != nil {
		t.Fatal(err)
	}
	time.Sleep(350 * time.Millisecond)

	// Takeover sees ExternalRef and parks as reconcile without second external call.
	takeover, err := scheduler.Claim(ctx, db, extKind, "live-worker")
	if err != nil || takeover == nil || takeover.Attempt != stalled.Attempt+1 {
		t.Fatalf("takeover = %+v, err=%v", takeover, err)
	}
	// Stalled worker must be fenced from writing results or renewing.
	if err := stalled.Renew(ctx, db); !errors.Is(err, scheduler.ErrLeaseLost) {
		t.Fatalf("stalled Renew = %v, want ErrLeaseLost", err)
	}
	if err := finishTask(ctx, db, stalled, "dead-worker"); !errors.Is(err, scheduler.ErrLeaseLost) {
		t.Fatalf("stalled finish = %v, want ErrLeaseLost", err)
	}
	if err := runExt(takeover, false); err != nil {
		t.Fatal(err)
	}
	if externalCalls.Load() != 1 {
		t.Fatalf("external call count = %d, want exactly 1 (never resent after crash)", externalCalls.Load())
	}
	var st, ref, lastErr string
	if err := db.QueryRow(`SELECT state, COALESCE(external_ref,''), last_error FROM scheduler_tasks WHERE id=$1`, extID).
		Scan(&st, &ref, &lastErr); err != nil {
		t.Fatal(err)
	}
	if st != scheduler.StateReconcile || ref != fmt.Sprintf("ext-req-%d", extID) {
		t.Fatalf("ext task state=%q ref=%q err=%q; want reconcile with preserved ref", st, ref, lastErr)
	}

	// 3. Crash BEFORE StartExternal -> lease expires -> retried cleanly and succeeds.
	quietID, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{Kind: extKind.Name, Env: "dev"})
	if err != nil {
		t.Fatal(err)
	}
	firstQuiet, err := scheduler.Claim(ctx, db, extKind, "dead-worker")
	if err != nil || firstQuiet == nil || firstQuiet.ID != quietID {
		t.Fatalf("claim quiet: %+v %v", firstQuiet, err)
	}
	time.Sleep(350 * time.Millisecond)
	retryQuiet, err := scheduler.Claim(ctx, db, extKind, "live-worker")
	if err != nil || retryQuiet == nil || retryQuiet.ID != quietID || retryQuiet.ExternalRef != "" {
		t.Fatalf("retry quiet: %+v %v", retryQuiet, err)
	}
	if err := finishTask(ctx, db, retryQuiet, "live-worker"); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT state FROM scheduler_tasks WHERE id=$1`, quietID).Scan(&st); err != nil || st != scheduler.StateDone {
		t.Fatalf("quiet task state=%q err=%v, want done", st, err)
	}
}

func TestQueryStatusAndCleanupDoneTasks(t *testing.T) {
	db := setupSchedulerDB(t)
	ctx := t.Context()

	k1 := scheduler.Kind{Name: "alpha.check", PollInterval: 5 * time.Second, Lease: 60 * time.Second, PerEnv: 2}
	k2 := scheduler.Kind{Name: "beta.sync", PollInterval: 10 * time.Second, Lease: 30 * time.Second, PerEnv: 1}

	// Enqueue one overdue task, one failed task, one done task backdated.
	if _, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{
		Kind:     k1.Name,
		Env:      "main",
		RunAfter: time.Now().Add(-3 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	failID, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{
		Kind: k1.Name, Env: "main", MaxAttempts: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Claim and fail failID (put overdue task slightly later or claim twice).
	t1, _ := scheduler.Claim(ctx, db, k1, "w1")
	t2, _ := scheduler.Claim(ctx, db, k1, "w1")
	if t1 == nil || t2 == nil {
		t.Fatalf("expected 2 claimed tasks, got %+v %+v", t1, t2)
	}
	// Put t1 back as overdue queued, fail t2.
	if t1.ID == failID {
		t1, t2 = t2, t1
	}
	if err := t2.Fail(ctx, db, errors.New("upstream returned 503")); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE scheduler_tasks SET state='queued', lease_owner=NULL, lease_until=NULL, run_after=clock_timestamp()-interval '4 seconds' WHERE id=$1`, t1.ID); err != nil {
		t.Fatal(err)
	}

	// Add an old done task to test CleanupDoneTasks.
	doneID, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{Kind: k2.Name, Env: "main"})
	if err != nil {
		t.Fatal(err)
	}
	dt, err := scheduler.Claim(ctx, db, k2, "w1")
	if err != nil || dt == nil {
		t.Fatalf("claim done task: %+v %v", dt, err)
	}
	if err := dt.CompleteDB(ctx, db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE scheduler_tasks SET finished_at=clock_timestamp()-interval '10 days' WHERE id=$1`, doneID); err != nil {
		t.Fatal(err)
	}

	report, err := scheduler.QueryStatus(ctx, db, []scheduler.Kind{k1, k2})
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Kinds) != 2 {
		t.Fatalf("expected 2 kinds in status report, got %d", len(report.Kinds))
	}
	alpha := report.Kinds[0]
	if alpha.Name != k1.Name || alpha.QueuedCount != 1 || alpha.DueQueuedCount != 1 || alpha.MaxLagSeconds < 3.0 || alpha.FailedCount24h != 1 || len(alpha.RecentFailures) != 1 || alpha.RecentFailures[0].LastError != "upstream returned 503" {
		t.Fatalf("unexpected alpha status: %+v", alpha)
	}

	removed, err := scheduler.CleanupDoneTasks(ctx, db, 7*24*time.Hour, 100)
	if err != nil || removed != 1 {
		t.Fatalf("CleanupDoneTasks removed=%d err=%v, want 1", removed, err)
	}
}
