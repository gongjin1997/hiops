package workflow_test

import (
	"strings"
	"testing"

	"hiops/internal/execution"
)

// Exercise both a previously failed dependency and a dependency whose last
// target failed before its step status was recomputed in this transaction.
func TestBlockedPlanItemRecordsDependencyPostgres(t *testing.T) {
	f := setupLedger(t)
	ctx := t.Context()
	svc := f.s.ExecutionService()
	for _, phase := range []string{"failed", "running"} {
		t.Run(phase, func(t *testing.T) {
			run, err := svc.CreateRun(ctx, execution.CreateRunRequest{
				EnvID: "main", Kind: execution.KindDeliveryPlan, SourceRef: phase, Name: "依赖校验", Actor: "admin",
				Steps: []execution.StepSpec{
					{Key: "boot", Name: "启动缓存", ExecutorType: "startStep"},
					{Key: "serve", Name: "启动应用", ExecutorType: "startStep", DependsOn: []string{"boot"}},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			f.sql(`INSERT INTO delivery_v2_projects(id,env_id,name,product,scenario,status,execution_run_id)
 VALUES ($1,'main',$1,'example','deploy','running',$2)`, phase, run.ID)
			f.sql(`INSERT INTO delivery_v2_plan_items(id,project_id,env_id,service_name,target_key,action,execution_id,execution_step_id)
 VALUES($1,$1,'main','app','control:serve','install',$2,$3)`, phase, run.ID, run.Steps[1].ID)
			f.sql(`UPDATE exec_steps SET status=$2 WHERE id=$1`, run.Steps[0].ID, phase)
			f.sql(`UPDATE exec_targets SET status='failed', attempt_count=max_attempts WHERE step_id=$1`, run.Steps[0].ID)
			if _, err := svc.AdvanceRun(ctx, run.ID); err != nil {
				t.Fatal(err)
			}
			var status, reason string
			if err := f.db.QueryRowContext(ctx, `SELECT execution_status,last_error FROM delivery_v2_plan_items WHERE id=$1`, phase).Scan(&status, &reason); err != nil {
				t.Fatal(err)
			}
			if status != execution.StatusCancelled || !strings.Contains(reason, "启动缓存") || !strings.Contains(reason, "失败") {
				t.Fatalf("downstream plan status=%q reason=%q", status, reason)
			}
		})
	}
}
