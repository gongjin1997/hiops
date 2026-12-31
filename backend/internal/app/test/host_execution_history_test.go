package app_test

import (
	"slices"
	"strconv"
	"testing"

	"hiops/internal/ops/executions"
)

func TestExecutionRecordsUseStableHostIdentityPostgres(t *testing.T) {
	s, h, admin, _ := enrollmentFixture(t)
	db := s.DB
	seed := func(sql string) {
		t.Helper()
		if _, err := db.Exec(sql); err != nil {
			t.Fatal(err)
		}
	}
	// The new machine has taken the name and IP. Both machines keep their
	// own node IDs, including the old node which has been renamed by enrollment.
	seed(`INSERT INTO cmdb_hosts(environment_id,id,name,address,lifecycle,retired_at) VALUES
 ('main','old','web','192.0.2.1','retired',now()),
 ('main','new','web','192.0.2.1','active',NULL),
 ('main','alone','other','192.0.2.2','active',NULL);
 INSERT INTO node_agents(id,environment_id,name,address,token_hash,host_asset_id)
 VALUES ('node-old','main','web-retired','192.0.2.1','a','old'),
        ('node-new','main','web','192.0.2.1','b','new'),
        ('node-alone','main','other','192.0.2.2','c','alone');
 UPDATE node_agents SET retired_at=now() WHERE id='node-old';
 INSERT INTO release_records(id,environment_id,name,application,artifact_id,artifact_name,artifact_version,
  artifact_filename,artifact_sha256,artifact_size,config_version_id,config_sha256,status,operation,requested_by)
 SELECT 'release-'||k,'main',k,k,'pkg','app','1','file',repeat('a',64),1,'cfg',repeat('b',64),'succeeded','deploy','initial-admin'
 FROM unnest(ARRAY['old','new','alone']) k;
 INSERT INTO release_tasks(environment_id,id,release_id,node_id,node_name,status)
 SELECT 'main','rt-'||k,'release-'||k,'node-'||k,'web','succeeded' FROM unnest(ARRAY['old','new','alone']) k`)
	seed(`INSERT INTO ops_jobs(environment_id,id,name,kind,status,parameters,requester,fingerprint,deadline,run_id)
 SELECT 'main', job,job,'runscript','success','{}','initial-admin',job,now(),CASE WHEN job='transport' THEN 'child' END
 FROM unnest(ARRAY['job-old','job-new','ambiguous','transport','job-alone','release-old']) job;
INSERT INTO ops_job_targets(environment_id,id,job,node_id,node_name,address,credential_hash,status)
SELECT 'main', 'target-'||id,id,
 CASE WHEN id='job-new' THEN 'node-new' WHEN id IN ('job-old','transport') THEN 'node-old' ELSE 'node-alone' END,
 CASE WHEN id IN ('job-alone','release-old') THEN 'other' ELSE 'web' END,'192.0.2.1','hash','success'
 FROM ops_jobs WHERE id<>'ambiguous';
 INSERT INTO exec_runs(id,environment_id,kind,parent_run_id) VALUES
 ('parent','main','operation',''),('child','main','operation','parent'),('bare','main','operation',''),
 ('by-id','main','operation',''),('by-asset','main','operation',''),('container','main','operation','');
 INSERT INTO exec_steps(id,run_id,step_key,executor_type)
 SELECT 's-'||id,id,'step','script' FROM exec_runs WHERE id<>'parent';
 INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key,external_ref)
 SELECT 't-'||run_id,run_id,id,CASE WHEN run_id='container' THEN 'container' ELSE 'host' END,
 CASE run_id WHEN 'by-id' THEN 'node-new' WHEN 'by-asset' THEN 'old' WHEN 'bare' THEN '192.0.2.1' ELSE 'other' END,
 CASE WHEN run_id='child' THEN 'basic:main:target-transport' ELSE '' END FROM exec_steps;
 INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key) VALUES('by-id-again','by-id','s-by-id','host','new');
 UPDATE ops_jobs SET started_at='2026-01-01T00:00:00Z' WHERE id='release-old';
 UPDATE release_records SET created_at='2026-01-01T00:00:00Z' WHERE id='release-old'`)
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
	assertHistory("alone", "ops_job/job-alone", "ops_job/release-old", "release/release-alone")
	const path = "/api/v1/environments/main/executions?"
	for _, query := range []string{"host=new&host=old", "host=", "host=%20", "host=%ZZ", "hostId=new", "host=new&limit=2&limit=3", "type=ops_job&type=release", "status=failed&status=succeeded", "from=2026-01-02&from=2026-01-03", "timezone=UTC&timezone=UTC", "offset=2&offset=3", "q=abc&q=def"} {
		identityRequest(t, h, "GET", path+query, nil, admin, 400, nil)
	}
	for _, tc := range []struct {
		query                       string
		total, size, jobs, releases int
	}{
		{"host=new&limit=2", 3, 2, 2, 1},
		{"host=new&limit=2&offset=2", 3, 1, 2, 1},
		{"host=new&limit=2&offset=4", 3, 0, 2, 1},
		{"host=new&type=release", 1, 1, 0, 1},
		{"host=old&type=ops_job", 3, 3, 3, 0},
		{"host=old&type=workflow_run", 0, 0, 0, 0},
		{"host=alone&q=release-old", 1, 1, 1, 0},
		{"host=old&status=failed", 0, 0, 0, 0},
	} {
		var page executions.ExecutionRecordPage
		identityRequest(t, h, "GET", path+tc.query, nil, admin, 200, &page)
		if page.Items == nil || len(page.Items) != tc.size || page.Total != tc.total || len(page.CountsByType) != 5 || page.CountsByType["ops_job"] != tc.jobs || page.CountsByType["release"] != tc.releases {
			t.Fatalf("query %s got size=%d total=%d counts=%v", tc.query, len(page.Items), page.Total, page.CountsByType)
		}
	}
	// 同时同编号的发布和作业要分开取详情，翻页不能带出另一个来源。
	for i, kind := range []string{"release", "ops_job"} {
		var page executions.ExecutionRecordPage
		identityRequest(t, h, "GET", path+"q=release-old&limit=1&offset="+strconv.Itoa(i), nil, admin, 200, &page)
		if page.Total != 2 || len(page.Items) != 1 || page.Items[0].ID != "release-old" || page.Items[0].Type != kind {
			t.Fatalf("offset=%d want %q, got %+v", i, kind, page)
		}
	}
	identityRequest(t, h, "GET", path+"host=missing&type=workflow_run", nil, admin, 404, nil)
	// Soft deletion preserves history. Do not reassign ambiguous, name-only
	// records to the remaining host just because the old one left the list.
	seed(`UPDATE cmdb_hosts SET deleted_at=now() WHERE id='old'`)
	assertHistory("new", "ops_job/job-new", "ops_job/by-id", "release/release-new")
	identityRequest(t, h, "GET", "/api/v1/environments/main/executions?host=old", nil, admin, 404, nil)
	var global struct{ Total int }
	identityRequest(t, h, "GET", "/api/v1/environments/main/executions?q=ambiguous", nil, admin, 200, &global)
	if global.Total != 1 {
		t.Errorf("job with no recorded target must remain visible globally, got %d", global.Total)
	}
}
