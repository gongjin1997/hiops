package app_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"hiops/internal/cmdb/host"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/workflow"
	"hiops/internal/deploy/api"
	"hiops/internal/envapi"
	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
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
	auth := func(http.ResponseWriter, *http.Request, perm.Level) (httpx.Actor, bool) {
		entered++
		return httpx.Actor{ID: "reader"}, true
	}
	kernel := execution.NewService(execution.Options{DB: db, Routes: routes, ProjectAuth: auth})
	kernel.RegisterRoutes(mux)
	executions.Service{DB: db, Routes: routes, ProjectAuth: auth}.RegisterRoutes(mux)
	(&observe.Service{DB: db, Routes: routes, ProjectAuth: auth,
		ActorAuth: func(w http.ResponseWriter, r *http.Request) (httpx.Actor, bool) { return auth(w, r, perm.LevelRead) },
	}).RegisterRoutes(mux)
	host.API{API: envapi.API{Routes: routes, ProjectAuth: auth, DB: db}}.Register(mux)
	api.NewService(api.Options{
		DB: db, ExecutionService: kernel, Routes: routes, ProjectAuth: auth,
	}).RegisterRoutes(mux)
	plans := site.NewService(site.Options{DB: db, Routes: routes, ProjectAuth: auth})
	plans.RegisterRoutes(mux)
	workflow.NewService(workflow.Options{
		DB: db, ExecutionService: kernel, SiteService: plans, Routes: routes, ProjectAuth: auth,
	}).RegisterRoutes(mux)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	expired, done := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
	defer done()
	const env = "environments/main/"
	for _, path := range []string{
		env + "overview?days=14", env + "overview/attention", env + "incidents",
		env + "metrics/business", "system/metrics/business",
		env + "hosts", env + "hosts/h", env + "hosts/h/uses", env + "hosts/h/history",
		env + "executions", env + "executions/r",
		env + "delivery/projects", env + "delivery/project-overview", env + "delivery/ledger",
		env + "delivery/projects/p", env + "delivery/projects/p/events",
		env + "delivery/projects/p/plan", env + "delivery/projects/p/acceptance-report",
		env + "site/plan?product=orders", env + "site/plan/history?product=orders",
		env + "site/prechecks/latest?projectId=p&versionId=v", env + "site/inventory/changes?serviceName=api&targetKey=h",
		env + "deploy/records", env + "deploy/stacks/s", env + "deploy/stacks/s/logs",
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
	testkit.CheckCanceledWrite(t, s.DB, h, admin, "/api/v1/environments/main/incidents", "LOCK TABLE observe_incidents IN SHARE MODE")
}
