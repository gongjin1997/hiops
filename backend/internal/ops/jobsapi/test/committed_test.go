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
				var db *sql.DB
				svc, mux := committedJobService(t, func(_ context.Context, _ string, d execution.DispatchRequest) (execution.DispatchResult, error) {
					if sent != "" {
						t.Fatal("job sent twice")
					}
					sent = d.RunID
					assertJobAudit(t, db, action, sent)
					return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded}, nil
				})
				db = svc.DB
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
				assertJobAudit(t, db, action, got.ID)
				live, err := svc.GetRun(t.Context(), got.EnvID, got.ID)
				if err != nil || live.Status != execution.StatusSucceeded || live.Steps[0].Targets[0].AttemptCount != 1 {
					t.Fatalf("committed status=%s err=%v", live.Status, err)
				}
			})
		}
	}
}

// The detached executor can finish after the HTTP request is interrupted.
// The matching admission audit must already be durable at dispatch time.
func assertJobAudit(t *testing.T, db *sql.DB, action, runID string) {
	t.Helper()
	want := map[string]string{"commands": "ops.command.execute", "file-dispatch": "ops.file_dispatch.create"}[action]
	var count int
	err := db.QueryRowContext(t.Context(), `SELECT count(*) FROM audit_env_events
  WHERE project_id='test' AND actor_id='operator' AND actor_type='user' AND action=$1
    AND resource_id=$2 AND resource_type='ops_job' AND outcome='success'
    AND detail->'hosts'='["node"]'::jsonb AND NOT detail ? 'content'`, want, runID).Scan(&count)
	if err != nil || count != 1 {
		t.Errorf("matching admission audits=%d err=%v", count, err)
	}
}

func TestOpsJobAdmissionAtomicPostgres(t *testing.T) {
	for _, action := range []string{"commands", "file-dispatch"} {
		for _, mode := range []string{"audit write", "commit", "omitted row"} {
			t.Run(action+"/"+mode, func(t *testing.T) {
				var sent int
				svc, mux := committedJobService(t, func(context.Context, string, execution.DispatchRequest) (execution.DispatchResult, error) {
					sent++
					return execution.DispatchResult{Done: true, Status: execution.StatusSucceeded}, nil
				})
				ctx := t.Context()
				ddl := `CREATE FUNCTION refuse_admission() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic audit fault'; END $$;`
				if mode == "omitted row" {
					ddl = strings.Replace(ddl, "RAISE EXCEPTION 'synthetic audit fault'", "RETURN NULL", 1)
				}
				if mode == "commit" {
					ddl += `CREATE CONSTRAINT TRIGGER failed_audit AFTER INSERT ON audit_env_events DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION refuse_admission()`
				} else {
					ddl += `CREATE TRIGGER failed_audit BEFORE INSERT ON audit_env_events FOR EACH ROW EXECUTE FUNCTION refuse_admission()`
				}
				if _, err := svc.DB.ExecContext(ctx, ddl); err != nil {
					t.Fatal(err)
				}
				resp := postCommittedJob(ctx, mux, action)
				state := snapshotOpsDB(t, ctx, svc.DB)
				if resp.Code != 500 || strings.Contains(resp.Body.String(), "synthetic audit fault") || sent != 0 || state != (opsDBSnapshot{}) {
					t.Fatalf("response=%d dispatched=%d state=%+v", resp.Code, sent, state)
				}
				var count int
				if err := svc.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM exec_events)+(SELECT count(*) FROM exec_attempts)+(SELECT count(*) FROM exec_target_locks)`).Scan(&count); err != nil || count != 0 {
					t.Fatalf("residual records=%d err=%v", count, err)
				}
			})
		}
	}
}

func TestOpsAccountAuditAtomicPostgres(t *testing.T) {
	for _, mode := range []string{"audit failure", "skip write", "skip audit", "commit failure"} {
		t.Run(mode, func(t *testing.T) {
			svc, mux := committedJobService(t, nil)
			ctx := t.Context()
			ddl := jobsapi.Schema + jobsapi.SoftDeleteSchema + `
   INSERT INTO ops_execution_accounts(id,env_id,name,username,secret_enc) VALUES('held','test','prior','operator','fixture');
   CREATE FUNCTION skip_test_record() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
   CREATE FUNCTION deny_test_record() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic audit write'; END $$;`
			switch mode {
			case "audit failure":
				ddl += `CREATE TRIGGER deny_insert BEFORE INSERT ON audit_env_events FOR EACH ROW EXECUTE FUNCTION deny_test_record()`
			case "commit failure":
				ddl += `CREATE CONSTRAINT TRIGGER deny_insert AFTER INSERT ON audit_env_events DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION deny_test_record()`
			case "skip write":
				ddl += `CREATE TRIGGER skip_change BEFORE INSERT OR UPDATE ON ops_execution_accounts FOR EACH ROW EXECUTE FUNCTION skip_test_record()`
			case "skip audit":
				ddl += `CREATE TRIGGER skip_insert BEFORE INSERT ON audit_env_events FOR EACH ROW EXECUTE FUNCTION skip_test_record()`
			}
			if _, err := svc.DB.ExecContext(ctx, ddl); err != nil {
				t.Fatal(err)
			}
			for _, method := range []string{"POST", "DELETE"} {
				url := "/api/v1/environments/test/ops/accounts"
				body := `{"name":"new","username":"operator"}`
				want := 500
				if method == "DELETE" {
					url += "/held"
					body = ""
					if mode == "skip write" {
						want = 404
					}
				}
				req := httptest.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				mux.ServeHTTP(w, req)
				var total, live, audits int
				if err := svc.DB.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER(WHERE id='held' AND deleted_at IS NULL AND secret_enc='fixture'),
     (SELECT count(*) FROM audit_env_events) FROM ops_execution_accounts`).Scan(&total, &live, &audits); err != nil {
					t.Fatal(err)
				}
				if w.Code != want || total != 1 || live != 1 || audits != 0 || strings.Contains(w.Body.String(), "synthetic audit write") {
					t.Errorf("%s HTTP %d rows=%d unchanged=%d audits=%d", method, w.Code, total, live, audits)
				}
			}
		})
	}
}
