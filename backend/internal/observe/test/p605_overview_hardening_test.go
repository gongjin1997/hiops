package observe_test

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/workflow"
	"hiops/internal/execution"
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
	svc := site.NewService(site.Options{DB: h.DB})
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
	u01Exec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256)
 VALUES('shared-version','shared-product','1.0.0',repeat('f',64))`)
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,current_step,target_version_id) VALUES
 ('p604-a',$1,'项目甲','shared-product','deploy','planned','precheck','shared-version'),
 ('p604-b',$1,'项目乙','shared-product','deploy','planned','precheck','shared-version')`, env)
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,action,to_version_id) VALUES
 ('item-a','p604-a',$1,'service-a','host-a','install','shared-version'),
 ('item-b','p604-b',$1,'service-b','host-b','install','shared-version')`, env)
	u01Exec(t, h.DB, `INSERT INTO delivery_precheck_runs(id,environment_id,product,version_id,status,gate_satisfied,created_at,project_id,services) VALUES
 ('expired-a',$1,'shared-product','shared-version','passed',true,now()-interval '48 hours','p604-a','{"service-a"}'),
 ('fresh-b',$1,'shared-product','shared-version','passed',true,now(),'p604-b','{"service-b"}')`, env)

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
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,current_step,target_version_id)
 VALUES('p604-a-done',$1,'项目甲已验收','shared-product','deploy','accepted','accept','shared-version')`, env)
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,action,to_version_id)
 VALUES('item-a-done','p604-a-done',$1,'service-a','host-a','install','shared-version')`, env)
	out = readAttention()
	if out.CountsByType.PrecheckExpired != 1 || out.Items[0].ProjectID != "p604-a" {
		t.Fatalf("sealed sibling broke unique usable routing: count=%d project=%q", out.CountsByType.PrecheckExpired, out.Items[0].ProjectID)
	}

	// 3. A second active project on service-a creates ambiguity -> must NOT guess ProjectID.
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,current_step,target_version_id)
 VALUES('p604-a2',$1,'项目甲二','shared-product','deploy','planned','precheck','shared-version')`, env)
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,action,to_version_id)
 VALUES('item-a2','p604-a2',$1,'service-a','host-a2','install','shared-version')`, env)
	out = readAttention()
	if out.CountsByType.PrecheckExpired != 1 || out.Items[0].PrecheckID != "expired-a" || out.Items[0].ProjectID != "" {
		t.Fatalf("ambiguous active projects must leave projectId empty: count=%d project=%q", out.CountsByType.PrecheckExpired, out.Items[0].ProjectID)
	}

	// 列表按预检取同一批工程。已封存工程仅供查看，续页不能换预检编号。
	projects := "/api/v1/environments/" + env + "/delivery/projects?limit=2&precheckId="
	page := func(id, cursor string) workflow.DeliveryProjectPage {
		t.Helper()
		path := projects + id
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		resp, raw := doReq(t, h, http.MethodGet, path, nil)
		var result workflow.DeliveryProjectPage
		if resp.StatusCode != http.StatusOK || json.Unmarshal(raw, &result) != nil || result.Items == nil {
			t.Fatalf("projects for %s: status=%d", id, resp.StatusCode)
		}
		return result
	}
	first := page("expired-a", "")
	if len(first.Items) != 2 || first.NextCursor == "" {
		t.Fatal("expected a second page")
	}
	if resp, _ := doReq(t, h, http.MethodGet, projects+"fresh-b&cursor="+url.QueryEscape(first.NextCursor), nil); resp.StatusCode != 400 {
		t.Fatal("cursor accepted for another precheck")
	}
	next := page("expired-a", first.NextCursor)
	var projectsA []string
	for _, p := range append(first.Items, next.Items...) {
		projectsA = append(projectsA, p.ID)
	}
	slices.Sort(projectsA)
	if next.NextCursor != "" || !slices.Equal(projectsA, []string{"p604-a", "p604-a-done", "p604-a2"}) {
		t.Fatalf("wrong project scope: %v", projectsA)
	}
	if got := page("fresh-b", ""); len(got.Items) != 1 || got.Items[0].ID != "p604-b" {
		t.Fatal("unrelated service affected project scope")
	}

	// 4. A newer superset precheck covering service-a replaces expired-a.
	u01Exec(t, h.DB, `INSERT INTO delivery_precheck_runs(id,environment_id,product,version_id,status,gate_satisfied,created_at,project_id,services)
 VALUES('fresh-ab',$1,'shared-product','shared-version','passed',true,now()+interval '1 minute','','{"service-a","service-b"}')`, env)
	out = readAttention()
	if out.CountsByType.PrecheckExpired != 0 || len(out.Items) != 0 {
		t.Fatalf("superset precheck must clear expired-a: count=%d items=%d", out.CountsByType.PrecheckExpired, len(out.Items))
	}

	if len(page("expired-a", "").Items) != 0 || len(page("fresh-b", "").Items) != 0 {
		t.Fatal("superseded run still has destinations")
	}

	// 5. A whole-version expired precheck (services=[]) is NOT cleared by a narrower scoped run,
	//    and IS cleared by a newer whole-version run.
	u01Exec(t, h.DB, `INSERT INTO delivery_precheck_runs(id,environment_id,product,version_id,status,gate_satisfied,created_at,project_id,services) VALUES
 ('whole-exp',$1,'whole-prod','whole-ver','passed',true,now()-interval '48 hours','','{}'),
 ('narrow-fresh',$1,'whole-prod','whole-ver','passed',true,now(),'','{"only-one"}')`, env)
	out = readAttention()
	if out.CountsByType.PrecheckExpired != 1 || len(out.Items) != 1 || out.Items[0].PrecheckID != "whole-exp" {
		t.Fatalf("narrow scoped run must not shadow whole-version expired run: count=%d", out.CountsByType.PrecheckExpired)
	}
	u01Exec(t, h.DB, `INSERT INTO delivery_precheck_runs(id,environment_id,product,version_id,status,gate_satisfied,created_at,project_id,services)
 VALUES('whole-fresh',$1,'whole-prod','whole-ver','passed',true,now()+interval '1 minute','','{}')`, env)
	out = readAttention()
	if out.CountsByType.PrecheckExpired != 0 {
		t.Fatalf("whole-version fresh run must clear whole-version expired run: count=%d", out.CountsByType.PrecheckExpired)
	}

	// 6. Scoped failed precheck on service-x is NOT shadowed by a disjoint passing run on service-y in /metrics/business.
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,current_step,target_version_id) VALUES
 ('p-fail-x',$1,'项目X','fail-prod','deploy','planned','precheck','fail-ver'),
 ('p-pass-y',$1,'项目Y','fail-prod','deploy','planned','precheck','fail-ver')`, env)
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,action,to_version_id) VALUES
 ('item-fx','p-fail-x',$1,'svc-x','host-x','install','fail-ver'),
 ('item-py','p-pass-y',$1,'svc-y','host-y','install','fail-ver')`, env)
	u01Exec(t, h.DB, `INSERT INTO delivery_precheck_runs(id,environment_id,product,version_id,status,gate_satisfied,failed_count,created_at,project_id,services) VALUES
 ('fail-x',$1,'fail-prod','fail-ver','failed',false,2,now()-interval '10 minutes','p-fail-x','{"svc-x"}'),
 ('pass-y',$1,'fail-prod','fail-ver','passed',true,0,now(),'p-pass-y','{"svc-y"}')`, env)
	u01Exec(t, h.DB, `INSERT INTO delivery_product_versions(id,product,name,version,manifest_sha256) VALUES('fail-ver','fail-prod','费用报销','3.8.2','sha')`)
	rep := readMetrics()
	if rep.FailedPrecheckCount != 1 || len(rep.FailedPrechecks) != 1 ||
		rep.FailedPrechecks[0].ProductName != "费用报销" || rep.FailedPrechecks[0].Version != "3.8.2" ||
		rep.FailedPrechecks[0].ID != "fail-x" || rep.FailedPrechecks[0].ProjectID != "p-fail-x" {
		t.Fatalf("disjoint pass shadowed scoped failed precheck: count=%d items=%d", rep.FailedPrecheckCount, len(rep.FailedPrechecks))
	}
	u01Exec(t, h.DB, `INSERT INTO delivery_precheck_runs(id,environment_id,product,version_id,status,gate_satisfied,failed_count,created_at,project_id,services)
 VALUES('pass-x',$1,'fail-prod','fail-ver','passed',true,0,now()+interval '1 minute','p-fail-x','{"svc-x"}')`, env)
	rep = readMetrics()
	if rep.FailedPrecheckCount != 0 {
		t.Fatalf("covering pass did not clear scoped failed precheck: count=%d", rep.FailedPrecheckCount)
	}

	// 自动回滚的每个实际版本各自保留待办。其他工程恰好检查同版整版时，不改变它们。
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,current_step)
 VALUES('back',$1,'实例回退','fail-prod','rollback','planned','precheck')`, env)
	u01Exec(t, h.DB, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,action,to_version_id) VALUES
 ('back-x','back',$1,'svc-x','host-x','rollback','fail-ver'),
 ('back-y','back',$1,'svc-y','host-y','rollback','old-ver')`, env)
	u01Exec(t, h.DB, `INSERT INTO delivery_precheck_runs(id,environment_id,product,version_id,status,gate_satisfied,created_at,project_id) VALUES
 ('fail-back',$1,'fail-prod','fail-ver','failed',false,now()-interval '1 hour','back'),
 ('expired-back',$1,'fail-prod','old-ver','passed',true,now()-interval '48 hours','back'),
 ('passed-all',$1,'fail-prod','fail-ver','passed',true,now(),''),
 ('passed-old',$1,'fail-prod','old-ver','passed',true,now(),'')`, env)
	out, rep = readAttention(), readMetrics()
	if len(out.Items) != 1 || out.Items[0].PrecheckID != "expired-back" || out.Items[0].ProjectID != "back" ||
		len(rep.FailedPrechecks) != 1 || rep.FailedPrechecks[0].ID != "fail-back" || rep.FailedPrechecks[0].ProjectID != "back" {
		t.Fatal("the two rollback prechecks must link to their own project")
	}
	u01Exec(t, h.DB, `INSERT INTO delivery_precheck_runs(id,environment_id,product,version_id,status,gate_satisfied,created_at,project_id) VALUES
 ('fixed-back',$1,'fail-prod','fail-ver','passed',true,now(),'back')`, env)
	if readMetrics().FailedPrecheckCount != 0 || readAttention().CountsByType.PrecheckExpired != 1 {
		t.Fatal("a passing recheck should clear only the same rollback target")
	}
}

func TestP605RetiredNodeExcludedFromOverviewAndIncidentsPostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres")
	}
	db := testkit.FreshDB(t, dsn)
	srv, err := app.New(t.Context(), db, app.Options{DSN: dsn, AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatalf("app.New failed: %T", err)
	}

	adminCookie := p605NewSession(t, srv, "initial-admin")
	handler := srv.Handler(nil)

	now := time.Now().UTC()
	stale := now.Add(-10 * time.Minute)
	if _, err := db.Exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen,disabled_at,retired_at) VALUES
 ('n-online','main','node-online','192.0.2.1','h1',$1,NULL,NULL),
 ('n-offline','main','node-offline','192.0.2.2','h2',$2,NULL,NULL),
 ('n-ret-fresh','main','node-ret-fresh','192.0.2.3','h3',$1,NULL,$1),
 ('n-ret-stale','main','node-ret-stale','192.0.2.4','h4',$2,NULL,$2)`, now, stale); err != nil {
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
	srv, err := app.New(t.Context(), db, app.Options{DSN: dsn, AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatalf("app.New failed: %T", err)
	}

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
	if _, err := db.Exec(`INSERT INTO delivery_live_inventory(environment_id,service_name,target_key,target_kind,product,version,running_replicas) VALUES
 ('main','api','h-1','host','prod-a','1.0.0',1),
 ('main','api','h-2','host','prod-a','1.0.0',1),
 ('main','api','h-3','host','prod-a','2.0.0',1),
 ('main','api','c-1','container','prod-a','2.0.0',3),
 ('main','scaled-zero','c-0','container','prod-a','2.0.0',0),
 ('main','worker','h-4','host','prod-b','3.1.0',1),
 ('env-deleted','ghost','h-del','host','prod-del','9.9.9',2)`); err != nil {
		t.Fatalf("seed delivery_live_inventory failed: %T", err)
	}

	// Seed orphaned queue/precheck/incident rows on env-deleted.
	if _, err := db.Exec(`INSERT INTO exec_runs(id,environment_id,kind,name,status,actor,created_at,updated_at)
 VALUES('del-pend','env-deleted','ops_job','deleted-run','pending','initial-admin',now()-interval '1 minute',now())`); err != nil {
		t.Fatalf("seed deleted exec_run failed: %T", err)
	}
	if _, err := db.Exec(`INSERT INTO delivery_precheck_runs(id,environment_id,product,version_id,status,gate_satisfied,failed_count,created_at)
 VALUES('del-pc','env-deleted','prod-del','v-del','failed',false,1,now())`); err != nil {
		t.Fatalf("seed deleted precheck failed: %T", err)
	}
	if _, err := db.Exec(`INSERT INTO observe_incidents(environment_id,kind,source_id,name,state)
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
	if _, err := db.Exec(`INSERT INTO iam_memberships(environment_id,user_id,level) VALUES('main','u-reader','read')`); err != nil {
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
	if _, err := db.Exec(`DELETE FROM iam_memberships WHERE environment_id='main' AND user_id='u-reader'`); err != nil {
		t.Fatalf("revoke membership failed: %T", err)
	}
	if st, _ := p605DoGet(t, handler, "/api/v1/environments/main/metrics/business", readerCookie); st != http.StatusNotFound {
		t.Fatalf("revoked member env metrics status=%d want=404", st)
	}
}

func TestP605ExecutionsBareDateSiteTimezoneAndDSTPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := u01CreateEnv(t, h, "p605-tz-exec")

	// Cross-day boundary runs + DST 23h (2026-03-08) & 25h (2026-11-01) in America/New_York:
	// - sh-next:    2026-12-18T17:30:00Z -> Asia/Shanghai 2026-12-19 01:30 | UTC/NY 2026-12-18
	// - ny-prev:    2026-12-19T02:30:00Z -> Asia/Shanghai/UTC 2026-12-19   | NY 2026-12-18 21:30
	// - common-19:  2026-12-19T12:00:00Z -> 2026-12-19 in all 3 zones
	// - dst23-end:  2026-03-09T03:59:59Z -> NY 2026-03-08 23:59:59 EDT (last second of 23h day)
	// - dst23-next: 2026-03-09T04:00:00Z -> NY 2026-03-09 00:00:00 EDT (first second of next day, <24h after 03-08 00:00 EST!)
	// - dst25-late: 2026-11-02T04:30:00Z -> NY 2026-11-01 23:30:00 EST (25th hour of 25h day, >24h after 11-01 00:00 EDT!)
	// - dst25-next: 2026-11-02T05:00:00Z -> NY 2026-11-02 00:00:00 EST (first second of next day)
	seed := []struct {
		id string
		ts string
	}{
		{"sh-next", "2026-12-18T17:30:00Z"},
		{"ny-prev", "2026-12-19T02:30:00Z"},
		{"common-19", "2026-12-19T12:00:00Z"},
		{"dst23-end", "2026-03-09T03:59:59Z"},
		{"dst23-next", "2026-03-09T04:00:00Z"},
		{"dst25-late", "2026-11-02T04:30:00Z"},
		{"dst25-next", "2026-11-02T05:00:00Z"},
	}
	for _, s := range seed {
		at, err := time.Parse(time.RFC3339, s.ts)
		if err != nil {
			t.Fatalf("parse %s: %T", s.id, err)
		}
		u01SeedExecRun(t, h.DB, env, s.id, execution.KindOpsJob, "", "failed", at)
	}

	queryIDs := func(q string) []string {
		t.Helper()
		p := n02List(t, h, env, q)
		ids := make([]string, 0, len(p.Items))
		for _, it := range p.Items {
			ids = append(ids, it.ID)
		}
		slices.Sort(ids)
		return ids
	}
	assertIDs := func(label, q string, want ...string) {
		t.Helper()
		got := queryIDs(q)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Fatalf("%s (%s): got=%v want=%v", label, q, got, want)
		}
	}

	// 1. Default site timezone (Asia/Shanghai): bare dates align to +08:00 business day.
	assertIDs("shanghai 12-18", "from=2026-12-18&to=2026-12-18")
	assertIDs("shanghai 12-19", "from=2026-12-19&to=2026-12-19", "common-19", "ny-prev", "sh-next")

	// 2. Explicit timezone=UTC override aligns bare dates to UTC.
	assertIDs("utc 12-18", "from=2026-12-18&to=2026-12-18&timezone=UTC", "sh-next")
	assertIDs("utc 12-19", "from=2026-12-19&to=2026-12-19&timezone=UTC", "common-19", "ny-prev")

	// 3. RFC3339 with explicit offset / Z keeps exact instant filtering regardless of site timezone.
	assertIDs("rfc3339 offset", "from="+url.QueryEscape("2026-12-19T01:00:00+08:00")+"&to="+url.QueryEscape("2026-12-19T02:00:00+08:00"), "sh-next")
	assertIDs("rfc3339 utc", "from="+url.QueryEscape("2026-12-19T02:00:00Z")+"&to="+url.QueryEscape("2026-12-19T03:00:00Z"), "ny-prev")

	// 4. Switch site timezone to America/New_York and verify cross-day + DST 23h & 25h boundaries.
	h.API(http.MethodPut, "/api/v1/system/settings/site", map[string]any{
		"name":     "P605-NY",
		"timezone": "America/New_York",
	}, http.StatusOK, nil)
	assertIDs("ny 12-18", "from=2026-12-18&to=2026-12-18", "ny-prev", "sh-next")
	assertIDs("ny 12-19", "from=2026-12-19&to=2026-12-19", "common-19")
	assertIDs("ny dst 23h day", "from=2026-03-08&to=2026-03-08", "dst23-end")
	assertIDs("ny dst 23h next", "from=2026-03-09&to=2026-03-09", "dst23-next")
	assertIDs("ny dst 25h day", "from=2026-11-01&to=2026-11-01", "dst25-late")
	assertIDs("ny dst 25h next", "from=2026-11-02&to=2026-11-02", "dst25-next")

	// 5. Invalid timezone returns 400.
	h.API(http.MethodGet, "/api/v1/environments/"+env+"/executions?from=2026-12-19&timezone=Bad/Zone", nil, http.StatusBadRequest, nil)
}

func TestP605BusinessMetricsQueueBreakdownTargetParityPostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated Postgres")
	}
	db := testkit.FreshDB(t, dsn)
	srv, err := app.New(t.Context(), db, app.Options{DSN: dsn, AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatalf("app.New failed: %T", err)
	}

	adminCookie := p605NewSession(t, srv, "initial-admin")
	handler := srv.Handler(nil)

	if _, err := db.Exec(`INSERT INTO env_environments(id,name,environment_class) VALUES('env-del-q','已删队列环境','staging')`); err != nil {
		t.Fatalf("seed deleted env failed: %T", err)
	}
	if _, err := db.Exec(`UPDATE env_environments SET deleted_at=now() WHERE id='env-del-q'`); err != nil {
		t.Fatalf("soft-delete env failed: %T", err)
	}

	// Main env: 1 run-level unconfirmed + 1 run-level manual_intervention + 1 running run with
	// 1 unconfirmed target and 1 manual_intervention target -> both top-level and breakdown must be (2, 2).
	// Deleted env: 1 running run with stuck targets -> excluded from platform top-level and breakdown.
	if _, err := db.Exec(`INSERT INTO exec_runs(id,environment_id,kind,name,status,actor,created_at,updated_at) VALUES
 ('r-run-u','main','ops_job','run-u','unconfirmed','initial-admin',now(),now()),
 ('r-run-m','main','ops_job','run-m','manual_intervention','initial-admin',now(),now()),
 ('r-active','main','ops_job','run-active','running','initial-admin',now(),now()),
 ('r-del-active','env-del-q','ops_job','del-active','running','initial-admin',now(),now())`); err != nil {
		t.Fatalf("seed exec_runs failed: %T", err)
	}
	if _, err := db.Exec(`INSERT INTO exec_steps(id,run_id,step_key,name,executor_type,status) VALUES
 ('st-main','r-active','s1','step-1','node_agent','running'),
 ('st-del','r-del-active','s1','step-1','node_agent','running')`); err != nil {
		t.Fatalf("seed exec_steps failed: %T", err)
	}
	if _, err := db.Exec(`INSERT INTO exec_targets(id,run_id,step_id,target_kind,target_key,status) VALUES
 ('t-main-u','r-active','st-main','host','host-1','unconfirmed'),
 ('t-main-m','r-active','st-main','host','host-2','manual_intervention'),
 ('t-del-u','r-del-active','st-del','host','host-del-1','unconfirmed'),
 ('t-del-m','r-del-active','st-del','host','host-del-2','manual_intervention')`); err != nil {
		t.Fatalf("seed exec_targets failed: %T", err)
	}

	for _, ep := range []string{"/api/v1/environments/main/metrics/business", "/api/v1/system/metrics/business"} {
		st, body := p605DoGet(t, handler, ep, adminCookie)
		if st != http.StatusOK {
			t.Fatalf("GET %s status=%d want=200", ep, st)
		}
		var rep observe.BusinessMetricsReport
		if err := json.Unmarshal(body, &rep); err != nil {
			t.Fatalf("decode %s: %T", ep, err)
		}
		if rep.UnconfirmedCount != 2 || rep.ManualInterventionCount != 2 {
			t.Fatalf("%s top-level mismatch: unconf=%d manual=%d want=2,2", ep, rep.UnconfirmedCount, rep.ManualInterventionCount)
		}
		if len(rep.EnvironmentQueueBreakdown) != 1 || rep.EnvironmentQueueBreakdown[0].EnvID != "main" {
			t.Fatalf("%s breakdown env count mismatch: len=%d", ep, len(rep.EnvironmentQueueBreakdown))
		}
		b := rep.EnvironmentQueueBreakdown[0]
		if b.UnconfirmedCount != rep.UnconfirmedCount || b.ManualInterventionCount != rep.ManualInterventionCount {
			t.Fatalf("%s breakdown/top-level mismatch: breakdown=(%d,%d) top=(%d,%d)",
				ep, b.UnconfirmedCount, b.ManualInterventionCount, rep.UnconfirmedCount, rep.ManualInterventionCount)
		}
	}
}
