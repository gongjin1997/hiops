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
