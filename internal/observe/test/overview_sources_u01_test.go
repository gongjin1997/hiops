package observe_test

import (
	"crypto/sha256"
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"hiops/internal/execution"
	"hiops/internal/httpx"
	"hiops/internal/testkit/sampleproduct"
)

func u01Exec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func TestOverviewAgentDispatchU01Postgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	const content = "U01 real dispatch\n"
	const name = "u01-dispatched.txt"
	var run execution.Run
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/ops/file-dispatch", map[string]any{
		"name": "U01 文件分发", "hosts": []string{h.Agents[0].Name}, "path": "/opt/hiops/files/" + name,
		"content": content, "executeUser": sampleproduct.CurrentOSUser(t), "mode": 0o600,
	}, http.StatusAccepted, &run)
	if run.ID == "" || run.Kind != execution.KindOpsJob {
		t.Fatal("missing accepted job")
	}
	engine := h.Server.ExecutionService()
	deadline := time.Now().Add(30 * time.Second)
	for !execution.IsTerminalStatus(run.Status) && time.Now().Before(deadline) {
		if _, err := engine.AdvanceRun(t.Context(), run.ID); err != nil {
			t.Fatal(err)
		}
		next, err := engine.GetRun(t.Context(), h.EnvID, run.ID)
		if err != nil {
			t.Fatal(err)
		}
		run = next
		if !execution.IsTerminalStatus(run.Status) {
			time.Sleep(150 * time.Millisecond)
		}
	}
	if run.Status != execution.StatusSucceeded || run.FinishedAt == nil {
		t.Fatalf("dispatch status=%s finished=%t", run.Status, run.FinishedAt != nil)
	}
	agent := h.Agents[0]
	data, err := os.ReadFile(filepath.Join(agent.ExchangeDir, h.EnvServer().LegacyAppID(), agent.Environment, name))
	if err != nil || string(data) != content {
		t.Fatalf("agent content mismatch, err=%v", err)
	}
	var jobs int
	if err := h.EnvDB().QueryRow(`SELECT count(*) FROM ops_jobs WHERE created_by='execution-kernel' AND four_name=$1`, run.ID).Scan(&jobs); err != nil || jobs != 1 {
		t.Fatalf("expected one linked transport job, got %d err=%v", jobs, err)
	}
	ov, _ := u01GetOverview(t, h, h.EnvID, "")
	if total, done, failed := u01SumDays(ov.Days); total != 1 || done != 1 || failed != 0 {
		t.Fatalf("completed dispatch got %d/%d/%d, want 1/1/0", total, done, failed)
	}
}

