package execution_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"sync/atomic"
	"testing"

	"github.com/lib/pq"

	"hiops/internal/execution"
	"hiops/internal/testkit"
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
	c, err := pq.NewConnector(testkit.PostgresDSN(t))
	if err != nil {
		t.Fatal(err)
	}
	counter := &queryCounter{Connector: c}
	db := sql.OpenDB(counter)
	t.Cleanup(func() { db.Close() })
	if _, err := db.ExecContext(t.Context(), executionFixtureSchema); err != nil {
		t.Fatal(err)
	}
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
