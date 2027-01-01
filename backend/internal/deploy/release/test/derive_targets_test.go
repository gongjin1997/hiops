package release_test

import (
	"crypto/rand"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/app"
	"hiops/internal/delivery/wire"
	"hiops/internal/deploy/release"
	"hiops/internal/httpx"
	"hiops/internal/software"
	"hiops/internal/testkit"
)

// A retry or rollback can be requested long after the original deployment.
// Recheck today's targets but retain the original throughput limits.
func TestDeriveReleaseUsesCurrentTargetsAndOriginalLimitsPostgres(t *testing.T) {
	ctx := t.Context()
	db := testkit.Postgres(t)
	s, err := app.New(ctx, db, app.Options{Delivery: wire.Options{CredentialKey: testkit.FileKey}, DSN: os.Getenv(testkit.DatabaseEnv), AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatal(err)
	}

	seedReleaseConfig(t, s)
	env := s.DB
	if _, err = db.Exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,disabled_at,retired_at,host_asset_id)
 SELECT n,'main',n,'192.0.2.1',CASE WHEN n='pending' THEN '' ELSE 'hash-'||n END,
 CASE WHEN n='disabled' THEN now() END, CASE WHEN n='retired' THEN now() END,
 CASE WHEN n IN ('maint-a','maint-b') THEN n ELSE '' END
 FROM unnest(ARRAY['ready-z','disabled','retired','pending','maint-a','maint-b','ready-a']) n;
 INSERT INTO release_records(id,environment_id,name,application,artifact_id,artifact_name,artifact_version,
 artifact_filename,artifact_sha256,artifact_size,config_version_id,config_sha256,status,operation,requested_by,max_concurrent_downloads,max_concurrent_installs)
 SELECT id,'main',id,app,'pkg-'||v,'pkg',v,'file',repeat('a',64),1,'cfg',encode(sha256('x=1'),'hex'),state,'deploy','initial-admin',3,1
 FROM (VALUES ('previous','service','1','succeeded'),('current','service','2','succeeded'),('failed','other','2','failed')) r(id,app,v,state);
 INSERT INTO release_tasks(environment_id,id,release_id,node_id,node_name,status,previous_release_id)
 SELECT 'main',r.id||'-'||n,r.id,n,n,r.state,r.prior
 FROM (VALUES (1,'previous','succeeded',NULL),(2,'current','succeeded','previous'),(3,'failed','failed',NULL)) r(seq,id,state,prior)
 CROSS JOIN unnest(ARRAY['ready-z','disabled','retired','pending','maint-a','maint-b','ready-a']) WITH ORDINALITY AS a(n,ord)
 ORDER BY r.seq,ord;
 INSERT INTO release_installations(node_id,application,task_id,queue_seq)
 SELECT node_id,'service',id,queue_seq FROM release_tasks WHERE release_id='current'`); err != nil {
		t.Fatal(err)
	}
	if _, err = env.Exec(`INSERT INTO cmdb_hosts(environment_id,id,name,address,lifecycle) VALUES
 ('main','maint-a','maint-a','192.0.2.1','maintenance'),('main','maint-b','maint-b','192.0.2.2','maintenance')`); err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"1", "2"} {
		testkit.SeedArtifact(t, env, testkit.Artifact{ID: "pkg-" + v, Platform: &software.TargetPlatform{Distribution: agentproto.LinuxRelease{ID: "ubuntu", Version: "24.04"}, Arch: "amd64"}, Name: "pkg", Version: v, Env: "main", Filename: "file", Content: []byte(v)})
	}
	if _, err = db.Exec(`INSERT INTO node_reports(node_id,observed_at,digest,os,distribution,arch,cpu_count,memory_bytes,disk_bytes,disks,interfaces,processes,managed_files)
 SELECT id,now(),'observed','linux','{"id":"ubuntu","version":"24.04","variant":"server"}','amd64',2,42,42,'[]','[]','[]','[]' FROM node_agents WHERE environment_id='main'`); err != nil {
		t.Fatal(err)
	}
	svc := s.ReleaseService()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = release.ReadReleaseTargets(ctx, tx, "main", []string{"pending", "maint-a", "maint-b"})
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
				return svc.DeriveReleaseTransaction(ctx, "main", tc.source, "initial-admin", tc.action, tc.action+key, release.ReleaseActionConfirmRequest{NodeIDs: nodes})
			}
			_, _, err := derive("-blocked", "disabled", "retired")
			var re *httpx.ReleaseError
			if !errors.As(err, &re) || re.Status != 409 || !strings.Contains(re.Message, "已停用") || !strings.Contains(re.Message, "已退役") {
				t.Fatalf("all blocked should conflict and explain: %v", err)
			}
			if _, err := db.Exec(`UPDATE release_records SET config_sha256=repeat('a',64) WHERE id IN ('failed','previous')`); err != nil {
				t.Fatal(err)
			}
			if _, _, err := derive("-digest"); !errors.As(err, &re) || re.Status != 422 || !strings.Contains(re.Message, "摘要") {
				t.Fatalf("derive with changed config: %v", err)
			}
			if _, err := db.Exec(`UPDATE release_records SET config_sha256=encode(sha256('x=1'),'hex') WHERE id IN ('failed','previous')`); err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec(`UPDATE node_reports SET arch='arm64' WHERE node_id='ready-z'`); err != nil {
				t.Fatal(err)
			}
			if _, _, err = derive("-arch"); !errors.As(err, &re) || re.Status != 422 || !strings.Contains(re.Message, "ready-z") {
				t.Fatalf("platform mismatch accepted during %s: %v", tc.action, err)
			}
			if _, err = db.Exec(`UPDATE node_reports SET arch='amd64' WHERE node_id='ready-z'`); err != nil {
				t.Fatal(err)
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
	if _, err = env.Exec(`UPDATE cmdb_hosts SET lifecycle='active' WHERE id IN ('maint-a','maint-b')`); err != nil {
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

func TestRollbackGroupsByPreviousReleasePostgres(t *testing.T) {
	ctx := t.Context()
	db := testkit.Postgres(t)
	s, err := app.New(ctx, db, app.Options{Delivery: wire.Options{CredentialKey: testkit.FileKey}, DSN: os.Getenv(testkit.DatabaseEnv), AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatal(err)
	}

	seedReleaseConfig(t, s)
	env := s.DB
	if _, err = env.Exec(`INSERT INTO config_files(environment_id,id,file_name,current_version) VALUES('main','second','other.properties',1)`); err != nil {
		t.Fatal(err)
	}
	testkit.SeedConfigRevision(t, s.DB, s.IAM.CredentialKey, "main", "second", "other", 1, "x=2")
	// 制品相同，配置不同。不能按版本字符串合组或默认拿第一台节点的配置。
	if _, err = db.Exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash)
 SELECT n,'main',n,'192.0.2.1','hash-'||n FROM unnest(ARRAY['a','b','c']) n;
 INSERT INTO release_records(id,environment_id,name,application,artifact_id,artifact_name,artifact_version,
 artifact_filename,artifact_sha256,artifact_size,config_version_id,config_sha256,status,operation,requested_by)
 SELECT id,'main',id,'service','pkg-'||v,'pkg',v,'file',repeat('a',64),1,cfg,encode(sha256(c::bytea),'hex'),'succeeded','deploy','initial-admin'
 FROM (VALUES ('prior-a','1','cfg','x=1'),('prior-b','1','other','x=2'),('current','2','cfg','x=1')) r(id,v,cfg,c);
 INSERT INTO release_tasks(environment_id,id,release_id,node_id,node_name,status)
 SELECT 'main','old-'||n,CASE WHEN n='b' THEN 'prior-b' ELSE 'prior-a' END,n,n,'succeeded' FROM unnest(ARRAY['a','b','c']) n;
 INSERT INTO release_tasks(environment_id,id,release_id,node_id,node_name,status,previous_release_id)
 SELECT 'main','current-'||node_id,'current',node_id,node_id,'succeeded',release_id FROM release_tasks;
 INSERT INTO release_installations(node_id,application,task_id,queue_seq)
 SELECT node_id,'service',id,queue_seq FROM release_tasks WHERE release_id='current'`); err != nil {
		t.Fatal(err)
	}
	service := s.ReleaseService()
	derive := func(key string, nodes ...string) (string, bool, error) {
		return service.DeriveReleaseTransaction(ctx, "main", "current", "initial-admin", "rollback", key, release.ReleaseActionConfirmRequest{NodeIDs: nodes})
	}
	for _, which := range [][]string{nil, {"a", "b"}, {"b", "c"}} {
		_, created, err := derive("mixed", which...)
		var reason *httpx.ReleaseError
		if created || !errors.As(err, &reason) || reason.Status != 409 || !strings.Contains(reason.Message, "上一发布") {
			t.Fatalf("mixed %v: created=%v err=%v", which, created, err)
		}
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM release_records WHERE operation='rollback'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("unexpected rollback %d %v", n, err)
	}
	for _, tc := range []struct {
		cfg   string
		nodes []string
	}{{"other", []string{"b"}}, {"cfg", []string{"c", "a"}}} {
		id, created, err := derive(tc.cfg, tc.nodes...)
		if !created || err != nil {
			t.Fatalf("group %v: %v", tc.nodes, err)
		}
		detail, err := service.ReadReleaseDetail(ctx, "main", id)
		if err != nil || detail.ConfigVersionID != tc.cfg || len(detail.Nodes) != len(tc.nodes) || detail.ArtifactVersion != "1" {
			t.Fatalf("wrong rollback %+v %v", detail, err)
		}
		for _, node := range detail.Nodes {
			if !slices.Contains(tc.nodes, node.NodeID) {
				t.Errorf("unexpected node %s", node.NodeID)
			}
		}
	}
}
