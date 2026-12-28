package execution_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"hiops/internal/iam/perm"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"hiops/internal/execution"
	"hiops/internal/httpx"
)

// Two independent steps can both be waiting on a human decision. The client
// may submit either step ID, step key, or the pair (step ID, target ID).
func resolutionRun(t *testing.T, status string, queried *[]string) (*execution.Service, execution.Run) {
	t.Helper()
	s := admissionService(t)
	s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
		return execution.DispatchResult{Done: true, Status: status, ExternalRef: "job-" + d.TargetKey, Message: "waiting for confirmation", Output: []byte(`{"proof": 1}`)}, nil
	}, qHook: func(q execution.QueryRequest) (execution.QueryResult, error) {
		*queried = append(*queried, q.TargetKey)
		return execution.QueryResult{Done: true, Status: execution.StatusSucceeded, Message: "received", Output: []byte(`{"proof": 1}`)}, nil
	}})
	req := admissionRequest(t, []string{"first"})
	st := admissionRequest(t, []string{"second"}).Steps[0]
	st.Key = "other"
	req.Steps = append(req.Steps, st)
	run, err := s.CreateRun(t.Context(), req)
	if err != nil {
		t.Fatal(err)
	}
	run = advanceProbe(t, s, run)
	if run.Status != status {
		t.Fatalf("initial status=%s, want %s", run.Status, status)
	}
	return s, run
}

func resolutionLocks(t *testing.T, s *execution.Service, runID string) int {
	t.Helper()
	var n int
	if err := s.DB.QueryRowContext(t.Context(), "SELECT count(*) FROM exec_target_locks WHERE run_id=$1", runID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestResolutionSelectorsPostgres(t *testing.T) {
	for _, action := range []string{"confirm", "abandon", "reconcile"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			var queried []string
			s, run := resolutionRun(t, execution.StatusManualIntervention, &queried)
			resolve := s.ConfirmSucceeded
			switch action {
			case "abandon":
				resolve = s.AbandonTarget
			case "reconcile":
				resolve = s.ReconcileTarget
			}
			for _, in := range []execution.ResolutionInput{
				{StepID: "removed"}, {TargetID: "removed"}, {StepID: "  "},
				{StepID: run.Steps[0].ID, TargetID: run.Steps[1].Targets[0].ID},
			} {
				_, err := resolve(ctx, run.EnvID, run.ID, in)
				var reason httpx.Rejection
				if !errors.As(err, &reason) {
					t.Fatalf("invalid scope %+v err=%v", in, err)
				}
			}
			if after, err := s.GetRun(ctx, run.EnvID, run.ID); err != nil || !reflect.DeepEqual(after, run) || len(queried) != 0 || resolutionLocks(t, s, run.ID) != 2 {
				t.Fatalf("invalid scope changed the run or made a query, err=%v queried=%v", err, queried)
			}
		})
	}
}

