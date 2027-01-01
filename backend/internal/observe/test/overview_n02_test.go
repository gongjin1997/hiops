package observe_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/deploy/flow"
	"hiops/internal/execution"
	"hiops/internal/ops/executions"
	"hiops/internal/testkit/sampleproduct"
)

func n02List(t *testing.T, h *sampleproduct.ClusterHarness, env, query string) executions.ExecutionRecordPage {
	t.Helper()
	res := h.DoRaw(http.MethodGet, "/api/v1/environments/"+env+"/executions?"+query, nil, nil)
	defer res.Body.Close()
	var p executions.ExecutionRecordPage
	if res.StatusCode != 200 {
		t.Fatalf("list %s returned %d", query, res.StatusCode)
	}
	if err := json.NewDecoder(res.Body).Decode(&p); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range p.CountsByType {
		n += c
	}
	if n != p.Total || len(p.CountsByType) != 5 || p.Items == nil {
		t.Fatalf("bad counts or items for %s: %d %+v", query, p.Total, p.CountsByType)
	}
	return p
}

func n02IDs(t *testing.T, p executions.ExecutionRecordPage, want ...string) {
	t.Helper()
	got := make([]string, 0, len(p.Items))
	for _, row := range p.Items {
		got = append(got, row.ID)
	}
	slices.Sort(got)
	want = slices.Sorted(slices.Values(want))
	if !slices.Equal(got, want) || p.Total != len(want) {
		t.Errorf("got %d %v want %v", p.Total, got, want)
	}
}

func n02Window(t *testing.T, h *sampleproduct.ClusterHarness, env string, days int, total, failed int64) string {
	t.Helper()
	ov, _ := u01GetOverview(t, h, env, fmt.Sprintf("days=%d&timezone=UTC", days))
	if len(ov.Days) != days || ov.Timezone != "UTC" {
		t.Fatal("unexpected overview window")
	}
	if n, _, f := u01SumDays(ov.Days); n != total || f != failed {
		t.Fatalf("overview got %d/%d want %d/%d", n, f, total, failed)
	}
	return "from=" + ov.Days[0].Day + "&to=" + ov.Days[days-1].Day + "&timezone=UTC"
}

