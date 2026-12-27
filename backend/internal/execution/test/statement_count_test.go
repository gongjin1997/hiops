package execution_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"reflect"
	"strconv"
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

func TestGetRunsPageSnapshotPostgres(t *testing.T) {
	s, counter := countedExecution(t)
	ctx := t.Context()
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO exec_runs(id,environment_id,kind,status)
 SELECT 'r'||i,CASE WHEN i=0 THEN 'foreign' ELSE 'main' END,'template','failed' FROM generate_series(0,100) i;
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
	for _, n := range []int{0, 1, 100} {
		ids := []string{"missing", "r0"}
		for i := 1; i <= n; i++ {
			ids = append(ids, "r"+strconv.Itoa(i))
		}
		if n > 0 {
			ids = append(ids, "r1")
		}
		counter.calls.Store(0)
		runs, err := s.GetRunsTx(ctx, tx, "main", ids)
		if err != nil {
			t.Fatal(err)
		}
		calls := counter.calls.Load()
		if len(runs) != n || runs["r0"] != nil || runs["missing"] != nil {
			t.Fatalf("read %d runs, want %d scoped runs", len(runs), n)
		}
		t.Logf("%d scoped runs: %d statements", n, calls)
		if calls > 4 || n == 0 && calls != 1 {
			t.Fatalf("%d runs needed %d statements", n, calls)
		}
		for _, r := range runs {
			if len(r.Steps) != 2 || len(r.Steps[0].Targets) != 2 || len(r.Steps[0].Targets[0].Attempts) != 2 {
				t.Fatalf("incomplete run %s", r.ID)
			}
		}
		if n == 0 {
			continue
		}
		one, err := s.GetRunTx(ctx, tx, "main", "r1")
		if err != nil || !reflect.DeepEqual(&one, runs[one.ID]) {
			t.Fatalf("batched details differ from a direct read: %v", err)
		}
	}
	if _, err := s.DB.ExecContext(ctx, "UPDATE exec_runs SET status='succeeded' WHERE id='r1'"); err != nil {
		t.Fatal(err)
	}
	old, err := s.GetRunsTx(ctx, tx, "main", []string{"r1"})
	if err != nil || old["r1"] == nil || old["r1"].Status != "failed" {
		t.Fatalf("lost caller's snapshot: %v", err)
	}
}
