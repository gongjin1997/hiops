package release_test

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/app"
	"hiops/internal/exec"
	"hiops/internal/release"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

type hostBatch struct {
	db, env *sql.DB
	svc     *release.Service
	input   release.ReleaseInput
	payload release.ReleasePayload
	ids     []string
	hosts   []exec.Target
}

func newHostBatch(t testing.TB) hostBatch {
	t.Helper()
	ctx := t.Context()
	db := testkit.Postgres(t)
	s, err := app.New(ctx, db, app.Options{DSN: os.Getenv(testkit.DatabaseEnv), AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Envs.Close() })
	if _, err := db.ExecContext(ctx, `INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen,host_asset_id)
 SELECT 'node-'||i,'main','host-'||i,'addr-'||i,'test-'||i,now(),'host-'||i FROM generate_series(1,1000) i;
 ANALYZE node_agents`); err != nil {
		t.Fatal(err)
	}
	env, err := s.Envs.Open(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.ExecContext(ctx, `INSERT INTO cmdb_hosts(id,name,address,lifecycle)
 SELECT 'host-'||i,'host-'||i,'addr-'||i,'active' FROM generate_series(1,1000) i; ANALYZE cmdb_hosts`); err != nil {
		t.Fatal(err)
	}
	input := release.ReleaseInput{Application: "test"}
	payload := release.ReleasePayload{ArtifactID: "pkg", ArtifactName: "pkg", ArtifactVersion: "1", Filename: "demo", SHA256: strings.Repeat("a", 64), Size: 1, ConfigVersionID: "cfg", ConfigSHA256: strings.Repeat("b", 64)}
	var ids []string
	var hosts []exec.Target
	for i := 1; i <= 1000; i++ {
		ids = append(ids, fmt.Sprintf("node-%d", i))
		hosts = append(hosts, exec.Target{HostName: fmt.Sprintf("host-%d", i), Address: fmt.Sprintf("addr-%d", i)})
	}
	return hostBatch{db, env, s.ReleaseService(), input, payload, ids, hosts}
}

func TestReleaseEnqueueAtomicPostgres(t *testing.T) {
	batch := newHostBatch(t)
	ctx := t.Context()
	for _, tc := range []struct{ name, table, condition string }{
		{"release", "release_records", ""},
		{"second-task", "release_tasks", "NEW.node_id='node-2'"},
		{"created", "release_events", "NEW.kind='deploy'"},
		{"maintenance", "release_events", "NEW.kind='release.maintenance'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer testkit.SkipWrite(t, batch.db, "INSERT", tc.table, tc.condition)()
			tx, err := batch.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			targets, err := release.ReadReleaseTargets(ctx, tx, "main", batch.ids[:2])
			if err != nil {
				t.Fatal(err)
			}
			targets[0].Maintenance = true
			id, err := batch.svc.InsertRelease(ctx, tx, "main", "initial-admin", "", "", "deploy", "", batch.input, batch.payload, targets)
			if !errors.Is(err, store.ErrWriteCount) || id != "" {
				t.Fatalf("accepted incomplete deployment or misreported the error: id=%s err=%v", id, err)
			}
		})
	}
}

func (b hostBatch) enqueuePair(t *testing.T) string {
	t.Helper()
	var id string
	testkit.InTx(t, b.db, func(tx *sql.Tx) error {
		targets, err := release.ReadReleaseTargets(t.Context(), tx, "main", b.ids[:2])
		if err != nil {
			return err
		}
		id, err = b.svc.InsertRelease(t.Context(), tx, "main", "initial-admin", "", "", "deploy", "", b.input, b.payload, targets)
		return err
	})
	return id
}

