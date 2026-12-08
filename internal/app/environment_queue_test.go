package app

import (
	"context"
	"database/sql"
	"errors"
	"hiops/internal/store"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

func TestSlowEnvironmentDoesNotHoldOtherArtifactQueues(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"slow-env", "healthy-env"} {
		if _, err = db.Exec("INSERT INTO projects(id,name) VALUES($1,$1)", id); err != nil {
			t.Fatal(err)
		}
		if _, err = s.legacyEnvironment(t.Context(), id); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	closed := make(chan struct{})
	defer func() { cancel(); <-closed }()
	started := make(chan struct{})
	scanned := make(chan struct{}, 1)
	finished := make(chan struct{})
	ready := atomic.Bool{}
	var passes, slowCalls, concurrent atomic.Int32
	go func() {
		defer close(closed)
		s.runEnvironmentQueues(ctx, environmentQueue{50 * time.Millisecond, func(env *Server, c context.Context) (bool, error) {
			switch env.legacyProject() {
			case s.legacyProject():
				if slowCalls.Add(1) == 1 {
					close(started)
				}
				<-c.Done()
				return false, c.Err()
			case "slow-env":
				return false, errors.New("isolated provider unavailable")
			case "healthy-env":
				if concurrent.Add(1) != 1 {
					t.Error("same environment claimed by this worker twice")
				}
				defer concurrent.Add(-1)
				if !ready.Load() {
					select {
					case scanned <- struct{}{}:
					default:
					}
					return false, nil
				}
				switch passes.Add(1) {
				case 1:
					return true, nil
				case 2:
					close(finished)
				}
			}
			return false, nil
		}})
	}()
	wait := func(c <-chan struct{}) {
		t.Helper()
		select {
		case <-c:
		case <-time.After(4 * time.Second):
			t.Fatal("healthy scope stopped behind a busy or failed scope")
		}
	}
	wait(started)
	wait(scanned)
	ready.Store(true)
	wait(finished)
	if slowCalls.Load() != 1 {
		t.Fatal("slow scope was executed concurrently", slowCalls.Load())
	}
}

func TestQueuesReadOneSharedEnvironmentDirectory(t *testing.T) {
	s, _ := projectionServer(t, Options{})
	const other = "shared-directory-fixture"
	if _, err := s.DB.Exec("INSERT INTO projects(id,name) VALUES($1,$1)", other); err != nil {
		t.Fatal(err)
	}
	if _, err := s.legacyEnvironment(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	// Count executions in PostgreSQL instead of inferring them from Go timers.
	_, err := s.DB.Exec(`CREATE SEQUENCE env_directory_reads;
ALTER TABLE ` + store.LegacyTablePrefix + `environment_storage RENAME TO directory_entries;
CREATE VIEW ` + store.LegacyTablePrefix + `environment_storage AS SELECT * FROM directory_entries WHERE nextval('env_directory_reads') > 0`)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := s.DB.Exec("DROP VIEW " + store.LegacyTablePrefix + "environment_storage; ALTER TABLE directory_entries RENAME TO " + store.LegacyTablePrefix + "environment_storage"); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithCancel(t.Context())
	completed := make(chan struct{})
	seen := make(chan int, 6)
	defer func() { cancel(); <-completed }()
	var queues []environmentQueue
	for i := 0; i < 6; i++ {
		queues = append(queues, environmentQueue{time.Hour, func(env *Server, ctx context.Context) (bool, error) {
			if env.legacyProject() == other {
				seen <- i
			}
			return false, nil
		}})
	}
	go func() { defer close(completed); s.runEnvironmentQueues(ctx, queues...) }()
	delivered := map[int]bool{}
	for len(delivered) < len(queues) {
		select {
		case i := <-seen:
			delivered[i] = true
		case <-time.After(4 * time.Second):
			t.Fatal("scheduled scope missing", delivered)
		}
	}
	var reads int
	if err := s.DB.QueryRow("SELECT last_value FROM env_directory_reads").Scan(&reads); err != nil || reads != 1 {
		t.Fatalf("six queues should share the initial database read: %d, %v", reads, err)
	}
}

func TestColdEnvironmentDoesNotExhaustOtherScopeConnections(t *testing.T) {
	s, _ := projectionServer(t, Options{})
	s.DB.SetMaxOpenConns(3)
	const slow, healthy = "scope-open-wait", "scope-open-other"
	if _, err := s.DB.Exec("INSERT INTO projects(id,name) VALUES($1,$1),($2,$2)", slow, healthy); err != nil {
		t.Fatal(err)
	}
	block, err := s.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer block.Rollback()
	var base string
	var locker int
	if err := block.QueryRow("SELECT current_schema(),pg_backend_pid()").Scan(&base, &locker); err != nil {
		t.Fatal(err)
	}
	key := "hiops:env-storage:" + environmentNamespace(base, slow)
	if _, err := block.Exec("SELECT pg_advisory_xact_lock(hashtextextended($1,0))", key); err != nil {
		t.Fatal(err)
	}
	observe, err := sql.Open("postgres", os.Getenv("HIOPS_TEST_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	defer observe.Close()
	leaderCtx, stopLeader := context.WithCancel(t.Context())
	defer stopLeader()
	first := make(chan error, 1)
	go func() { _, err := s.legacyEnvironment(leaderCtx, slow); first <- err }()
	blocked := func() int {
		t.Helper()
		var n int
		if err := observe.QueryRow("SELECT count(*) FROM pg_stat_activity WHERE $1=ANY(pg_blocking_pids(pid))", locker).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	deadline := time.Now().Add(4 * time.Second)
	for blocked() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("initial scope did not block on its migration")
		}
		time.Sleep(10 * time.Millisecond)
	}
	waitCtx, stopWait := context.WithTimeout(t.Context(), 12*time.Second)
	defer stopWait()
	type result struct {
		scope *legacyEnvironment
		err   error
	}
	const count = 8
	started := make(chan bool, count)
	results := make(chan result, count)
	for range count {
		go func() { started <- true; v, e := s.legacyEnvironment(waitCtx, slow); results <- result{v, e} }()
	}
	for range count {
		<-started
	}
	short, release := context.WithTimeout(t.Context(), 150*time.Millisecond)
	_, err = s.legacyEnvironment(short, slow)
	release()
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("waiter cancellation", err)
	}
	if used := s.DB.Stats().InUse; used != 2 {
		t.Fatalf("expected one open transaction and one scope migration, got %d active connections", used)
	}
	if n := blocked(); n != 1 {
		t.Fatalf("one environment should have one waiting migration, got %d", n)
	}
	other, e := s.legacyEnvironment(waitCtx, healthy)
	if e != nil || other == nil {
		t.Fatal("unrelated scope failed during cold initialization", e)
	}
	stopLeader()
	if e = <-first; !errors.Is(e, context.Canceled) {
		t.Fatal("leader cancellation", e)
	}
	if e = block.Rollback(); e != nil {
		t.Fatal(e)
	}
	var common *legacyEnvironment
	for range count {
		got := <-results
		if got.err != nil || got.scope == nil || (common != nil && got.scope != common) {
			t.Fatal("scope was lost or opened twice after cancellation", got.err)
		}
		common = got.scope
	}
	if common == other {
		t.Fatal("unrelated scope shared a handler")
	}
}