func TestOverviewIndependentExecutionsU01Postgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	today := u01DBTodayDate(t, h.DB, "UTC")
	when := today.AddDate(0, 0, -1).Add(12 * time.Hour)

	t.Run("UnpagedAndStartTimes", func(t *testing.T) {
		env, db := u01CreateEnv(t, h, "u01-volume")
		// The unified HTTP list reads at most 300 kernel rows and 500 domain rows.
		u01Exec(t, h.DB, `INSERT INTO exec_runs(id,env_id,kind,source_ref,status,created_at,started_at)
 SELECT 'batch-'||n, $1, 'ops_job', 'same-object', CASE WHEN n<=500 THEN 'succeeded' ELSE 'failed' END,
 $2::timestamptz - interval '20 days', $2 FROM generate_series(1,503) n`, env, when)
		u01Exec(t, db, `INSERT INTO ops_jobs(job_oid,appid,status,timeout,apply_type,created_date,start_time)
 SELECT 'job-'||n,'app','success',60,0,$1::timestamp - interval '20 days',$1 FROM generate_series(1,501) n`, when)
		u01Exec(t, db, `INSERT INTO ops_jobs(job_oid,appid,status,timeout,apply_type,created_date)
 VALUES('no-start','app','timed_out',60,0,$1)`, when)
		u01Exec(t, h.DB, `INSERT INTO exec_runs(id,env_id,kind,status,created_at)
 VALUES('no-start',$1,'ops_job','pending',$2)`, env, when)
		ov, _ := u01GetOverview(t, h, env, "")
		u01AssertDay(t, "unpaged", u01DayIndex(ov.Days), when.Format(time.DateOnly), 1006, 1001, 4)
	})

	t.Run("WorkflowReleaseAndRetry", func(t *testing.T) {
		env, _ := u01CreateEnv(t, h, "u01-workflow")
		u01Exec(t, h.DB, `INSERT INTO flow_templates(project_id,id,name,revision) VALUES($1,'tpl','U01',1)`, env)
		u01Exec(t, h.DB, `INSERT INTO flow_versions(project_id,template,revision,spec) VALUES($1,'tpl',1,'{}')`, env)
		u01Exec(t, h.DB, `INSERT INTO flow_runs(project_id,id,template,revision,owner_id,state,intent_key,fingerprint,created_at)
 VALUES($1,'wf','tpl',1,'initial-admin','succeeded','wf','a',$2),
 ($1,'wf-old','tpl',1,'initial-admin','failed','old','b',$2::timestamptz-interval '20 days'),
 ($1,'wf-fail','tpl',1,'initial-admin','failed','fail','c',$2)`, env, when)
		u01SeedExecRun(t, h.DB, env, "flow-kernel", execution.KindRelease, "flow-child", "succeeded", when)
		u01SeedRelease(t, h.DB, env, "flow-child", "succeeded", "flow-kernel", when)
		u01SeedRelease(t, h.DB, env, "late-child", "failed", "", when)
		u01Exec(t, h.DB, `INSERT INTO flow_steps(project_id,run_id,key,kind,state,release_id)
 VALUES($1,'wf','step-a','deploy','succeeded','flow-child'),($1,'wf-old','step-a','deploy','failed','late-child')`, env)
		// AdvanceFlow replaces release_id on retry. The former attempt still
		// has the exact workflow key and request hash generated on dispatch.
		key := "flow-wf-step-a-1234abcd"
		u01SeedRelease(t, h.DB, env, "prior-attempt", "failed", "", when)
		u01Exec(t, h.DB, `UPDATE release_records SET idempotency_key=$1,request_hash=$2 WHERE id='prior-attempt'`, key, fmt.Sprintf("%x", sha256.Sum256([]byte(key))))
		u01SeedRelease(t, h.DB, env, "similar-key", "failed", "", when)
		u01Exec(t, h.DB, `UPDATE release_records SET idempotency_key='flow-wf-step-a-1234abce' WHERE id='similar-key'`)
		ov, _ := u01GetOverview(t, h, env, "")
		u01AssertDay(t, "workflow plus standalone release", u01DayIndex(ov.Days), when.Format(time.DateOnly), 3, 1, 2)
	})

	t.Run("ChecksAndChildJobs", func(t *testing.T) {
		env, db := u01CreateEnv(t, h, "u01-checks")
		u01Exec(t, h.DB, `INSERT INTO observe_check_runs(id,project_id,trigger_type,trigger_ref,status,started_at) VALUES
 ('manual',$1,'manual','','passed',$2), ('periodic',$1,'periodic','periodic','timeout',$2),
 ('stack-check',$1,'stack','deployed-stack','failed',$2), ('pending',$1,'manual','','pending_config',$2),
 ('delivery-start',$1,'delivery_start','eng:svc','failed',$2),('delivery-test',$1,'delivery_test','eng:svc','passed',$2)`, env, when)
		u01Exec(t, h.DB, `INSERT INTO observe_check_results(run_id,attempt,verdict) VALUES('manual',1,'failed'),('manual',2,'passed')`)
		// Node-side checks and model transports create jobs under the user,
		// whereas separate stack commands are independent executions.
		u01Exec(t, db, `INSERT INTO ops_jobs(job_oid,appid,status,timeout,apply_type,created_by,created_date,four_name)
 SELECT id,'app','fail',60,0,'initial-admin',$1,'manual' FROM unnest(ARRAY['check-job','model-script','model-file','cmd']) id`, when)
		u01Exec(t, db, `INSERT INTO ops_basic_jobs(job,kind,parameters,requester,fingerprint,deadline)
 VALUES('check-job','runscript','{}','admin','service-check-v1/manual/test/1',now()),
 ('model-script','runscript','{"modelScript":{}}','admin','model-script-v1/a',now()),
 ('model-file','sendfile','{"modelFile":{}}','admin','model-send-file-v1/b',now()),
 ('cmd','runscript','{}','admin','stack-cmd-v1/stack/cmd',now())`)
		ov, _ := u01GetOverview(t, h, env, "")
		u01AssertDay(t, "standalone checks and command", u01DayIndex(ov.Days), when.Format(time.DateOnly), 5, 1, 3)
	})

	t.Run("IndependentKindsAndParentIDs", func(t *testing.T) {
		env, _ := u01CreateEnv(t, h, "u01-kinds")
		for _, kind := range []string{execution.KindWorkflow, execution.KindServiceCheck, execution.KindRelease, execution.KindDeliveryVerify, execution.KindContainerDeploy} {
			u01SeedExecRun(t, h.DB, env, "run-"+kind, kind, "same-source", "succeeded", when)
			u01SeedExecRun(t, h.DB, env, "child-"+kind, kind, "same-source", "failed", when)
		}
		u01Exec(t, h.DB, `UPDATE exec_runs SET parent_run_id='run-workflow' WHERE env_id=$1 AND id LIKE 'child-%'`, env)
		u01SeedExecRun(t, h.DB, env, "old-linked", execution.KindRelease, "old-release", "failed", when)
		u01SeedRelease(t, h.DB, env, "old-release", "failed", "old-linked", when.AddDate(0, 0, -16))
		u01SeedRelease(t, h.DB, env, "queued-rel", "queued", "", when)
		u01SeedRelease(t, h.DB, env, "missing-run", "succeeded", "missing", when)
		for _, status := range []string{"manual_intervention", "unconfirmed", "pending", "running", "skipped", "cancelled"} {
			u01SeedExecRun(t, h.DB, env, "status-"+status, execution.KindDeliveryPlan, "proj", status, when)
		}
		ov, _ := u01GetOverview(t, h, env, "")
		u01AssertDay(t, "independent kernel executions", u01DayIndex(ov.Days), when.Format(time.DateOnly), 13, 6, 0)
		if ov.Total != 3 || ov.Active != 1 {
			t.Errorf("top-level release counters changed: total=%d active=%d", ov.Total, ov.Active)
		}
	})

	t.Run("LinkedChildrenAcrossDaysAndWarning", func(t *testing.T) {
		env, _ := u01CreateEnv(t, h, "u01-parents")
		u01SeedExecRun(t, h.DB, env, "outer", execution.KindWorkflow, "tpl", execution.StatusSucceededWithWarnings, when)
		for i, stamp := range []time.Time{when, when.AddDate(0, 0, -15)} {
			id := fmt.Sprintf("sub-release-%d", i)
			u01SeedExecRun(t, h.DB, env, id, execution.KindRelease, "", "failed", stamp)
			u01Exec(t, h.DB, `UPDATE exec_runs SET parent_run_id='outer' WHERE id=$1`, id)
			u01SeedRelease(t, h.DB, env, "native-"+id, "failed", id, when)
		}
		// Linking multiple mirrors must not erase an unrelated execution in
		// another environment or create several copies of the same run.
		u01SeedExecRun(t, h.DB, env, "one-release", execution.KindRelease, "", "succeeded", when)
		u01SeedRelease(t, h.DB, env, "mirror-a", "succeeded", "one-release", when)
		u01SeedRelease(t, h.DB, env, "mirror-b", "succeeded", "one-release", when)
		u01SeedRelease(t, h.DB, h.EnvID, "other-env", "failed", "one-release", when)
		ov, _ := u01GetOverview(t, h, env, "")
		u01AssertDay(t, "parent and one independent release", u01DayIndex(ov.Days), when.Format(time.DateOnly), 2, 2, 0)
		other, _ := u01GetOverview(t, h, h.EnvID, "")
		u01AssertDay(t, "same link in different environment", u01DayIndex(other.Days), when.Format(time.DateOnly), 1, 0, 1)
	})

	t.Run("ZonedLegacyDatesAndFourteenDayBounds", func(t *testing.T) {
		env, db := u01CreateEnv(t, h, "u01-dates")
		const zone = "Asia/Shanghai"
		local := u01DBTodayDate(t, h.DB, zone)
		start := local.AddDate(0, 0, -13)
		u01SeedExecRun(t, h.DB, env, "before-start", execution.KindOpsJob, "", "failed", start.Add(-time.Microsecond))
		u01SeedExecRun(t, h.DB, env, "exact-start", execution.KindOpsJob, "", "failed", start)
		u01SeedExecRun(t, h.DB, env, "next-day", execution.KindOpsJob, "", "failed", local.AddDate(0, 0, 1))
		u01Exec(t, db, `INSERT INTO deploy_stacks(family,id,payload) VALUES
 ('dp_appmodel_job_t','utc',jsonb_build_object('createDate',$1::text,'status','success')),
 ('dp_appmodel_job_t','zoned',jsonb_build_object('createDate',$2::text,'status','error')),
 ('dp_appmodel_job_t','manual-stack',jsonb_build_object('createDate',$2::text,'status','fail','manualIntervention',true)),
 ('dp_appmodel_job_t','bad','{"status":"fail","createDate":"2026-02-31 00:00:00"}'),
 ('dp_appmodel_job_t','empty','{"status":"success"}')`, start.UTC().Format(time.DateTime), start.Format(time.RFC3339Nano))
		u01Exec(t, db, `INSERT INTO ops_jobs(job_oid,appid,status,timeout,apply_type,created_date)
 VALUES('ops-utc','app','success',60,0,$1)`, start.UTC())
		ov, _ := u01GetOverview(t, h, env, "days=14&timezone="+zone)
		u01AssertDay(t, "14d exact start", u01DayIndex(ov.Days), start.Format(time.DateOnly), 5, 2, 2)
		if total, done, failed := u01SumDays(ov.Days); total != 5 || done != 2 || failed != 2 {
			t.Errorf("14d window got %d/%d/%d", total, done, failed)
		}
	})

	t.Run("EngineeringReceiptsAndNestedStacks", func(t *testing.T) {
		env, db := u01CreateEnv(t, h, "u01-receipts")
		u01SeedRelease(t, h.DB, env, "eng-rel", "failed", "", when)
		u01Exec(t, db, `INSERT INTO delivery_projects(id,name,version) VALUES('ep','工程','1')`)
		u01Exec(t, db, `INSERT INTO delivery_engineering_runs(id,project,task_key,stage,level,actor,state,started)
 VALUES('eng','ep','task','deploy','M1','initial-admin','fail',$1)`, when)
		u01Exec(t, db, `INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,app_id,deploy_type,deploy_level,batch_id,status)
 SELECT 'svc-'||n,'ep','t-'||n,'svc-'||n,'app','appDeploy','M1',1,'fail' FROM generate_series(1,4) n`)
		u01Exec(t, db, `INSERT INTO delivery_engineering_items(run_id,service,position,state,inputs,receipt) VALUES
 ('eng','svc-1',1,'fail','{}','{"provider":"appDeploy","jobId":"eng-stack"}'),
 ('eng','svc-2',2,'fail','{}','{"provider":"appDeployGroup","id":"eng-group"}'),
 ('eng','svc-3',3,'fail','{}',jsonb_build_object('provider',$1::text,'releaseId','eng-rel')),
 ('eng','svc-4',4,'fail','{}','{"provider":"checks","checks":[{"provider":"appDeploy","jobId":"eng-check"}]}')`, httpx.LegacyWatchProvider)
		u01Exec(t, db, `INSERT INTO deploy_run_group_stacks(id,payload)
 SELECT id,jsonb_build_object('groupId','template','createTime',$1::text,'status','success')
 FROM unnest(ARRAY['eng-group','independent-group']) id`, when.Format(time.DateTime))
		u01Exec(t, db, `INSERT INTO deploy_stacks(family,id,payload)
 SELECT 'dp_appmodel_job_t',id, jsonb_build_object('createDate',$1::text,'status','fail','parentId',parent,'groupId',grp)
 FROM (VALUES ('eng-stack','',''),('eng-check','',''),('independent','',''),('nested','independent',''),('member','','independent-group')) t(id,parent,grp)`, when.Format(time.DateTime))
		ov, _ := u01GetOverview(t, h, env, "")
		u01AssertDay(t, "one engineering run, one group, one stack", u01DayIndex(ov.Days), when.Format(time.DateOnly), 3, 1, 2)
	})

	t.Run("SourceFailureIsNotAnEmptyTrend", func(t *testing.T) {
		env, db := u01CreateEnv(t, h, "u01-read-error")
		// Hide a required column in this disposable environment only.
		u01Exec(t, db, `ALTER TABLE ops_jobs RENAME COLUMN start_time TO unavailable`)
		resp := h.DoRaw(http.MethodGet, "/api/v1/environments/"+env+"/overview", nil, nil)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusInternalServerError {
			t.Fatalf("source missing: got %d, want 500", resp.StatusCode)
		}
	})

	t.Run("MissingControlSource", func(t *testing.T) {
		env, _ := u01CreateEnv(t, h, "u01-control-failure")
		u01Exec(t, h.DB, `ALTER TABLE observe_check_runs RENAME COLUMN trigger_type TO unavailable`)
		defer u01Exec(t, h.DB, `ALTER TABLE observe_check_runs RENAME COLUMN unavailable TO trigger_type`)
		resp := h.DoRaw(http.MethodGet, "/api/v1/environments/"+env+"/overview", nil, nil)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusInternalServerError {
			t.Fatalf("unreadable checks returned %d, want 500", resp.StatusCode)
		}
	})
}
