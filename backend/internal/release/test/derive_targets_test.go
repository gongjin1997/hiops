package release_test

import (
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/httpx"
	"hiops/internal/release"
	"hiops/internal/testkit"
)

// A retry or rollback can be requested long after the original deployment.
// Recheck today's targets but retain the original throughput limits.
func TestDeriveReleaseUsesCurrentTargetsAndOriginalLimitsPostgres(t *testing.T) {
	ctx := t.Context()
	db := testkit.Postgres(t)
	s, err := app.New(ctx, db, app.Options{EnvironmentDSN: os.Getenv(testkit.DatabaseEnv), AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	env, err := s.OpenEnvironmentDB(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,disabled_at,retired_at,host_asset_id)
 SELECT n,'main',n,'staging','192.0.2.1',CASE WHEN n='pending' THEN '' ELSE 'hash-'||n END,
 CASE WHEN n='disabled' THEN now() END, CASE WHEN n='retired' THEN now() END,
 CASE WHEN n IN ('maint-a','maint-b') THEN 'host-m' ELSE '' END
 FROM unnest(ARRAY['ready-z','disabled','retired','pending','maint-a','maint-b','ready-a']) n;
 INSERT INTO release_records(id,project_id,name,application,environment,artifact_id,artifact_name,artifact_version,
 artifact_filename,artifact_sha256,artifact_size,config_version_id,config_content,config_sha256,status,operation,requested_by,max_concurrent_downloads,max_concurrent_installs)
 SELECT id,'main',id,app,'staging','pkg-'||v,'pkg',v,'file',repeat('a',64),1,'cfg','',repeat('b',64),state,'deploy','initial-admin',3,1
 FROM (VALUES ('previous','service','1','succeeded'),('current','service','2','succeeded'),('failed','other','2','failed')) r(id,app,v,state);
 INSERT INTO release_tasks(id,release_id,node_id,node_name,status,previous_release_id)
 SELECT r.id||'-'||n,r.id,n,n,r.state,r.prior
 FROM (VALUES (1,'previous','succeeded',NULL),(2,'current','succeeded','previous'),(3,'failed','failed',NULL)) r(seq,id,state,prior)
 CROSS JOIN unnest(ARRAY['ready-z','disabled','retired','pending','maint-a','maint-b','ready-a']) WITH ORDINALITY AS a(n,ord)
 ORDER BY r.seq,ord;
 INSERT INTO release_installations(node_id,application,environment,release_id,task_id,queue_seq)
 SELECT node_id,'service','staging',release_id,id,queue_seq FROM release_tasks WHERE release_id='current'`); err != nil {
		t.Fatal(err)
	}
	if _, err = env.Exec(`INSERT INTO cmdb_instances(kind,id,payload)
 VALUES ('cmdb_host_t','host-m','{"id":"host-m","appid":"main","host_name":"maint","lifecycle_status":"maintenance"}')`); err != nil {
		t.Fatal(err)
	}
	svc := s.ReleaseService()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = release.ReadReleaseTargets(ctx, tx, "main", "staging", []string{"pending", "maint-a", "maint-b"})
	tx.Rollback()
	if err == nil || !strings.Contains(err.Error(), "pending（未接入）") || strings.Contains(err.Error(), "maint-") {
		t.Errorf("new deployment should only reject the pending node: %v", err)
	}
	source, err := svc.ReadReleaseDetail(ctx, "main", "failed")
	if err != nil {
		t.Fatal(err)
	}
	blocked := map[string]string{"retired": "已退役", "disabled": "已停用", "pending": "未接入"}
	for _, n := range source.Nodes {
		if n.ReleaseBlockedReason != blocked[n.NodeID] || n.Maintenance != strings.HasPrefix(n.NodeID, "maint-") || n.Status != "failed" {
			t.Errorf("current availability should not change the original task: %+v", n)
		}
	}
	for _, tc := range []struct{ action, source, version string }{{"retry", "failed", "2"}, {"rollback", "current", "1"}} {
		t.Run(tc.action, func(t *testing.T) {
			derive := func(key string, nodes ...string) (string, bool, error) {
				return svc.DeriveReleaseTransactionForTest(ctx, "main", tc.source, "initial-admin", tc.action, tc.action+key, nodes...)
			}
			_, _, err := derive("-blocked", "disabled", "retired")
			var re *httpx.ReleaseError
			if !errors.As(err, &re) || re.Status != 409 || !strings.Contains(re.Message, "已停用") || !strings.Contains(re.Message, "已退役") {
				t.Fatalf("all blocked should conflict and explain: %v", err)
			}
			id, fresh, err := derive("-all")
			if err != nil || !fresh {
				t.Fatalf("partial %s: fresh=%v err=%v", tc.action, fresh, err)
			}
			view, err := svc.ReadReleaseDetail(ctx, "main", id)
			if err != nil || len(view.Nodes) != 4 || view.Nodes[0].NodeID != "ready-z" || view.Nodes[1].NodeID != "maint-a" || view.Nodes[2].NodeID != "maint-b" || view.Nodes[3].NodeID != "ready-a" || view.ArtifactVersion != tc.version {
				t.Fatalf("wrong targets/order or version: %+v, %v", view, err)
			}
			if view.MaxConcurrentDownloads != 3 || view.MaxConcurrentInstalls != 1 {
				t.Errorf("limits lost: %d downloads, %d installs", view.MaxConcurrentDownloads, view.MaxConcurrentInstalls)
			}
			var message string
			if err = db.QueryRow("SELECT message FROM release_events WHERE release_id=$1 AND kind='release.targets_skipped'", id).Scan(&message); err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{"disabled（已停用）", "retired（已退役）", "pending（未接入）"} {
				if !strings.Contains(message, text) {
					t.Errorf("skipped targets missing %q: %s", text, message)
				}
			}
			if strings.Contains(message, "maint-") {
				t.Errorf("maintenance must not skip nodes: %s", message)
			}
			if err = db.QueryRow("SELECT message FROM release_events WHERE release_id=$1 AND kind='release.maintenance'", id).Scan(&message); err != nil ||
				!strings.Contains(message, "maint-a、maint-b") || strings.Contains(message, "ready-") {
				t.Errorf("expected both maintenance nodes in the warning: %s %v", message, err)
			}
			if again, created, err := derive("-all"); err != nil || created || again != id {
				t.Errorf("replay %s %t %v", again, created, err)
			}
			if tc.action == "rollback" {
				var matching int
				if err = db.QueryRow("SELECT count(*) FROM release_tasks WHERE release_id=$1 AND expected_task_id='current-'||node_id", id).Scan(&matching); err != nil || matching != 4 {
					t.Errorf("rollback lost installed task references: %d %v", matching, err)
				}
			}
		})
	}
	if _, err = env.Exec(`UPDATE cmdb_instances SET payload=payload||'{"lifecycle_status":"active"}'::jsonb WHERE id='host-m'`); err != nil {
		t.Fatal(err)
	}
	var retryID string
	if err = db.QueryRow(`SELECT id FROM release_records WHERE source_release_id='failed'`).Scan(&retryID); err != nil {
		t.Fatal(err)
	}
	view, err := svc.ReadReleaseDetail(ctx, "main", retryID)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range view.Nodes {
		if n.Maintenance {
			t.Fatalf("maintenance stale on %s", n.NodeID)
		}
	}
	if len(view.Events) < 2 || view.Events[1].Kind != "release.maintenance" {
		t.Fatal("current host state overwrote the historical maintenance warning")
	}

}
