package execution_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/execution"
	"hiops/internal/httpx"
)

func TestKernelActionScopePostgres(t *testing.T) {
	var queries []string
	s, run := resolutionRun(t, execution.StatusUnconfirmed, &queries)
	s.ProjectAuth = func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool) {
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
