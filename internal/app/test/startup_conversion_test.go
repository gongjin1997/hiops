package app_test

import (
	"context"
	"os"
	"testing"
	"time"

	"hiops/internal/app"
)

// Every start turns records of older versions into today's form, once.
func TestStartupConvertsOldRecordsPostgres(t *testing.T) {
	db := environmentTestDB(t)
	options := app.Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")}
	start := func() *app.Server {
		t.Helper()
		s, err := app.New(t.Context(), db, options)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := start()
	env := mainEnvDB(t, s)
	if _, err := env.Exec(`
 INSERT INTO deploy_templates(family,id,payload) VALUES
  ('ops_component_template_t','general','{"type":"native","contentType":"json","name":"keep","retiredReason":"old"}'),
  ('ops_component_template_t','terraform','{"type":"native","contentType":"TF"}'),
  ('ops_component_template_t','external','{"type":"external","contentType":"YAML","retiredReason":"自己写的原因"}'),
  ('other_family','untouched','{"type":"native","contentType":"json"}')`); err != nil {
		t.Fatal(err)
	}
	state := func(s *app.Server) (templates string) {
		t.Helper()
		env := mainEnvDB(t, s)
		if err := env.QueryRow(`SELECT string_agg(concat_ws('/',id,payload->>'type',payload->>'contentType',payload->>'name',payload->>'status',payload->>'disabled',payload->>'retiredReason'),E'\n' ORDER BY id)
 FROM deploy_templates WHERE family IN ('ops_component_template_t','other_family')`).Scan(&templates); err != nil {
			t.Fatal(err)
		}
		return templates
	}
	closeProjectionScopes(s)
	s = start()
	templates := state(s)
	if want := `external/external/YAML/已停用/true/自己写的原因
general/通用/JSON/keep/active/false
terraform/native/TF/已停用/true/原外部模板类型或格式已停用，仅支持查看或删除
untouched/native/json`; templates != want {
		t.Errorf("templates:\n%s\nwant:\n%s", templates, want)
	}

	closeProjectionScopes(s)
	s = start()
	defer closeProjectionScopes(s)
	if again := state(s); again != templates {
		t.Errorf("second start changed records:\n%s", again)
	}
}

// The program's own background loop ends a node job whose node stayed silent.
func TestSchedulersEndOverdueNodeJobPostgres(t *testing.T) {
	s, _ := projectionServer(t, Options{})
	env := mainEnvDB(t, s)
	if _, err := env.Exec(`
 INSERT INTO ops_jobs(job_oid,job_name,appid,job_group,status,content,timeout,apply_type,created_by,last_updated_by)
 VALUES('silent','silent','main','runscript','running','{}',300,0,'initial-admin','initial-admin');
 INSERT INTO ops_tasks(id,job_oid,status,task_type,order_by_task,timeout_second) VALUES('silent-task','silent','running','runscript',1,300);
 INSERT INTO ops_basic_jobs(job,kind,parameters,requester,fingerprint,deadline)
 VALUES('silent','runscript','{}','initial-admin','silent',now()-interval '1 minute');
 INSERT INTO ops_basic_targets(id,job,task,node_name,address,environment,ordinal,status)
 VALUES('silent-target','silent','silent-task','node-a','192.0.2.9','staging',1,'running')`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() { defer close(stopped); s.RunSchedulers(ctx) }()
	var job, target string
	for deadline := time.Now().Add(20 * time.Second); target != "fail" && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if err := env.QueryRow(`SELECT j.status,t.status FROM ops_jobs j JOIN ops_basic_targets t ON t.job=j.job_oid WHERE j.job_oid='silent'`).Scan(&job, &target); err != nil {
			t.Fatal(err)
		}
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("schedulers did not stop")
	}
	if target != "fail" || job == "running" {
		t.Fatalf("job %s, target %s", job, target)
	}
}
