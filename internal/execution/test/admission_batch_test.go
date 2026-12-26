package execution_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"hiops/internal/execution"
	"hiops/internal/testkit"
)

func admissionService(t testing.TB) *execution.Service {
	t.Helper()
	db := testkit.Postgres(t)
	if _, err := db.ExecContext(t.Context(), execution.Schema); err != nil {
		t.Fatal(err)
	}
	s := execution.NewService(execution.Options{DB: db})
	s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true})
	return s
}

func admissionRequest(t testing.TB, hosts []string) execution.CreateRunRequest {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"hosts": hosts, "threshold": json.Number("9007199254740993")})
	if err != nil {
		t.Fatal(err)
	}
	return execution.CreateRunRequest{
		EnvID: "main", Kind: execution.KindTemplate, Name: "批量受理", ServiceName: "cart", Actor: "planner",
		Steps: []execution.StepSpec{{
			Key: "apply", Name: "写入", ExecutorType: "admissionProbe", Input: raw,
			Policy: execution.StepPolicy{BatchSize: 10, RetryCount: 2},
		}},
	}
}

func BenchmarkAdmissionPostgres(b *testing.B) {
	for _, size := range []int{1, 100, 1000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			s := admissionService(b)
			hosts := make([]string, size)
			for i := range hosts {
				hosts[i] = fmt.Sprintf("node-%04d", i)
			}
			req := admissionRequest(b, hosts)
			ctx := b.Context()
			b.ReportAllocs()
			for b.Loop() {
				tx, err := s.DB.BeginTx(ctx, nil)
				if err != nil {
					b.Fatal(err)
				}
				run, err := s.CreateRunTx(ctx, tx, req)
				if rb := tx.Rollback(); rb != nil {
					b.Fatal(rb)
				}
				if err != nil {
					b.Fatal(err)
				}
				if len(run.Steps) != 1 || len(run.Steps[0].Targets) != size {
					b.Fatal("incomplete target expansion")
				}
			}
		})
	}
}

func TestTargetLockBatchPostgres(t *testing.T) {
	ctx := t.Context()
	db := admissionService(t).DB
	if _, err := db.ExecContext(ctx, `CREATE TABLE lock_inserts (n int);
CREATE FUNCTION count_lock_inserts() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO lock_inserts SELECT count(*) FROM acquired;
 RETURN NULL;
END $$;
CREATE TRIGGER count_insert AFTER INSERT ON exec_target_locks
 REFERENCING NEW TABLE AS acquired FOR EACH STATEMENT EXECUTE FUNCTION count_lock_inserts()`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	lock := func(host string) execution.TargetLockKey {
		return execution.TargetLockKey{EnvID: "main", ServiceName: "cart", TargetKey: host}
	}
	keys := []execution.TargetLockKey{
		lock("z"), lock(" first  "), lock("first"), lock(""), lock("节点,\"\\{}"),
		{EnvID: "east", ServiceName: "cart", TargetKey: "first"},
		{EnvID: "main", ServiceName: "billing", TargetKey: "first"},
	}
	if err := execution.AcquireTargetLocksTx(ctx, tx, "existing", "delivery", keys); err != nil {
		t.Fatal(err)
	}
	var statements, inserted int
	if err := tx.QueryRowContext(ctx, `SELECT count(*),coalesce(sum(n),0) FROM lock_inserts`).Scan(&statements, &inserted); err != nil {
		t.Fatal(err)
	}
	if statements != 1 || inserted != 5 {
		t.Errorf("expected one insert for five distinct instances, got statements=%d inserted=%d", statements, inserted)
	}
	// A retry may already own some of the requested keys. The original owner kind must survive.
	if err := execution.AcquireTargetLocksTx(ctx, tx, "existing", "", []execution.TargetLockKey{lock("first"), lock("next")}); err != nil {
		t.Fatal(err)
	}
	err = execution.AcquireTargetLocksTx(ctx, tx, "other", "", []execution.TargetLockKey{lock("z"), lock("first"), lock("a")})
	var conflict execution.TargetLockConflict
	if !errors.As(err, &conflict) || !errors.Is(err, execution.ErrTargetLocked) ||
		conflict.ServiceName != "cart" || conflict.TargetKey != "first" || conflict.HolderRunID != "existing" || conflict.OwnerKind != "delivery" {
		t.Fatalf("expected first conflict in canonical order with original owner, got %+v", err)
	}
	// The caller can continue the transaction after handling a business conflict.
	var count int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM exec_target_locks WHERE run_id='other'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Errorf("conflicting batch left %d partial locks", count)
	}
	if err := execution.ReleaseTargetLocksTx(ctx, tx, "existing"); err != nil {
		t.Fatal(err)
	}
	if err := execution.AcquireTargetLocksTx(ctx, tx, "other", "", keys); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM exec_target_locks WHERE run_id='other' AND owner_kind='kernel'`).Scan(&count); err != nil || count != 5 {
		t.Fatalf("unexpected retry after release: count=%d err=%v", count, err)
	}
}

func TestTargetLockBatchWaitsForConcurrentOwnerPostgres(t *testing.T) {
	db := admissionService(t).DB
	for _, commit := range []bool{true, false} {
		t.Run(fmt.Sprintf("commit=%t", commit), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			holder, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = holder.Rollback() })
			waiter, err := db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = waiter.Rollback() })
			key := execution.TargetLockKey{EnvID: t.Name(), ServiceName: "cart", TargetKey: "second"}
			if err := execution.AcquireTargetLocksTx(ctx, holder, "other", "template", []execution.TargetLockKey{key}); err != nil {
				t.Fatal(err)
			}
			var ownerPID, waiterPID int
			if err := holder.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&ownerPID); err != nil {
				t.Fatal(err)
			}
			if err := waiter.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&waiterPID); err != nil {
				t.Fatal(err)
			}
			first := key
			first.TargetKey = "first"
			done := make(chan error, 1)
			go func() {
				done <- execution.AcquireTargetLocksTx(ctx, waiter, "new", "delivery", []execution.TargetLockKey{key, first})
			}()
			for {
				var blocked bool
				if err := holder.QueryRowContext(ctx, `SELECT $1::int=ANY(pg_blocking_pids($2))`, ownerPID, waiterPID).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				if blocked {
					break
				}
				select {
				case early := <-done:
					t.Fatalf("acquired before holder finished: %v", early)
				case <-time.After(5 * time.Millisecond):
				case <-ctx.Done():
					t.Fatal(ctx.Err())
				}
			}
			if commit {
				if err := holder.Commit(); err != nil {
					t.Fatal(err)
				}
				var conflict execution.TargetLockConflict
				if err := <-done; !errors.As(err, &conflict) || conflict.TargetKey != key.TargetKey || conflict.HolderRunID != "other" || conflict.OwnerKind != "template" {
					t.Fatalf("expected committed owner after wait, got %v", err)
				}
			} else {
				if err := holder.Rollback(); err != nil {
					t.Fatal(err)
				}
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
			var owned int
			if err := waiter.QueryRowContext(ctx, `SELECT count(*) FROM exec_target_locks WHERE env_id=$1 AND run_id='new'`, key.EnvID).Scan(&owned); err != nil {
				t.Fatal(err)
			}
			if commit && owned != 0 || !commit && owned != 2 {
				t.Fatalf("partially acquired target locks: %d", owned)
			}
		})
	}
}
