package jobsapi_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/audit"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/ops/jobsapi"
	"hiops/internal/testkit"
)

func committedJobService(t *testing.T, dispatch func(context.Context, string, execution.DispatchRequest) (execution.DispatchResult, error)) (*execution.Service, *http.ServeMux) {
	t.Helper()
	db := testkit.Postgres(t)
	if _, err := db.ExecContext(t.Context(), execution.Schema+`CREATE FUNCTION deny_frozen_overwrite() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'immutable'; END $$;`+audit.UnifiedAuditSchema+audit.SignKeyIDSchema+`
 CREATE TABLE env_environments(id text PRIMARY KEY,name text,environment_class text);
 INSERT INTO env_environments VALUES ('test','local','staging')`); err != nil {
		t.Fatal(err)
	}
	reg := execution.NewRegistry()
	execution.RegisterBuiltins(reg, execution.TemplateStepAdapter{Dispatch: dispatch})
	svc := execution.NewService(execution.Options{DB: db, Registry: reg})
	jobs := jobsapi.NewService(jobsapi.Options{
		ControlDB: db, ExecutionService: svc, Routes: httpx.NewRouteRegistry(nil),
		ProjectAuth: func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool) {
			return httpx.Actor{ID: "operator", Username: "test-operator", SubjectType: "user"}, true
		},
	})
	mux := http.NewServeMux()
	jobs.RegisterRoutes(mux)
	return svc, mux
}

func postCommittedJob(ctx context.Context, mux *http.ServeMux, action string) *httptest.ResponseRecorder {
	body := `{"hosts":["node"],"path":"/tmp/hiops-synthetic","content":"synthetic"}`
	if action == "commands" {
		body = `{"hosts":["node"],"scriptName":"approved","scriptType":"shell","scriptDigest":"demo"}`
	}
	req := httptest.NewRequestWithContext(ctx, "POST", "/api/v1/environments/test/ops/"+action, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	return w
}

// A disconnect can occur after business commit, during inline advancement
// or its final refresh. Even then the acknowledgement must identify the
// original admitted run and cannot turn into an empty success response.
func TestOpsCommittedResponsePostgres(t *testing.T) {
	for _, action := range []string{"commands", "file-dispatch"} {
		for _, mode := range []string{"normal", "interrupted refresh"} {
			t.Run(action+"/"+mode, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var sent string
				svc, mux := committedJobService(t, func(_ context.Context, _ string, d execution.DispatchRequest) (execution.DispatchResult, error) {
					if sent != "" {
						t.Fatal("job sent twice")
					}
					sent = d.RunID
					return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded}, nil
				})
				want := execution.StatusSucceeded
				if mode != "normal" {
					want = execution.StatusPending
					svc.OnRunTerminal = func(context.Context, *sql.Tx, execution.Run) error { cancel(); return nil }
				}
				resp := postCommittedJob(ctx, mux, action)
				var got execution.Run
				if err := json.Unmarshal(resp.Body.Bytes(), &got); err != nil || resp.Code != http.StatusAccepted || got.ID == "" || got.ID != sent || got.EnvID != "test" || got.Kind != execution.KindOpsJob || got.Status != want || len(got.Steps) != 1 {
					t.Fatalf("response HTTP %d id=%q sent=%q status=%s err=%v", resp.Code, got.ID, sent, got.Status, err)
				}
				live, err := svc.GetRun(t.Context(), got.EnvID, got.ID)
				if err != nil || live.Status != execution.StatusSucceeded || live.Steps[0].Targets[0].AttemptCount != 1 {
					t.Fatalf("committed status=%s err=%v", live.Status, err)
				}
			})
		}
	}
}