func TestN02IndependentExecutionListPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	today := u01DBTodayDate(t, h.DB, "UTC")
	at := today.AddDate(0, 0, -1).Add(10 * time.Hour)

	t.Run("EqualTotalsDifferentIdentities", func(t *testing.T) {
		env := u01CreateEnv(t, h, "n02-identity")
		u01SeedExecRun(t, h.DB, env, "template", execution.KindTemplate, "shared", "succeeded", at)
		u01SeedExecRun(t, h.DB, env, "sent", execution.KindOpsJob, "shared", "succeeded", at)
		u01SeedExecRun(t, h.DB, env, "failed", execution.KindOpsJob, "shared", "failed", at)
		u01SeedKernelOpsSubJob(t, h.DB, env, "sub-pass", "sent", "success", at)
		u01SeedKernelOpsSubJob(t, h.DB, env, "sub-fail", "failed", "fail", at)
		u01Exec(t, h.DB, `INSERT INTO observe_check_runs(id,environment_id,trigger_type,status,started_at,finished_at) VALUES
 ('manual',$1,'manual','failed',$2,$2),('periodic',$1,'periodic','timeout',$2,$2),
 ('stack-child',$1,'stack','failed',$2,$2)`, env, at)
		u01Exec(t, h.DB, `INSERT INTO observe_check_results(run_id,attempt,verdict) VALUES('manual',1,'failed'),('manual',2,'failed')`)
		u01SeedExecRun(t, h.DB, h.EnvID, "other", execution.KindOpsJob, "shared", "failed", at)
		query := n02Window(t, h, env, 7, 6, 4)
		page := n02List(t, h, env, query)
		n02IDs(t, page, "template", "sent", "failed", "manual", "periodic", "stack-child")
		n02IDs(t, n02List(t, h, env, query+"&status=failed"), "manual", "periodic", "stack-child", "failed")
		n02IDs(t, n02List(t, h, env, "type=ops_job&status=failed,succeeded"), "manual", "periodic", "stack-child", "failed", "sent")
		n02IDs(t, n02List(t, h, h.EnvID, query), "other")
		base := "/api/v1/environments/" + env
		for _, row := range page.Items {
			if row.ID == "manual" || row.ID == "periodic" || row.ID == "stack-child" {
				if row.Type != "ops_job" || row.TypeLabel != "服务检查" || row.DetailPath != base+"/check-runs/"+row.ID || row.Status != "failed" {
					t.Errorf("bad check reference: %+v", row)
				}
			}
			var detail struct{ ID string }
			h.API(http.MethodGet, row.DetailPath, nil, 200, &detail)
			if detail.ID != row.ID {
				t.Errorf("detail mismatch for %s", row.ID)
			}
		}
		// Removing a transport row from the list must not remove its direct detail.
		h.API(http.MethodGet, base+"/ops/jobs/sub-pass", nil, 200, nil)
		h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/check-runs/manual", nil, 404, nil)
	})

	t.Run("CrossWindowLinksAndFilters", func(t *testing.T) {
		env := u01CreateEnv(t, h, "n02-window")
		first := today.AddDate(0, 0, -13)
		u01SeedRelease(t, h.DB, env, "outside", "failed", "", first.Add(-time.Microsecond))
		u01SeedRelease(t, h.DB, env, "native", "failed", "", first)
		u01SeedExecRun(t, h.DB, env, "last", execution.KindOpsJob, "", "failed", today.AddDate(0, 0, 1).Add(-time.Microsecond))
		u01SeedExecRun(t, h.DB, env, "tomorrow", execution.KindOpsJob, "", "failed", today.AddDate(0, 0, 1))
		u01SeedExecRun(t, h.DB, env, "kernel-child", "service_check", "", "failed", at)
		u01Exec(t, h.DB, `UPDATE exec_runs SET parent_run_id='last' WHERE id='kernel-child'`)
		u01Exec(t, h.DB, `INSERT INTO observe_check_runs(id,environment_id,trigger_type,status,started_at) VALUES
 ('passed',$1,'manual','passed',$2),('stack',$1,'stack','failed',$2)`, env, at)
		u01SeedExecRun(t, h.DB, env, "manual-stack", execution.KindTemplate, "", "manual_intervention", at)
		query := n02Window(t, h, env, 14, 5, 3)
		n02IDs(t, n02List(t, h, env, query), "native", "last", "passed", "stack", "manual-stack")
		n02IDs(t, n02List(t, h, env, query+"&status=failed"), "native", "last", "stack")
		n02IDs(t, n02List(t, h, env, query+"&status=succeeded"), "passed")
		n02IDs(t, n02List(t, h, env, query+"&type=deploy_stack&status=manual_intervention"), "manual-stack")
		n02IDs(t, n02List(t, h, env, query+"&object=u01-app&q=initial-admin"), "native")
		n02IDs(t, n02List(t, h, env, n02Window(t, h, env, 7, 4, 2)+"&type=release"))
		n02IDs(t, n02List(t, h, env, "from="+today.Format(time.DateOnly)+"&to="+today.Format(time.DateOnly)+"&timezone=UTC"), "last")
		n02IDs(t, n02List(t, h, env, "to="+url.QueryEscape(first.Format(time.RFC3339))), "outside", "native")
		// 时间戳按精确边界包含，数据库精度以内的前后 1ns 也要区分。
		instant := func(at time.Time) string { return url.QueryEscape(at.Format(time.RFC3339Nano)) }
		n02IDs(t, n02List(t, h, env, "from="+instant(first)+"&to="+instant(first)), "native")
		n02IDs(t, n02List(t, h, env, "from="+instant(first.Add(time.Nanosecond))+"&to="+instant(at.Add(-time.Nanosecond))))
		for _, q := range []string{"type=unknown", "type=,", "status=bad", "status=failed,", "offset=-1", "limit=201", "from=bad", "to=bad",
			"from=2026-01-02&to=2026-01-01", "timezone=%20", "from=2026-01-01+12:00:00"} {
			h.API("GET", "/api/v1/environments/"+env+"/executions?"+q, nil, 400, nil)
		}
	})

	t.Run("WorkflowDetailAndCrossTypeChildren", func(t *testing.T) {
		env := u01CreateEnv(t, h, "n02-flow")
		u01Exec(t, h.DB, `INSERT INTO flow_templates(environment_id,id,name,revision) VALUES($1,'tpl','sample',1)`, env)
		u01Exec(t, h.DB, `INSERT INTO flow_versions(environment_id,template,revision,spec) VALUES($1,'tpl',1,'{"name":"sample","steps":[{"key":"step","kind":"deploy","release":{"name":"子发布","application":"u01-app","artifactId":"art-sub-release","configVersionId":"cfg-sub-release","nodeIds":["n1"]}}]}')`, env)
		u01Exec(t, h.DB, `INSERT INTO flow_runs(environment_id,id,template,revision,owner_id,state,intent_key,fingerprint,created_at)
 VALUES($1,'wf','tpl',1,'initial-admin','failed','wf','a',$2)`, env, at)
		u01SeedRelease(t, h.DB, env, "sub-release", "failed", "wf", at)
		u01Exec(t, h.DB, `INSERT INTO flow_steps(environment_id,run_id,key,kind,state,release_id)
 VALUES($1,'wf','step','deploy','failed','sub-release')`, env)
		n02IDs(t, n02List(t, h, env, "type=release&status=failed"))
		p := n02List(t, h, env, "type=workflow_run&object=tpl")
		n02IDs(t, p, "wf")
		if len(p.Items) != 1 {
			return
		}
		if !strings.HasSuffix(p.Items[0].DetailPath, "/workflows/runs/wf") {
			t.Errorf("wrong workflow path %q", p.Items[0].DetailPath)
		}
		var detail flow.WorkflowRunDetail
		h.API("GET", p.Items[0].DetailPath, nil, 200, &detail)
		run := detail.Run
		if run.ID != "wf" || run.Spec.Name != "sample" || run.Revision != 1 || run.Owner == "" || run.State != "failed" ||
			len(run.Spec.Steps) != 1 || run.Spec.Steps[0].Key != "step" || len(detail.Steps) != 1 {
			t.Fatalf("workflow revision mismatch: %+v", run)
		}
		step := detail.Steps[0]
		if step.Key != "step" || step.State != "failed" || step.ReleaseID == nil || *step.ReleaseID != "sub-release" {
			t.Errorf("missing workflow child: %+v", step)
		}
	})

	t.Run("UncappedStablePages", func(t *testing.T) {
		env := u01CreateEnv(t, h, "n02-paging")
		u01Exec(t, h.DB, `INSERT INTO exec_runs(id,environment_id,kind,status,created_at,started_at)
 SELECT 'run-'||lpad(n::text,4,'0'),$1,'ops_job','failed',$2::timestamptz-interval '30 days',$2 FROM generate_series(1,503)n`, env, at)
		u01Exec(t, h.DB, `INSERT INTO ops_jobs(environment_id,id,name,kind,status,parameters,requester,fingerprint,started_at,deadline)
SELECT $1, 'job-'||lpad(n::text,4,'0'),'bulk','runscript','fail','{}','initial-admin','job-'||n,$2,$2 FROM generate_series(1,501)n`, env, at)
		q := n02Window(t, h, env, 7, 1004, 1004) + "&status=failed"
		for offset := 0; offset <= 1200; offset += 200 {
			p := n02List(t, h, env, q+fmt.Sprintf("&offset=%d&limit=200", offset))
			if p.Total != 1004 || p.CountsByType["ops_job"] != 1004 || p.Offset != offset || p.Limit != 200 || len(p.Items) != max(0, min(200, 1004-offset)) {
				t.Fatalf("offset %d got total %d page length %d", offset, p.Total, len(p.Items))
			}
			for i, row := range p.Items {
				n := offset + i
				want := fmt.Sprintf("run-%04d", 503-n)
				if n >= 503 {
					want = fmt.Sprintf("job-%04d", 1004-n)
				}
				if row.ID != want {
					t.Fatalf("at %d got %s want %s", n, row.ID, want)
				}
			}
		}
	})

	t.Run("SelectedSources", func(t *testing.T) {
		env := u01CreateEnv(t, h, "n02-selected")
		u01SeedExecRun(t, h.DB, env, "verify", execution.KindDeliveryVerify, "project", "failed", at)
		u01SeedExecRun(t, h.DB, env, "plan", execution.KindDeliveryPlan, "project", "succeeded", at)
		u01SeedExecRun(t, h.DB, env, "container", execution.KindTemplate, "", "succeeded", at)
		u01SeedExecRun(t, h.DB, env, "custom", execution.KindOpsJob, "", "failed", at)
		u01SeedRelease(t, h.DB, env, "manual-rel", "failed", "", at)
		n02IDs(t, n02List(t, h, env, "type=delivery_plan"), "plan", "verify")
		n02IDs(t, n02List(t, h, env, "type=ops_job,release"), "custom", "manual-rel")
		n02IDs(t, n02List(t, h, env, "type=deploy_stack,delivery_plan&status=succeeded"), "container", "plan")
		// 模糊匹配按字面量处理 % 和 _，计数与返回的分页应用同一组条件。
		u01Exec(t, h.DB, `UPDATE exec_runs SET name='账单 Beta_5%' WHERE id='verify' AND environment_id=$1`, env)
		u01Exec(t, h.DB, `UPDATE exec_runs SET name='账单 Beta-50' WHERE id='plan' AND environment_id=$1`, env)
		n02IDs(t, n02List(t, h, env, "q="+url.QueryEscape("bETA_5%")), "verify")
		p := n02List(t, h, env, "type=delivery_plan&object="+url.QueryEscape("账单")+"&limit=1&offset=1")
		if p.Total != 2 || p.CountsByType["delivery_plan"] != 2 || len(p.Items) != 1 || p.Items[0].ID != "plan" {
			t.Fatalf("筛选后翻页不一致 %+v", p)
		}
	})

	t.Run("SourceReadErrors", func(t *testing.T) {
		env := u01CreateEnv(t, h, "n02-errors")
		path := "/api/v1/environments/" + env + "/executions?status=failed"
		u01Exec(t, h.DB, `ALTER TABLE observe_check_runs RENAME COLUMN trigger_type TO unavailable`)
		res := h.DoRaw("GET", path, nil, nil)
		res.Body.Close()
		filtered := h.DoRaw("GET", path+"&type=release", nil, nil)
		filtered.Body.Close()
		u01Exec(t, h.DB, `ALTER TABLE observe_check_runs RENAME COLUMN unavailable TO trigger_type`)
		if filtered.StatusCode != 200 {
			t.Errorf("发布查询不应读取服务检查，实际 HTTP %d", filtered.StatusCode)
		}
		if res.StatusCode != 500 {
			t.Errorf("check read error got HTTP %d", res.StatusCode)
		}
		u01Exec(t, h.DB, `ALTER TABLE exec_runs RENAME COLUMN parent_run_id TO unavailable`)
		res = h.DoRaw("GET", path, nil, nil)
		res.Body.Close()
		filtered = h.DoRaw("GET", path+"&type=release,workflow_run", nil, nil)
		filtered.Body.Close()
		u01Exec(t, h.DB, `ALTER TABLE exec_runs RENAME COLUMN unavailable TO parent_run_id`)
		if filtered.StatusCode != 200 {
			t.Errorf("发布与编排不应读取内核表，实际 HTTP %d", filtered.StatusCode)
		}
		if res.StatusCode != 500 {
			t.Errorf("kernel read error got HTTP %d", res.StatusCode)
		}
		u01Exec(t, h.DB, `ALTER TABLE ops_jobs RENAME COLUMN started_at TO unavailable`)
		defer u01Exec(t, h.DB, `ALTER TABLE ops_jobs RENAME COLUMN unavailable TO started_at`)
		res = h.DoRaw("GET", path, nil, nil)
		res.Body.Close()
		if res.StatusCode != 500 {
			t.Errorf("job read error got HTTP %d", res.StatusCode)
		}
	})

	t.Run("HistoricDetailsAndIDCollisions", func(t *testing.T) {
		env := u01CreateEnv(t, h, "n02-history")
		u01Exec(t, h.DB, `INSERT INTO ops_jobs(environment_id,id,name,kind,status,parameters,requester,fingerprint,started_at,deadline) VALUES
 ($1,'older','older','runscript','success','{}','initial-admin','older',$2::timestamptz-interval '30 days',$2),
 ($1,'shared','shared','runscript','fail','{}','initial-admin','shared',$2,$2)`, env, at)
		u01Exec(t, h.DB, `INSERT INTO observe_check_runs(id,environment_id,trigger_type,status,started_at)
 VALUES('shared',$1,'manual','passed',$2)`, env, at)
		u01SeedExecRun(t, h.DB, env, "shared", execution.KindOpsJob, "", "succeeded", at)
		n02IDs(t, n02List(t, h, env, ""), "older", "shared", "shared", "shared")
		query := n02Window(t, h, env, 7, 3, 1)
		n02IDs(t, n02List(t, h, env, query+"&status=failed"), "shared")
		base := "/api/v1/environments/" + env
		for offset, suffix := range []string{"/executions/shared", "/ops/jobs/shared", "/check-runs/shared"} {
			p := n02List(t, h, env, query+fmt.Sprintf("&offset=%d&limit=1", offset))
			if p.Total != 3 || len(p.Items) != 1 || p.Items[0].DetailPath != base+suffix {
				t.Fatalf("unstable page %d: %+v", offset, p)
			}
			h.API("GET", base+suffix, nil, 200, nil)
		}
		var detail map[string]any
		h.API("GET", base+"/ops/jobs/older", nil, 200, &detail)
		if _, set := detail["endedAt"]; set || detail["name"] != "older" || detail["status"] != "succeeded" {
			t.Fatalf("unexpected job detail without finish time: %+v", detail)
		}
	})
}
