package observe_test

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/delivery/site"
	"hiops/internal/httpx"
	"hiops/internal/observe"
	"hiops/internal/store"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func p605NewSession(t *testing.T, srv *app.Server, userID string) *http.Cookie {
	t.Helper()
	tok := rand.Text()
	if _, err := srv.DB.Exec(`INSERT INTO iam_sessions(token_hash,user_id,expires_at) VALUES($1,$2,now()+interval '1 hour')`,
		store.TokenDigest(tok), userID); err != nil {
		t.Fatalf("insert session: %T", err)
	}
	return &http.Cookie{Name: httpx.SessionCookieName, Value: tok}
}

func p605DoGet(t *testing.T, handler http.Handler, path string, cookie *http.Cookie) (int, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func TestP605ScopedPrecheckAttentionAndFailedMetricsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := h.EnvID
	svc := &site.Service{DB: h.DB}
	route := "/api/v1/environments/" + env + attentionSuffix
	metricsRoute := "/api/v1/environments/" + env + "/metrics/business"

	readAttention := func() observe.OverviewAttention {
		t.Helper()
		resp, raw := doReq(t, h, http.MethodGet, route+"?limit=20", nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET attention status=%d want=200", resp.StatusCode)
		}
		var out observe.OverviewAttention
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatalf("decode attention: %T", err)
		}
		return out
	}
	readMetrics := func() observe.BusinessMetricsReport {
		t.Helper()
		resp, raw := doReq(t, h, http.MethodGet, metricsRoute, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET metrics status=%d want=200", resp.StatusCode)
		}
		var rep observe.BusinessMetricsReport
		if err := json.Unmarshal(raw, &rep); err != nil {
			t.Fatalf("decode metrics: %T", err)
		}
		return rep
	}

	// 1. Two in-flight projects on the same version deploying disjoint services A and B.
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_projects(id,env_id,name,product,scenario,status,current_step,target_version_id) VALUES
 ('p604-a',$1,'项目甲','shared-product','deploy','planned','precheck','shared-version'),
 ('p604-b',$1,'项目乙','shared-product','deploy','planned','precheck','shared-version')`, env)
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,env_id,service_name,target_key,action,to_version_id) VALUES
 ('item-a','p604-a',$1,'service-a','host-a','install','shared-version'),
 ('item-b','p604-b',$1,'service-b','host-b','install','shared-version')`, env)
	u01Exec(t, h.DB, `INSERT INTO delivery_precheck_runs(id,env_id,product,version_id,status,gate_satisfied,created_at,project_id,services) VALUES
 ('expired-a',$1,'shared-product','shared-version','passed',true,now()-interval '48 hours','p604-a','["service-a"]'),
 ('fresh-b',$1,'shared-product','shared-version','passed',true,now(),'p604-b','["service-b"]')`, env)

	for _, pair := range [][2]string{{"p604-a", "expired-a"}, {"p604-b", "fresh-b"}} {
		p, err := svc.GetLatestProjectPrecheck(t.Context(), env, "shared-version", pair[0])
		if err != nil || p.ID != pair[1] {
			t.Fatalf("site latest for %s got=%q want=%q err=%T", pair[0], p.ID, pair[1], err)
		}
	}

	out := readAttention()
	if out.CountsByType.PrecheckExpired != 1 || len(out.Items) != 1 {
		t.Fatalf("expected 1 expired scoped precheck, got count=%d items=%d", out.CountsByType.PrecheckExpired, len(out.Items))
	}
	if out.Items[0].PrecheckID != "expired-a" || out.Items[0].ProjectID != "p604-a" {
		t.Fatalf("scoped expired precheck mismatch: precheck=%q project=%q", out.Items[0].PrecheckID, out.Items[0].ProjectID)
	}

	// 2. A sealed (accepted) project on service-a must NOT block unique usable routing to p604-a.
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_projects(id,env_id,name,product,scenario,status,current_step,target_version_id)
 VALUES('p604-a-done',$1,'项目甲已验收','shared-product','deploy','accepted','accept','shared-version')`, env)
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,env_id,service_name,target_key,action,to_version_id)
 VALUES('item-a-done','p604-a-done',$1,'service-a','host-a','install','shared-version')`, env)
	out = readAttention()
	if out.CountsByType.PrecheckExpired != 1 || out.Items[0].ProjectID != "p604-a" {
		t.Fatalf("sealed sibling broke unique usable routing: count=%d project=%q", out.CountsByType.PrecheckExpired, out.Items[0].ProjectID)
	}

	// 3. A second active project on service-a creates ambiguity -> must NOT guess ProjectID.
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_projects(id,env_id,name,product,scenario,status,current_step,target_version_id)
 VALUES('p604-a2',$1,'项目甲二','shared-product','deploy','planned','precheck','shared-version')`, env)
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,env_id,service_name,target_key,action,to_version_id)
 VALUES('item-a2','p604-a2',$1,'service-a','host-a2','install','shared-version')`, env)
	out = readAttention()
	if out.CountsByType.PrecheckExpired != 1 || out.Items[0].PrecheckID != "expired-a" || out.Items[0].ProjectID != "" {
		t.Fatalf("ambiguous active projects must leave projectId empty: count=%d project=%q", out.CountsByType.PrecheckExpired, out.Items[0].ProjectID)
	}

	// 4. A newer superset precheck covering service-a replaces expired-a.
	u01Exec(t, h.DB, `INSERT INTO delivery_precheck_runs(id,env_id,product,version_id,status,gate_satisfied,created_at,project_id,services)
 VALUES('fresh-ab',$1,'shared-product','shared-version','passed',true,now()+interval '1 minute','','["service-a","service-b"]')`, env)
	out = readAttention()
	if out.CountsByType.PrecheckExpired != 0 || len(out.Items) != 0 {
		t.Fatalf("superset precheck must clear expired-a: count=%d items=%d", out.CountsByType.PrecheckExpired, len(out.Items))
	}

	// 5. Legacy whole-version expired precheck (services=[]) is NOT cleared by a narrower scoped run,
	//    and IS cleared by a newer whole-version run.
	u01Exec(t, h.DB, `INSERT INTO delivery_precheck_runs(id,env_id,product,version_id,status,gate_satisfied,created_at,project_id,services) VALUES
 ('whole-exp',$1,'whole-prod','whole-ver','passed',true,now()-interval '48 hours','','[]'),
 ('narrow-fresh',$1,'whole-prod','whole-ver','passed',true,now(),'','["only-one"]')`, env)
	out = readAttention()
	if out.CountsByType.PrecheckExpired != 1 || len(out.Items) != 1 || out.Items[0].PrecheckID != "whole-exp" {
		t.Fatalf("narrow scoped run must not shadow whole-version expired run: count=%d", out.CountsByType.PrecheckExpired)
	}
	u01Exec(t, h.DB, `INSERT INTO delivery_precheck_runs(id,env_id,product,version_id,status,gate_satisfied,created_at,project_id,services)
 VALUES('whole-fresh',$1,'whole-prod','whole-ver','passed',true,now()+interval '1 minute','','[]')`, env)
	out = readAttention()
	if out.CountsByType.PrecheckExpired != 0 {
		t.Fatalf("whole-version fresh run must clear whole-version expired run: count=%d", out.CountsByType.PrecheckExpired)
	}

	// 6. Scoped failed precheck on service-x is NOT shadowed by a disjoint passing run on service-y in /metrics/business.
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_projects(id,env_id,name,product,scenario,status,current_step,target_version_id) VALUES
 ('p-fail-x',$1,'项目X','fail-prod','deploy','planned','precheck','fail-ver'),
 ('p-pass-y',$1,'项目Y','fail-prod','deploy','planned','precheck','fail-ver')`, env)
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,env_id,service_name,target_key,action,to_version_id) VALUES
 ('item-fx','p-fail-x',$1,'svc-x','host-x','install','fail-ver'),
 ('item-py','p-pass-y',$1,'svc-y','host-y','install','fail-ver')`, env)
	u01Exec(t, h.DB, `INSERT INTO delivery_precheck_runs(id,env_id,product,version_id,status,gate_satisfied,failed_count,created_at,project_id,services) VALUES
 ('fail-x',$1,'fail-prod','fail-ver','failed',false,2,now()-interval '10 minutes','p-fail-x','["svc-x"]'),
 ('pass-y',$1,'fail-prod','fail-ver','passed',true,0,now(),'p-pass-y','["svc-y"]')`, env)
	rep := readMetrics()
	if rep.FailedPrecheckCount != 1 || len(rep.FailedPrechecks) != 1 ||
		rep.FailedPrechecks[0].ID != "fail-x" || rep.FailedPrechecks[0].ProjectID != "p-fail-x" {
		t.Fatalf("disjoint pass shadowed scoped failed precheck: count=%d items=%d", rep.FailedPrecheckCount, len(rep.FailedPrechecks))
	}
	u01Exec(t, h.DB, `INSERT INTO delivery_precheck_runs(id,env_id,product,version_id,status,gate_satisfied,failed_count,created_at,project_id,services)
 VALUES('pass-x',$1,'fail-prod','fail-ver','passed',true,0,now()+interval '1 minute','p-fail-x','["svc-x"]')`, env)
	rep = readMetrics()
	if rep.FailedPrecheckCount != 0 {
		t.Fatalf("covering pass did not clear scoped failed precheck: count=%d", rep.FailedPrecheckCount)
	}
}

