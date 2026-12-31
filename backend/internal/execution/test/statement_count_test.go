package execution_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"reflect"
	"sync/atomic"
	"testing"

	"github.com/lib/pq"

	"hiops/internal/execution"
)

// Count calls made to the real PostgreSQL driver. Transaction boundaries
// are excluded. No timing threshold depends on the load of the CI host.
type queryCounter struct {
	driver.Connector
	calls atomic.Int64
}
type queryConn struct {
	driver.Conn
	counter *queryCounter
}

func (c *queryCounter) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &queryConn{conn, c}, nil
}
func (c *queryConn) BeginTx(ctx context.Context, ops driver.TxOptions) (driver.Tx, error) {
	return c.Conn.(driver.ConnBeginTx).BeginTx(ctx, ops)
}
func (c *queryConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	c.counter.calls.Add(1)
	return c.Conn.(driver.ExecerContext).ExecContext(ctx, query, args)
}
func (c *queryConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.counter.calls.Add(1)
	return c.Conn.(driver.QueryerContext).QueryContext(ctx, query, args)
}

func countedExecution(t testing.TB) (*execution.Service, *queryCounter) {
	t.Helper()
	_, dsn := admissionDB(t)
	c, err := pq.NewConnector(dsn)
	if err != nil {
		t.Fatal(err)
	}
	counter := &queryCounter{Connector: c}
	db := sql.OpenDB(counter)
	t.Cleanup(func() { db.Close() })
	s := execution.NewService(execution.Options{DB: db})
	s.Registry.MustRegister(&customProbeExecutor{typ: "admissionProbe", hosts: true})
	return s, counter
}

func TestCancelQueryCountPostgres(t *testing.T) {
	s, counter := countedExecution(t)
	ctx := t.Context()
	for _, n := range []int{1, 100} {
		run, err := s.CreateRun(ctx, admissionRequest(t, cancelHosts(n)))
		if err != nil {
			t.Fatal(err)
		}
		counter.calls.Store(0)
		got, err := s.CancelRun(ctx, run.EnvID, run.ID, execution.ResolutionInput{ActorID: "operator"})
		if err != nil || got.Status != execution.StatusCancelled || len(got.Steps[0].Targets) != n {
			t.Fatalf("cancel %d: status=%s err=%v", n, got.Status, err)
		}
		calls := counter.calls.Load()
		t.Logf("%d pending targets: %d database calls", n, calls)
		if calls > 9 {
			t.Errorf("excessive cancellation round trips: %d", calls)
		}
	}
}

func TestGetRunDetailSnapshotPostgres(t *testing.T) {
	s, counter := countedExecution(t)
	ctx := t.Context()
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO env_environments(id,name) VALUES ('foreign','远端');
 INSERT INTO exec_runs(id,environment_id,kind,status)
 SELECT 'r'||i,CASE WHEN i=0 THEN 'foreign' ELSE 'main' END,'template','failed' FROM generate_series(0,2) i;
 INSERT INTO exec_steps(id,run_id,step_key,executor_type,status,"position")
 SELECT id||'-s'||n,id,'step'||n,'probe','failed',n FROM exec_runs CROSS JOIN generate_series(1,2)n ORDER BY n DESC;
 INSERT INTO exec_targets(id,run_id,step_id,target_key,status,ordinal,attempt_count)
 SELECT id||'-t'||n,run_id,id,'t'||n,'failed',n,2 FROM exec_steps CROSS JOIN generate_series(1,2)n ORDER BY n DESC;
 INSERT INTO exec_attempts(id,run_id,step_id,target_id,attempt_no,status)
 SELECT id||'-a'||n,run_id,step_id,id,n,'failed' FROM exec_targets CROSS JOIN generate_series(1,2)n ORDER BY n DESC`); err != nil {
		t.Fatal(err)
	}
	tx, err := s.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	for _, id := range []string{"missing", "r0"} {
		if _, err := s.GetRunTx(ctx, tx, "main", id); err != sql.ErrNoRows {
			t.Fatalf("unavailable run %s: %v", id, err)
		}
	}
	counter.calls.Store(0)
	one, err := s.GetRunTx(ctx, tx, "main", "r1")
	if err != nil || one.Status != "failed" || len(one.Steps) != 2 || len(one.Steps[0].Targets) != 2 || len(one.Steps[0].Targets[0].Attempts) != 2 {
		t.Fatalf("incomplete detail: %v", err)
	}
	if n := counter.calls.Load(); n > 4 {
		t.Fatalf("detail needed %d statements", n)
	}
	if _, err := s.DB.ExecContext(ctx, "UPDATE exec_runs SET status='succeeded' WHERE id='r1'"); err != nil {
		t.Fatal(err)
	}
	old, err := s.GetRunTx(ctx, tx, "main", "r1")
	if err != nil || !reflect.DeepEqual(old, one) {
		t.Fatalf("lost caller's snapshot: %v", err)
	}
}

func TestRunReadScopeAndPolicyPostgres(t *testing.T) {
	s, counter := countedExecution(t)
	ctx := t.Context()
	retrySQL(t, s, `INSERT INTO exec_runs(id,environment_id,kind) VALUES ('r','main','template');
 INSERT INTO exec_steps(id,run_id,step_key,executor_type) VALUES ('s','r','step','probe')`)
	for _, read := range []func(context.Context, string, string) (execution.Run, error){s.GetRunHeader, s.GetRunProgress, s.GetRun} {
		for _, env := range []string{"", "other"} {
			counter.calls.Store(0)
			if run, err := read(ctx, env, "r"); err != sql.ErrNoRows || run.ID != "" || counter.calls.Load() > 1 {
				t.Errorf("env %q returned run=%q err=%v queries=%d", env, run.ID, err, counter.calls.Load())
			}
		}
	}
	// 错误的限额或执行策略不能悄悄变成零值，再按默认策略执行。
	for _, tc := range []struct{ table, policy string }{
		{"exec_runs", `{"maxErrorCount":"not-a-number"}`},
		{"exec_steps", `{"batchSize":"not-a-number"}`},
		{"exec_runs", "null"}, {"exec_steps", "null"},
		{"exec_runs", `{"overallTimeoutSeconds":-1}`},
		{"exec_runs", `{"maxErrorCount":-1}`},
		{"exec_steps", `{"retryCount":2147483647}`},
		{"exec_steps", `{"onFailure":"skip"}`},
		{"exec_steps", `{"failureTolerancePercent":101}`},
	} {
		retrySQL(t, s, "UPDATE "+tc.table+" SET policy_json=$1", tc.policy)
		if run, err := s.GetRunProgress(ctx, "main", "r"); err == nil || run.ID != "" {
			t.Errorf("accepted %s %s as a valid policy", tc.table, tc.policy)
		}
		retrySQL(t, s, "UPDATE "+tc.table+" SET policy_json='{}'")
	}
}
