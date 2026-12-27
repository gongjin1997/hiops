package app_test

import (
	"context"
	"testing"
	"time"
)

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
 INSERT INTO ops_basic_targets(id,job,task,node_id,node_name,credential_hash,address,environment,ordinal,status)
 VALUES('silent-target','silent','silent-task','node-a','node-a','hash','192.0.2.9','staging',1,'running')`); err != nil {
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
