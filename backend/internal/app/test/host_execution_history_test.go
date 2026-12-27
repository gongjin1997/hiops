package app_test

import (
	"slices"
	"testing"

	"hiops/internal/ops/executions"
)

func TestExecutionRecordsUseStableHostIdentityPostgres(t *testing.T) {
	s, h, admin, _ := enrollmentFixture(t)
	db := mainEnvDB(t, s)
	seed := func(sql string) {
		t.Helper()
		if _, err := db.Exec(sql); err != nil {
			t.Fatal(err)
		}
	}
	// The new machine has taken the name and IP. Both machines keep their
	// own node IDs, including the old node which has been renamed by enrollment.
	seed(`INSERT INTO cmdb_instances(kind,id,payload) VALUES
 ('cmdb_host_t','old','{"id":"old","host_name":"web","host_innerip":"192.0.2.1","lifecycle_status":"retired"}'),
 ('cmdb_host_t','new','{"id":"new","host_name":"web","host_innerip":"192.0.2.1","go_node_id":"node-new"}'),
 ('cmdb_host_t','alone','{"id":"alone","host_name":"other","host_innerip":"192.0.2.2"}');
 INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,host_asset_id)
 VALUES ('node-old','main','web-retired','staging','192.0.2.1','a','old'),
        ('node-new','main','web','staging','192.0.2.1','b',''),
        ('node-alone','main','other','staging','192.0.2.2','c','');
 UPDATE node_agents SET retired_at=now() WHERE id='node-old';
 INSERT INTO release_records(id,project_id,name,application,environment,artifact_id,artifact_name,artifact_version,
  artifact_filename,artifact_sha256,artifact_size,config_version_id,config_content,config_sha256,status,operation,requested_by)
 SELECT 'release-'||k,'main',k,k,'staging','pkg','app','1','file',repeat('a',64),1,'cfg','',repeat('b',64),'succeeded','deploy','initial-admin'
 FROM unnest(ARRAY['old','new','alone']) k;
 INSERT INTO release_tasks(id,release_id,node_id,node_name,status)
 SELECT 'rt-'||k,'release-'||k,'node-'||k,'web','succeeded' FROM unnest(ARRAY['old','new','alone']) k`)
	seed(`INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by,created_date,four_name)
 SELECT job,job,'main','runscript','success','{}',60,0,CASE WHEN job='transport' THEN 'execution-kernel' ELSE 'initial-admin' END,
 'initial-admin',now(),CASE WHEN job='transport' THEN 'child' ELSE '' END
 FROM unnest(ARRAY['job-old','job-new','ambiguous','transport','legacy','release-old']) job;
 INSERT INTO ops_tasks(id,job_oid,status,task_type,order_by_task,timeout_second,created_date)
 SELECT 'task-'||job_oid,job_oid,'success','runscript',1,60,now() FROM ops_jobs;
 INSERT INTO ops_task_hosts(task_oid,host_name)
 SELECT id,CASE WHEN job_oid IN ('legacy','release-old','transport') THEN 'other' ELSE 'web' END FROM ops_tasks;
 INSERT INTO ops_basic_jobs(job,kind,parameters,requester,fingerprint,deadline)
 SELECT job_oid,'runscript','{}','initial-admin',job_oid,now() FROM ops_jobs WHERE job_oid IN ('job-old','job-new','transport');
 INSERT INTO ops_basic_targets(id,job,task,node_id,node_name,address,environment,credential_hash,ordinal,status)
 SELECT 'target-'||job,job,'task-'||job,CASE WHEN job='job-new' THEN 'node-new' ELSE 'node-old' END,'web','192.0.2.1','staging','hash',1,'success'
 FROM ops_basic_jobs;
 INSERT INTO exec_runs(id,env_id,kind,parent_run_id) VALUES
 ('parent','main','operation',''),('child','main','operation','parent'),('bare','main','operation',''),
 ('by-id','main','operation',''),('by-asset','main','operation',''),('container','main','operation','');
 INSERT INTO exec_steps(id,run_id,step_key,executor_type)
 SELECT 's-'||id,id,'step','script' FROM exec_runs WHERE id<>'parent';
 INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key,external_ref)
 SELECT 't-'||run_id,run_id,id,CASE WHEN run_id='container' THEN 'container' ELSE 'host' END,
 CASE run_id WHEN 'by-id' THEN 'node-new' WHEN 'by-asset' THEN 'old' WHEN 'bare' THEN '192.0.2.1' ELSE 'other' END,
 CASE WHEN run_id='child' THEN 'basic:main:target-transport' ELSE '' END FROM exec_steps`)
	assertHistory := func(host string, want ...string) {
		t.Helper()
		var result struct {
			Items []executions.ExecutionRecordView
			Total int
		}
		identityRequest(t, h, "GET", "/api/v1/environments/main/executions?host="+host, nil, admin, 200, &result)
		got := make([]string, 0, len(result.Items))
		for _, it := range result.Items {
			got = append(got, it.Type+"/"+it.ID)
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) || result.Total != len(want) {
			t.Errorf("host=%s want=%v got=%v (total %d)", host, want, got, result.Total)
		}
	}
	assertHistory("old", "ops_job/job-old", "ops_job/parent", "ops_job/by-asset", "release/release-old")
	assertHistory("new", "ops_job/job-new", "ops_job/by-id", "release/release-new")
	assertHistory("alone", "ops_job/legacy", "ops_job/release-old", "release/release-alone")
	// Soft deletion preserves history. Do not reassign ambiguous, name-only
	// records to the remaining host just because the old one left the list.
	seed(`UPDATE cmdb_instances SET kind='cmdb_host_deleted' WHERE id='old'`)
	assertHistory("new", "ops_job/job-new", "ops_job/by-id", "release/release-new")
	identityRequest(t, h, "GET", "/api/v1/environments/main/executions?host=old", nil, admin, 404, nil)
	var global struct{ Total int }
	identityRequest(t, h, "GET", "/api/v1/environments/main/executions?q=ambiguous", nil, admin, 200, &global)
	if global.Total != 1 {
		t.Errorf("name-only job must remain visible globally, got %d", global.Total)
	}
}