func TestP605RetiredNodeExcludedFromOverviewAndIncidentsPostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres")
	}
	db := testkit.FreshDB(t, dsn)
	srv, err := app.New(t.Context(), db, app.Options{EnvironmentDSN: dsn, AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatalf("app.New failed: %T", err)
	}
	defer srv.Close()

	adminCookie := p605NewSession(t, srv, "initial-admin")
	handler := srv.Handler(nil)

	now := time.Now().UTC()
	stale := now.Add(-10 * time.Minute)
	if _, err := db.Exec(`INSERT INTO node_agents(id,project_id,name,address,environment,token_hash,last_seen,disabled_at,retired_at) VALUES
 ('n-online','main','node-online','192.0.2.1','staging','h1',$1,NULL,NULL),
 ('n-offline','main','node-offline','192.0.2.2','staging','h2',$2,NULL,NULL),
 ('n-ret-fresh','main','node-ret-fresh','192.0.2.3','staging','h3',$1,NULL,$1),
 ('n-ret-stale','main','node-ret-stale','192.0.2.4','staging','h4',$2,NULL,$2)`, now, stale); err != nil {
		t.Fatalf("seed node_agents failed: %T", err)
	}

	// 1. Overview must count only non-retired nodes: 1 online / 2 total.
	status, body := p605DoGet(t, handler, "/api/v1/environments/main/overview?days=7", adminCookie)
	if status != http.StatusOK {
		t.Fatalf("GET overview status=%d want=200", status)
	}
	var ov struct {
		Online int64 `json:"online"`
		Nodes  int64 `json:"nodes"`
	}
	if err := json.Unmarshal(body, &ov); err != nil {
		t.Fatalf("decode overview failed: %T", err)
	}
	if ov.Online != 1 || ov.Nodes != 2 {
		t.Fatalf("overview retired-node counts mismatch: online=%d nodes=%d want 1/2", ov.Online, ov.Nodes)
	}

	// 2. SyncIncidents via GET /incidents must alert ONLY on n-offline, NOT on n-ret-stale.
	status, body = p605DoGet(t, handler, "/api/v1/environments/main/incidents", adminCookie)
	if status != http.StatusOK {
		t.Fatalf("GET incidents status=%d want=200", status)
	}
	type incRow struct {
		Kind             string     `json:"kind"`
		SourceID         string     `json:"sourceId"`
		State            string     `json:"state"`
		SourceResolvedAt *time.Time `json:"sourceResolvedAt"`
	}
	var incs []incRow
	if err := json.Unmarshal(body, &incs); err != nil {
		t.Fatalf("decode incidents failed: %T", err)
	}
	openNodeSources := []string{}
	for _, x := range incs {
		if x.Kind == "node" && x.SourceResolvedAt == nil {
			openNodeSources = append(openNodeSources, x.SourceID)
		}
	}
	if !reflect.DeepEqual(openNodeSources, []string{"n-offline"}) {
		t.Fatalf("unexpected unresolved node incident sources count=%d", len(openNodeSources))
	}

	// 3. Retiring n-offline auto-resolves its incident and reduces active nodes to 1/1.
	if _, err := db.Exec(`UPDATE node_agents SET retired_at=now() WHERE id='n-offline'`); err != nil {
		t.Fatalf("retire node failed: %T", err)
	}
	status, body = p605DoGet(t, handler, "/api/v1/environments/main/incidents", adminCookie)
	if status != http.StatusOK {
		t.Fatalf("GET incidents after retire status=%d want=200", status)
	}
	incs = nil
	if err := json.Unmarshal(body, &incs); err != nil {
		t.Fatalf("decode incidents after retire failed: %T", err)
	}
	resolved := false
	for _, x := range incs {
		if x.Kind == "node" && x.SourceID == "n-offline" && x.State == "resolved" && x.SourceResolvedAt != nil {
			resolved = true
		}
		if x.Kind == "node" && x.SourceResolvedAt == nil {
			t.Fatalf("retired node still has unresolved incident")
		}
	}
	if !resolved {
		t.Fatalf("retired offline node incident was not auto-resolved")
	}

	status, body = p605DoGet(t, handler, "/api/v1/environments/main/overview?days=7", adminCookie)
	if status != http.StatusOK {
		t.Fatalf("GET overview after retire status=%d want=200", status)
	}
	if err := json.Unmarshal(body, &ov); err != nil {
		t.Fatalf("decode overview after retire failed: %T", err)
	}
	if ov.Online != 1 || ov.Nodes != 1 {
		t.Fatalf("overview after retire mismatch: online=%d nodes=%d want 1/1", ov.Online, ov.Nodes)
	}
}

