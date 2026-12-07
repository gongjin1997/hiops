package platform

import (
	"database/sql"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"liveops/internal/legacydelivery"
	"liveops/internal/legacysystem"
)

func TestEnvironmentImportPreservesScopeAndRollback(t *testing.T) {
	s, h := projectionServer(t, Options{LegacyAppID: "installed-app"})
	admin := loginProjectionUser(t, h, "admin")
	other := createProjectionEnvironment(t, h, admin, "交付迁入")
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "deploy_project.jsonl")
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const row = `{"id":"same","version":"1","name":"history"}`
	write(row)
	run := func(env string, check bool, expectedApp string) (legacydelivery.ImportCount, error) {
		t.Helper()
		target := ImportTarget{Environment: env, InstalledApp: "installed-app", Check: check}
		var count legacydelivery.ImportCount
		err := target.Run(ctx, s.DB, func(tx *sql.Tx, app string) error {
			if app != expectedApp {
				t.Fatalf("got app %q, want %q", app, expectedApp)
			}
			counts, err := legacydelivery.ImportDirectoryTx(ctx, tx, dir)
			if err == nil {
				count = counts[0]
			}
			return err
		})
		return count, err
	}
	if c, err := run("", false, "installed-app"); err != nil || c.Inserted != 1 {
		t.Fatal(c, err)
	}
	var namespace string
	if err := s.DB.QueryRow("SELECT current_schema()").Scan(&namespace); err != nil {
		t.Fatal(err)
	}
	namespace = environmentNamespace(namespace, other)
	if c, err := run(other, true, other); err != nil || c.Inserted != 1 {
		t.Fatal(c, err)
	}
	// Dry runs that created a new environment schema must roll back the DDL too.
	var registered bool
	if err := s.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM pg_namespace WHERE nspname=$1)", namespace).Scan(&registered); err != nil || registered {
		t.Fatal("dry-run namespace", registered, err)
	}
	write(`{"id":"same","version":"2","name":"other"}`)
	if c, err := run(other, false, other); err != nil || c.Inserted != 1 {
		t.Fatal(c, err)
	}
	if c, err := run(other, false, other); err != nil || c.Unchanged != 1 {
		t.Fatal(c, err)
	}
	write("{\"id\":\"before-conflict\",\"version\":\"3\",\"name\":\"cancelled\"}\n" + row)
	if _, err := run(other, false, other); err == nil {
		t.Fatal("conflicting history was accepted")
	}
	if _, err := run("missing-target", false, ""); err == nil {
		t.Fatal("unknown environment was accepted")
	}
	scope, err := s.legacyEnvironment(ctx, other)
	if err != nil {
		t.Fatal(err)
	}
	for db, name := range map[*sql.DB]string{s.DB: "history", scope.db: "other"} {
		var total int
		var value string
		if err := db.QueryRow("SELECT count(*),min(name) FROM legacy_deploy_project").Scan(&total, &value); err != nil || total != 1 || value != name {
			t.Fatal(total, value, err)
		}
	}
}

func TestEnvironmentHTTPRoutesOpenOnFirstRequest(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	first := createProjectionEnvironment(t, h, admin, "有请求的环境")
	second := createProjectionEnvironment(t, h, admin, "只运行后台任务的环境")
	active, err := s.legacyEnvironment(t.Context(), first)
	if err != nil {
		t.Fatal(err)
	}
	quiet, err := s.legacyEnvironment(t.Context(), second)
	if err != nil {
		t.Fatal(err)
	}
	if active.mux != nil || quiet.mux != nil {
		t.Fatal("opening data also built HTTP routes")
	}
	identityRequest(t, h, "POST", testNativeAPI+"/session/environment", portalInput{"environmentId": first}, admin, 200, nil)
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			r := httptest.NewRequest("GET", legacysystem.DictionaryPath, nil)
			r.AddCookie(admin)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 200 {
				t.Errorf("http status %d", w.Code)
			}
		})
	}
	workers.Wait()
	if active.mux == nil || quiet.mux != nil {
		t.Fatal("HTTP routes initialized for the wrong environment")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := active.db.PingContext(t.Context()); err == nil {
		t.Fatal("closed scope still accepts queries")
	}
	if err := quiet.db.PingContext(t.Context()); err == nil {
		t.Fatal("idle scope still accepts queries")
	}
	if _, err := s.legacyEnvironment(t.Context(), first); !errors.Is(err, sql.ErrConnDone) {
		t.Fatal(err)
	}
	if err := s.DB.PingContext(t.Context()); err != nil {
		t.Fatal("the caller's DB was closed", err)
	}
}
