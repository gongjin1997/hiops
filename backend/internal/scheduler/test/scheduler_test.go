package scheduler_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lib/pq"

	"hiops/internal/scheduler"
	"hiops/internal/testkit"
)

func setupSchedulerDB(t *testing.T) *sql.DB {
	t.Helper()
	db := testkit.Platform(t)
	if _, err := db.Exec(`CREATE TABLE test_results (task bigint NOT NULL, worker text NOT NULL);`); err != nil {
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
		r := scheduler.NewRunner(db)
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

	// Use the PostgreSQL clock and a confirmed extension past the original
	// deadline. A short sleep relative to a lease cannot prove a renewal.
	longKind := scheduler.Kind{Name: "long.job", PollInterval: time.Second, Lease: 1500 * time.Millisecond, PerEnv: 1}
	if _, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{Kind: longKind.Name, Env: "prod"}); err != nil {
		t.Fatal(err)
	}
	task, err := scheduler.Claim(ctx, db, longKind, "w1")
	if err != nil || task == nil {
		t.Fatalf("claim long task: %+v %v", task, err)
	}
	var initial time.Time
	if err = db.QueryRowContext(ctx, "SELECT lease_until FROM scheduler_tasks WHERE id=$1", task.ID).Scan(&initial); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.Work(ctx, db, task, func(ctx context.Context, tk *scheduler.Task) error {
		limit, stop := context.WithTimeout(ctx, 10*time.Second)
		defer stop()
		for {
			var extended bool
			err := db.QueryRowContext(limit, `SELECT clock_timestamp()>$2 AND lease_until>$2+interval '1 second'
			 AND lease_until>clock_timestamp() AND attempts=1
			 FROM scheduler_tasks WHERE id=$1`, tk.ID, initial).Scan(&extended)
			if err != nil {
				return fmt.Errorf("waiting for lease extension: %w", err)
			}
			if extended {
				break
			}
			select {
			case <-limit.Done():
				return fmt.Errorf("waiting for lease extension: %w", limit.Err())
			case <-time.After(50 * time.Millisecond):
			}
		}
		other, err := scheduler.Claim(ctx, db, longKind, "w2")
		if err != nil || other != nil {
			return fmt.Errorf("claim after original lease: %+v %v", other, err)
		}
		return finishTask(ctx, db, tk, "w1")
	}); err != nil {
		t.Fatalf("work with renewed lease: %v", err)
	}

	expire := func(tk *scheduler.Task) {
		t.Helper()
		res, err := db.ExecContext(ctx, `UPDATE scheduler_tasks SET lease_until=clock_timestamp()-interval '1 second'
WHERE id=$1 AND state='running' AND attempts=$2`, tk.ID, tk.Attempt)
		if err != nil {
			t.Fatal(err)
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			t.Fatalf("expire task %d: %d %v", tk.ID, n, err)
		}
	}

	// 2. Crash after StartExternal -> lease expires -> next worker reconciles WITHOUT resending.
	extKind := scheduler.Kind{Name: "ext.notify", PollInterval: time.Second, Lease: 30 * time.Second, PerEnv: 1}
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
	expire(stalled)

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
	if st != "reconcile" || ref != fmt.Sprintf("ext-req-%d", extID) {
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
	expire(firstQuiet)
	retryQuiet, err := scheduler.Claim(ctx, db, extKind, "live-worker")
	if err != nil || retryQuiet == nil || retryQuiet.ID != quietID || retryQuiet.ExternalRef != "" {
		t.Fatalf("retry quiet: %+v %v", retryQuiet, err)
	}
	if err := finishTask(ctx, db, retryQuiet, "live-worker"); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT state FROM scheduler_tasks WHERE id=$1`, quietID).Scan(&st); err != nil || st != "done" {
		t.Fatalf("quiet task state=%q err=%v, want done", st, err)
	}
}

func TestQueryStatusAndCleanupDoneTasks(t *testing.T) {
	db := setupSchedulerDB(t)
	ctx := t.Context()

	k1 := scheduler.Kind{Name: "alpha.check", PollInterval: 5 * time.Second, Lease: 60 * time.Second, PerEnv: 2}
	k2 := scheduler.Kind{Name: "beta.sync", PollInterval: 10 * time.Second, Lease: 30 * time.Second, PerEnv: 1}

	// Enqueue one overdue task, one failed task, one done task backdated.
	if _, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{Kind: k1.Name, Env: "main"}); err != nil {
		t.Fatal(err)
	}
	failID, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{Kind: k1.Name, Env: "main"})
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
	if err := dt.Complete(ctx, db); err != nil {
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

// TestSchedulerPanicIsolationAndMaxAttemptsPostgres verifies Issue 20b & Issue 27d:
//   - Handler panics are recovered and logged without exiting the process.
//   - Sibling environments/tasks continue executing normally.
//   - Per-object tasks stop being claimed once they hit MaxAttempts
//     and appear as failed in QueryStatus.
//   - Crashed tasks whose lease expired at max attempts transition to failed instead of reclaiming.
func TestSchedulerPanicIsolationAndMaxAttemptsPostgres(t *testing.T) {
	ctx := t.Context()
	db := setupSchedulerDB(t)

	k := scheduler.Kind{
		Name:         "test.panic_isolated",
		PollInterval: 20 * time.Millisecond,
		Lease:        2 * time.Second,
		PerEnv:       1,
		Workers:      1,
		MaxAttempts:  3,
	}
	r := scheduler.NewRunner(db)
	var badAttempts, goodAttempts atomic.Int32
	if err := r.Register(scheduler.Registration{
		Kind: k,
		Handle: func(ctx context.Context, task *scheduler.Task) error {
			if task.Env == "env-bad" {
				badAttempts.Add(1)
				panic("simulated handler crash on bad payload")
			}
			goodAttempts.Add(1)
			return task.Complete(ctx, db)
		},
	}); err != nil {
		t.Fatal(err)
	}

	badID, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{Kind: k.Name, Env: "env-bad", DedupeKey: "bad-1"})
	if err != nil {
		t.Fatal(err)
	}
	goodID, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{Kind: k.Name, Env: "env-good", DedupeKey: "good-1"})
	if err != nil {
		t.Fatal(err)
	}

	// Execute until both tasks are processed across 3 retries for badID.
	for i := 0; i < 6; i++ {
		if _, err := db.ExecContext(ctx, `UPDATE scheduler_tasks SET run_after=clock_timestamp()-interval '1 second' WHERE state='queued'`); err != nil {
			t.Fatal(err)
		}
		_, _ = r.ProcessKindOnceForTest(ctx, k.Name)
	}

	if goodAttempts.Load() != 1 {
		t.Fatalf("expected healthy env-good task to succeed once despite sibling panic, got %d", goodAttempts.Load())
	}
	if badAttempts.Load() != 3 {
		t.Fatalf("expected panicking env-bad task to stop at MaxAttempts=3, got %d", badAttempts.Load())
	}

	var goodState, badState, badErr string
	if err := db.QueryRowContext(ctx, `SELECT state FROM scheduler_tasks WHERE id=$1`, goodID).Scan(&goodState); err != nil || goodState != "done" {
		t.Fatalf("expected good task done, got %q err=%v", goodState, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT state, last_error FROM scheduler_tasks WHERE id=$1`, badID).Scan(&badState, &badErr); err != nil || badState != "failed" {
		t.Fatalf("expected bad task permanently failed, got %q err=%v", badState, err)
	}
	if !strings.Contains(badErr, "panic") || !strings.Contains(badErr, "需人工处理") {
		t.Fatalf("expected bad task last_error to record panic and manual intervention hint, got %q", badErr)
	}

	// Subsequent Claim must never re-claim the failed task.
	extra, err := scheduler.Claim(ctx, db, k, "after-cap")
	if err != nil || extra != nil {
		t.Fatalf("expected nil claim after max attempts exhausted, got task=%+v err=%v", extra, err)
	}

	// Crashed task at attempts == max_attempts with expired lease transitions to failed on Claim.
	crashedID, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{Kind: k.Name, Env: "env-crash", DedupeKey: "crash-1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE scheduler_tasks SET state='running', attempts=3, lease_owner='dead', lease_until=clock_timestamp()-interval '5 seconds' WHERE id=$1`, crashedID); err != nil {
		t.Fatal(err)
	}
	reclaimed, err := scheduler.Claim(ctx, db, k, "sweeper")
	if err != nil || reclaimed != nil {
		t.Fatalf("expected exhausted crashed task NOT to be reclaimed, got task=%+v err=%v", reclaimed, err)
	}
	var crashedState string
	if err := db.QueryRowContext(ctx, `SELECT state FROM scheduler_tasks WHERE id=$1`, crashedID).Scan(&crashedState); err != nil || crashedState != "failed" {
		t.Fatalf("expected exhausted crashed task marked failed, got %q err=%v", crashedState, err)
	}

	report, err := scheduler.QueryStatus(ctx, db, []scheduler.Kind{k})
	if err != nil || len(report.Kinds) != 1 || report.Kinds[0].FailedCount24h != 2 {
		t.Fatalf("expected QueryStatus to report 2 failed tasks, got %+v err=%v", report, err)
	}
}