func TestResolutionScopeAndAttemptsPostgres(t *testing.T) {
	for _, status := range []string{execution.StatusManualIntervention, execution.StatusUnconfirmed} {
		for _, action := range []string{"confirm", "abandon", "reconcile"} {
			t.Run(status+"/"+action, func(t *testing.T) {
				ctx := t.Context()
				var queried, closed []string
				s, run := resolutionRun(t, status, &queried)
				finished := 0
				s.OnTargetsTerminal = eachTerminalTarget(func(_ context.Context, _ *sql.Tx, _ execution.Run, _ execution.Step, tgt execution.Target) error {
					closed = append(closed, tgt.TargetKey)
					if len(tgt.Attempts) != 1 || tgt.Attempts[0].Status != tgt.Status || tgt.Attempts[0].FinishedAt == nil || tgt.FinishedAt == nil || !tgt.FinishedAt.Equal(*tgt.Attempts[0].FinishedAt) || string(tgt.Attempts[0].Output) != string(tgt.Output) || tgt.Attempts[0].ExternalRef != "job-"+tgt.TargetKey {
						t.Errorf("callback received incomplete attempt for %s", tgt.TargetKey)
					}
					return nil
				})
				s.OnRunTerminal = func(_ context.Context, _ *sql.Tx, _ execution.Run) error { finished++; return nil }
				resolve := s.ConfirmSucceeded
				want := execution.StatusSucceeded
				in := execution.ResolutionInput{Rationale: "核对外部记录", StepID: run.Steps[0].ID, TargetID: run.Steps[0].Targets[0].ID}
				switch action {
				case "abandon":
					resolve = s.AbandonTarget
					want = execution.StatusFailed
				case "reconcile":
					resolve = s.ReconcileTarget
					in.StepID = "apply"
					in.TargetID = ""
				}
				got, err := resolve(ctx, run.EnvID, run.ID, in)
				if err != nil {
					t.Fatal(err)
				}
				if got.Status != status || got.Steps[0].Status != want || !reflect.DeepEqual(run.Steps[1], got.Steps[1]) || finished != 0 || resolutionLocks(t, s, run.ID) != 2 || !slices.Equal(closed, []string{"first"}) {
					t.Fatalf("incorrect scope: run=%s steps=%s/%s callbacks=%v finished=%d", got.Status, got.Steps[0].Status, got.Steps[1].Status, closed, finished)
				}
				if action == "reconcile" && !slices.Equal(queried, []string{"first"}) {
					t.Fatalf("queried %v", queried)
				}
				in.TargetID = got.Steps[1].Targets[0].ID
				in.StepID = ""
				got, err = resolve(ctx, run.EnvID, run.ID, in)
				if err != nil || got.Status != want || finished != 1 || resolutionLocks(t, s, run.ID) != 0 || !slices.Equal(closed, []string{"first", "second"}) {
					t.Fatalf("completion: err=%v run=%s callbacks=%v finished=%d", err, got.Status, closed, finished)
				}
			})
		}
	}
}

func TestResolutionAtomicPostgres(t *testing.T) {
	for _, table := range []string{"exec_attempts", "exec_targets", "exec_events", "exec_steps", "exec_runs"} {
		t.Run(table, func(t *testing.T) {
			ctx := t.Context()
			var queried []string
			s, run := resolutionRun(t, execution.StatusManualIntervention, &queried)
			op := "UPDATE"
			if table == "exec_events" {
				op = "INSERT"
			}
			retrySQL(t, s, `CREATE FUNCTION omit_resolution() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
  CREATE TRIGGER omit BEFORE `+op+` ON `+table+` FOR EACH ROW EXECUTE FUNCTION omit_resolution()`)
			_, err := s.ConfirmSucceeded(ctx, run.EnvID, run.ID, execution.ResolutionInput{TargetID: run.Steps[0].Targets[0].ID})
			if err == nil {
				t.Fatal("accepted incomplete resolution")
			}
			after, err := s.GetRun(ctx, run.EnvID, run.ID)
			if err != nil || !reflect.DeepEqual(run, after) || resolutionLocks(t, s, run.ID) != 2 {
				t.Fatalf("partial resolution: err=%v status=%s", err, after.Status)
			}
			var n int
			if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM exec_events WHERE run_id=$1 AND event_type='target.confirm_succeeded'", run.ID).Scan(&n); err != nil || n != 0 {
				t.Fatalf("partial events=%d err=%v", n, err)
			}
		})
	}
}

