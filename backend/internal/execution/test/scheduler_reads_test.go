package execution_test

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"testing"
	"time"

	"hiops/internal/execution"
	"hiops/internal/scheduler"
)

func eachTerminalTarget(f func(context.Context, *sql.Tx, execution.Run, execution.Step, execution.Target) error) execution.TargetsTerminalFunc {
	return func(ctx context.Context, tx *sql.Tx, run execution.Run, items []execution.TerminalTarget) error {
		for _, it := range items {
			if err := f(ctx, tx, run, *it.Step, *it.Target); err != nil {
				return err
			}
		}
		return nil
	}
}

func TestRunTerminalCallbackSnapshotPostgres(t *testing.T) {
	for _, mode := range []string{"completed", "failed prerequisite"} {
		t.Run(mode, func(t *testing.T) {
			s := admissionService(t)
			req := admissionRequest(t, []string{"one"})
			req.Steps[0].Policy = execution.StepPolicy{}
			child := admissionRequest(t, []string{"two"}).Steps[0]
			child.Key = "child"
			child.DependsOn = []string{"apply"}
			req.Steps = append(req.Steps, child)
			if mode == "failed prerequisite" {
				s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(execution.DispatchRequest) (execution.DispatchResult, error) {
					return execution.DispatchResult{Status: execution.StatusFailed, Done: true, Message: "failure"}, nil
				}})
			}
			run, err := s.CreateRun(t.Context(), req)
			if err != nil {
				t.Fatal(err)
			}
			finished, targets := 0, 0
			s.OnTargetsTerminal = eachTerminalTarget(func(_ context.Context, _ *sql.Tx, _ execution.Run, _ execution.Step, tgt execution.Target) error {
				targets++
				if len(tgt.Attempts) != tgt.AttemptCount || tgt.FinishedAt == nil {
					t.Errorf("target history missing for %s", tgt.TargetKey)
				}
				return nil
			})
			s.OnRunTerminal = func(ctx context.Context, tx *sql.Tx, final execution.Run) error {
				finished++
				current, err := s.GetRunTx(ctx, tx, run.EnvID, run.ID)
				if err != nil {
					return err
				}
				if !reflect.DeepEqual(final, current) {
					t.Errorf("callback differs from ledger: run updated=%v/%v last step finished=%v/%v", final.UpdatedAt, current.UpdatedAt, final.Steps[1].FinishedAt, current.Steps[1].FinishedAt)
				}
				return nil
			}
			for i := 0; i < 3 && !execution.IsTerminalStatus(run.Status); i++ {
				run = advanceProbe(t, s, run)
			}
			if finished != 1 || targets != 2 {
				t.Errorf("terminal callbacks: runs=%d targets=%d", finished, targets)
			}
		})
	}
}

func benchmarkAdvance(b *testing.B, req execution.CreateRunRequest) {
	s := admissionService(b)
	s.OnTargetsTerminal = eachTerminalTarget(func(_ context.Context, _ *sql.Tx, _ execution.Run, _ execution.Step, tgt execution.Target) error {
		if tgt.Status != execution.StatusSucceeded || len(tgt.Attempts) != 1 {
			return fmt.Errorf("incorrect history: status=%s attempts=%d", tgt.Status, len(tgt.Attempts))
		}
		return nil
	})
	s.OnRunTerminal = func(context.Context, *sql.Tx, execution.Run) error { return nil }
	b.ReportAllocs()
	for b.Loop() {
		b.StopTimer()
		run, err := s.CreateRun(b.Context(), req)
		if err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
		for range req.Steps {
			if _, err := s.AdvanceRun(b.Context(), run.ID); err != nil {
				b.Fatal(err)
			}
		}
		b.StopTimer()
		final, err := s.GetRun(b.Context(), run.EnvID, run.ID)
		if err != nil || final.Status != execution.StatusSucceeded {
			b.Fatalf("status=%s err=%v", final.Status, err)
		}
		b.StartTimer()
	}
}

func BenchmarkAdvanceTargetsPostgres(b *testing.B) {
	for _, n := range []int{1, 100, 1000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			req := admissionRequest(b, cancelHosts(n))
			req.Steps[0].Policy = execution.StepPolicy{}
			benchmarkAdvance(b, req)
		})
	}
}

func BenchmarkAdvanceStepsPostgres(b *testing.B) {
	for _, n := range []int{1, 20, 100} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			req := admissionRequest(b, nil)
			req.Steps = nil
			for i := 0; i < n; i++ {
				st := execution.StepSpec{Key: fmt.Sprintf("step-%03d", i), Name: "控制", ExecutorType: "startStep"}
				if i > 0 {
					st.DependsOn = []string{req.Steps[i-1].Key}
				}
				req.Steps = append(req.Steps, st)
			}
			benchmarkAdvance(b, req)
		})
	}
}

