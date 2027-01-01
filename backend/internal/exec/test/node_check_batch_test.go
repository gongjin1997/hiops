package exec_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/exec"
	"hiops/internal/testkit"
)

// 通过语句级触发器数批次，通过行级触发器模拟不同节点的独立回执。
func TestCheckNodeFilesBatchPostgres(t *testing.T) {
	ctx := t.Context()
	db := testkit.Postgres(t)
	s, err := app.New(ctx, db, app.Options{DSN: os.Getenv(testkit.DatabaseEnv), AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatal(err)
	}
	env := s.DB
	if _, err := db.ExecContext(ctx, `INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen,disabled_at,retired_at)
 SELECT 'node-'||i,'main','lab-'||i,'192.0.2.'||i,CASE WHEN i=36 THEN '' ELSE 'test-'||i END,now(),
 CASE WHEN i=33 THEN now() END, CASE WHEN i IN (34,35) THEN now() END FROM generate_series(1,36) i`); err != nil {
		t.Fatal(err)
	}
	if _, err := env.ExecContext(ctx, `CREATE TABLE check_inserts(name text);
 CREATE FUNCTION count_file_checks() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
   INSERT INTO check_inserts(name) VALUES (TG_TABLE_NAME);
   RETURN NULL;
 END $$;
 DO $$
 DECLARE tbl text;
 BEGIN
   FOREACH tbl IN ARRAY ARRAY['ops_jobs','ops_job_targets'] LOOP
     EXECUTE format('CREATE TRIGGER count_batch AFTER INSERT ON %I FOR EACH STATEMENT EXECUTE FUNCTION count_file_checks()',tbl);
   END LOOP;
 END $$;
 CREATE FUNCTION answer_file_check() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
   IF NEW.node_id='reject' THEN RAISE EXCEPTION 'reject file check'; END IF;
   NEW.status:=CASE WHEN NEW.node_id='node-1' THEN 'fail' ELSE 'success' END;
   NEW.receipt:=jsonb_build_object('serviceCheck', jsonb_build_object('fileState',
     CASE WHEN NEW.status='fail' THEN 'mismatch' ELSE 'match' END,'message',NEW.node_id));
   RETURN NEW;
 END $$;
 CREATE TRIGGER reply BEFORE INSERT ON ops_job_targets FOR EACH ROW EXECUTE FUNCTION answer_file_check();`); err != nil {
		t.Fatal(err)
	}
	const path = "/etc/设备/app,web.conf"
	digest := strings.Repeat("a", 64)
	ids := []string{"node-1", "missing"}
	for i := 36; i >= 1; i-- {
		ids = append(ids, fmt.Sprintf("node-%d", i))
	}
	check, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	got, err := exec.CheckNodeFiles(check, env, "main", ids, path, digest)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 32 {
		t.Errorf("answers=%d, want 32 active nodes", len(got))
	}
	for i := 1; i <= 32; i++ {
		id := fmt.Sprintf("node-%d", i)
		want := "match"
		if i == 1 {
			want = "mismatch"
		}
		if ans, ok := got[id]; !ok || ans.Message != id || ans.FileState != want {
			t.Errorf("node %s: %+v", id, ans)
		}
	}
	var targets, jobs, origins int
	if err := env.QueryRowContext(ctx, `SELECT count(*),count(DISTINCT j.id),count(DISTINCT j.fingerprint)
 FROM ops_job_targets d JOIN ops_jobs j ON j.id=d.job
 JOIN node_agents n ON n.id=d.node_id
 WHERE j.requester='node-inspect' AND j.name='节点巡检：核对文件'
 AND (j.parameters->>'timeout')::int>0 AND j.kind='check' AND j.run_id IS NULL
 AND j.parameters#>>'{serviceCheck,filePath}'=$2 AND j.parameters#>>'{serviceCheck,fileSha256}'=$3
 AND j.fingerprint LIKE $4 AND j.deadline>j.started_at
 AND n.name=d.node_name AND n.address=d.address AND n.environment_id=$1
 AND d.credential_hash=n.token_hash`, "main", path, digest, "inspect/%").Scan(&targets, &jobs, &origins); err != nil {
		t.Fatal(err)
	}
	if targets != 32 || jobs != 32 || origins != 32 {
		t.Errorf("targets=%d jobs=%d origins=%d, want 32 each", targets, jobs, origins)
	}
	if _, err := db.ExecContext(ctx, `UPDATE ops_jobs SET kind='runscript' WHERE environment_id='main' AND kind='check'`); err == nil {
		t.Fatal("a service check cannot be a script job")
	}
	var writes, tables int
	if err := env.QueryRowContext(ctx, `SELECT count(*),count(DISTINCT name) FROM check_inserts`).Scan(&writes, &tables); err != nil {
		t.Fatal(err)
	}
	if writes != 2 || tables != 2 {
		t.Errorf("%d insert statements on %d tables, want one per table", writes, tables)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen)
 VALUES('reject','main','reject','192.0.2.42','test-reject',now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.CheckNodeFiles(check, env, "main", []string{"node-1", "reject"}, path, digest); err == nil || !strings.Contains(err.Error(), "reject file check") {
		t.Fatalf("want rollback on rejected target, err=%v", err)
	}
	var remaining int
	if err := env.QueryRowContext(ctx, `SELECT count(*) FROM ops_jobs WHERE requester='node-inspect'`).Scan(&remaining); err != nil || remaining != jobs {
		t.Errorf("partial jobs after rollback: %d, before %d, err=%v", remaining, jobs, err)
	}
}
