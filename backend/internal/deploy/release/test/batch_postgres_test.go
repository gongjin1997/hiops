package release_test

import (
	"context"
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
	"hiops/internal/deploy/release"
	"hiops/internal/exec"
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

func seedReleaseConfig(t testing.TB, s *app.Server) {
	t.Helper()
	env, err := s.Envs.Open(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.ExecContext(t.Context(), `INSERT INTO config_files(id,file_name,current_version) VALUES('file','test.properties',1);
 INSERT INTO config_file_revisions(file_id,revision,contents,version_id,content_encoding) VALUES('file',1,'x=1','cfg','utf8')`); err != nil {
		t.Fatal(err)
	}
}

func newHostBatch(t testing.TB, size int) hostBatch {
	t.Helper()
	ctx := t.Context()
	db := testkit.Postgres(t)
	s, err := app.New(ctx, db, app.Options{DSN: os.Getenv(testkit.DatabaseEnv), AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Envs.Close() })
	if _, err := db.ExecContext(ctx, fmt.Sprintf(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen,host_asset_id)
 SELECT 'node-'||i,'main','host-'||i,'addr-'||i,'test-'||i,now(),'host-'||i FROM generate_series(1,%d) i;
 ANALYZE node_agents`, size)); err != nil {
		t.Fatal(err)
	}
	env, err := s.Envs.Open(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.ExecContext(ctx, fmt.Sprintf(`INSERT INTO cmdb_hosts(id,name,address,lifecycle)
 SELECT 'host-'||i,'host-'||i,'addr-'||i,'active' FROM generate_series(1,%d) i; ANALYZE cmdb_hosts`, size)); err != nil {
		t.Fatal(err)
	}
	seedReleaseConfig(t, s)
	input := release.ReleaseInput{Application: "test"}
	payload := release.ReleasePayload{ArtifactID: "pkg", ArtifactName: "pkg", ArtifactVersion: "1", Filename: "demo", SHA256: strings.Repeat("a", 64), Size: 1, ConfigVersionID: "cfg", ConfigSHA256: store.SHA256Hex([]byte("x=1"))}
	ids := make([]string, 0, size)
	hosts := make([]exec.Target, 0, size)
	for i := 1; i <= size; i++ {
		ids = append(ids, fmt.Sprintf("node-%d", i))
		hosts = append(hosts, exec.Target{HostName: fmt.Sprintf("host-%d", i), Address: fmt.Sprintf("addr-%d", i)})
	}
	return hostBatch{db, env, s.ReleaseService(), input, payload, ids, hosts}
}

func TestReleaseEnqueueAtomicPostgres(t *testing.T) {
	batch := newHostBatch(t, 2)
	ctx := t.Context()
	for _, tc := range []struct{ name, table, condition string }{
		{"release", "release_records", ""},
		{"second-task", "release_tasks", "NEW.node_id='node-2'"},
		{"created", "release_events", "NEW.kind='deploy'"},
		{"maintenance", "release_events", "NEW.kind='release.maintenance'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer testkit.SkipWrite(t, batch.db, "INSERT", tc.table, tc.condition)()
			tx := batch.begin(t)
			defer tx.Rollback()
			id, _, err := batch.insert(ctx, tx, batch.ids, true)
			if !errors.Is(err, store.ErrWriteCount) || id != "" {
				t.Fatalf("accepted incomplete deployment or misreported the error: id=%s err=%v", id, err)
			}
		})
	}
}

func (b hostBatch) begin(t *testing.T) *sql.Tx {
	t.Helper()
	tx, err := b.db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.LockReleaseProject(t.Context(), tx, "main"); err != nil {
		tx.Rollback()
		t.Fatal(err)
	}
	return tx
}

func (b hostBatch) insert(ctx context.Context, tx *sql.Tx, ids []string, maintenance bool) (string, []release.ReleaseTarget, error) {
	targets, err := release.ReadReleaseTargets(ctx, tx, "main", ids)
	if err != nil {
		return "", nil, err
	}
	if maintenance {
		targets[0].Maintenance = true
	}
	id, err := b.svc.InsertRelease(ctx, tx, "main", "initial-admin", "", "", "deploy", "", b.input, b.payload, targets)
	return id, targets, err
}

func (b hostBatch) enqueue(t *testing.T) (string, []release.ReleaseTarget) {
	t.Helper()
	tx := b.begin(t)
	defer tx.Rollback()
	id, targets, err := b.insert(t.Context(), tx, b.ids, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return id, targets
}

func TestReleaseCancelAtomicPostgres(t *testing.T) {
	batch := newHostBatch(t, 2)
	id, _ := batch.enqueue(t)
	cancel := func(t *testing.T) error {
		tx := batch.begin(t)
		defer tx.Rollback()
		if err := release.RequestReleaseCancelTx(t.Context(), tx, "main", id, "initial-admin"); err != nil {
			return err
		}
		return tx.Commit()
	}
	for _, tc := range []struct{ name, event, table, condition string }{
		{"request", "UPDATE", "release_records", "NOT OLD.cancel_requested"},
		{"second-task", "UPDATE", "release_tasks", "NEW.node_id='node-2'"},
		{"second-event", "INSERT", "release_events", "NEW.kind='task.cancelled' AND NEW.node_id='node-2'"},
		{"status", "UPDATE", "release_records", "NEW.status='cancelled'"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer testkit.SkipWrite(t, batch.db, tc.event, tc.table, tc.condition)()
			if err := cancel(t); !errors.Is(err, store.ErrWriteCount) {
				t.Fatalf("incomplete cancellation: %v", err)
			}
		})
	}
	// Retry the command. Both tasks change exactly once.
	for range 2 {
		if err := cancel(t); err != nil {
			t.Fatal(err)
		}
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

func TestClaimPinsOriginalConfigAndReconcilesMissingReceiptPostgres(t *testing.T) {
	b := newHostBatch(t, 1)
	ctx := t.Context()
	id, _ := b.enqueue(t)
	node := release.ReleaseAgentIdentity{ID: b.ids[0], Project: "main"}
	if _, err := b.env.Exec(`INSERT INTO config_file_revisions(file_id,revision,contents,version_id,content_encoding) VALUES('file',2,'x=2','cfg-next','utf8');
 UPDATE config_files SET current_version=2 WHERE id='file'`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, mutation string
		uncertain      bool
	}{
		{"original", "", false},
		{"digest changed", "config_sha256=repeat('a',64)", false},
		{"missing revision", "config_version_id='absent'", false},
		{"unconfirmed install", "config_version_id='absent'", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx := b.begin(t)
			defer tx.Rollback()
			if tc.mutation != "" {
				if _, err := tx.ExecContext(ctx, "UPDATE release_records SET "+tc.mutation+" WHERE id=$1", id); err != nil {
					t.Fatal(err)
				}
			}
			if tc.uncertain {
				if _, err := tx.ExecContext(ctx, "UPDATE release_tasks SET attempt=1,result_uncertain=true WHERE release_id=$1", id); err != nil {
					t.Fatal(err)
				}
			}
			work, err := b.svc.TakeReleaseTask(ctx, tx, node, false)
			if err != nil {
				t.Fatal(err)
			}
			switch {
			case tc.uncertain:
				if work == nil || !work.Reconcile || work.Config != "" || work.ConfigSHA256 != b.payload.ConfigSHA256 {
					t.Fatal("unconfirmed install should only reconcile")
				}
			case tc.mutation != "":
				var status string
				if err := tx.QueryRowContext(ctx, "SELECT status FROM release_records WHERE id=$1", id).Scan(&status); err != nil || status != "failed" || work != nil {
					t.Fatalf("expected failed release without dispatch, status=%s err=%v", status, err)
				}
			case work == nil || work.Reconcile || work.Config != "x=1" || work.ConfigSHA256 != b.payload.ConfigSHA256:
				t.Fatal("newer revision replaced the pinned one")
			}
		})
	}
}

func TestReleaseTaskAtomicPostgres(t *testing.T) {
	b := newHostBatch(t, 2)
	id, _ := b.enqueue(t)
	ctx := t.Context()
	node := release.ReleaseAgentIdentity{ID: b.ids[0], Project: "main"}
	t.Run("claim", func(t *testing.T) {
		defer testkit.SkipWrite(t, b.db, "UPDATE", "release_tasks", "NEW.status='running'")()
		tx := b.begin(t)
		defer tx.Rollback()
		work, err := b.svc.TakeReleaseTask(ctx, tx, node, false)
		if !errors.Is(err, store.ErrWriteCount) || work != nil {
			t.Fatalf("claim returned work=%t error=%v", work != nil, err)
		}
	})
	tx := b.begin(t)
	defer tx.Rollback()
	work, err := b.svc.TakeReleaseTask(ctx, tx, node, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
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
			tx := b.begin(t)
			defer tx.Rollback()
			reply, err := b.svc.UpdateReleaseReport(ctx, tx, node, work.TaskID, report)
			if !errors.Is(err, store.ErrWriteCount) || reply.Accepted {
				t.Fatalf("partial response accepted=%t err=%v", reply.Accepted, err)
			}
		})
	}
	t.Run("newer-install", func(t *testing.T) {
		newer, _ := b.enqueue(t)
		tx := b.begin(t)
		defer tx.Rollback()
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
	err = b.db.QueryRowContext(ctx, `SELECT status='succeeded' AND attempt=1
      AND (SELECT count(*) FROM release_installations WHERE task_id=$1)=1
      AND (SELECT count(*) FROM release_receipts WHERE task_id=$1)=1
      AND (SELECT count(*) FROM release_events WHERE task_id=$1 AND kind='task.succeeded')=1
      FROM release_tasks WHERE id=$1`, work.TaskID).Scan(&ok)
	if err != nil || !ok {
		t.Fatalf("receipt history after retry: %v", err)
	}
}

func TestReleaseBatchQueueOrderPostgres(t *testing.T) {
	batch := newHostBatch(t, 1000)
	ctx := t.Context()
	slices.Reverse(batch.ids)
	if _, err := batch.db.Exec(`UPDATE node_agents SET name=$1 WHERE id='node-1000'`, `first, "one"	wo`); err != nil {
		t.Fatal(err)
	}
	id, targets := batch.enqueue(t)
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
	batch := newHostBatch(b, 1000)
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
			_, _, err := batch.insert(ctx, tx, batch.ids[:size], false)
			return err
		})
		measure("resolve", batch.env, func(tx *sql.Tx) error {
			_, err := exec.ResolveTargetsTx(ctx, tx, "main", batch.hosts[:size])
			return err
		})
	}
}
