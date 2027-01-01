package execution_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
)

func admissionDB(t testing.TB) (*sql.DB, string) {
	t.Helper()
	db, dsn := testkit.PlatformDSN(t)
	if _, err := db.ExecContext(t.Context(), "INSERT INTO env_environments(id,name,environment_class) VALUES ('main','演练环境','staging')"); err != nil {
		t.Fatal(err)
	}
	return db, dsn
}

func admissionService(t testing.TB) *execution.Service {
	t.Helper()
	db, _ := admissionDB(t)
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

func TestExecutionPolicyBoundsPostgres(t *testing.T) {
	s := admissionService(t)
	check := func(run execution.RunPolicy, step execution.StepPolicy, want ...string) {
		t.Helper()
		req := admissionRequest(t, []string{"one"})
		req.Policy, req.Steps[0].Policy = run, step
		tx, err := s.DB.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		_, err = s.CreateRunTx(t.Context(), tx, req)
		if len(want) == 0 {
			if err != nil {
				t.Errorf("valid boundary: %v", err)
			}
			return
		}
		fields, ok := httpx.AsFieldErrors(err)
		if !ok {
			t.Errorf("want %v, got %v", want, err)
			return
		}
		var got []string
		for _, field := range fields.List() {
			got = append(got, field.Field)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("fields %v, want %v", got, want)
		}
	}
	check(execution.RunPolicy{OverallTimeoutSeconds: -1, MaxErrorCount: -1}, execution.StepPolicy{}, "policy.overallTimeoutSeconds", "policy.maxErrorCount")
	check(execution.RunPolicy{}, execution.StepPolicy{RetryCount: math.MaxInt32}, "steps[0].policy.retryCount")
	seconds := int64(math.MaxInt64) / int64(time.Second)
	if int64(math.MaxInt) > seconds {
		maxTime := int(seconds)
		check(execution.RunPolicy{OverallTimeoutSeconds: maxTime, MaxErrorCount: math.MaxInt32}, execution.StepPolicy{
			StartAfterSeconds: maxTime, TimeoutSeconds: maxTime, RetryIntervalSeconds: maxTime, RetryCount: math.MaxInt32 - 1,
		})
		check(execution.RunPolicy{OverallTimeoutSeconds: maxTime + 1, MaxErrorCount: math.MaxInt}, execution.StepPolicy{
			StartAfterSeconds: maxTime + 1, TimeoutSeconds: maxTime + 1, RetryIntervalSeconds: maxTime + 1,
		}, "policy.overallTimeoutSeconds", "policy.maxErrorCount", "steps[0].policy.startAfterSeconds", "steps[0].policy.timeoutSeconds", "steps[0].policy.retryIntervalSeconds")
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
		return execution.TargetLockKey{ServiceName: "cart", TargetKey: host}
	}
	keys := []execution.TargetLockKey{
		lock("z"), lock(" first  "), lock("first"), lock(""), lock("节点,\"\\{}"),
		lock("other-host"),
		{ServiceName: "billing", TargetKey: "first"},
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO exec_runs(id,environment_id,kind) VALUES('existing','main','delivery_plan')"); err != nil {
		t.Fatal(err)
	}
	if err := execution.AcquireTargetLocksTx(ctx, tx, "main", "existing", keys); err != nil {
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
	if err := execution.AcquireTargetLocksTx(ctx, tx, "main", "existing", []execution.TargetLockKey{lock("first"), lock("next")}); err != nil {
		t.Fatal(err)
	}
	err = execution.AcquireTargetLocksTx(ctx, tx, "main", "other", []execution.TargetLockKey{lock("z"), lock("first"), lock("a")})
	var conflict execution.TargetLockConflict
	if !errors.As(err, &conflict) || !errors.Is(err, execution.ErrTargetLocked) ||
		conflict.ServiceName != "cart" || conflict.TargetKey != "first" || conflict.HolderRunID != "existing" || conflict.OwnerKind != execution.KindDeliveryPlan {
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
	if err := execution.AcquireTargetLocksTx(ctx, tx, "main", "other", keys); err != nil {
		t.Fatal(err)
	}
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM exec_target_locks WHERE run_id='other'`).Scan(&count); err != nil || count != 5 {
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
			envID := t.Name()
			testkit.AddEnvironment(t, db, envID)
			key := execution.TargetLockKey{ServiceName: "cart", TargetKey: "second"}
			if err := execution.AcquireTargetLocksTx(ctx, holder, envID, "other", []execution.TargetLockKey{key}); err != nil {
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
				done <- execution.AcquireTargetLocksTx(ctx, waiter, envID, "new", []execution.TargetLockKey{key, first})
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
				if _, err := holder.ExecContext(ctx, "INSERT INTO exec_runs(id,environment_id,kind) VALUES ('other',$1,'template')", envID); err != nil {
					t.Fatal(err)
				}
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
			if err := waiter.QueryRowContext(ctx, `SELECT count(*) FROM exec_target_locks WHERE environment_id=$1 AND run_id='new'`, envID).Scan(&owned); err != nil {
				t.Fatal(err)
			}
			if commit && owned != 0 || !commit && owned != 2 {
				t.Fatalf("partially acquired target locks: %d", owned)
			}
		})
	}
}

func TestAdmissionBatchPostgres(t *testing.T) {
	ctx := t.Context()
	s := admissionService(t)
	if _, err := s.DB.ExecContext(ctx, `CREATE TABLE admission_inserts (name text);
CREATE FUNCTION count_admission_inserts() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 INSERT INTO admission_inserts VALUES(TG_TABLE_NAME);
 RETURN NULL;
END $$;
CREATE TRIGGER step_insert AFTER INSERT ON exec_steps FOR EACH STATEMENT EXECUTE FUNCTION count_admission_inserts();
CREATE TRIGGER target_insert AFTER INSERT ON exec_targets FOR EACH STATEMENT EXECUTE FUNCTION count_admission_inserts();
ALTER TABLE exec_targets ADD CONSTRAINT reject_last_target CHECK (target_key <> 'reject-last')`); err != nil {
		t.Fatal(err)
	}
	keys := []string{" first ", "NULL", "first", "节点,\"\\{}\t\nend", "", "last"}
	req := admissionRequest(t, keys)
	req.IdempotencyKey = "admission-one"
	req.Steps[0].Policy.BatchSize = 2
	req.Steps = append(req.Steps,
		execution.StepSpec{Key: "check", ExecutorType: "admissionProbe", DependsOn: []string{"apply"}},
		execution.StepSpec{Key: "verify", ExecutorType: "admissionProbe", DependsOn: []string{"apply", "check"}, Input: json.RawMessage("null")})
	run, err := s.CreateRun(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Steps) != 3 || run.Status != execution.StatusPending {
		t.Fatalf("incomplete run: %d steps, status=%s", len(run.Steps), run.Status)
	}
	for i, st := range run.Steps {
		spec := req.Steps[i]
		if st.StepKey != spec.Key || st.Position != i || st.Name != spec.Name || st.RunID != run.ID || st.Status != execution.StatusPending ||
			!slices.Equal(st.DependsOn, spec.DependsOn) || st.Policy != spec.Policy {
			t.Fatalf("step %d lost input, dependencies or policy: %+v", i, st)
		}
	}
	var input struct {
		Threshold json.Number `json:"threshold"`
	}
	if err := json.Unmarshal(run.Steps[0].Input, &input); err != nil || input.Threshold.String() != "9007199254740993" ||
		string(run.Steps[1].Input) != "{}" || string(run.Steps[2].Input) != "null" {
		t.Fatal("JSON number precision, empty input or explicit JSON null changed")
	}
	targets := run.Steps[0].Targets
	wantKeys := []string{"first", "NULL", keys[3], "target-4", "last"}
	if len(targets) != len(wantKeys) {
		t.Fatalf("got %d targets", len(targets))
	}
	for i, ord := range []int{0, 1, 3, 4, 5} {
		got := targets[i]
		if got.TargetKey != wantKeys[i] || got.Ordinal != ord || got.BatchIndex != ord/2 || got.MaxAttempts != 3 ||
			got.RunID != run.ID || got.StepID != run.Steps[0].ID || got.TargetKind != execution.TargetHost || got.ServiceName != req.ServiceName ||
			got.Status != execution.StatusPending {
			t.Fatalf("target %d changed: %+v", i, got)
		}
	}
	if len(run.Steps[1].Targets) != 1 || run.Steps[1].Targets[0].TargetKind != execution.TargetExternal {
		t.Fatal("missing external target")
	}
	replay, err := s.CreateRun(ctx, req)
	if err != nil || !reflect.DeepEqual(replay, run) {
		t.Fatalf("admission and idempotent replay differ: %v", err)
	}
	failed := admissionRequest(t, []string{"new-host", "reject-last"})
	if _, err := s.CreateRun(ctx, failed); err == nil {
		t.Fatal("last target error must roll back admission")
	}
	var stepWrites, targetWrites, locks, unlocked, runs int
	if err := s.DB.QueryRowContext(ctx, `SELECT
 count(*) FILTER (WHERE name='exec_steps'),count(*) FILTER (WHERE name='exec_targets'),
 (SELECT count(*) FROM exec_target_locks),
 (SELECT count(*) FROM exec_targets t LEFT JOIN exec_target_locks l USING (run_id,service_name,target_key)
   WHERE t.target_kind='host' AND l.run_id IS NULL),
 (SELECT count(*) FROM exec_runs)
FROM admission_inserts`).Scan(&stepWrites, &targetWrites, &locks, &unlocked, &runs); err != nil {
		t.Fatal(err)
	}
	if stepWrites != 1 || targetWrites != 1 || locks != len(wantKeys) || unlocked != 0 || runs != 1 {
		t.Fatalf("step inserts=%d target inserts=%d locks=%d unlocked=%d runs=%d", stepWrites, targetWrites, locks, unlocked, runs)
	}
}

func TestSingleTargetAdmissionPostgres(t *testing.T) {
	ctx := t.Context()
	s := admissionService(t)
	req := admissionRequest(t, []string{" 节点,a "})
	req.Policy.OverallTimeoutSeconds = 3600
	req.Inputs = json.RawMessage(`{"z":null,"a":9007199254740993}`)
	run, err := s.CreateRun(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	if len(run.Steps) != 1 || len(run.Steps[0].Targets) != 1 {
		t.Fatal("missing single host")
	}
	persisted, err := s.GetRun(ctx, req.EnvID, run.ID)
	if err != nil || !reflect.DeepEqual(persisted, run) {
		t.Fatalf("admission and persisted single target run differ: %v", err)
	}
	step := run.Steps[0]
	target := step.Targets[0]
	if step.Position != 0 || step.StepKey != "apply" || step.Policy.BatchSize != 10 || len(step.DependsOn) != 0 ||
		target.TargetKey != "节点,a" || target.Ordinal != 0 || target.BatchIndex != 0 || target.MaxAttempts != 3 || target.ServiceName != req.ServiceName {
		t.Fatalf("single host lost rollout settings: %+v", target)
	}
	tx, err := s.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	keys := []execution.TargetLockKey{{ServiceName: req.ServiceName, TargetKey: target.TargetKey}}
	if err := execution.AcquireTargetLocksTx(ctx, tx, "main", run.ID, keys); err != nil {
		t.Fatal(err)
	}
	var conflict execution.TargetLockConflict
	if err := execution.AcquireTargetLocksTx(ctx, tx, "main", "other", keys); !errors.As(err, &conflict) || conflict.HolderRunID != run.ID || conflict.OwnerKind != req.Kind {
		t.Fatalf("incorrect single instance owner: %v", err)
	}
	if err := execution.ReleaseTargetLocksTx(ctx, tx, run.ID); err != nil {
		t.Fatal(err)
	}
	if err := execution.AcquireTargetLocksTx(ctx, tx, "main", "other", keys); err != nil {
		t.Fatal(err)
	}
}

func TestAdmissionRequiresCompleteLedgerPostgres(t *testing.T) {
	for _, tc := range []struct{ name, table, trigger, want string }{
		{"exec_runs", "exec_runs", "RETURN NULL;", ""},
		{"exec_steps", "exec_steps", "RETURN NULL;", "执行受理时写入了 0 个步骤，应为 1 个"},
		{"position", "exec_steps", "NEW.position := NEW.position+1; RETURN NEW;", "执行受理时第 1 步的编号或顺序不匹配"},
		{"exec_targets", "exec_targets", "RETURN NULL;", "执行受理时第 1 步写入了 0 个目标，应为 2 个"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s := admissionService(t)
			// Simulate an insert that PostgreSQL accepts but omits or changes.
			if _, err := s.DB.ExecContext(ctx, `CREATE FUNCTION omit_admission_row() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 `+tc.trigger+`
END $$;
CREATE TRIGGER omit_row BEFORE INSERT ON `+tc.table+` FOR EACH ROW EXECUTE FUNCTION omit_admission_row()`); err != nil {
				t.Fatal(err)
			}
			req := admissionRequest(t, []string{"first", "second"})
			if _, err := s.CreateRun(ctx, req); err == nil {
				t.Fatalf("accepted incomplete rows from %s", tc.table)
			} else if tc.want != "" && err.Error() != tc.want {
				t.Fatalf("admission error=%q, want %q", err, tc.want)
			}
			var count int
			if err := s.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM exec_runs)
 + (SELECT count(*) FROM exec_steps) + (SELECT count(*) FROM exec_targets)
 + (SELECT count(*) FROM exec_target_locks) + (SELECT count(*) FROM exec_events)`).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 0 {
				t.Fatalf("failed admission left %d records", count)
			}
		})
	}
}

func TestTargetLockEnvironmentsPostgres(t *testing.T) {
	s := admissionService(t)
	testkit.AddEnvironment(t, s.DB, "east")
	req := admissionRequest(t, []string{"web-1", "web-2"})
	for _, envID := range []string{"main", "east"} {
		req.EnvID = envID
		run, err := s.CreateRun(t.Context(), req)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.CreateRun(t.Context(), req)
		var conflict execution.TargetLockConflict
		if !errors.As(err, &conflict) || conflict.HolderRunID != run.ID || conflict.OwnerKind != req.Kind || !strings.Contains(conflict.Error(), "模板部署") {
			t.Fatalf("%s conflict for %s: %v", envID, run.ID, err)
		}
	}
}