func TestReleaseCancelAtomicPostgres(t *testing.T) {
	batch := newHostBatch(t)
	id := batch.enqueuePair(t)
	cancel := func(tx *sql.Tx) error {
		if err := store.LockReleaseProject(t.Context(), tx, "main"); err != nil {
			return err
		}
		return release.RequestReleaseCancelTx(t.Context(), tx, "main", id, "initial-admin")
	}
	for _, tc := range []struct{ name, event, table, condition string }{
		{"request", "UPDATE", "release_records", "NOT OLD.cancel_requested"},
		{"second-task", "UPDATE", "release_tasks", "NEW.node_id='node-2'"},
		{"second-event", "INSERT", "release_events", "NEW.kind='task.cancelled' AND NEW.node_id='node-2'"},
		{"status", "UPDATE", "release_records", "NEW.status='cancelled'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer testkit.SkipWrite(t, batch.db, tc.event, tc.table, tc.condition)()
			tx, err := batch.db.BeginTx(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err := cancel(tx); !errors.Is(err, store.ErrWriteCount) {
				t.Fatalf("incomplete cancellation: %v", err)
			}
		})
	}
	// Retry the command. Both tasks change exactly once.
	for range 2 {
		testkit.InTx(t, batch.db, cancel)
	}
	var ok bool
	err := batch.db.QueryRowContext(t.Context(), `SELECT cancel_requested AND status='cancelled'
    AND (SELECT count(*) FROM release_tasks WHERE release_id=$1 AND status='cancelled')=2
    AND (SELECT count(*) FROM release_events WHERE release_id=$1 AND kind='task.cancelled')=2
    AND (SELECT count(*) FROM release_events WHERE release_id=$1 AND kind='release.cancel_requested')=1
    FROM release_records WHERE id=$1`, id).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("cancel or duplicate changed history: %v", err)
	}
}

func TestReleaseTaskAtomicPostgres(t *testing.T) {
	b := newHostBatch(t)
	id := b.enqueuePair(t)
	ctx := t.Context()
	node := release.ReleaseAgentIdentity{ID: b.ids[0], Project: "main"}
	t.Run("claim", func(t *testing.T) {
		defer testkit.SkipWrite(t, b.db, "UPDATE", "release_tasks", "NEW.status='running'")()
		tx, err := b.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := store.LockReleaseProject(ctx, tx, node.Project); err != nil {
			t.Fatal(err)
		}
		work, err := b.svc.TakeReleaseTask(ctx, tx, node, false)
		if !errors.Is(err, store.ErrWriteCount) || work != nil {
			t.Fatalf("claim returned work=%t error=%v", work != nil, err)
		}
	})
	var work *agentproto.ReleaseWork
	testkit.InTx(t, b.db, func(tx *sql.Tx) error {
		if err := store.LockReleaseProject(ctx, tx, node.Project); err != nil {
			return err
		}
		var err error
		work, err = b.svc.TakeReleaseTask(ctx, tx, node, false)
		return err
	})
	if work == nil || work.ReleaseID != id {
		t.Fatal("missing release work")
	}
	report := agentproto.ReleaseTaskReport{LeaseToken: work.LeaseToken, Status: "succeeded", Progress: 100}
	for _, tc := range []struct{ name, event, table string }{
		{"finish", "UPDATE", "release_tasks"},
		{"install", "INSERT", "release_installations"},
		{"receipt", "INSERT", "release_receipts"},
		{"event", "INSERT", "release_events"},
		{"refresh", "UPDATE", "release_records"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer testkit.SkipWrite(t, b.db, tc.event, tc.table)()
			tx, err := b.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if err := store.LockReleaseProject(ctx, tx, node.Project); err != nil {
				t.Fatal(err)
			}
			reply, err := b.svc.UpdateReleaseReport(ctx, tx, node, work.TaskID, report)
			if !errors.Is(err, store.ErrWriteCount) || reply.Accepted {
				t.Fatalf("partial response accepted=%t err=%v", reply.Accepted, err)
			}
		})
	}
	t.Run("newer-install", func(t *testing.T) {
		newer := b.enqueuePair(t)
		tx, err := b.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err := store.LockReleaseProject(ctx, tx, node.Project); err != nil {
			t.Fatal(err)
		}
		if err := store.RequireOne(tx.ExecContext(ctx, `INSERT INTO release_installations(node_id,application,release_id,task_id,queue_seq)
        SELECT node_id,'test',release_id,id,queue_seq FROM release_tasks WHERE release_id=$1 AND node_id=$2`, newer, node.ID)); err != nil {
			t.Fatal(err)
		}
		reply, err := b.svc.UpdateReleaseReport(ctx, tx, node, work.TaskID, report)
		if err != nil || !reply.Accepted {
			t.Fatal("late receipt was rejected", err)
		}
		var got string
		if err := tx.QueryRowContext(ctx, `SELECT release_id FROM release_installations WHERE node_id=$1 AND application='test'`, node.ID).Scan(&got); err != nil || got != newer {
			t.Fatal("late report overwrote newer installation", err)
		}
	})
	for range 2 {
		testkit.InTx(t, b.db, func(tx *sql.Tx) error {
			if err := store.LockReleaseProject(ctx, tx, node.Project); err != nil {
				return err
			}
			reply, err := b.svc.UpdateReleaseReport(ctx, tx, node, work.TaskID, report)
			if err == nil && !reply.Accepted {
				t.Fatal("replay was not accepted")
			}
			return err
		})
	}
	var ok bool
	err := b.db.QueryRowContext(ctx, `SELECT status='succeeded' AND attempt=1
      AND (SELECT count(*) FROM release_installations WHERE task_id=$1)=1
      AND (SELECT count(*) FROM release_receipts WHERE task_id=$1)=1
      AND (SELECT count(*) FROM release_events WHERE task_id=$1 AND kind='task.succeeded')=1
      FROM release_tasks WHERE id=$1`, work.TaskID).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("receipt history after retry: %v", err)
	}
}

