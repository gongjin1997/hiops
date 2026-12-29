package execution_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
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
	execSvc := th.srv.Execution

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
	checkCancel := func(idx int, run execution.Run, host string) {
		t.Helper()
		probe.mu.Lock()
		defer probe.mu.Unlock()
		if len(probe.cancels) <= idx {
			t.Fatal("missing cancellation")
		}
		c := probe.cancels[idx]
		if c.EnvID != th.envID || c.RunID != run.ID || c.StepKey != "s1" || c.StepID != run.Steps[0].ID ||
			c.Actor != "admin" || c.TargetKind != execution.TargetHost || c.TargetKey != host || c.AttemptNo != 1 ||
			c.TargetID != run.Steps[0].Targets[0].ID || c.ExternalRef != "job-"+host || !strings.Contains(string(c.StepInput), host) {
			t.Errorf("cancel did not carry dispatch context for %s", host)
		}
	}
	checkCancel(0, run1, "h1")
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

	// Cancel an already acknowledged target through the regular path as well.
	ack, ackDone := newRun("race-ack", "ack")
	release <- execution.DispatchResult{Status: execution.StatusRunning, ExternalRef: "job-ack"}
	if err := <-ackDone; err != nil {
		t.Fatal(err)
	}
	if _, err := execSvc.CancelRun(ctx, th.envID, ack.ID, execution.ResolutionInput{Rationale: "测试取消"}); err != nil {
		t.Fatal(err)
	}
	checkCancel(1, ack, "ack")

	// 1b. Cancel mid-dispatch, and a synchronous non-sendAPI dispatch then reports it already
	// finished with a real terminal outcome (e.g., committed sqlTool): preserve the true outcome
	// and output rather than rewriting committed work to cancelled, and release the lock.
	run1b, done1b := newRun("race-1b", "h1b")
	if _, err := execSvc.CancelRun(ctx, th.envID, run1b.ID, execution.ResolutionInput{Rationale: "测试取消"}); err != nil {
		t.Fatal(err)
	}
	release <- execution.DispatchResult{
		Done:    true,
		Status:  execution.StatusSucceeded,
		Output:  json.RawMessage(`{"summary":"committed-before-cancel"}`),
		Message: "late ok",
	}
	if err := <-done1b; err != nil {
		t.Fatal(err)
	}
	if st, _ := target(run1b.ID); st != execution.StatusSucceeded {
		t.Fatalf("finished sync dispatch on a cancelled run must preserve true succeeded outcome, got %s", st)
	}
	var out1b string
	if err := th.db.QueryRow(`SELECT output_json::text FROM exec_targets WHERE run_id=$1`, run1b.ID).Scan(&out1b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out1b, "committed-before-cancel") {
		t.Fatalf("finished sync dispatch output lost: %s", out1b)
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
	if refs := probe.cancelRefs(); len(refs) != 3 || refs[2] != "job-h3" {
		t.Fatalf("late started job on a cancelled target was not stopped: %v", refs)
	}
}

type sendAPIProbeExecutor struct {
	db      *sql.DB
	onCheck func(req execution.DispatchRequest) (execution.DispatchResult, error)
}

func (e *sendAPIProbeExecutor) Type() string       { return execution.APICallType }
func (e *sendAPIProbeExecutor) TargetsHosts() bool { return false }
func (e *sendAPIProbeExecutor) Descriptor() execution.ExecutorDescriptor {
	return execution.ExecutorDescriptor{Type: execution.APICallType, DisplayName: "接口调用探针", Category: "external", Implemented: true, Available: true}
}
func (e *sendAPIProbeExecutor) Validate(context.Context, json.RawMessage) error { return nil }
func (e *sendAPIProbeExecutor) ExpandTargets(context.Context, execution.ExpandRequest) ([]execution.TargetSpec, error) {
	return []execution.TargetSpec{{Key: "platform", Kind: execution.TargetExternal}}, nil
}
func (e *sendAPIProbeExecutor) IdempotencyKey(r execution.DispatchRequest) string {
	r.AttemptNo = 0
	return execution.DefaultIdempotencyKey(r)
}
func (e *sendAPIProbeExecutor) Dispatch(_ context.Context, r execution.DispatchRequest) (execution.DispatchResult, error) {
	return e.onCheck(r)
}
func (e *sendAPIProbeExecutor) Query(context.Context, execution.QueryRequest) (execution.QueryResult, error) {
	return execution.QueryResult{Status: execution.StatusUnconfirmed, Message: execution.ErrAPICallUnknown.Error()}, nil
}
func (e *sendAPIProbeExecutor) Cancel(context.Context, execution.CancelRequest) error { return nil }
func (e *sendAPIProbeExecutor) ValidateRetry(context.Context, *sql.Tx, execution.Run, execution.Step) error {
	return nil
}

