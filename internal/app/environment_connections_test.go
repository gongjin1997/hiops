package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/store"
)

type environmentSessionProbe struct {
	scope string
	path  string
	db    *sql.DB
}

func prepareEnvironmentSessionProbes(t *testing.T, n int) (*Server, []environmentSessionProbe) {
	t.Helper()
	s, _ := projectionServer(t, Options{})
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	ctx := t.Context()
	probes := make([]environmentSessionProbe, 0, n)
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("connection-probe-%02d", i)
		if _, err := s.DB.ExecContext(ctx, "INSERT INTO projects(id,name) VALUES($1,$1)", id); err != nil {
			t.Fatal(err)
		}
		scope, err := s.legacyEnvironment(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := scope.db.ExecContext(ctx, "CREATE TABLE environment_session_probe (value text)"); err != nil {
			t.Fatal(err)
		}
		if _, err := scope.db.ExecContext(ctx, "INSERT INTO environment_session_probe VALUES($1)", id); err != nil {
			t.Fatal(err)
		}
		var path string
		if err := scope.db.QueryRowContext(ctx, "SHOW search_path").Scan(&path); err != nil {
			t.Fatal(err)
		}
		probes = append(probes, environmentSessionProbe{id, path, scope.db})
	}
	return s, probes
}

func TestSharedEnvironmentSessionsResetBeforeReassignment(t *testing.T) {
	s, probes := prepareEnvironmentSessionProbes(t, 2)
	ctx := t.Context()
	var pool store.EnvironmentConnections
	defer pool.Close()
	left, err := pool.Open(s.options.EnvironmentDSN, probes[0].path)
	if err != nil {
		t.Fatal(err)
	}
	defer left.Close()
	right, err := pool.Open(s.options.EnvironmentDSN, probes[1].path)
	if err != nil {
		t.Fatal(err)
	}
	defer right.Close()
	conn, err := left.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err = conn.ExecContext(ctx, "SET lock_timeout='17ms'; CREATE TEMP TABLE environment_temp_probe(value text); PREPARE environment_session_probe_before_switch AS SELECT value FROM environment_session_probe"); err != nil {
		t.Fatal(err)
	}
	var first, second int
	if err = conn.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&first); err != nil {
		t.Fatal(err)
	}
	if err = conn.Close(); err != nil {
		t.Fatal(err)
	}
	tx, err := right.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	var scope, timeout string
	var temp, statement bool
	err = tx.QueryRowContext(ctx, "SELECT pg_backend_pid(), value, current_setting('lock_timeout'), to_regclass('pg_temp.environment_temp_probe') IS NOT NULL, EXISTS(SELECT FROM pg_prepared_statements WHERE name='environment_session_probe_before_switch') FROM environment_session_probe").Scan(&second, &scope, &timeout, &temp, &statement)
	if err != nil || first != second || scope != probes[1].scope || timeout != "0" || temp || statement {
		t.Fatalf("switch result %d/%d scope=%s timeout=%s temp=%t prepare=%t err=%v", first, second, scope, timeout, temp, statement, err)
	}
	if _, err = tx.ExecContext(ctx, "INSERT INTO environment_session_probe VALUES('rolled-back')"); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err = tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil || second != pid {
		t.Fatalf("unpinned transaction pid %d/%d: %v", second, pid, err)
	}
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = right.QueryRowContext(ctx, "SELECT count(*) FROM environment_session_probe").Scan(&count); err != nil || count != 1 {
		t.Fatalf("rollback count %d: %v", count, err)
	}
	if err = left.QueryRowContext(ctx, "SELECT value FROM environment_session_probe").Scan(&scope); err != nil || scope != probes[0].scope {
		t.Fatalf("reattached old schema %s: %v", scope, err)
	}
}