func TestReleaseBatchQueueOrderPostgres(t *testing.T) {
	batch := newHostBatch(t)
	ctx := t.Context()
	slices.Reverse(batch.ids)
	if _, err := batch.db.Exec(`UPDATE node_agents SET name=$1 WHERE id='node-1000'`, `first, "one"	wo`); err != nil {
		t.Fatal(err)
	}
	tx, err := batch.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	targets, err := release.ReadReleaseTargets(ctx, tx, "main", batch.ids)
	if err != nil {
		t.Fatal(err)
	}
	id, err := batch.svc.InsertRelease(ctx, tx, "main", "initial-admin", "", "", "deploy", "", batch.input, batch.payload, targets)
	if err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	record, err := batch.svc.ReadReleaseDetail(ctx, "main", id)
	if err != nil {
		t.Fatal(err)
	}
	if len(record.Nodes) != len(batch.ids) || record.NodeCount != len(batch.ids) {
		t.Fatalf("expected %d tasks, got %d (%d reported)", len(batch.ids), len(record.Nodes), record.NodeCount)
	}
	for i, task := range record.Nodes {
		if task.NodeID != batch.ids[i] || task.NodeName != targets[i].Name || task.Status != "queued" {
			t.Fatalf("task %d: want %s %q queued, got %+v", i, batch.ids[i], targets[i].Name, task)
		}
	}
	if record.Nodes[0].NodeName != `first, "one"	wo` {
		t.Fatal("name did not survive batch encoding")
	}
}

// Use the real schema and the same set of nodes for validation, enqueue and
// job binding. Roll back each iteration so the amount of history stays fixed.
func BenchmarkHostBatchPostgres(b *testing.B) {
	ctx := b.Context()
	batch := newHostBatch(b)
	for _, size := range []int{1, 100, 1000} {
		measure := func(name string, db *sql.DB, run func(*sql.Tx) error) {
			b.Run(fmt.Sprintf("%s/%d", name, size), func(b *testing.B) {
				for b.Loop() {
					tx, err := db.BeginTx(ctx, nil)
					if err != nil {
						b.Fatal(err)
					}
					err = run(tx)
					if rollbackErr := tx.Rollback(); rollbackErr != nil {
						b.Fatal(rollbackErr)
					}
					if err != nil {
						b.Fatal(err)
					}
				}
			})
		}
		measure("release", batch.db, func(tx *sql.Tx) error {
			if err := store.LockReleaseProject(ctx, tx, "main"); err != nil {
				return err
			}
			targets, err := release.ReadReleaseTargets(ctx, tx, "main", batch.ids[:size])
			if err != nil {
				return err
			}
			_, err = batch.svc.InsertRelease(ctx, tx, "main", "initial-admin", "", "", "deploy", "", batch.input, batch.payload, targets)
			return err
		})
		measure("resolve", batch.env, func(tx *sql.Tx) error {
			_, err := exec.ResolveTargetsTx(ctx, tx, "main", batch.hosts[:size])
			return err
		})
	}
}
