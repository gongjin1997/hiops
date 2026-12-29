package observe_test

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"testing"
	"time"

	"hiops/internal/execution"
	"hiops/internal/observe"
	"hiops/internal/testkit/sampleproduct"
)

func TestIncidentJobSourceAndRecoveryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env, db := u01CreateEnv(t, h, "incident-jobs")
	path := "/api/v1/environments/" + env + "/incidents"
	if _, err := db.Exec(`INSERT INTO ops_jobs(id,name,kind,status,parameters,requester,fingerprint,deadline,finished_at)
 VALUES('standalone','巡检前置','runscript','fail','{}','initial-admin','monitor',now(),now())`); err != nil {
		t.Fatal(err)
	}
	u01SeedKernelOpsSubJob(t, db, "internal-child", "kernel", "fail", time.Now())
	type incident struct {
		ID                             int64
		Revision                       int
		State, Handler, SourceID, Kind string
	}
	load := func(n int) incident {
		var list []incident
		h.API("GET", path, nil, 200, &list)
		if len(list) != n || list[0].SourceID != "standalone" || list[0].Kind != "job" {
			t.Fatalf("wanted one alert per standalone episode, got %d", len(list))
		}
		return list[0]
	}
	first := load(1)
	// A missing environment storage registration is not evidence of recovery.
	partial := h.Server.ObserveService()
	partial.Trends.InEnvironment = func(context.Context, *sql.Tx, string, func() error) error { return sql.ErrNoRows }
	if err := partial.SyncIncidents(t.Context(), env); err != nil {
		t.Fatal(err)
	}

	if first.State != "open" || first.Handler != "" || load(1).ID != first.ID {
		t.Fatal("duplicate or invalid initial state")
	}
	uri := fmt.Sprintf("%s/%d", path, first.ID)
	h.API("POST", uri+"/actions", map[string]any{"action": "ack", "revision": first.Revision, "reason": "开始排查"}, 200, nil)
	ack := load(1)
	if ack.Handler == "" || ack.State != "acknowledged" {
		t.Fatal("missing handler")
	}
	if _, err := db.Exec("UPDATE ops_jobs SET status='success' WHERE id='standalone'"); err != nil {
		t.Fatal(err)
	}
	recovered := load(1)
	if recovered.ID != first.ID || recovered.Handler != ack.Handler || recovered.State != "resolved" {
		t.Fatal("incorrect recovery")
	}
	var detail struct {
		History  []struct{ Action string }
		Incident incident
	}
	h.API("GET", uri, nil, 200, &detail)
	if len(detail.History) != 2 || detail.History[0].Action != "ack" || detail.History[1].Action != "resolve" || detail.Incident.Handler != ack.Handler {
		t.Fatal("missing history or operator")
	}
	if _, err := db.Exec("UPDATE ops_jobs SET status='fail' WHERE id='standalone'"); err != nil {
		t.Fatal(err)
	}
	if load(2).ID == first.ID {
		t.Fatal("new episode reused old id")
	}
}

func TestTelemetryPeriodTotalsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env, _ := u01CreateEnv(t, h, "metrics-scope")
	if _, err := h.DB.Exec(`INSERT INTO observe_api_minute_stats(environment_id,minute,route,calls,client_errors,server_errors,elapsed_us,max_us)
 VALUES($1,date_trunc('hour',now())-interval '2 hours','GET /api/v1/environments/{environment}/checks',4,1,1,60000,40000),
 ($1,date_trunc('hour',now())-interval '119 minutes','GET /api/v1/environments/{environment}/checks',2,0,1,6000,4000),
 ($1,now()-interval '7 hours','outside',5,0,0,0,0),
 ($1,now()+interval '1 hour','future',5,0,0,0,0),
 ('main',now(),'other',10,0,0,0,0)`, env); err != nil {
		t.Fatal(err)
	}
	type series struct {
		Calls, ClientErrors, ServerErrors int
		Errors                            *int
		AverageMs, MaxMs                  float64
	}
	var result struct {
		Routes, Timeline []series
		Hours            int
	}
	h.API("GET", "/api/v1/environments/"+env+"/telemetry?hours=6", nil, 200, &result)
	if result.Hours != 6 || len(result.Routes) != 1 || len(result.Timeline) != 1 {
		t.Fatalf("extraneous observations: routes %d hours %d", len(result.Routes), len(result.Timeline))
	}
	for _, v := range []series{result.Routes[0], result.Timeline[0]} {
		if v.Calls != 6 || v.ClientErrors != 1 || v.ServerErrors != 2 || v.AverageMs != 11 || v.MaxMs != 40 {
			t.Fatalf("inconsistent aggregates %+v", v)
		}
	}
	if result.Timeline[0].Errors != nil || result.Routes[0].Errors != nil {
		t.Fatal("服务端错误只由 serverErrors 表示")
	}
}

func TestNodeOnlineSamplePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env, _ := u01CreateEnv(t, h, "node-trend")
	ctx := t.Context()
	if _, err := h.DB.Exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen,disabled_at,retired_at)
 SELECT k,$1,k,'127.0.0.1','fixture-'||k,CASE WHEN k!='pending' THEN now() END,
 CASE WHEN k='disabled' THEN now() END,CASE WHEN k='retired' THEN now() END
 FROM unnest(ARRAY['active','disabled','pending','retired']) k`, env); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.Exec("INSERT INTO observe_node_minute_stats VALUES($1,now()-interval '9 days',1,1)", env); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := h.Server.ObserveService().SweepIncidents(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := h.DB.QueryRow(`SELECT count(*) FROM observe_node_minute_stats WHERE environment_id=$1 AND
 (online<>1 OR nodes<>3 OR minute<now()-interval '2 minutes')`, env).Scan(&n); err != nil || n != 0 {
		t.Fatalf("sample mismatch %d %v", n, err)
	}
	if _, err := h.DB.Exec("INSERT INTO observe_node_minute_stats VALUES($1,now()-interval '3 hours',0,0)", env); err != nil {
		t.Fatal(err)
	}
	var out struct {
		NodeTimeline []struct {
			OnlineRate float64
			Samples    int
		}
	}
	h.API("GET", "/api/v1/environments/"+env+"/telemetry?hours=6", nil, 200, &out)
	if len(out.NodeTimeline) == 0 {
		t.Fatal("missing online samples")
	}
	for _, item := range out.NodeTimeline {
		if item.OnlineRate != 33.33 || item.Samples < 1 {
			t.Fatalf("incorrect sample %+v", item)
		}
	}
}

func TestJobDayBreakdownPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env, db := u01CreateEnv(t, h, "metrics-jobs")
	const zone = "Asia/Shanghai"
	midnight := u01DBTodayDate(t, h.DB, zone).AddDate(0, 0, -1)
	u01SeedExecRun(t, h.DB, env, "job-ok", execution.KindOpsJob, "", execution.StatusSucceeded, midnight)
	u01SeedExecRun(t, h.DB, env, "job-before", execution.KindOpsJob, "", execution.StatusFailed, midnight.Add(-time.Second))
	u01SeedRelease(t, h.DB, env, "release-not-job", "failed", "", midnight)
	u01SeedKernelOpsSubJob(t, db, "child", "job-ok", "fail", midnight)
	u01Exec(t, h.DB, `INSERT INTO observe_check_runs(id,environment_id,trigger_type,status,started_by,summary,started_at,finished_at)
 VALUES('independent',$1,'manual','failed','initial-admin','fixture',$2,$2)`, env, midnight)
	var result struct {
		Days []struct {
			Day                                               string
			Total, Done, Failed, JobTotal, JobDone, JobFailed int
		}
	}
	h.API("GET", "/api/v1/environments/"+env+"/overview?days=14&timezone=Asia%2FShanghai", nil, 200, &result)
	var matches int
	for _, d := range result.Days {
		switch d.Day {
		case midnight.Format(time.DateOnly):
			matches++
			if d.Total != 3 || d.Done != 1 || d.Failed != 2 || d.JobTotal != 2 || d.JobDone != 1 || d.JobFailed != 1 {
				t.Errorf("mixed sources %+v", d)
			}
		case midnight.AddDate(0, 0, -1).Format(time.DateOnly):
			matches++
			if d.JobTotal != 1 || d.JobFailed != 1 || d.JobDone != 0 {
				t.Errorf("previous day %+v", d)
			}
		}
	}
	if matches != 2 {
		t.Fatal("missing calendar days")
	}
}

// A drill-down is scoped before the most-recent-300 limit. Acknowledged
// incidents still count as active, unlike a closed check awaiting recovery.
func TestMonitorActiveAndCheckDrillDownPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env, _ := u01CreateEnv(t, h, "monitor-active")
	path := "/api/v1/environments/" + env
	u01Exec(t, h.DB, `INSERT INTO observe_checks(id,environment_id,scope_type,name,check_type,executor,alert_after_failures,consecutive_failures)
 SELECT id,$1,'periodic','相同名称','http','platform',2,2
 FROM unnest(ARRAY['case-1','case-11','case-closed']) id`, env)
	first := seedSyntheticIncident(t, h.DB, env, "service_check", "case-1", "相同名称", "acknowledged", false)
	second := seedSyntheticIncident(t, h.DB, env, "service_check", "case-11", "相同名称", "open", false)
	seedSyntheticIncident(t, h.DB, env, "service_check", "case-closed", "相同名称", "closed", false)
	seedSyntheticIncident(t, h.DB, env, "node", "case-1", "相同名称", "resolved", true)
	seedSyntheticIncident(t, h.DB, "main", "service_check", "case-1", "其他环境", "resolved", true)
	u01Exec(t, h.DB, `INSERT INTO observe_incidents(environment_id,kind,source_id,name,state,source_resolved_at)
 SELECT $1,'service_check','previous-'||n,'相同名称','resolved',now() FROM generate_series(1,301) n`, env)
	type incident struct {
		ID                    int64
		State, SourceID, Kind string
	}
	get := func(query string) []incident {
		t.Helper()
		var rows []incident
		h.API("GET", path+"/incidents"+query, nil, 200, &rows)
		return rows
	}
	for _, invalid := range []string{"state=unknown", "state=open&state=active", "checkId=a&checkId=b", "checkId=%00", "kind=host", "kind=node&kind=api"} {
		h.API("GET", path+"/incidents?"+invalid, nil, 400, nil)
	}
	if got := get(""); len(got) != 300 || got[0].State != "resolved" {
		t.Fatal("default history changed")
	}
	var counts struct{ OpenIncidentsCount int }
	h.API("GET", path+"/metrics/business", nil, 200, &counts)
	if got := get("?state=active"); counts.OpenIncidentsCount != 2 || len(got) != 2 || got[0].ID != second || got[1].ID != first {
		t.Errorf("active card %d, list %d", counts.OpenIncidentsCount, len(got))
	}
	if got := get("?checkId=case-1"); len(got) != 1 || got[0].ID != first {
		t.Errorf("wrong check scope, got %d", len(got))
	}
	if got := get("?state=active&checkId=case-closed"); len(got) != 0 {
		t.Errorf("closed incident returned, got %d", len(got))
	}
	if got := get("?kind=service_check&state=open"); len(got) != 1 || got[0].Kind != "service_check" {
		t.Errorf("wrong source scope, got %d", len(got))
	}
	if got := get("?kind=node"); len(got) != 1 || got[0].Kind != "node" {
		t.Errorf("older node incident displaced by other sources, got %d", len(got))
	}
	// 主机健康状态靠它判断：恢复了的再多，也不能把没恢复的挤掉；人工关闭的也还没有恢复。
	if got := get("?state=unresolved"); len(got) != 3 || slices.ContainsFunc(got, func(v incident) bool { return v.State == "resolved" }) {
		t.Errorf("unresolved incidents = %+v", got)
	}
	u01Exec(t, h.DB, `UPDATE observe_checks SET consecutive_failures=0 WHERE environment_id=$1 AND id='case-1'`, env)
	if got := get("?state=active"); len(got) != 1 || got[0].ID != second {
		t.Error("recovered incident remained active")
	}
	if got := get("?state=resolved&checkId=case-1"); len(got) != 1 || got[0].ID != first || got[0].State != "resolved" {
		t.Error("recovery missing from history")
	}
}

func TestMonitorRefreshKeepsLastCheckOccurrencePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env, _ := u01CreateEnv(t, h, "monitor-last-failure")
	u01Exec(t, h.DB, `INSERT INTO observe_checks(id,environment_id,scope_type,name,check_type,executor,alert_after_failures,consecutive_failures,last_verdict,last_run_at)
 VALUES ('local-health',$1,'periodic','回环','http','platform',2,2,'failed',now()-interval '1 minute')`, env)
	u01Exec(t, h.DB, `INSERT INTO observe_incidents(environment_id,kind,source_id,name,state,first_seen,last_seen)
 SELECT environment_id,'service_check',id,name,'acknowledged',last_run_at,last_run_at FROM observe_checks WHERE environment_id=$1`, env)
	path := "/api/v1/environments/" + env + "/incidents"
	var rows []struct {
		ID                  int64
		FirstSeen, LastSeen time.Time
	}
	h.API("GET", path, nil, 200, &rows)
	if len(rows) != 1 {
		t.Fatal("expected one failing check")
	}
	if !rows[0].FirstSeen.Equal(rows[0].LastSeen) {
		t.Error("listing changed last occurrence without a new result")
	}
	before := rows[0]
	h.API("GET", path+"?state=active", nil, 200, &rows)
	if len(rows) != 1 || rows[0].ID != before.ID || !rows[0].LastSeen.Equal(before.LastSeen) {
		t.Error("refresh changed last occurrence")
	}
}

func TestMonitorCheckWindowPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	path := "/api/v1/environments/" + h.EnvID
	if _, err := h.DB.Exec(`INSERT INTO observe_check_minute_stats
 (environment_id,minute,check_id,check_name,runs,passed,failed,total_duration_ms,max_duration_ms)
 VALUES ($1,date_trunc('minute',now()),'a','核心服务',2,1,1,35,25),
 ($1,date_trunc('minute',now())-interval '5 hours','a','核心服务',1,1,0,10,10),
 ($1,date_trunc('minute',now())-interval '6 hours','a','核心服务',11,0,11,11,11),
 ($1,date_trunc('minute',now())+interval '1 hour','a','核心服务',10,0,10,10,10),
 ($1,now(),'b','其他服务',1,0,1,500,500)`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	var metrics observe.CheckMetricsReport
	h.API("GET", path+"/check-metrics?hours=6&checkId=a", nil, 200, &metrics)
	if metrics.Hours != 6 || len(metrics.Checks) != 1 || len(metrics.Timeline) != 2 {
		t.Fatalf("统计窗口包含其他检查、窗口左端或未来样本 %+v", metrics)
	}
	a := metrics.Checks[0]
	if a.CheckID != "a" || a.Runs != 3 || a.Passed != 2 || a.Failed != 1 || a.PassRate != 66.67 || a.AverageMs != 15 || a.MaxDurationMs != 25 ||
		metrics.Timeline[0].Runs != 1 || metrics.Timeline[1].Runs != 2 {
		t.Fatalf("汇总和时间线不一致 %+v", metrics)
	}
}

func TestMonitorReadFiltersPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	path := "/api/v1/environments/" + h.EnvID
	for _, suffix := range []string{
		"/check-runs?limit=%zz", "/check-runs?checkId=%zz&limit=10", "/check-runs?limit=201", "/check-runs?limit=bad", "/check-runs?limit=0", "/check-runs?limit=2&limit=1",
		"/check-runs?pageSize=30", "/check-runs?checkId=a&checkId=b", "/check-runs?triggerType=other", "/check-runs?triggerType=delivery_start", "/check-runs?triggerType=delivery_test", "/check-runs?triggerRef=%FF",
		"/checks?scopeId=a&scopeId=b", "/checks?stage=%00", "/checks?scopeType=other",
		"/telemetry?hours=7&hours=8", "/telemetry?hours=0", "/telemetry?hours=169", "/telemetry?period=1",
		"/check-metrics?hours=2&hours=3", "/check-metrics?checkId=a&checkId=b", "/check-metrics?checkId=%00", "/check-metrics?hours=bad",
		"/incidents?checkId=%FF", "/incidents?page=2",
		"/overview?days=14&days=7", "/overview?timezone=UTC&timezone=Asia%2FShanghai", "/overview?day=14", "/overview?timezone=%FF",
	} {
		h.API("GET", path+suffix, nil, 400, nil)
	}
	for _, suffix := range []string{
		"/checks?scopeType=periodic", "/check-runs?triggerType=manual&limit=200", "/check-runs?triggerType=stack&triggerRef=abc&limit=1", "/telemetry?hours=168", "/check-metrics?hours=1",
	} {
		h.API("GET", path+suffix, nil, 200, nil)
	}
}
