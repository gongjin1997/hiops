package store_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"hiops/internal/iam/perm"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestAuthorizeChangeActiveEnvironmentPostgres(t *testing.T) {
	db := testkit.Environment(t)
	testkit.AddAdmin(t, db, "admin")
	testkit.AddUser(t, db, "operator", "main", perm.LevelOperate)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	change := func(tx *sql.Tx, actor string) error {
		return store.AuthorizeChange(ctx, tx, "main", actor, perm.LevelOperate, errors.New("denied"))
	}
	testkit.InTx(t, db, func(tx *sql.Tx) error {
		return errors.Join(change(tx, "admin"), change(tx, "operator"))
	})
	writer, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	done := make(chan struct{})
	var result error
	testkit.InTx(t, db, func(removal *sql.Tx) error {
		if err := store.LockReleaseProject(ctx, removal, "main"); err != nil {
			return err
		}
		if _, err := removal.ExecContext(ctx, "UPDATE env_environments SET deleted_at=now() WHERE id='main'"); err != nil {
			return err
		}
		go func() {
			defer close(done)
			result = change(writer, "operator")
		}()
		return testkit.WaitBlockedWriter(ctx, removal, done)
	})
	<-done
	if !errors.Is(result, sql.ErrNoRows) {
		t.Fatalf("waiting operator: %v", result)
	}
	if err := change(writer, "admin"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("admin after deletion: %v", err)
	}
}

type querier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// newEnvironments has the environments "left" and "right". Each has a table
// "marker" with its own name in it.
func newEnvironments(t *testing.T) (*store.Environments, *sql.DB) {
	t.Helper()
	platform, dsn := testkit.PlatformDSN(t)
	for _, id := range []string{"left", "right"} {
		if _, err := testkit.AddEnvironment(t, platform, id).Exec(`CREATE TABLE marker AS SELECT '` + id + `'::text AS value`); err != nil {
			t.Fatal(err)
		}
	}
	envs := store.NewEnvironments(platform, dsn)
	t.Cleanup(func() { _ = envs.Close() })
	return envs, platform
}

