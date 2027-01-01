package app_test

import (
	"context"
	"testing"
	"time"
)

// The program's own background loop ends a node job whose node stayed silent.
func TestSchedulersEndOverdueNodeJobPostgres(t *testing.T) {
	s, _ := projectionServer(t, Options{})
	env := s.DB
	if _, err := env.Exec(`
 INSERT INTO ops_jobs(environment_id,id,name,kind,parameters,requester,fingerprint,deadline)
 VALUES('main','silent','silent','runscript','{}','initial-admin','silent',now()-interval '1 minute');
INSERT INTO ops_job_targets(environment_id,id,job,node_id,node_name,credential_hash,address,status)
VALUES('main','silent-target','silent','node-a','node-a','hash','192.0.2.9','running')`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() { defer close(stopped); s.RunSchedulers(ctx) }()
	var job, target string
	for deadline := time.Now().Add(20 * time.Second); target != "fail" && time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if err := env.QueryRow(`SELECT j.status,t.status FROM ops_jobs j JOIN ops_job_targets t ON t.job=j.id WHERE j.id='silent'`).Scan(&job, &target); err != nil {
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
