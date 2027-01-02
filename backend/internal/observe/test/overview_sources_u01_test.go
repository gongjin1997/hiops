package observe_test

import (
	"database/sql"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lib/pq"

	"hiops/internal/execution"
	"hiops/internal/testkit"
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
	ack := h.SubmitFile("u01-text", map[string]any{
		"name": "U01 文件分发", "hosts": []string{h.Agents[0].Name}, "path": "/opt/hiops/files/" + name,
		"uploadId": h.UploadDispatch([]byte(content)), "mode": 0o600,
	})
	run := h.WaitJob(ack.ID)
	if run.Status != execution.StatusSucceeded || run.FinishedAt == nil {
		t.Fatalf("dispatch status=%s finished=%t", run.Status, run.FinishedAt != nil)
	}
	agent := h.Agents[0]
	data, err := os.ReadFile(filepath.Join(agent.ExchangeDir, h.EnvID, name))
	if err != nil || string(data) != content {
		t.Fatalf("agent content mismatch, err=%v", err)
	}
	var jobs int
	if err := h.DB.QueryRow(`SELECT count(*) FROM ops_jobs WHERE requester='execution-kernel' AND run_id=$1`, run.ID).Scan(&jobs); err != nil || jobs != 1 {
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
		env := u01CreateEnv(t, h, "u01-volume")
		// The unified HTTP list reads at most 300 kernel rows and 500 domain rows.
		u01Exec(t, h.DB, `INSERT INTO exec_runs(id,environment_id,kind,source_ref,status,created_at,started_at)
 SELECT 'batch-'||n, $1, 'ops_job', 'same-object', CASE WHEN n<=500 THEN 'succeeded' ELSE 'failed' END,
 $2::timestamptz - interval '20 days', $2 FROM generate_series(1,503) n`, env, when)
		u01Exec(t, h.DB, `INSERT INTO ops_jobs(environment_id,id,name,kind,status,parameters,requester,fingerprint,started_at,deadline)
 SELECT $1, 'job-'||n,'batch','runscript','success','{}','initial-admin','job-'||n,$2,$2 FROM generate_series(1,501) n`, env, when)
		u01Exec(t, h.DB, `INSERT INTO ops_jobs(environment_id,id,name,kind,status,parameters,requester,fingerprint,started_at,deadline)
 VALUES($1,'no-start','deadline','runscript','fail','{}','initial-admin','timeout',$2,$2)`, env, when)
		u01Exec(t, h.DB, `INSERT INTO exec_runs(id,environment_id,kind,status,created_at)
 VALUES('no-start',$1,'ops_job','pending',$2)`, env, when)
		ov, _ := u01GetOverview(t, h, env, "")
		u01AssertDay(t, "unpaged", u01DayIndex(ov.Days), when.Format(time.DateOnly), 1006, 1001, 4)
	})

	t.Run("WorkflowReleaseAndRetry", func(t *testing.T) {
		env := u01CreateEnv(t, h, "u01-workflow")
		u01Exec(t, h.DB, `INSERT INTO flow_templates(environment_id,id,name,revision) VALUES($1,'tpl','U01',1)`, env)
		u01Exec(t, h.DB, `INSERT INTO flow_versions(environment_id,template,revision,spec) VALUES($1,'tpl',1,'{}')`, env)
		u01Exec(t, h.DB, `INSERT INTO flow_runs(environment_id,id,template,revision,owner_id,state,intent_key,fingerprint,created_at)
 VALUES($1,'wf','tpl',1,'initial-admin','succeeded','wf','a',$2),
 ($1,'wf-old','tpl',1,'initial-admin','failed','old','b',$2::timestamptz-interval '20 days'),
 ($1,'wf-fail','tpl',1,'initial-admin','failed','fail','c',$2)`, env, when)
		u01SeedRelease(t, h.DB, env, "flow-child", "succeeded", "wf", when)
		u01SeedRelease(t, h.DB, env, "late-child", "failed", "wf-old", when)
		u01Exec(t, h.DB, `INSERT INTO flow_steps(environment_id,run_id,key,kind,state,release_id)
 VALUES($1,'wf','step-a','deploy','succeeded','flow-child'),($1,'wf-old','step-a','deploy','failed','late-child')`, env)
		// 编排重试后，旧尝试不能变成独立发布。
		u01SeedRelease(t, h.DB, env, "prior-attempt", "failed", "wf", when)
		u01SeedRelease(t, h.DB, env, "standalone", "failed", "", when)
		other := u01CreateEnv(t, h, "u01-release-other")
		u01SeedRelease(t, h.DB, other, "elsewhere", "failed", "", when)
		_, err := h.DB.Exec(`UPDATE release_records SET flow_run_id='wf' WHERE environment_id=$1 AND id='elsewhere'`, other)
		if pg, ok := err.(*pq.Error); !ok || pg.Code != "23503" {
			t.Fatalf("跨环境关联应违反外键约束，实际为 %v", err)
		}
		ov, _ := u01GetOverview(t, h, env, "")
		u01AssertDay(t, "workflow plus standalone release", u01DayIndex(ov.Days), when.Format(time.DateOnly), 3, 1, 2)
	})

	t.Run("ChecksAndChildJobs", func(t *testing.T) {
		env := u01CreateEnv(t, h, "u01-checks")
		u01Exec(t, h.DB, `INSERT INTO observe_check_runs(id,environment_id,trigger_type,trigger_ref,status,started_at) VALUES
 ('manual',$1,'manual','','passed',$2), ('periodic',$1,'periodic','periodic','timeout',$2),
 ('stack-check',$1,'stack','deployed-stack','failed',$2), ('pending',$1,'manual','','pending_config',$2)`, env, when)
		u01Exec(t, h.DB, `INSERT INTO observe_check_results(run_id,attempt,verdict) VALUES('manual',1,'failed'),('manual',2,'passed')`)
		// Node-side checks and kernel transports belong to the parent operation.
		u01Exec(t, h.DB, `INSERT INTO ops_jobs(environment_id,id,name,kind,status,parameters,requester,run_id,fingerprint,started_at,deadline,file_scope,file_id,digest,size_bytes) VALUES
 ($1,'check-job','check','check','fail','{"serviceCheck":{}}','initial-admin',NULL,'manual/test/1',$2,$2,NULL,NULL,NULL,NULL),
 ($1,'collect','collect','pushfile','fail','{}','initial-admin','run-collect','collect-file',$2,$2,NULL,NULL,NULL,NULL),
 ($1,'kernel','dispatch','sendfile','fail','{}','execution-kernel','run-file','send',$2,$2,$1,$3,'sent',4),
 ($1,'cmd','restart','runscript','fail','{}','initial-admin',NULL,'stack-cmd/stack/cmd',$2,$2,NULL,NULL,NULL,NULL)`, env, when, testkit.ScriptFile(t, h.DB, env, "sent"))
		ov, _ := u01GetOverview(t, h, env, "")
		u01AssertDay(t, "standalone checks and command", u01DayIndex(ov.Days), when.Format(time.DateOnly), 5, 1, 3)
	})

	t.Run("IndependentKindsAndParentIDs", func(t *testing.T) {
		env := u01CreateEnv(t, h, "u01-kinds")
		for _, kind := range []string{execution.KindTemplate, execution.KindOpsJob, execution.KindDeliveryVerify, execution.KindDeliveryPlan} {
			u01SeedExecRun(t, h.DB, env, "run-"+kind, kind, "same-source", "succeeded", when)
			u01SeedExecRun(t, h.DB, env, "child-"+kind, kind, "same-source", "failed", when)
		}
		u01Exec(t, h.DB, `UPDATE exec_runs SET parent_run_id='run-template' WHERE environment_id=$1 AND id LIKE 'child-%'`, env)
		u01SeedRelease(t, h.DB, env, "old-release", "failed", "", when.AddDate(0, 0, -16))
		u01SeedRelease(t, h.DB, env, "queued-rel", "queued", "", when)
		u01SeedRelease(t, h.DB, env, "done-rel", "succeeded", "", when)
		for _, status := range []string{"manual_intervention", "unconfirmed", "pending", "running", "skipped", "cancelled"} {
			u01SeedExecRun(t, h.DB, env, "status-"+status, execution.KindDeliveryPlan, "proj", status, when)
		}
		ov, _ := u01GetOverview(t, h, env, "")
		u01AssertDay(t, "independent kernel executions", u01DayIndex(ov.Days), when.Format(time.DateOnly), 12, 5, 0)
		if ov.Total != 3 || ov.Active != 1 {
			t.Errorf("top-level release counters changed: total=%d active=%d", ov.Total, ov.Active)
		}
	})

	t.Run("LinkedChildrenAcrossDaysAndWarning", func(t *testing.T) {
		env := u01CreateEnv(t, h, "u01-parents")
		u01SeedExecRun(t, h.DB, env, "outer", execution.KindTemplate, "tpl", execution.StatusSucceededWithWarnings, when)
		for i, stamp := range []time.Time{when, when.AddDate(0, 0, -15)} {
			id := fmt.Sprintf("sub-job-%d", i)
			u01SeedExecRun(t, h.DB, env, id, execution.KindOpsJob, "", "failed", stamp)
			u01Exec(t, h.DB, `UPDATE exec_runs SET parent_run_id='outer' WHERE id=$1`, id)
		}
		u01SeedRelease(t, h.DB, env, "direct-release", "succeeded", "", when)
		u01SeedRelease(t, h.DB, h.EnvID, "other-env", "failed", "", when)
		ov, _ := u01GetOverview(t, h, env, "")
		u01AssertDay(t, "parent and one independent release", u01DayIndex(ov.Days), when.Format(time.DateOnly), 2, 2, 0)
		other, _ := u01GetOverview(t, h, h.EnvID, "")
		u01AssertDay(t, "only releases from the requested environment", u01DayIndex(other.Days), when.Format(time.DateOnly), 1, 0, 1)
	})

	t.Run("ZonedDatesAndFourteenDayBounds", func(t *testing.T) {
		env := u01CreateEnv(t, h, "u01-dates")
		const zone = "Asia/Shanghai"
		local := u01DBTodayDate(t, h.DB, zone)
		start := local.AddDate(0, 0, -13)
		u01SeedExecRun(t, h.DB, env, "before-start", execution.KindOpsJob, "", "failed", start.Add(-time.Microsecond))
		u01SeedExecRun(t, h.DB, env, "exact-start", execution.KindOpsJob, "", "failed", start)
		u01SeedExecRun(t, h.DB, env, "next-day", execution.KindOpsJob, "", "failed", local.AddDate(0, 0, 1))
		u01SeedExecRun(t, h.DB, env, "stack-ok", execution.KindTemplate, "", "succeeded", start.UTC())
		u01SeedExecRun(t, h.DB, env, "stack-failed", execution.KindTemplate, "", "failed", start)
		u01SeedExecRun(t, h.DB, env, "stack-manual", execution.KindTemplate, "", "manual_intervention", start)
		u01Exec(t, h.DB, `INSERT INTO ops_jobs(environment_id,id,name,kind,status,parameters,requester,fingerprint,started_at,deadline)
 VALUES($1,'ops-utc','clock','runscript','success','{}','initial-admin','utc',$2,$2)`, env, start.UTC())
		ov, _ := u01GetOverview(t, h, env, "days=14&timezone="+zone)
		u01AssertDay(t, "14d exact start", u01DayIndex(ov.Days), start.Format(time.DateOnly), 5, 2, 2)
		if total, done, failed := u01SumDays(ov.Days); total != 5 || done != 2 || failed != 2 {
			t.Errorf("14d window got %d/%d/%d", total, done, failed)
		}
	})

	t.Run("SourceFailureIsNotAnEmptyTrend", func(t *testing.T) {
		env := u01CreateEnv(t, h, "u01-read-error")
		// Hide a required column in this disposable environment only.
		u01Exec(t, h.DB, `ALTER TABLE ops_jobs RENAME COLUMN started_at TO unavailable`)
		resp := h.DoRaw(http.MethodGet, "/api/v1/environments/"+env+"/overview", nil, nil)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusInternalServerError {
			t.Fatalf("source missing: got %d, want 500", resp.StatusCode)
		}
	})

	t.Run("MissingControlSource", func(t *testing.T) {
		env := u01CreateEnv(t, h, "u01-control-failure")
		u01Exec(t, h.DB, `ALTER TABLE observe_check_runs RENAME COLUMN trigger_type TO unavailable`)
		defer u01Exec(t, h.DB, `ALTER TABLE observe_check_runs RENAME COLUMN unavailable TO trigger_type`)
		resp := h.DoRaw(http.MethodGet, "/api/v1/environments/"+env+"/overview", nil, nil)
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusInternalServerError {
			t.Fatalf("unreadable checks returned %d, want 500", resp.StatusCode)
		}
	})
}