func TestAvailableResolutions(t *testing.T) {
	s := execution.NewService(execution.Options{})
	s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe"})
	const review = execution.StatusUnconfirmed
	const isolated = execution.StatusManualIntervention
	const failed = execution.StatusFailed
	const running = execution.StatusRunning
	const pending = execution.StatusPending
	step := func(kind, status, ref string) execution.Step {
		return execution.Step{ExecutorType: kind, Status: status, Targets: []execution.Target{{ID: "one", Status: status, ExternalRef: ref, AttemptCount: 1, MaxAttempts: 1}}}
	}
	probe := step("admissionProbe", review, "receipt")
	manual := execution.ResolutionOptions{CanConfirm: true, CanAbandon: true}
	all := execution.ResolutionOptions{CanReconcile: true, CanConfirm: true, CanAbandon: true}
	for _, tc := range []struct {
		name, status string
		steps        []execution.Step
		want         execution.ResolutionOptions
	}{
		{"queryable", review, []execution.Step{probe}, all},
		{"no reference", review, []execution.Step{step("admissionProbe", review, "")}, manual},
		{"unregistered", review, []execution.Step{step("unknown", review, "ref")}, manual},
		{"mixed receipt requirements", review, []execution.Step{probe, step("copyFile", review, "")}, execution.ResolutionOptions{CanReconcile: true, CanAbandon: true}},
		{"isolated unsent", isolated, []execution.Step{step("admissionProbe", pending, "")}, execution.ResolutionOptions{CanAbandon: true}},
		{"exhausted", isolated, []execution.Step{step("admissionProbe", failed, "")}, execution.ResolutionOptions{}},
		{"ordinary execution", running, []execution.Step{step("admissionProbe", running, "ref")}, execution.ResolutionOptions{}},
		{"terminal with unresolved receipt", failed, []execution.Step{probe}, execution.ResolutionOptions{CanReconcile: true}},
	} {
		run := execution.Run{Status: tc.status, Kind: execution.KindTemplate, Steps: tc.steps}
		if got := s.AvailableResolutions(run); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestResolutionIsolatedRunPostgres(t *testing.T) {
	for _, action := range []string{"abandon", "confirm", "not dispatched"} {
		t.Run(action, func(t *testing.T) {
			ctx := t.Context()
			s := admissionService(t)
			req := admissionRequest(t, []string{"one"})
			downstream := admissionRequest(t, []string{"two"}).Steps[0]
			downstream.Key = "two"
			downstream.DependsOn = []string{"apply"}
			req.Steps = append(req.Steps, downstream)
			s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true, hook: func(d execution.DispatchRequest) (execution.DispatchResult, error) {
				return execution.DispatchResult{ExternalRef: "ref-" + d.TargetKey}, nil
			}})
			run, err := s.CreateRun(ctx, req)
			if err != nil {
				t.Fatal(err)
			}
			if action != "not dispatched" {
				run = advanceProbe(t, s, run)
			}
			retrySQL(t, s, "UPDATE exec_runs SET status='manual_intervention',error_count=5,manual_reason='internal failure' WHERE id=$1", run.ID)
			current, err := s.GetRun(ctx, run.EnvID, run.ID)
			if err != nil {
				t.Fatal(err)
			}
			dispatched := action != "not dispatched"
			if options := s.AvailableResolutions(current); !options.CanAbandon || options.CanConfirm != dispatched || options.CanReconcile != dispatched {
				t.Fatalf("isolated run: %+v", options)
			}
			if _, err := s.ConfirmSucceeded(ctx, run.EnvID, run.ID, execution.ResolutionInput{StepID: run.Steps[1].ID}); err == nil {
				t.Fatal("accepted a decision for an unsent target")
			}
			if action == "not dispatched" {
				if _, err := s.ConfirmSucceeded(ctx, run.EnvID, run.ID, execution.ResolutionInput{}); err == nil {
					t.Fatal("accepted success with no dispatched targets")
				}
			}
			if action == "confirm" {
				got, err := s.ConfirmSucceeded(ctx, run.EnvID, run.ID, execution.ResolutionInput{})
				if err != nil || got.Status != execution.StatusRunning || got.Steps[0].Targets[0].Attempts[0].Status != execution.StatusSucceeded ||
					!reflect.DeepEqual(got.Steps[1], run.Steps[1]) || resolutionLocks(t, s, run.ID) != 2 {
					t.Fatalf("should resolve only the attempted work, status=%s err=%v", got.Status, err)
				}
				return
			}
			got, err := s.AbandonTarget(ctx, run.EnvID, run.ID, execution.ResolutionInput{Rationale: "人工核实"})
			if err != nil || got.Status != execution.StatusFailed || got.Steps[1].Targets[0].Status != execution.StatusFailed || resolutionLocks(t, s, run.ID) != 0 {
				t.Fatalf("abandon failed status=%s err=%v", got.Status, err)
			}
			for _, attempt := range got.Steps[0].Targets[0].Attempts {
				if attempt.Status != execution.StatusFailed || attempt.FinishedAt == nil {
					t.Fatal("open attempt after abandonment")
				}
			}
		})
	}
}

