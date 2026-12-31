package release_test

import (
	"context"
	"testing"

	"hiops/internal/deploy/release"
	"hiops/internal/scheduler"
	"hiops/internal/testkit"
)

// 前面的环境正在等待重试，后面的环境还有节点需要处理。每个环境只排一次。
func TestReleaseSweepBusyPrefixPostgres(t *testing.T) {
	db := testkit.Platform(t)
	if _, err := db.Exec(`INSERT INTO env_environments(id,name)
 SELECT 'lab-'||k,'lab-'||k FROM (SELECT lpad(n::text,3,'0') k FROM generate_series(1,104)n) envs;
 INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen)
 SELECT id,id,'node','192.0.2.7',id,now() FROM env_environments;
 INSERT INTO release_records(id,environment_id,name,application,artifact_id,artifact_name,artifact_version,
 artifact_filename,artifact_sha256,artifact_size,config_version_id,config_sha256,requested_by)
 SELECT id,id,id,'app','bundle','pkg','1','file',repeat('a',64),1,'cfg',repeat('b',64),'owner' FROM env_environments;
 INSERT INTO release_tasks(environment_id,id,release_id,node_id,node_name,status,expires_at,lease_until,result_uncertain)
 SELECT id,id,id,id,'node',CASE WHEN id='lab-102' THEN 'running' ELSE 'queued' END,
 now()+CASE WHEN id='lab-103' THEN interval '1 day' ELSE interval '-1 minute' END,now()-interval '1 minute',id='lab-104' FROM env_environments;
 INSERT INTO scheduler_tasks(kind,environment_id,dedupe_key,run_after)
 SELECT 'release.sweep',id,'release-sweep:'||id,now()+interval '1 hour' FROM env_environments WHERE id<'lab-101'`); err != nil {
		t.Fatal(err)
	}
	r := scheduler.NewRunner(db)
	seen := map[string]int{}
	if err := release.RegisterScheduledTasks(r, release.ScheduledTasksDeps{DB: db, SweepReleaseProject: func(_ context.Context, env string) error {
		seen[env]++
		return nil
	}}); err != nil {
		t.Fatal(err)
	}
	if n, err := r.DrainKindForTest(t.Context(), release.KindReleaseSweep, 5); err != nil || n != 2 || seen["lab-101"] != 1 || seen["lab-102"] != 1 {
		t.Fatalf("清扫环境 %v，任务 %d，错误 %v", seen, n, err)
	}
}
