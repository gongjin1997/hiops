package execution_test

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"hiops/internal/execution"
)

type cancelRecordingExecutor struct {
	customProbeExecutor
	mu      sync.Mutex
	cancels []execution.CancelRequest
}

func (e *cancelRecordingExecutor) Cancel(_ context.Context, req execution.CancelRequest) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cancels = append(e.cancels, req)
	return nil
}

func (e *cancelRecordingExecutor) cancelRefs() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []string
	for _, c := range e.cancels {
		out = append(out, c.ExternalRef)
	}
	return out
}

// TestCancelDuringDispatchPostgres checks P-04: a cancel that lands while a target's dispatch
// is still running keeps the target's lock, tells the node to stop once the dispatch returns,
// and a late dispatch result never overwrites a target that was already cancelled.
func TestCancelDuringDispatchPostgres(t *testing.T) {
	ctx := context.Background()
	th := newHarness(t)
	execSvc := th.srv.ExecutionService()

	entered := make(chan string, 4)
	release := make(chan execution.DispatchResult, 4)
	var queryDone sync.Map
	probe := &cancelRecordingExecutor{customProbeExecutor: customProbeExecutor{
		typ:   "raceProbe",
		hosts: true,
		hook: func(req execution.DispatchRequest) (execution.DispatchResult, error) {
			entered <- req.TargetKey
			return <-release, nil
		},
		qHook: func(req execution.QueryRequest) (execution.QueryResult, error) {
			if _, ok := queryDone.Load(req.TargetKey); ok {
				return execution.QueryResult{Done: true, Status: execution.StatusCancelled, Message: "node stopped"}, nil
			}
			return execution.QueryResult{Done: false, Status: execution.StatusRunning}, nil
		},
	}}
	execSvc.Registry.MustRegister(probe)

	newRun := func(name, host string) (execution.Run, chan error) {
		run, err := execSvc.CreateRun(ctx, execution.CreateRunRequest{
			EnvID: th.envID, Kind: execution.KindTemplate, Name: name, ServiceName: "svc-race", Actor: "admin",
			Steps: []execution.StepSpec{{Key: "s1", Name: "下发", ExecutorType: "raceProbe",
				Input: json.RawMessage(`{"hosts":["` + host + `"]}`), Policy: execution.StepPolicy{TimeoutSeconds: 300}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { _, err := execSvc.AdvanceRun(ctx, run.ID); done <- err }()
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("dispatch never started")
		}
		return run, done
	}
	lockHeld := func(runID, host string) bool {
		var n int
		if err := th.db.QueryRow(`SELECT count(*) FROM exec_target_locks WHERE run_id=$1 AND target_key=$2`, runID, host).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n > 0
	}
	target := func(runID string) (status, ref string) {
		if err := th.db.QueryRow(`SELECT status, external_ref FROM exec_targets WHERE run_id=$1`, runID).Scan(&status, &ref); err != nil {
			t.Fatal(err)
		}
		return
	}

	// 1. Cancel while this process is still dispatching: the target waits for the node, the
	// lock stays, and the node gets a Cancel as soon as the dispatch returns its reference.
	run1, done1 := newRun("race-1", "h1")
	if _, err := execSvc.CancelRun(ctx, th.envID, run1.ID, execution.ResolutionInput{Rationale: "测试取消"}); err != nil {
		t.Fatal(err)
	}
	if st, _ := target(run1.ID); st != execution.StatusUnconfirmed {
		t.Fatalf("target cancelled mid-dispatch should wait for the node, got %s", st)
	}
	if !lockHeld(run1.ID, "h1") {
		t.Fatal("lock released while the dispatch was still running")
	}
	release <- execution.DispatchResult{Done: false, Status: execution.StatusRunning, ExternalRef: "job-h1"}
	if err := <-done1; err != nil {
		t.Fatal(err)
	}
	if refs := probe.cancelRefs(); len(refs) != 1 || refs[0] != "job-h1" {
		t.Fatalf("node was not told to stop: %v", refs)
	}
	if st, ref := target(run1.ID); st != execution.StatusUnconfirmed || ref != "job-h1" {
		t.Fatalf("after dispatch returned: %s %q", st, ref)
	}
	queryDone.Store("h1", true)
	if _, err := execSvc.AdvanceRun(ctx, run1.ID); err != nil {
		t.Fatal(err)
	}
	if st, _ := target(run1.ID); st != execution.StatusCancelled {
		t.Fatalf("target should end cancelled once the node confirms, got %s", st)
	}
	if lockHeld(run1.ID, "h1") {
		t.Fatal("lock kept after the node confirmed the stop")
	}

	// 1b. Cancel mid-dispatch, and the dispatch then reports it already finished: nothing is
	// left on the node, so the target ends cancelled (not succeeded) and the lock is released.
	run1b, done1b := newRun("race-1b", "h1b")
	if _, err := execSvc.CancelRun(ctx, th.envID, run1b.ID, execution.ResolutionInput{Rationale: "测试取消"}); err != nil {
		t.Fatal(err)
	}
	release <- execution.DispatchResult{Done: true, Status: execution.StatusSucceeded, Message: "late ok"}
	if err := <-done1b; err != nil {
		t.Fatal(err)
	}
	if st, _ := target(run1b.ID); st != execution.StatusCancelled {
		t.Fatalf("finished dispatch on a cancelled run should end cancelled, got %s", st)
	}
	if lockHeld(run1b.ID, "h1b") {
		t.Fatal("lock kept after a cancelled target finished")
	}

	// 2. The target was cancelled elsewhere while the dispatch ran: a late "succeeded" must not
	// overwrite it, and a late "started" result gets a Cancel.
	for i, res := range []execution.DispatchResult{
		{Done: true, Status: execution.StatusSucceeded, Message: "late ok"},
		{Done: false, Status: execution.StatusRunning, ExternalRef: "job-h3"},
	} {
		host := []string{"h2", "h3"}[i]
		run, done := newRun("race-"+host, host)
		if _, err := th.db.Exec(`UPDATE exec_targets SET status='cancelled', finished_at=now() WHERE run_id=$1`, run.ID); err != nil {
			t.Fatal(err)
		}
		release <- res
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if st, _ := target(run.ID); st != execution.StatusCancelled {
			t.Fatalf("%s: late dispatch result overwrote a cancelled target: %s", host, st)
		}
	}
	if refs := probe.cancelRefs(); len(refs) != 2 || refs[1] != "job-h3" {
		t.Fatalf("late started job on a cancelled target was not stopped: %v", refs)
	}
}