func dueProbe(t *testing.T, s *execution.Service, host, envID string, age int) execution.Run {
	t.Helper()
	req := admissionRequest(t, []string{host})
	req.EnvID = envID
	run, err := s.CreateRun(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	retrySQL(t, s, `UPDATE exec_runs SET due=statement_timestamp()-$2::int * interval '1 minute' WHERE id=$1`, run.ID, age)
	return run
}

func checkScheduled(t *testing.T, s *execution.Service, run execution.Run, want string) {
	t.Helper()
	current, err := s.GetRun(t.Context(), run.EnvID, run.ID)
	if err != nil || current.Status != want {
		t.Fatalf("%s status=%s want=%s err=%v", run.Steps[0].Targets[0].TargetKey, current.Status, want, err)
	}
}

func TestAdvanceBatchSkipsBusyPostgres(t *testing.T) {
	for _, mode := range []string{"advisory", "row", "all environments"} {
		t.Run(mode, func(t *testing.T) {
			s := admissionService(t)
			locked := dueProbe(t, s, "blocked", "main", 5)
			ready := dueProbe(t, s, "ready", "main", 3)
			retrySQL(t, s, "INSERT INTO env_environments(id,name) VALUES ('other','另一个环境')")
			other := dueProbe(t, s, "other", "other", 4)
			later := dueProbe(t, s, "later", "main", -60)
			tx, err := s.DB.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if mode == "row" {
				_, err = tx.ExecContext(t.Context(), `SELECT id FROM exec_runs WHERE id=$1 FOR UPDATE`, locked.ID)
			} else {
				err = execution.LockRunTx(t.Context(), tx, locked.EnvID, locked.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			selected := "main"
			if mode == "all environments" {
				selected = ""
				ready, other = other, ready
			}
			// Release the lock only after the batch returns. A waiting worker
			// cannot run the next due execution before this deadline.
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			cfg := execution.AdvanceConfig{BatchSize: 1, Concurrency: 2}
			n, err := s.AdvanceBatch(ctx, selected, cfg)
			if err != nil || n != 1 || ctx.Err() != nil {
				t.Fatalf("blocked first execution stalled batch n=%d err=%v ctx=%v", n, err, ctx.Err())
			}
			checkScheduled(t, s, locked, execution.StatusPending)
			checkScheduled(t, s, ready, execution.StatusSucceeded)
			checkScheduled(t, s, other, execution.StatusPending)
			checkScheduled(t, s, later, execution.StatusPending)
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			if n, err = s.AdvanceBatch(ctx, selected, cfg); err != nil || n != 1 {
				t.Fatalf("after unlock n=%d err=%v", n, err)
			}
			checkScheduled(t, s, locked, execution.StatusSucceeded)
			checkScheduled(t, s, other, execution.StatusPending)
		})
	}
}

func TestAdvanceBatchRechecksDuePostgres(t *testing.T) {
	s := admissionService(t)
	first := dueProbe(t, s, "first", "main", 6)
	moved := dueProbe(t, s, "moved", "main", 5)
	next := dueProbe(t, s, "next", "main", 4)
	extra := dueProbe(t, s, "extra", "main", 3)
	var sent []string
	s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
		sent = append(sent, d.TargetKey)
		if d.RunID == first.ID {
			_, err := s.DB.ExecContext(t.Context(), `UPDATE exec_runs SET due=statement_timestamp()+interval '1 hour' WHERE id=$1`, moved.ID)
			if err != nil {
				t.Error(err)
			}
		}
		return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded}, nil
	}})
	n, err := s.AdvanceBatch(t.Context(), "main", execution.AdvanceConfig{BatchSize: 2, Concurrency: 1})
	if err != nil || n != 2 || !reflect.DeepEqual(sent, []string{"first", "next"}) {
		t.Fatalf("stale selection n=%d sent=%v err=%v", n, sent, err)
	}
	checkScheduled(t, s, moved, execution.StatusPending)
	checkScheduled(t, s, next, execution.StatusSucceeded)
	checkScheduled(t, s, extra, execution.StatusPending)
	// Direct advancement is explicit and need not wait for the next poll.
	if _, err := s.AdvanceRun(t.Context(), moved.ID); err != nil {
		t.Fatal(err)
	}
	checkScheduled(t, s, moved, execution.StatusSucceeded)
}