func TestMeasureEnvironmentConnectionPolicies(t *testing.T) {
	const n = 12
	s, probes := prepareEnvironmentSessionProbes(t, n)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, policy := range []string{"per-environment", "disconnect-idle", "shared-idle"} {
		t.Run(policy, func(t *testing.T) {
			var pool store.EnvironmentConnections
			defer pool.Close()
			dsn := environmentMeasurementDSN(t, s.options.EnvironmentDSN, policy)
			dbs := make([]*sql.DB, 0, n)
			for _, probe := range probes {
				var db *sql.DB
				var err error
				if policy == "shared-idle" {
					db, err = pool.Open(dsn, probe.path)
				} else {
					db, err = sql.Open("postgres", environmentMeasurementDSN(t, dsn, policy, probe.path))
				}
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { db.Close() })
				db.SetMaxOpenConns(4)
				if policy == "per-environment" {
					db.SetMaxIdleConns(1)
				} else {
					db.SetMaxIdleConns(0)
				}
				dbs = append(dbs, db)
			}
			ctx := t.Context()
			const query = "SELECT pg_backend_pid(),value FROM environment_session_probe"
			stats := func() int {
				var count int
				if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM pg_stat_activity WHERE application_name=$1 AND state='idle'", policy).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			pids := map[int]bool{}
			start := time.Now()
			for range 8 {
				for i, db := range dbs {
					pid, err := environmentMeasurementProbe(ctx, db, query, probes[i].scope)
					if err != nil {
						t.Fatal(err)
					}
					pids[pid] = true
				}
			}
			serial := time.Since(start)
			t.Logf("serial polls=96 idle=%d backend-sessions=%d elapsed=%s", stats(), len(pids), serial)
			if policy == "shared-idle" && (len(pids) != 1 || stats() != 1) {
				t.Fatal("serial polling created additional physical sessions", len(pids))
			}
			const clients = 8
			const rounds = 100
			type event struct {
				pid      int
				duration time.Duration
				err      error
			}
			events := make(chan event, clients*rounds)
			var wg sync.WaitGroup
			start = time.Now()
			for client := range clients {
				wg.Go(func() {
					for range rounds {
						i := client % 4
						at := time.Now()
						pid, err := environmentMeasurementProbe(ctx, dbs[i], query, probes[i].scope)
						events <- event{pid, time.Since(at), err}
					}
				})
			}
			wg.Wait()
			total := time.Since(start)
			close(events)
			pids = map[int]bool{}
			latencies := make([]time.Duration, 0, rounds*clients)
			for result := range events {
				if result.err != nil {
					t.Fatal(result.err)
				}
				pids[result.pid] = true
				latencies = append(latencies, result.duration)
			}
			sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
			t.Logf("hot concurrent clients=%d operations=%d idle=%d used-pids=%d elapsed=%s qps=%.0f p95=%s", clients, len(latencies), stats(), len(pids), total, float64(len(latencies))/total.Seconds(), latencies[len(latencies)*95/100])
			txs := make([]*sql.Tx, 0, n)
			defer func() {
				for _, tx := range txs {
					_ = tx.Rollback()
				}
			}()
			active := map[int]bool{}
			for i, db := range dbs {
				tx, err := db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				txs = append(txs, tx)
				pid, err := environmentMeasurementProbe(ctx, tx, query, probes[i].scope)
				if err != nil {
					t.Fatal(err)
				}
				active[pid] = true
			}
			if len(active) != n {
				t.Fatal("active transactions did not own separate sessions", len(active))
			}
			for _, tx := range txs {
				if err := tx.Rollback(); err != nil {
					t.Fatal(err)
				}
			}
			// Session counting is a server snapshot. The wire close can complete
			// asynchronously relative to the next statistics collector read.
			deadline := time.Now().Add(time.Second)
			want := map[string]int{"per-environment": n, "disconnect-idle": 0, "shared-idle": store.EnvironmentIdleConnections}[policy]
			for stats() > want && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if got := stats(); got != want {
				t.Fatalf("after active burst idle %d, want %d", got, want)
			}
			t.Logf("active burst peak=%d idle-after=%d", len(active), stats())
		})
	}
}

type environmentProbeQuery interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func environmentMeasurementProbe(ctx context.Context, db environmentProbeQuery, query, expected string) (int, error) {
	var pid int
	var value string
	err := db.QueryRowContext(ctx, query).Scan(&pid, &value)
	if err == nil && value != expected {
		err = fmt.Errorf("desired scope %s, returned %s", expected, value)
	}
	return pid, err
}

func environmentMeasurementDSN(t *testing.T, dsn, app string, path ...string) string {
	t.Helper()
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("application_name", app)
		if len(path) != 0 {
			q.Set("search_path", path[0])
		}
		u.RawQuery = q.Encode()
		return u.String()
	}
	dsn += " application_name=" + app
	if len(path) != 0 {
		dsn += " search_path='" + strings.ReplaceAll(path[0], "'", "\\'") + "'"
	}
	return dsn
}

func TestSharedEnvironmentSessionsDiscardDeadConnectionsAndClose(t *testing.T) {
	s, probes := prepareEnvironmentSessionProbes(t, 2)
	ctx := t.Context()
	const query = "SELECT pg_backend_pid(),value FROM environment_session_probe"
	first, err := environmentMeasurementProbe(ctx, probes[0].db, query, probes[0].scope)
	if err != nil {
		t.Fatal(err)
	}
	var ended bool
	if err := s.DB.QueryRowContext(ctx, "SELECT pg_terminate_backend($1)", first).Scan(&ended); err != nil || !ended {
		t.Fatalf("cannot close the isolated test session: %t %v", ended, err)
	}
	fresh, err := environmentMeasurementProbe(ctx, probes[1].db, query, probes[1].scope)
	if err != nil || fresh == first {
		t.Fatalf("dead session reused: %d/%d (%v)", first, fresh, err)
	}

	tx, err := probes[1].db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "INSERT INTO environment_session_probe VALUES('temporary-change')"); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	var inFlight int
	if err := tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&inFlight); err != nil || inFlight != fresh {
		t.Fatalf("closing the idle pool interrupted an active user: %d/%d (%v)", fresh, inFlight, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.legacyEnvironment(ctx, probes[1].scope); !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("closed root accepted a scope: %v", err)
	}
	if err := s.DB.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
}