func TestKernelActionScopePostgres(t *testing.T) {
	var queries []string
	s, run := resolutionRun(t, execution.StatusUnconfirmed, &queries)
	s.ProjectAuth = func(http.ResponseWriter, *http.Request, perm.Level) (httpx.Actor, bool) {
		return httpx.Actor{ID: "operator"}, true
	}
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	post := func(action, body string, want int) {
		t.Helper()
		url := "/api/v1/environments/" + run.EnvID + "/executions/" + run.ID + "/actions/" + action
		req := httptest.NewRequest("POST", url, strings.NewReader(body))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s HTTP %d, want %d", action, rec.Code, want)
		}
	}
	for _, tc := range []struct{ action, body string }{
		{"reconcile", `{"targetId":null}`},
		{"reconcile", `{"stepId":"apply","stepId":""}`},
		{"confirm-succeeded", `{"targetId":""}`},
		{"abandon", `{"stepId":null}`},
		{"cancel", `{"stepId":"apply"}`},
		{"cancel", `{"rationale":"one","rationale":"two"}`},
	} {
		post(tc.action, tc.body, 422)
	}
	post("reconcile", `{}{}`, 400)
	post("cancel", `{"rationale":"`+strings.Repeat("x", 64<<10)+`"}`, 400)
	after, err := s.GetRun(t.Context(), run.EnvID, run.ID)
	if err != nil || len(queries) != 0 || !after.UpdatedAt.Equal(run.UpdatedAt) || resolutionLocks(t, s, run.ID) != 2 {
		t.Fatalf("invalid scope advanced run: queries=%v err=%v", queries, err)
	}
	post("confirm-succeeded", fmt.Sprintf(`{"stepId":"apply","targetId":%q,"rationale":"reviewed"}`, run.Steps[0].Targets[0].ID), 200)
	after, err = s.GetRun(t.Context(), run.EnvID, run.ID)
	if err != nil || after.Status != execution.StatusUnconfirmed || after.Steps[0].Status != execution.StatusSucceeded || after.Steps[1].Status != execution.StatusUnconfirmed {
		t.Fatalf("wrong explicit scope: status=%s err=%v", after.Status, err)
	}
	// Omission remains an intentional run-wide action.
	post("reconcile", "", 200)
	if len(queries) != 1 || queries[0] != "second" || resolutionLocks(t, s, run.ID) != 0 {
		t.Fatalf("remaining queries=%v", queries)
	}
}