func TestP605VersionDistributionMixedEmptyDeletedEnvAndPermsPostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres")
	}
	db := testkit.FreshDB(t, dsn)
	srv, err := app.New(t.Context(), db, app.Options{EnvironmentDSN: dsn, AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatalf("app.New failed: %T", err)
	}
	defer srv.Close()

	adminCookie := p605NewSession(t, srv, "initial-admin")
	handler := srv.Handler(nil)

	// Create two additional environments: one active empty, one soft-deleted.
	if _, err := db.Exec(`INSERT INTO env_environments(id,name,environment_class) VALUES
 ('env-empty','空环境','development'),
 ('env-deleted','已删除环境','staging')`); err != nil {
		t.Fatalf("seed environments failed: %T", err)
	}
	if _, err := db.Exec(`UPDATE env_environments SET deleted_at=now() WHERE id='env-deleted'`); err != nil {
		t.Fatalf("soft-delete environment failed: %T", err)
	}

	// Seed mixed versions on main, including a 0-replica container service:
	// - prod-a / api: 1.0.0 on 2 hosts, 2.0.0 on 1 host AND 1 container (3 replicas)
	// - prod-a / scaled-zero: 2.0.0 on 1 container (0 replicas -> must stay 0, not 1)
	// - prod-b / worker: 3.1.0 on 1 host
	if _, err := db.Exec(`INSERT INTO delivery_live_inventory(env_id,service_name,target_key,target_kind,product,version,running_replicas,source_status) VALUES
 ('main','api','h-1','host','prod-a','1.0.0',1,'verified'),
 ('main','api','h-2','host','prod-a','1.0.0',1,'verified'),
 ('main','api','h-3','host','prod-a','2.0.0',1,'verified'),
 ('main','api','c-1','container','prod-a','2.0.0',3,'verified'),
 ('main','scaled-zero','c-0','container','prod-a','2.0.0',0,'verified'),
 ('main','worker','h-4','host','prod-b','3.1.0',1,'verified'),
 ('env-deleted','ghost','h-del','host','prod-del','9.9.9',2,'verified')`); err != nil {
		t.Fatalf("seed delivery_live_inventory failed: %T", err)
	}

	// Seed orphaned queue/precheck/incident rows on env-deleted.
	if _, err := db.Exec(`INSERT INTO exec_runs(id,env_id,kind,name,status,actor,created_at,updated_at)
 VALUES('del-pend','env-deleted','ops_job','deleted-run','pending','initial-admin',now()-interval '1 minute',now())`); err != nil {
		t.Fatalf("seed deleted exec_run failed: %T", err)
	}
	if _, err := db.Exec(`INSERT INTO delivery_precheck_runs(id,env_id,product,version_id,status,gate_satisfied,failed_count,created_at)
 VALUES('del-pc','env-deleted','prod-del','v-del','failed',false,1,now())`); err != nil {
		t.Fatalf("seed deleted precheck failed: %T", err)
	}
	if _, err := db.Exec(`INSERT INTO observe_incidents(project_id,kind,source_id,name,state)
 VALUES('env-deleted','api','/deleted','deleted-alert','open')`); err != nil {
		t.Fatalf("seed deleted incident failed: %T", err)
	}

	// 1. Empty environment returns [] (not null) and its own envId.
	status, body := p605DoGet(t, handler, "/api/v1/environments/env-empty/metrics/business", adminCookie)
	if status != http.StatusOK {
		t.Fatalf("empty env metrics status=%d want=200", status)
	}
	var emptyRep observe.BusinessMetricsReport
	if err := json.Unmarshal(body, &emptyRep); err != nil {
		t.Fatalf("decode empty env metrics failed: %T", err)
	}
	if emptyRep.EnvID != "env-empty" || emptyRep.VersionDistribution == nil || len(emptyRep.VersionDistribution) != 0 {
		t.Fatalf("empty env versionDistribution mismatch: env=%q len=%d nil=%v", emptyRep.EnvID, len(emptyRep.VersionDistribution), emptyRep.VersionDistribution == nil)
	}

	// 2. Active environment returns deterministic mixed-version distribution and preserves 0 replicas for containers.
	status, body = p605DoGet(t, handler, "/api/v1/environments/main/metrics/business", adminCookie)
	if status != http.StatusOK {
		t.Fatalf("main env metrics status=%d want=200", status)
	}
	var mainRep observe.BusinessMetricsReport
	if err := json.Unmarshal(body, &mainRep); err != nil {
		t.Fatalf("decode main env metrics failed: %T", err)
	}
	wantDist := []observe.VersionDistributionItem{
		{EnvID: "main", Product: "prod-a", ServiceName: "api", Version: "1.0.0", TargetKind: "host", InstanceCount: 2, TotalReplicas: 2},
		{EnvID: "main", Product: "prod-a", ServiceName: "api", Version: "2.0.0", TargetKind: "container", InstanceCount: 1, TotalReplicas: 3},
		{EnvID: "main", Product: "prod-a", ServiceName: "api", Version: "2.0.0", TargetKind: "host", InstanceCount: 1, TotalReplicas: 1},
		{EnvID: "main", Product: "prod-a", ServiceName: "scaled-zero", Version: "2.0.0", TargetKind: "container", InstanceCount: 1, TotalReplicas: 0},
		{EnvID: "main", Product: "prod-b", ServiceName: "worker", Version: "3.1.0", TargetKind: "host", InstanceCount: 1, TotalReplicas: 1},
	}
	if mainRep.EnvID != "main" || !reflect.DeepEqual(mainRep.VersionDistribution, wantDist) {
		t.Fatalf("main env versionDistribution mismatch: count=%d", len(mainRep.VersionDistribution))
	}

	// 3. Platform-wide metrics exclude soft-deleted environment from distribution, queue, prechecks, and incidents.
	status, body = p605DoGet(t, handler, "/api/v1/system/metrics/business", adminCookie)
	if status != http.StatusOK {
		t.Fatalf("platform metrics status=%d want=200", status)
	}
	var sysRep observe.BusinessMetricsReport
	if err := json.Unmarshal(body, &sysRep); err != nil {
		t.Fatalf("decode platform metrics failed: %T", err)
	}
	if !reflect.DeepEqual(sysRep.VersionDistribution, wantDist) {
		t.Fatalf("platform versionDistribution leaked deleted env: count=%d", len(sysRep.VersionDistribution))
	}
	if sysRep.PendingExecutions != 0 || sysRep.FailedPrecheckCount != 0 || sysRep.OpenIncidentsCount != 0 {
		t.Fatalf("platform counters leaked deleted env: pending=%d prechecks=%d alerts=%d",
			sysRep.PendingExecutions, sysRep.FailedPrecheckCount, sysRep.OpenIncidentsCount)
	}
	for _, b := range sysRep.EnvironmentQueueBreakdown {
		if b.EnvID == "env-deleted" {
			t.Fatalf("platform queue breakdown leaked soft-deleted environment")
		}
	}

	// 4. Permission isolation & membership revocation.
	if _, err := db.Exec(`INSERT INTO iam_users(id,username,name,password_hash,is_admin,account_status,must_change_password)
 VALUES('u-reader','p605-reader','只读成员','unused',false,'active',false)`); err != nil {
		t.Fatalf("seed reader user failed: %T", err)
	}
	if _, err := db.Exec(`INSERT INTO iam_memberships(project_id,user_id,role,level) VALUES('main','u-reader','viewer','read')`); err != nil {
		t.Fatalf("seed membership failed: %T", err)
	}
	readerCookie := p605NewSession(t, srv, "u-reader")

	if st, _ := p605DoGet(t, handler, "/api/v1/environments/main/metrics/business", readerCookie); st != http.StatusOK {
		t.Fatalf("member env metrics status=%d want=200", st)
	}
	if st, _ := p605DoGet(t, handler, "/api/v1/environments/env-empty/metrics/business", readerCookie); st != http.StatusNotFound {
		t.Fatalf("non-member env metrics status=%d want=404", st)
	}
	if st, _ := p605DoGet(t, handler, "/api/v1/system/metrics/business", readerCookie); st != http.StatusForbidden {
		t.Fatalf("non-admin platform metrics status=%d want=403", st)
	}

	// Revoke membership and verify immediate 404.
	if _, err := db.Exec(`DELETE FROM iam_memberships WHERE project_id='main' AND user_id='u-reader'`); err != nil {
		t.Fatalf("revoke membership failed: %T", err)
	}
	if st, _ := p605DoGet(t, handler, "/api/v1/environments/main/metrics/business", readerCookie); st != http.StatusNotFound {
		t.Fatalf("revoked member env metrics status=%d want=404", st)
	}
}