// A second scheduler must make progress while the first is still writing
// its terminal callback. Both share a small pool with one spare connection.
func TestAdvanceBatchConcurrentPostgres(t *testing.T) {
	s := admissionService(t)
	s.DB.SetMaxOpenConns(2)
	peer := execution.NewService(execution.Options{DB: s.DB, Registry: s.Registry})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req := admissionRequest(t, []string{"one"})
	req.Steps = []execution.StepSpec{{Key: "start", ExecutorType: "startStep"}}
	first, err := s.CreateRun(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	retrySQL(t, s, `UPDATE exec_runs SET due=statement_timestamp()-interval '10 minutes' WHERE id=$1`, first.ID)
	second := dueProbe(t, s, "next", first.EnvID, 5)
	ready, release := make(chan struct{}), make(chan struct{})
	s.OnRunTerminal = func(_ context.Context, _ *sql.Tx, r execution.Run) error {
		if r.ID != first.ID {
			return fmt.Errorf("unexpected first run")
		}
		close(ready)
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	cfg := execution.AdvanceConfig{BatchSize: 1, Concurrency: 1}
	done := make(chan error, 1)
	go func() {
		n, err := s.AdvanceBatch(ctx, first.EnvID, cfg)
		if err == nil && n != 1 {
			err = fmt.Errorf("first batch size=%d", n)
		}
		done <- err
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("first scheduler returned before callback: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	n, peerErr := peer.AdvanceBatch(ctx, first.EnvID, cfg)
	close(release)
	if err := <-done; err != nil || n != 1 || peerErr != nil {
		t.Fatalf("first=%v peer count=%d err=%v", err, n, peerErr)
	}
	for _, run := range []execution.Run{first, second} {
		checkScheduled(t, s, run, execution.StatusSucceeded)
		var attempts int
		if err := s.DB.QueryRowContext(ctx, `SELECT count(*) FROM exec_attempts WHERE run_id=$1`, run.ID).Scan(&attempts); err != nil || attempts != 1 {
			t.Fatalf("attempts=%d err=%v", attempts, err)
		}
	}
}

// The first 128 environments already have active poll tasks. They must not
// starve the following ones or cost two extra round trips per environment.
func TestExecutionPollerBacklogPostgres(t *testing.T) {
	s, count := countedExecution(t)
	retrySQL(t, s, `
 INSERT INTO env_environments(id,name) SELECT 'busy-'||i,'busy-'||i FROM generate_series(1,128) AS i;
 INSERT INTO env_environments(id,name) VALUES ('z-ready','就绪'),('z-later','等候');
 INSERT INTO exec_runs(id,environment_id,kind)
 SELECT 'run-'||i,'busy-'||i,'template' FROM generate_series(1,128) AS i;
 INSERT INTO scheduler_tasks(kind,environment_id,dedupe_key,state)
 SELECT 'execution.advance',environment_id,'poll:'||environment_id,'reconcile' FROM exec_runs;`)
	ready := dueProbe(t, s, "first", "z-ready", 1)
	also := dueProbe(t, s, "second", "z-ready", 1)
	later := dueProbe(t, s, "later", "z-later", -60)
	runner := scheduler.NewRunner(s.DB)
	if err := s.RegisterScheduledTasks(runner); err != nil {
		t.Fatal(err)
	}
	count.calls.Store(0)
	processed, err := runner.ProcessKindOnceForTest(t.Context(), execution.KindExecutionAdvance)
	calls := count.calls.Load()
	t.Logf("128 existing active environments + one ready: processed=%t driver calls=%d", processed, calls)
	if err != nil || !processed || calls > 72 {
		t.Fatalf("ready environment missed or excessive lookups: processed=%t calls=%d err=%v", processed, calls, err)
	}
	checkScheduled(t, s, ready, execution.StatusSucceeded)
	checkScheduled(t, s, also, execution.StatusSucceeded)
	checkScheduled(t, s, later, execution.StatusPending)
	count.calls.Store(0)
	if again, err := runner.ProcessKindOnceForTest(t.Context(), execution.KindExecutionAdvance); err != nil || again || count.calls.Load() > 8 {
		t.Fatalf("idle repeat processed=%v calls=%d err=%v", again, count.calls.Load(), err)
	}
	var all, active, finished int
	if err := s.DB.QueryRowContext(t.Context(), `SELECT count(*),count(*) FILTER(WHERE state='reconcile'),
   count(*) FILTER(WHERE environment_id='z-ready' AND state='done' AND dedupe_key='poll:z-ready' AND kind='execution.advance') FROM scheduler_tasks`).Scan(&all, &active, &finished); err != nil || all != 129 || active != 128 || finished != 1 {
		t.Fatalf("tasks=%d active=%d finished=%d err=%v", all, active, finished, err)
	}
}