func openEnvironment(t *testing.T, envs *store.Environments, id string) *sql.DB {
	t.Helper()
	db, err := envs.Open(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return db
}

// session returns the PostgreSQL process that answers for the environment id.
func session(t *testing.T, q querier, id string) (pid int) {
	t.Helper()
	var value string
	if err := q.QueryRowContext(t.Context(), "SELECT pg_backend_pid(),value FROM marker").Scan(&pid, &value); err != nil || value != id {
		t.Fatalf("read the tables of %q, want %q: %v", value, id, err)
	}
	return pid
}

func TestEnvironmentsAreOpenedOncePostgres(t *testing.T) {
	envs, platform := newEnvironments(t)
	left := openEnvironment(t, envs, "left")
	if openEnvironment(t, envs, "left") != left || openEnvironment(t, envs, "right") == left {
		t.Fatal("each environment has one pool")
	}
	if _, err := envs.Open(t.Context(), "unknown"); err == nil || !strings.Contains(err.Error(), "unknown") {
		t.Fatal(err)
	}
	// A cancelled first caller does not spoil the environment for the next.
	if _, err := platform.Exec(`INSERT INTO env_environments(id,name) VALUES('later','later')`); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := envs.Open(cancelled, "right"); err != nil {
		t.Fatal("an open environment needs no query", err)
	}
	if _, err := envs.Open(cancelled, "later"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := envs.Open(t.Context(), "later"); err == nil {
		t.Fatal("an environment without tables was opened")
	}
}

// Environments share idle sessions. Nothing of one environment may be left
// when another one takes over its session.
func TestSharedSessionsAreResetPostgres(t *testing.T) {
	envs, _ := newEnvironments(t)
	left, right := openEnvironment(t, envs, "left"), openEnvironment(t, envs, "right")
	ctx := t.Context()
	conn, err := left.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, `SET lock_timeout='17ms'; CREATE TEMP TABLE leftover(value text); PREPARE leftover AS SELECT value FROM marker`); err != nil {
		t.Fatal(err)
	}
	first := session(t, conn, "left")
	if err = conn.Close(); err != nil {
		t.Fatal(err)
	}
	tx, err := right.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if second := session(t, tx, "right"); second != first {
		t.Fatalf("the idle session %d was not used again: %d", first, second)
	}
	var clean bool
	if err = tx.QueryRowContext(ctx, `SELECT current_setting('lock_timeout')='0' AND to_regclass('pg_temp.leftover') IS NULL
 AND NOT EXISTS(SELECT FROM pg_prepared_statements WHERE name='leftover')`).Scan(&clean); err != nil || !clean {
		t.Fatal("the session keeps settings of another environment", err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	session(t, left, "left")
}

func TestDeadSessionsAndClosePostgres(t *testing.T) {
	envs, platform := newEnvironments(t)
	left, right := openEnvironment(t, envs, "left"), openEnvironment(t, envs, "right")
	first := session(t, left, "left")
	var ended bool
	if err := platform.QueryRow("SELECT pg_terminate_backend($1,5000)", first).Scan(&ended); err != nil || !ended {
		t.Fatal("cannot end the session of this test", err)
	}
	if session(t, right, "right") == first {
		t.Fatal("a dead session was used again")
	}
	tx, err := right.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	running := session(t, tx, "right")
	if err = envs.Close(); err != nil {
		t.Fatal(err)
	}
	if session(t, tx, "right") != running {
		t.Fatal("closing interrupted a running transaction")
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err = envs.Open(t.Context(), "left"); !errors.Is(err, sql.ErrConnDone) {
		t.Fatal(err)
	}
	if err = platform.Ping(); err != nil {
		t.Fatal("the platform pool belongs to the caller", err)
	}
}

// One cold environment must not put every caller on the platform connection
// queue. A cancelled caller must not make the others lose their turn.
func TestEnvironmentOpenCancellationPostgres(t *testing.T) {
	envs, platform := newEnvironments(t)
	platform.SetMaxOpenConns(1)
	block, err := platform.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer block.Close()
	waits := platform.Stats().WaitCount
	waitFor := func(want int64) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for platform.Stats().WaitCount < want {
			if time.Now().After(deadline) {
				t.Fatal("expected a registration query")
			}
			time.Sleep(time.Millisecond)
		}
	}
	first, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := envs.Open(first, "left"); done <- err }()
	waitFor(waits + 1)
	short, stop := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer stop()
	if _, err := envs.Open(short, "left"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if got := platform.Stats().WaitCount - waits; got != 1 {
		t.Fatalf("concurrent opens queued %d queries, want one", got)
	}
	next, finish := context.WithTimeout(t.Context(), 8*time.Second)
	defer finish()
	other := make(chan error, 1)
	go func() { _, err := envs.Open(next, "left"); other <- err }()
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	waitFor(waits + 2)
	if err := block.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-other; err != nil {
		t.Fatal(err)
	}
	if openEnvironment(t, envs, "left") == nil {
		t.Fatal("environment lost after retry")
	}
}

func TestEnvironmentRegistrationMismatchPostgres(t *testing.T) {
	envs, platform := newEnvironments(t)
	if _, err := platform.Exec("UPDATE env_storages SET namespace='unrelated' WHERE environment_id='left'"); err != nil {
		t.Fatal(err)
	}
	if db, err := envs.Open(t.Context(), "left"); err == nil || db != nil {
		t.Fatal("wrong pool opened")
	}
	tx, err := platform.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := store.InEnvironment(t.Context(), tx, "left", func() error { t.Fatal("wrong environment selected"); return nil }); err == nil {
		t.Fatal("mismatched registration must fail")
	}
	if openEnvironment(t, envs, "right") == nil {
		t.Fatal("unrelated environment not available")
	}
}
