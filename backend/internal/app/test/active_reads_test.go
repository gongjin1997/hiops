package app_test

import (
	"context"
	"database/sql"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"hiops/internal/cmdb/host"
	"hiops/internal/deploy/api"
	"hiops/internal/envapi"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/ops/executions"
	"hiops/internal/testkit"
)

// The browser can leave a page between authorization and the first read.
// Only a request canceled by the client may finish without a failure ID.
func TestCanceledActiveReadsPostgres(t *testing.T) {
	db := testkit.Postgres(t)
	mux := http.NewServeMux()
	routes := httpx.NewRouteRegistry(func(_ httpx.RouteSpec, next http.HandlerFunc) http.HandlerFunc { return next })
	var entered int
	auth := func(http.ResponseWriter, *http.Request, string) (httpx.Actor, bool) {
		entered++
		return httpx.Actor{ID: "reader"}, true
	}
	kernel := execution.NewService(execution.Options{DB: db, Routes: routes, ProjectAuth: auth})
	kernel.RegisterRoutes(mux)
	executions.Service{DB: db, Routes: routes, ProjectAuth: auth}.RegisterRoutes(mux)
	(&observe.Service{DB: db, Routes: routes, ProjectAuth: auth,
		ActorAuth: func(w http.ResponseWriter, r *http.Request) (httpx.Actor, bool) { return auth(w, r, "") },
	}).RegisterRoutes(mux)
	open := func(ctx context.Context, _ string) (*sql.DB, error) { return db, ctx.Err() }
	host.API{API: envapi.API{Routes: routes, ProjectAuth: auth, OpenEnvDB: open}}.Register(mux)
	api.NewService(api.Options{
		ControlDB: db, ExecutionService: kernel, Routes: routes, ProjectAuth: auth,
		OpenEnvDB: func(ctx context.Context, env string) (*sql.DB, string, error) { return db, env, ctx.Err() },
	}).RegisterRoutes(mux)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, done := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer done()
	const env = "environments/main/"
	for _, path := range []string{
		env + "overview?days=14", env + "overview/attention", env + "incidents",
		env + "metrics/business", "system/metrics/business",
		env + "hosts", env + "hosts/h",
		env + "executions", env + "executions/r",
		env + "deploy/stacks", env + "deploy/stacks/s", env + "deploy/stacks/s/logs",
		env + "deploy/templates", env + "deploy/templates/t", env + "deploy/templates/t/versions",
		env + "deploy/run-groups", env + "deploy/run-groups/g", env + "deploy/components",
	} {
		t.Run(path, func(t *testing.T) {
			for _, ctx := range []context.Context{canceled, expired} {
				entered = 0
				req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/"+path, nil)
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, req)
				if entered != 1 {
					t.Fatalf("entered %d handlers", entered)
				}
				if ctx.Err() == context.Canceled {
					if rec.Body.Len() != 0 || rec.Code >= 400 {
						t.Errorf("canceled read reported a failure: status=%d bytes=%d", rec.Code, rec.Body.Len())
					}
				} else if rec.Code != 500 || rec.Body.Len() == 0 || rec.Header().Get(httpx.RequestIDHeader) == "" {
					t.Errorf("deadline failure missing: status=%d bytes=%d", rec.Code, rec.Body.Len())
				}
			}
		})
	}
}

// Incident reads also synchronize state. A canceled write still needs its
// correlation ID, even though the request happens to use the GET method.
func TestCanceledIncidentWritePostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	ctx, done := context.WithTimeout(t.Context(), 15*time.Second)
	defer done()
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "LOCK TABLE observe_incidents IN SHARE MODE"); err != nil {
		t.Fatal(err)
	}
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req := httptest.NewRequestWithContext(reqCtx, http.MethodGet, "/api/v1/environments/main/incidents", nil)
	req.AddCookie(admin)
	w := httptest.NewRecorder()
	finished := make(chan struct{})
	go func() { defer close(finished); h.ServeHTTP(w, req) }()
	defer func() {
		cancel()
		_ = tx.Rollback()
		<-finished
	}()
	if err := waitBlockedWriter(ctx, tx, finished); err != nil {
		t.Fatalf("incident writer did not reach the lock: %v", err)
	}
	cancel()
	select {
	case <-ctx.Done():
		t.Fatal("database write ignored cancellation")
	case <-finished:
	}
	if w.Code != 500 || w.Body.Len() == 0 || w.Header().Get(httpx.RequestIDHeader) == "" {
		t.Fatalf("canceled incident write not reported: status=%d bytes=%d", w.Code, w.Body.Len())
	}
}