// TestB20RepeatedCancelRetryScopeSendAPIAndStaleReconcilePostgres verifies all B20 tightening rules:
//  1. Repeated CancelRun before external_ref returns keeps unconfirmed + lock (never flips cancelled).
//  2. RetryRun after an old cancel does NOT inherit attempt-1's cancel intent; non-cancel unconfirmed
//     (e.g., timeout) on attempt 2 must NOT send spurious Cancel or mark attempt 2 cancelled.
//  3. Failed dispatch/query after CancelRun must NOT schedule automatic retries even when RetryCount > 0.
//  4. sendAPI mid-dispatch cancel preserves reserved external_ref & receipt_json in unconfirmed state,
//     never rewrites reserved/unknown to cancelled, and blocks replay on RetryRun.
//  5. Stale ReconcileTarget cannot overwrite a newer attempt or a manually settled terminal target.
func TestB20RepeatedCancelRetryScopeSendAPIAndStaleReconcilePostgres(t *testing.T) {
	ctx := context.Background()
	th := newHarness(t)
	execSvc := th.srv.Execution

	lockHeld := func(runID, key string) bool {
		var n int
		if err := th.db.QueryRow(`SELECT count(*) FROM exec_target_locks WHERE run_id=$1 AND target_key=$2`, runID, key).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n > 0
	}
	targetRow := func(runID string) (status, ref, receipt string, attempt, maxAttempts int, nextRetry sql.NullTime) {
		if err := th.db.QueryRow(`SELECT status, external_ref, receipt_json::text, attempt_count, max_attempts, next_retry_at FROM exec_targets WHERE run_id=$1`, runID).Scan(
			&status, &ref, &receipt, &attempt, &maxAttempts, &nextRetry,
		); err != nil {
			t.Fatal(err)
		}
		return
	}

	// ---- 1. Repeated CancelRun before external_ref returns + 2. Old cancel does not poison RetryRun ----
	t.Run("RepeatedCancelAndRetryAttemptScope", func(t *testing.T) {
		entered := make(chan execution.DispatchRequest, 4)
		release := make(chan struct {
			res execution.DispatchResult
			err error
		}, 4)
		var qMu sync.Mutex
		qMap := map[string]execution.QueryResult{}
		probe := &cancelRecordingExecutor{customProbeExecutor: customProbeExecutor{
			typ:   "b20TightProbe",
			hosts: true,
			hook: func(req execution.DispatchRequest) (execution.DispatchResult, error) {
				entered <- req
				out := <-release
				return out.res, out.err
			},
			qHook: func(req execution.QueryRequest) (execution.QueryResult, error) {
				qMu.Lock()
				res, ok := qMap[req.ExternalRef]
				qMu.Unlock()
				if ok {
					return res, nil
				}
				return execution.QueryResult{Done: false, Status: execution.StatusRunning}, nil
			},
		}}
		execSvc.Registry.MustRegister(probe)

		run, err := execSvc.CreateRun(ctx, execution.CreateRunRequest{
			EnvID: th.envID, Kind: execution.KindTemplate, Name: "repeat-and-retry", ServiceName: "svc-rep", Actor: "admin",
			Steps: []execution.StepSpec{{Key: "s1", Name: "下发", ExecutorType: "b20TightProbe",
				Input: json.RawMessage(`{"hosts":["h-rep"]}`), Policy: execution.StepPolicy{TimeoutSeconds: 300}}},
		})
		if err != nil {
			t.Fatal(err)
		}

		// Attempt 1: enter Phase 2, then call CancelRun TWICE while external_ref is still empty!
		done1 := make(chan error, 1)
		go func() { _, aerr := execSvc.AdvanceRun(ctx, run.ID); done1 <- aerr }()
		req1 := <-entered
		if req1.AttemptNo != 1 {
			t.Fatalf("expected attempt 1, got %d", req1.AttemptNo)
		}
		if _, err := execSvc.CancelRun(ctx, th.envID, run.ID, execution.ResolutionInput{Rationale: "首次停止"}); err != nil {
			t.Fatalf("first CancelRun: %v", err)
		}
		if _, err := execSvc.CancelRun(ctx, th.envID, run.ID, execution.ResolutionInput{Rationale: "重复停止"}); err != nil {
			t.Fatalf("second CancelRun: %v", err)
		}
		if st, ref, _, _, _, _ := targetRow(run.ID); st != execution.StatusUnconfirmed || ref != "" {
			t.Fatalf("repeated CancelRun before external_ref must keep unconfirmed, got status=%q ref=%q", st, ref)
		}
		if !lockHeld(run.ID, "h-rep") {
			t.Fatal("repeated CancelRun before external_ref released lock prematurely")
		}

		release <- struct {
			res execution.DispatchResult
			err error
		}{res: execution.DispatchResult{Done: false, Status: execution.StatusRunning, ExternalRef: "job-att1"}}
		if err := <-done1; err != nil {
			t.Fatal(err)
		}
		if refs := probe.cancelRefs(); len(refs) != 1 || refs[0] != "job-att1" {
			t.Fatalf("expected late Cancel for job-att1, got %v", refs)
		}
		qMu.Lock()
		qMap["job-att1"] = execution.QueryResult{Done: true, Status: execution.StatusCancelled, Message: "stopped"}
		qMu.Unlock()
		if _, err := execSvc.AdvanceRun(ctx, run.ID); err != nil {
			t.Fatal(err)
		}
		if st, _, _, _, _, _ := targetRow(run.ID); st != execution.StatusCancelled {
			t.Fatalf("attempt 1 should end cancelled, got %q", st)
		}
		if lockHeld(run.ID, "h-rep") {
			t.Fatal("lock not released after attempt 1 cancelled")
		}

		// Attempt 2 on the SAME run.ID via RetryRun: simulate non-cancel unconfirmed (e.g., timeout)
		// while Phase 2 is in flight. Old attempt-1 cancel event MUST NOT trigger spurious Cancel!
		if _, err := execSvc.RetryRun(ctx, th.envID, run.ID, execution.ResolutionInput{ActorID: "admin"}); err != nil {
			t.Fatalf("RetryRun attempt 2: %v", err)
		}
		done2 := make(chan error, 1)
		go func() { _, aerr := execSvc.AdvanceRun(ctx, run.ID); done2 <- aerr }()
		req2 := <-entered
		if req2.AttemptNo != 2 {
			t.Fatalf("expected attempt 2, got %d", req2.AttemptNo)
		}
		if _, err := th.db.Exec(`UPDATE exec_targets SET status=$2, error_message='模拟超时转待核对' WHERE run_id=$1`, run.ID, execution.StatusUnconfirmed); err != nil {
			t.Fatal(err)
		}
		release <- struct {
			res execution.DispatchResult
			err error
		}{res: execution.DispatchResult{Done: false, Status: execution.StatusRunning, ExternalRef: "job-att2"}}
		if err := <-done2; err != nil {
			t.Fatal(err)
		}
		if refs := probe.cancelRefs(); len(refs) != 1 {
			t.Fatalf("non-cancel unconfirmed on attempt 2 must NOT send spurious Cancel, got %v", refs)
		}
		if st, ref, _, _, _, _ := targetRow(run.ID); st != execution.StatusUnconfirmed || ref != "job-att2" {
			t.Fatalf("attempt 2 non-cancel unconfirmed should persist ref and stay unconfirmed, got status=%q ref=%q", st, ref)
		}
		// Settle attempt 2 as failed, then RetryRun into attempt 3 and verify non-cancel unconfirmed
		// with dispatch error does NOT turn into cancelled from attempt 1's old run.cancel_requested.
		qMu.Lock()
		qMap["job-att2"] = execution.QueryResult{Done: true, Status: execution.StatusFailed, Message: "att2 failed"}
		qMu.Unlock()
		if _, err := execSvc.AdvanceRun(ctx, run.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := execSvc.RetryRun(ctx, th.envID, run.ID, execution.ResolutionInput{ActorID: "admin"}); err != nil {
			t.Fatalf("RetryRun attempt 3: %v", err)
		}
		done3 := make(chan error, 1)
		go func() { _, aerr := execSvc.AdvanceRun(ctx, run.ID); done3 <- aerr }()
		req3 := <-entered
		if req3.AttemptNo != 3 {
			t.Fatalf("expected attempt 3, got %d", req3.AttemptNo)
		}
		if _, err := th.db.Exec(`UPDATE exec_targets SET status=$2, error_message='模拟非取消待核对' WHERE run_id=$1`, run.ID, execution.StatusUnconfirmed); err != nil {
			t.Fatal(err)
		}
		release <- struct {
			res execution.DispatchResult
			err error
		}{err: errors.New("dispatch transport timeout")}
		if err := <-done3; err != nil {
			t.Fatal(err)
		}
		if st, _, _, _, _, _ := targetRow(run.ID); st != execution.StatusUnconfirmed {
			t.Fatalf("attempt 3 non-cancel unconfirmed must NOT be falsely rewritten to cancelled by old attempt-1 event, got %q", st)
		}
		if !lockHeld(run.ID, "h-rep") {
			t.Fatal("lock must remain held while attempt 3 is unconfirmed")
		}
	})

	// ---- 3. No automatic retry after CancelRun (both dOutcomes and qOutcomes with RetryCount > 0) ----
	t.Run("NoAutoRetryAfterCancel", func(t *testing.T) {
		dEntered := make(chan string, 4)
		dRelease := make(chan execution.DispatchResult, 4)
		qEntered := make(chan string, 4)
		qRelease := make(chan execution.QueryResult, 4)
		probe := &cancelRecordingExecutor{customProbeExecutor: customProbeExecutor{
			typ:   "b20NoAutoRetryProbe",
			hosts: true,
			hook: func(req execution.DispatchRequest) (execution.DispatchResult, error) {
				dEntered <- req.TargetKey
				return <-dRelease, nil
			},
			qHook: func(req execution.QueryRequest) (execution.QueryResult, error) {
				qEntered <- req.TargetKey
				return <-qRelease, nil
			},
		}}
		execSvc.Registry.MustRegister(probe)

		// 3a: Dispatch fails synchronously after mid-dispatch CancelRun (RetryCount=2) -> must NOT auto-retry!
		runA, err := execSvc.CreateRun(ctx, execution.CreateRunRequest{
			EnvID: th.envID, Kind: execution.KindTemplate, Name: "no-auto-retry-dispatch", ServiceName: "svc-nar-d", Actor: "admin",
			Steps: []execution.StepSpec{{Key: "s1", Name: "下发", ExecutorType: "b20NoAutoRetryProbe",
				Input: json.RawMessage(`{"hosts":["h-nar-d"]}`), Policy: execution.StepPolicy{TimeoutSeconds: 300, RetryCount: 2, RetryIntervalSeconds: 1}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		doneA := make(chan error, 1)
		go func() { _, aerr := execSvc.AdvanceRun(ctx, runA.ID); doneA <- aerr }()
		<-dEntered
		if _, err := execSvc.CancelRun(ctx, th.envID, runA.ID, execution.ResolutionInput{Rationale: "取消禁止自动重试"}); err != nil {
			t.Fatal(err)
		}
		dRelease <- execution.DispatchResult{Done: true, Status: execution.StatusFailed, Message: "late dispatch fail"}
		if err := <-doneA; err != nil {
			t.Fatal(err)
		}
		stA, _, _, attA, maxA, nextA := targetRow(runA.ID)
		if stA != execution.StatusFailed || attA != 1 || maxA != 1 || nextA.Valid {
			t.Fatalf("3a: failed dispatch after cancel must not schedule auto-retry: st=%q att=%d max=%d next=%v", stA, attA, maxA, nextA)
		}
		if lockHeld(runA.ID, "h-nar-d") {
			t.Fatal("3a: lock not released after terminal fail")
		}
		// Another AdvanceRun must NOT dispatch attempt 2.
		if _, err := execSvc.AdvanceRun(ctx, runA.ID); err != nil {
			t.Fatal(err)
		}
		select {
		case k := <-dEntered:
			t.Fatalf("3a: unexpected automatic retry dispatched for %s after cancel", k)
		default:
		}

		// 3b: Query returns StatusFailed while CancelRun concurrently moved running target to unconfirmed (RetryCount=2)!
		runB, err := execSvc.CreateRun(ctx, execution.CreateRunRequest{
			EnvID: th.envID, Kind: execution.KindTemplate, Name: "no-auto-retry-query", ServiceName: "svc-nar-q", Actor: "admin",
			Steps: []execution.StepSpec{{Key: "s1", Name: "下发", ExecutorType: "b20NoAutoRetryProbe",
				Input: json.RawMessage(`{"hosts":["h-nar-q"]}`), Policy: execution.StepPolicy{TimeoutSeconds: 300, RetryCount: 2, RetryIntervalSeconds: 1}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		doneB1 := make(chan error, 1)
		go func() { _, aerr := execSvc.AdvanceRun(ctx, runB.ID); doneB1 <- aerr }()
		<-dEntered
		dRelease <- execution.DispatchResult{Done: false, Status: execution.StatusRunning, ExternalRef: "job-nar-q"}
		if err := <-doneB1; err != nil {
			t.Fatal(err)
		}
		// Start Query pass; while Query is in-flight, CancelRun runs!
		doneB2 := make(chan error, 1)
		go func() { _, aerr := execSvc.AdvanceRun(ctx, runB.ID); doneB2 <- aerr }()
		<-qEntered
		if _, err := execSvc.CancelRun(ctx, th.envID, runB.ID, execution.ResolutionInput{Rationale: "查询期间取消"}); err != nil {
			t.Fatal(err)
		}
		qRelease <- execution.QueryResult{Done: true, Status: execution.StatusFailed, Message: "node failed"}
		if err := <-doneB2; err != nil {
			t.Fatal(err)
		}
		stB, _, _, attB, maxB, nextB := targetRow(runB.ID)
		if stB != execution.StatusFailed || attB != 1 || maxB != 1 || nextB.Valid {
			t.Fatalf("3b: failed query after concurrent cancel must not schedule auto-retry: st=%q att=%d max=%d next=%v", stB, attB, maxB, nextB)
		}
		if lockHeld(runB.ID, "h-nar-q") {
			t.Fatal("3b: lock not released after terminal query fail")
		}
	})

	// ---- 4. sendAPI mid-dispatch cancel preserves reserved external_ref & receipt_json, never writes unknown->cancelled, blocks replay ----
	t.Run("SendAPIProtectedOnMidDispatchCancel", func(t *testing.T) {
		origAPI, hadOrigAPI := execSvc.Registry.Get(execution.APICallType)
		t.Cleanup(func() {
			if hadOrigAPI {
				execSvc.Registry.MustRegister(origAPI)
			}
		})

		type apiCase struct {
			name          string
			cancelBefore  bool // true: cancel before ReserveAPICall; false: cancel after ReserveAPICall (during HTTP send)
			returnStatus  string
			returnCode    int
			wantReceiptIn string
		}
		for _, tc := range []apiCase{
			{name: "reserved-then-200", cancelBefore: false, returnStatus: execution.StatusSucceeded, returnCode: 200, wantReceiptIn: `"sending"`},
			{name: "reserved-then-timeout-unknown", cancelBefore: false, returnStatus: execution.StatusUnconfirmed, returnCode: 0, wantReceiptIn: `"sending"`},
			{name: "cancel-before-reserve-unknown", cancelBefore: true, returnStatus: execution.StatusUnconfirmed, returnCode: 0, wantReceiptIn: `"unconfirmed"`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				paused := make(chan struct{}, 1)
				proceed := make(chan struct{})
				execSvc.Registry.MustRegister(&sendAPIProbeExecutor{
					db: th.db,
					onCheck: func(r execution.DispatchRequest) (execution.DispatchResult, error) {
						ref := "api:" + r.IdempotencyKey
						if tc.cancelBefore {
							paused <- struct{}{}
							<-proceed
						}
						err := execution.ReserveAPICall(ctx, th.db, r, func(*sql.Tx) error { return nil })
						if errors.Is(err, execution.ErrAPICallUnknown) {
							safe, _ := json.Marshal(map[string]any{"state": "unconfirmed"})
							return execution.DispatchResult{Done: true, Status: execution.StatusUnconfirmed, ExternalRef: ref, Receipt: safe, Output: safe, Message: execution.ErrAPICallUnknown.Error()}, nil
						}
						if err != nil {
							return execution.DispatchResult{}, err
						}
						if !tc.cancelBefore {
							paused <- struct{}{}
							<-proceed
						}
						safe, _ := json.Marshal(map[string]any{"state": tc.returnStatus, "httpStatus": tc.returnCode})
						return execution.DispatchResult{Done: true, Status: tc.returnStatus, ExternalRef: ref, Receipt: safe, Output: safe, Message: "api response"}, nil
					},
				})

				run, err := execSvc.CreateRun(ctx, execution.CreateRunRequest{
					EnvID: th.envID, Kind: execution.KindTemplate, Name: "api-" + tc.name, ServiceName: "svc-api-" + tc.name,
					SourceRef: "stack-" + tc.name, Actor: "admin", ActorType: "user",
					Steps: []execution.StepSpec{{
						Key: "s-api", Name: "接口调用", ExecutorType: execution.APICallType, PreparedAPI: true,
						Input:  json.RawMessage(`{"sealed":"opaque"}`),
						Policy: execution.StepPolicy{TimeoutSeconds: 30, RetryCount: 0, OnFailure: execution.OnFailureFail},
					}},
				})
				if err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() { _, aerr := execSvc.AdvanceRun(ctx, run.ID); done <- aerr }()
				<-paused
				if _, err := execSvc.CancelRun(ctx, th.envID, run.ID, execution.ResolutionInput{Rationale: "接口调用中取消"}); err != nil {
					t.Fatal(err)
				}
				close(proceed)
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				st, ref, rec, _, _, _ := targetRow(run.ID)
				if st != execution.StatusUnconfirmed {
					t.Fatalf("%s: sendAPI must stay unconfirmed (never cancelled or overwritten), got status=%q", tc.name, st)
				}
				if !strings.HasPrefix(ref, "api:") {
					t.Fatalf("%s: sendAPI must preserve api: external_ref, got %q", tc.name, ref)
				}
				if !strings.Contains(rec, tc.wantReceiptIn) {
					t.Fatalf("%s: sendAPI receipt must contain %s, got %s", tc.name, tc.wantReceiptIn, rec)
				}
				if _, rerr := execSvc.RetryRun(ctx, th.envID, run.ID, execution.ResolutionInput{ActorID: "admin"}); rerr == nil {
					t.Fatalf("%s: RetryRun must be rejected for unconfirmed/reserved sendAPI", tc.name)
				}
			})
		}
	})

	// ---- 5. Stale ReconcileTarget cannot overwrite manually settled result or newer attempt ----
	t.Run("StaleReconcileGuardedByAttemptRefAndStatus", func(t *testing.T) {
		type qCall struct {
			req   execution.QueryRequest
			reply chan execution.QueryResult
		}
		qCalls := make(chan qCall, 8)
		var dRef sync.Map
		probe := &cancelRecordingExecutor{customProbeExecutor: customProbeExecutor{
			typ:   "b20StaleRecProbe",
			hosts: true,
			hook: func(req execution.DispatchRequest) (execution.DispatchResult, error) {
				v, _ := dRef.Load(req.TargetKey)
				ref := v.(string)
				if req.AttemptNo > 1 {
					ref = ref + "-att2"
				}
				return execution.DispatchResult{Done: false, Status: execution.StatusRunning, ExternalRef: ref}, nil
			},
			qHook: func(req execution.QueryRequest) (execution.QueryResult, error) {
				ch := make(chan execution.QueryResult, 1)
				qCalls <- qCall{req: req, reply: ch}
				return <-ch, nil
			},
		}}
		execSvc.Registry.MustRegister(probe)

		// 5a: Stale ReconcileTarget races against ConfirmSucceeded on attempt 1 -> must NOT overwrite succeeded!
		dRef.Store("h-rec-a", "job-rec-a")
		runA, err := execSvc.CreateRun(ctx, execution.CreateRunRequest{
			EnvID: th.envID, Kind: execution.KindTemplate, Name: "stale-rec-settled", ServiceName: "svc-rec-a", Actor: "admin",
			Steps: []execution.StepSpec{{Key: "s1", Name: "下发", ExecutorType: "b20StaleRecProbe",
				Input: json.RawMessage(`{"hosts":["h-rec-a"]}`), Policy: execution.StepPolicy{TimeoutSeconds: 300}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := execSvc.AdvanceRun(ctx, runA.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := execSvc.CancelRun(ctx, th.envID, runA.ID, execution.ResolutionInput{Rationale: "转待核对"}); err != nil {
			t.Fatal(err)
		}
		recDoneA := make(chan error, 1)
		go func() {
			_, rerr := execSvc.ReconcileTarget(ctx, th.envID, runA.ID, execution.ResolutionInput{Rationale: "旧核对", ActorID: "admin"})
			recDoneA <- rerr
		}()
		qcA := <-qCalls
		if qcA.req.ExternalRef != "job-rec-a" {
			t.Fatalf("5a: unexpected query ref %q", qcA.req.ExternalRef)
		}
		// Concurrently settle via ConfirmSucceeded while ReconcileTarget is in Query!
		if _, err := execSvc.ConfirmSucceeded(ctx, th.envID, runA.ID, execution.ResolutionInput{Rationale: "人工确认已成功", ActorID: "admin"}); err != nil {
			t.Fatalf("5a: ConfirmSucceeded: %v", err)
		}
		qcA.reply <- execution.QueryResult{Done: true, Status: execution.StatusFailed, Message: "stale fail"}
		if err := <-recDoneA; err != nil {
			t.Fatal(err)
		}
		if st, _, _, _, _, _ := targetRow(runA.ID); st != execution.StatusSucceeded {
			t.Fatalf("5a: stale ReconcileTarget overwrote manually settled succeeded target to %q", st)
		}

		// 5b: Stale attempt-1 ReconcileTarget races against attempt-2 RetryRun -> must NOT overwrite attempt 2!
		dRef.Store("h-rec-b", "job-rec-b")
		runB, err := execSvc.CreateRun(ctx, execution.CreateRunRequest{
			EnvID: th.envID, Kind: execution.KindTemplate, Name: "stale-rec-new-attempt", ServiceName: "svc-rec-b", Actor: "admin",
			Steps: []execution.StepSpec{{Key: "s1", Name: "下发", ExecutorType: "b20StaleRecProbe",
				Input: json.RawMessage(`{"hosts":["h-rec-b"]}`), Policy: execution.StepPolicy{TimeoutSeconds: 300}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := execSvc.AdvanceRun(ctx, runB.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := execSvc.CancelRun(ctx, th.envID, runB.ID, execution.ResolutionInput{Rationale: "转待核对"}); err != nil {
			t.Fatal(err)
		}
		recDoneB := make(chan error, 1)
		go func() {
			_, rerr := execSvc.ReconcileTarget(ctx, th.envID, runB.ID, execution.ResolutionInput{Rationale: "尝试1核对", ActorID: "admin"})
			recDoneB <- rerr
		}()
		qcStaleB := <-qCalls
		if qcStaleB.req.ExternalRef != "job-rec-b" {
			t.Fatalf("5b: unexpected attempt-1 query ref %q", qcStaleB.req.ExternalRef)
		}
		// Advance attempt 1 to failed via a second Query, then RetryRun into attempt 2 while first ReconcileTarget is still paused!
		advDoneB := make(chan error, 1)
		go func() { _, aerr := execSvc.AdvanceRun(ctx, runB.ID); advDoneB <- aerr }()
		qcAdvB := <-qCalls
		qcAdvB.reply <- execution.QueryResult{Done: true, Status: execution.StatusFailed, Message: "att1 failed"}
		if err := <-advDoneB; err != nil {
			t.Fatal(err)
		}
		// RetryRun also invokes Query for attempt 1's external_ref to confirm it is terminal.
		retryDoneB := make(chan error, 1)
		go func() {
			_, rerr := execSvc.RetryRun(ctx, th.envID, runB.ID, execution.ResolutionInput{ActorID: "admin"})
			retryDoneB <- rerr
		}()
		qcRetryB := <-qCalls
		qcRetryB.reply <- execution.QueryResult{Done: true, Status: execution.StatusFailed, Message: "att1 still failed"}
		if err := <-retryDoneB; err != nil {
			t.Fatalf("5b: RetryRun: %v", err)
		}
		if _, err := execSvc.AdvanceRun(ctx, runB.ID); err != nil {
			t.Fatalf("5b: AdvanceRun attempt 2: %v", err)
		}
		// Now attempt 2 is running with external_ref="job-rec-b-att2". Unblock stale attempt-1 ReconcileTarget!
		qcStaleB.reply <- execution.QueryResult{Done: true, Status: execution.StatusCancelled, Message: "stale att1 cancelled"}
		if err := <-recDoneB; err != nil {
			t.Fatal(err)
		}
		stB, refB, _, attB, _, _ := targetRow(runB.ID)
		if stB != execution.StatusRunning || refB != "job-rec-b-att2" || attB != 2 {
			t.Fatalf("5b: stale attempt-1 ReconcileTarget corrupted attempt 2: status=%q ref=%q attempt=%d", stB, refB, attB)
		}
	})
}
