package group_test

import (
	"testing"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/group"
	"hiops/internal/execution"
)

// TestLegacyTemplateLockKeepsKernelTemplateLocks checks P-03: when a legacy template deploy
// reaps stale template locks before taking its own, it must not delete a lock held by a running
// kernel template run (same owner_kind "template", run_id is an exec_runs row). The legacy
// deploy is rejected instead of running on the same service instance at the same time.
func TestLegacyTemplateLockKeepsKernelTemplateLocks(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(execution.Schema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO exec_runs(id,env_id,kind,service_name,status) VALUES('kernel-run','app1','template','svc','running');
INSERT INTO exec_target_locks(env_id,service_name,target_key,run_id,owner_kind) VALUES
 ('app1','svc','10.0.0.1','kernel-run','template'),
 ('app1','svc','10.0.0.2','gone-legacy-job','template')`); err != nil {
		t.Fatal(err)
	}
	plan := func(host string) []*contract.DeploymentJob {
		return []*contract.DeploymentJob{{
			Job:   contract.Document{"amId": "tpl", "serviceName": "svc", "jobId": "legacy-" + host, "jobName": "legacy"},
			Model: contract.Document{"amId": "tpl"},
			Steps: []contract.DeploymentStep{{Point: contract.Document{"stepType": "script", "hosts": []any{host}}}},
		}}
	}
	check := func(host string) error {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		err = group.CheckSameTargetActiveDeploymentTx(t.Context(), tx, "app1", plan(host))
		if err == nil {
			if cerr := tx.Commit(); cerr != nil {
				t.Fatal(cerr)
			}
		}
		return err
	}
	if err := check("10.0.0.1"); err == nil {
		t.Fatal("legacy deploy took a host locked by a running kernel template run")
	}
	var holder string
	if err := db.QueryRow(`SELECT run_id FROM exec_target_locks WHERE env_id='app1' AND service_name='svc' AND target_key='10.0.0.1'`).Scan(&holder); err != nil || holder != "kernel-run" {
		t.Fatalf("kernel lock lost: %q %v", holder, err)
	}
	// A stale legacy lock whose job no longer exists is still reaped.
	if err := check("10.0.0.2"); err != nil {
		t.Fatalf("stale legacy lock was not reaped: %v", err)
	}
	if err := db.QueryRow(`SELECT run_id FROM exec_target_locks WHERE env_id='app1' AND service_name='svc' AND target_key='10.0.0.2'`).Scan(&holder); err != nil || holder != "legacy-10.0.0.2" {
		t.Fatalf("legacy lock after reap: %q %v", holder, err)
	}
}
