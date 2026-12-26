package ops_test

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/ops"
	"hiops/internal/testkit"
)

// 通过语句级触发器数批次，通过行级触发器模拟不同节点的独立回执。
func TestCheckNodeFilesBatchPostgres(t *testing.T) {
	ctx := t.Context()
	db := testkit.Postgres(t)
	s, err := app.New(ctx, db, app.Options{EnvironmentDSN: os.Getenv(testkit.DatabaseEnv), AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	env, err := s.OpenEnvironmentDB(ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen,disabled_at,retired_at)
 SELECT 'node-'||i,'main','lab-'||i,'staging','192.0.2.'||i,CASE WHEN i=36 THEN '' ELSE 'test-'||i END,now(),
 CASE WHEN i=33 THEN now() END, CASE WHEN i=34 THEN now() END FROM generate_series(1,36) i;
 INSERT INTO cmdb_inventory_groups(project_id,id,tree,parent_id,name) VALUES
 ('main','test-b','business',NULL,'lab-b'),('main','test-r','resource',NULL,'lab-r');
 INSERT INTO cmdb_inventory_models(project_id,id,name,fields) VALUES ('main','lab-model','test-model','[]');
 INSERT INTO cmdb_inventory_assets(project_id,id,model_id,name,external_key,environment,business_group,resource_group,node_id,attrs,retired_at) VALUES
 ('main','old','lab-model','old','old','staging','test-b','test-r','node-35','{}',now());`); err != nil {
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
   FOREACH tbl IN ARRAY ARRAY['ops_jobs','ops_basic_jobs','ops_tasks','ops_task_hosts','ops_basic_targets'] LOOP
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
 CREATE TRIGGER reply BEFORE INSERT ON ops_basic_targets FOR EACH ROW EXECUTE FUNCTION answer_file_check();`); err != nil {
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
	got, err := ops.CheckNodeFiles(check, env, "main", s.LegacyAppID(), ids, path, digest)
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
	if err := env.QueryRowContext(ctx, `SELECT count(*),count(DISTINCT j.job_oid),count(DISTINCT b.fingerprint)
 FROM ops_basic_targets d JOIN ops_jobs j ON j.job_oid=d.job JOIN ops_basic_jobs b ON b.job=d.job
 JOIN ops_tasks t ON t.id=d.task AND t.job_oid=d.job JOIN ops_task_hosts h ON h.task_oid=t.id
 JOIN node_agents n ON n.id=d.node_id
 WHERE j.appid=$1 AND j.created_by='node-inspect' AND j.job_name='节点巡检：核对文件'
 AND j.content::jsonb=b.parameters AND t.timeout_second=j.timeout AND j.timeout>0
 AND b.parameters#>>'{serviceCheck,filePath}'=$2 AND b.parameters#>>'{serviceCheck,fileSha256}'=$3
 AND b.fingerprint LIKE $4 AND b.deadline>j.created_date AND b.requester=j.created_by
 AND n.name=h.host_name AND n.name=d.node_name AND n.address=d.address AND n.environment=d.environment
 AND d.credential_hash=n.token_hash AND d.ordinal=1`, s.LegacyAppID(), path, digest, ops.ServiceCheckFingerprintPrefix+"inspect/%").Scan(&targets, &jobs, &origins); err != nil {
		t.Fatal(err)
	}
	if targets != 32 || jobs != 32 || origins != 32 {
		t.Errorf("targets=%d jobs=%d origins=%d, want 32 each", targets, jobs, origins)
	}
	var writes, tables int
	if err := env.QueryRowContext(ctx, `SELECT count(*),count(DISTINCT name) FROM check_inserts`).Scan(&writes, &tables); err != nil {
		t.Fatal(err)
	}
	if writes != 5 || tables != 5 {
		t.Errorf("%d insert statements on %d tables, want one per table", writes, tables)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen)
 VALUES('reject','main','reject','staging','192.0.2.42','test-reject',now())`); err != nil {
		t.Fatal(err)
	}
	if _, err := ops.CheckNodeFiles(check, env, "main", s.LegacyAppID(), []string{"node-1", "reject"}, path, digest); err == nil || !strings.Contains(err.Error(), "reject file check") {
		t.Fatalf("want rollback on rejected target, err=%v", err)
	}
	var remaining int
	if err := env.QueryRowContext(ctx, `SELECT count(*) FROM ops_jobs WHERE created_by='node-inspect'`).Scan(&remaining); err != nil || remaining != jobs {
		t.Errorf("partial jobs after rollback: %d, before %d, err=%v", remaining, jobs, err)
	}
}