func TestActionScopePostgres(t *testing.T) {
	s, failed := failedProbeRun(t)
	if _, err := s.RetryRun(t.Context(), failed.EnvID, failed.ID, execution.ResolutionInput{TargetID: failed.Steps[0].Targets[0].ID}); err == nil || resolutionLocks(t, s, failed.ID) != 0 {
		t.Fatalf("target selector broadened to retry: %v", err)
	}
	run, err := s.CreateRun(t.Context(), admissionRequest(t, []string{"one", "two"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range []execution.ResolutionInput{{StepID: run.Steps[0].ID}, {TargetID: run.Steps[0].Targets[0].ID}} {
		if _, err := s.CancelRun(t.Context(), run.EnvID, run.ID, in); err == nil || resolutionLocks(t, s, run.ID) != 2 {
			t.Fatalf("selector broadened to cancel: %v", err)
		}
	}
}

const suppressActionAudit = `CREATE FUNCTION suppress_audit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
 CREATE TRIGGER skip_audit BEFORE INSERT ON audit_env_events FOR EACH ROW EXECUTE FUNCTION suppress_audit()`

func TestActionAuditAtomicPostgres(t *testing.T) {
	for _, name := range []string{"retry", "reconcile", "confirm", "abandon"} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			var s *execution.Service
			var run execution.Run
			var queried []string
			if name == "retry" {
				s, run = failedProbeRun(t)
			} else {
				s, run = resolutionRun(t, execution.StatusUnconfirmed, &queried)
			}
			invoke := s.RetryRun
			switch name {
			case "confirm":
				invoke = s.ConfirmSucceeded
			case "abandon":
				invoke = s.AbandonTarget
			case "reconcile":
				invoke = s.ReconcileTarget
			}
			snapshot := func() execution.Run {
				t.Helper()
				current, err := s.GetRun(ctx, run.EnvID, run.ID)
				if err != nil {
					t.Fatal(err)
				}
				return current
			}
			counts := func() [3]int {
				t.Helper()
				var n [3]int
				if err := s.DB.QueryRowContext(ctx, `SELECT
     (SELECT count(*) FROM exec_events WHERE run_id=$1),
     (SELECT count(*) FROM exec_target_locks WHERE run_id=$1),
     (SELECT count(*) FROM audit_env_events WHERE resource_id=$1)`, run.ID).Scan(&n[0], &n[1], &n[2]); err != nil {
					t.Fatal(err)
				}
				return n
			}
			in := execution.ResolutionInput{ActorID: "operator", Rationale: "manual check"}
			before, state := snapshot(), counts()
			retrySQL(t, s, suppressActionAudit)
			if _, err := invoke(ctx, run.EnvID, run.ID, in); err == nil || !reflect.DeepEqual(before, snapshot()) || counts() != state {
				t.Fatalf("missing audit changed %s err=%v", name, err)
			}
			retrySQL(t, s, `DROP TRIGGER skip_audit ON audit_env_events`)
			if _, err := invoke(ctx, run.EnvID, run.ID, in); err != nil || counts()[2] != state[2]+1 {
				t.Fatalf("recovery failed %s err=%v", name, err)
			}
		})
	}
}

func TestCreateRunAuditAtomicPostgres(t *testing.T) {
	s := admissionService(t)
	s.ProjectAuth = func(http.ResponseWriter, *http.Request, perm.Level) (httpx.Actor, bool) {
		return httpx.Actor{ID: "operator", Name: "operator"}, true
	}
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	body := `{"kind":"template","name":"demo","serviceName":"cart","steps":[{"stepKey":"one","executorType":"admissionProbe","input":{"hosts":["node"]}}]}`
	post := func(want int, count int) {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), "POST", "/api/v1/environments/main/executions", strings.NewReader(body))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		var runs, locks, audits int
		if err := s.DB.QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM exec_runs),(SELECT count(*) FROM exec_target_locks),
    (SELECT count(*) FROM audit_env_events a JOIN exec_runs r ON a.resource_id=r.id AND a.environment_id=r.environment_id
     WHERE a.action='execution.create' AND a.actor_id='operator' AND a.resource_type='execution')`).Scan(&runs, &locks, &audits); err != nil {
			t.Fatal(err)
		}
		if w.Code != want || runs != count || locks != count || audits != count {
			t.Fatalf("HTTP %d want %d runs=%d locks=%d audits=%d", w.Code, want, runs, locks, audits)
		}
	}
	retrySQL(t, s, suppressActionAudit)
	post(500, 0)
	retrySQL(t, s, `DROP TRIGGER skip_audit ON audit_env_events`)
	post(202, 1)
}