func TestEnvPollerPrunesOlderDoneRows(t *testing.T) {
	db := setupSchedulerDB(t)
	ctx := t.Context()

	var runs atomic.Int32
	r := scheduler.NewRunner(db)
	if err := scheduler.RegisterEnvPoller(r, scheduler.EnvPollerConfig{
		Name:         "test.poller",
		PollInterval: time.Second,
		Lease:        15 * time.Second,
		MaxBurst:     1,
		ListEnvs:     func(context.Context) []string { return []string{"main"} },
		HasWork:      func(context.Context, string) bool { return runs.Load() < 5 },
		Run: func(context.Context, string) (bool, error) {
			n := runs.Add(1)
			return n < 5, nil
		},
	}); err != nil {
		t.Fatal(err)
	}

	processed, err := r.DrainKindForTest(ctx, "test.poller", 10)
	if err != nil {
		t.Fatalf("DrainKindForTest failed: %v", err)
	}
	if processed != 5 || runs.Load() != 5 {
		t.Fatalf("expected 5 poll executions, got processed=%d runs=%d", processed, runs.Load())
	}
	var doneCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM scheduler_tasks WHERE kind='test.poller' AND environment_id='main' AND state='done'`).Scan(&doneCount); err != nil {
		t.Fatal(err)
	}
	if doneCount != 1 {
		t.Fatalf("expected only latest 1 done poll row kept after 5 runs, got %d", doneCount)
	}
}

func TestIdleWorkersWakeOnNewWorkNotice(t *testing.T) {
	db, dsn := testkit.PlatformDSN(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	// A slow poll makes the test discriminate between an actual notice and
	// a lucky timer tick without tying success to host scheduling latency.
	const kind = "sample.notify"
	handled := make(chan int64, 4)
	worker, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	worker.SetMaxOpenConns(1)
	var pid int
	if err = worker.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	r := scheduler.NewRunner(worker)
	if err := r.Register(scheduler.Registration{
		Kind: scheduler.Kind{Name: kind, PollInterval: time.Minute, Lease: 30 * time.Second, Workers: 1},
		Handle: func(_ context.Context, task *scheduler.Task) error {
			handled <- task.ID
			return nil
		},
	}); err != nil {
		t.Fatal(err)
	}
	r.EnableNotify(dsn)
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	// An empty Claim rolls back its transaction. Wait for that boundary
	// before each write so a startup or drain attempt cannot mask a lost wake.
	idle := func() {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			var ready bool
			if err := db.QueryRowContext(ctx, `SELECT
	      EXISTS (SELECT FROM pg_stat_activity WHERE datname=current_database() AND state='idle'
	        AND query LIKE 'LISTEN%' || $1 || '%')
	      AND EXISTS (SELECT FROM pg_stat_activity WHERE pid=$2 AND state='idle' AND query ILIKE 'rollback%')`,
				scheduler.NotifyChannel, pid).Scan(&ready); err != nil {
				t.Fatal(err)
			}
			if ready {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("listener or worker never became idle")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	expect := func(id int64) {
		t.Helper()
		select {
		case got := <-handled:
			if got != id {
				t.Fatalf("handled task %d, want %d", got, id)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("notice for task %d did not wake the worker before its next poll", id)
		}
	}
	idle()
	id, created, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{Kind: kind})
	if err != nil || !created {
		t.Fatalf("enqueue: created=%v err=%v", created, err)
	}
	expect(id)

	// Simulate a queued job that has been rescheduled for immediate execution.
	idle()
	id, _, err = scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{Kind: "sample.later"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.ExecContext(ctx, `UPDATE scheduler_tasks SET kind=$1,run_after=clock_timestamp() WHERE id=$2`, kind, id); err != nil {
		t.Fatal(err)
	}
	select {
	case got := <-handled:
		t.Fatalf("worker ran unannounced task %d", got)
	case <-time.After(150 * time.Millisecond):
	}
	if _, err = db.ExecContext(ctx, `SELECT pg_notify($1,$2)`, scheduler.NotifyChannel, kind); err != nil {
		t.Fatal(err)
	}
	expect(id)
}

func TestDedupedEnqueueStillReportsExisting(t *testing.T) {
	db := setupSchedulerDB(t)
	ctx := t.Context()
	in := scheduler.EnqueueInput{Kind: "sample.dedupe", DedupeKey: "k"}
	id, created, err := scheduler.Enqueue(ctx, db, in)
	if err != nil || !created || id == 0 {
		t.Fatalf("first enqueue: id=%d created=%v err=%v", id, created, err)
	}
	id, created, err = scheduler.Enqueue(ctx, db, in)
	if err != nil || created || id != 0 {
		t.Fatalf("duplicate enqueue: id=%d created=%v err=%v", id, created, err)
	}

	in.DedupeKey = " "
	var prev int64
	for range 2 {
		id, created, err = scheduler.Enqueue(ctx, db, in)
		if err != nil || !created || id == 0 || id == prev {
			t.Fatalf("无去重键的任务应分别插入 id=%d created=%v err=%v", id, created, err)
		}
		prev = id
	}
}

func TestNextIdleWaitBacksOffOnlyWithNotices(t *testing.T) {
	poll := 500 * time.Millisecond
	if got := scheduler.NextIdleWait(poll, poll, false); got != poll {
		t.Fatalf("without notices wait should stay at poll, got %v", got)
	}
	wait := poll
	for range 3 {
		wait = scheduler.NextIdleWait(wait, poll, true)
	}
	if wait != 4*time.Second {
		t.Fatalf("expected 4s after three idle rounds, got %v", wait)
	}
	for range 5 {
		wait = scheduler.NextIdleWait(wait, poll, true)
	}
	if wait != scheduler.IdleWaitCap {
		t.Fatalf("expected wait capped at %v, got %v", scheduler.IdleWaitCap, wait)
	}
	slow := 15 * time.Minute
	if got := scheduler.NextIdleWait(slow, slow, true); got != slow {
		t.Fatalf("kinds slower than the cap keep their interval, got %v", got)
	}
}

func TestEnvPollerReadyQueryPostgres(t *testing.T) {
	db, dsn := testkit.PlatformDSN(t)
	var err error
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	const kind = "test.batch.ready"
	if _, err := db.ExecContext(ctx, `
  ALTER TABLE scheduler_tasks ADD CHECK(environment_id<>'reject');
  INSERT INTO scheduler_tasks(kind,environment_id,dedupe_key,state,run_after,lease_until)
   SELECT 'test.batch.ready',s,'poll:'||s,s,now()+interval '1 day',now()+interval '1 day'
   FROM unnest(ARRAY['queued','running','reconcile']) s`); err != nil {
		t.Fatal(err)
	}
	r := scheduler.NewRunner(db)
	var seen []string
	cfg := scheduler.EnvPollerConfig{Name: kind, ReadyQuery: "SELECT env FROM ready_work", Run: func(_ context.Context, env string) (bool, error) {
		seen = append(seen, env)
		return false, nil
	}}
	if err := scheduler.RegisterEnvPoller(r, cfg); err != nil {
		t.Fatal(err)
	}
	cfg.ListEnvs = func(context.Context) []string { return []string{"second-source"} }
	if err := scheduler.RegisterEnvPoller(scheduler.NewRunner(db), cfg); err == nil {
		t.Fatal("accepted ambiguous poll sources")
	}
	if _, err = r.ProcessKindOnceForTest(ctx, kind); err == nil {
		t.Fatal("source read failure ignored")
	}
	if _, err = db.ExecContext(ctx, `CREATE TABLE ready_work(env text);
 INSERT INTO ready_work VALUES ('queued'),('running'),('reconcile'),('live'),(' live '),('live'),(''),(' '),(NULL),('reject')`); err != nil {
		t.Fatal(err)
	}
	if _, err = r.ProcessKindOnceForTest(ctx, kind); err == nil {
		t.Fatal("poll batch failure ignored")
	}
	var count int
	if err = db.QueryRowContext(ctx, "SELECT count(*) FROM scheduler_tasks").Scan(&count); err != nil || count != 3 {
		t.Fatalf("partial batch count=%d err=%v", count, err)
	}
	if _, err = db.ExecContext(ctx, "DELETE FROM ready_work WHERE env='reject'"); err != nil {
		t.Fatal(err)
	}
	listener := pq.NewListener(dsn, 10*time.Millisecond, time.Second, nil)
	defer listener.Close()
	if err = listener.Listen(scheduler.NotifyChannel); err != nil {
		t.Fatal(err)
	}
	processed, err := r.ProcessKindOnceForTest(ctx, kind)
	if err != nil || !processed || len(seen) != 1 || seen[0] != "live" {
		t.Fatalf("processed=%v seen=%v err=%v", processed, seen, err)
	}
	for {
		select {
		case msg := <-listener.Notify:
			if msg == nil || msg.Extra != kind {
				continue
			}
		case <-ctx.Done():
			t.Fatal("no wake-up after enqueue")
		}
		break
	}
	if _, err = db.ExecContext(ctx, "DELETE FROM ready_work WHERE btrim(env)='live'"); err != nil {
		t.Fatal(err)
	}
	if processed, err = r.ProcessKindOnceForTest(ctx, kind); err != nil || processed {
		t.Fatalf("duplicate active poll: %v err=%v", processed, err)
	}
	if err = db.QueryRowContext(ctx, "SELECT count(*) FROM scheduler_tasks").Scan(&count); err != nil || count != 4 {
		t.Fatalf("tasks=%d err=%v", count, err)
	}
}

// The task database remains available when the independent LISTEN connection
// cannot be opened. Polling and shutdown must both work in this state.
func TestRunnerStopsWhenNotifyUnavailable(t *testing.T) {
	db := setupSchedulerDB(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	handled := make(chan struct{}, 1)
	r := scheduler.NewRunner(db)
	if err := r.Register(scheduler.Registration{
		Kind:   scheduler.Kind{Name: "sample.offline", PollInterval: 25 * time.Millisecond, Lease: 10 * time.Second, Workers: 1},
		Handle: func(context.Context, *scheduler.Task) error { handled <- struct{}{}; return nil },
	}); err != nil {
		t.Fatal(err)
	}
	// A private empty directory has no PostgreSQL socket.
	r.EnableNotify("host=" + t.TempDir() + " sslmode=disable connect_timeout=1")
	done := make(chan struct{})
	go func() { defer close(done); r.Run(ctx) }()
	if _, created, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{Kind: "sample.offline"}); err != nil || !created {
		t.Fatalf("enqueue: %v %v", created, err)
	}
	select {
	case <-handled:
	case <-time.After(5 * time.Second):
		t.Fatal("listener outage disabled polling")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("runner blocked waiting for initial LISTEN after shutdown")
	}
}

func TestLatePollCleanupKeepsNewerCompletionPostgres(t *testing.T) {
	db := testkit.Platform(t)
	task := &scheduler.Task{Kind: "cleanup", Env: "main", DedupeKey: "poll:main"}
	const q = `INSERT INTO scheduler_tasks(kind,environment_id,dedupe_key,state) VALUES ('cleanup','main','poll:main','done') RETURNING id`
	var next int64
	if err := db.QueryRow(q).Scan(&task.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(q).Scan(&next); err != nil {
		t.Fatal(err)
	}
	latest := *task
	latest.ID = next
	scheduler.PruneOlderDonePolls(t.Context(), db, &latest)
	scheduler.PruneOlderDonePolls(t.Context(), db, task)
	var n int
	if err := db.QueryRow("SELECT count(*) FROM scheduler_tasks WHERE kind='cleanup' AND id=$1", next).Scan(&n); err != nil || n != 1 {
		t.Fatalf("迟到的清理删除了新结果 %d: %v", n, err)
	}
}
