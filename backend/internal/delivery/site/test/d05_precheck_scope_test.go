package site_test

import (
	"context"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/testkit/sampleproduct"
)

func scopedPrecheckPlan(t *testing.T) (*sampleproduct.ClusterHarness, version.ProductVersion, string) {
	t.Helper()
	ctx := t.Context()
	h := sampleproduct.NewClusterHarness(t, 1)
	h.AllowLocalOutbound()
	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{}); err != nil {
		t.Fatal(err)
	}
	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &pv)
	var other string
	for _, sv := range pv.Services {
		if sv.Name != "cfg-core" && sv.DeployMode != "none" && sv.DeployMode != "container" {
			other = sv.Name
			break
		}
	}
	if other == "" {
		t.Fatalf("sample version needs a second host service: %+v", pv.Services)
	}
	jdbcURL, pgUser, pgPass, _ := h.PGTargetSchema()
	h.API(http.MethodPut, "/api/v1/environments/"+h.EnvID+"/site/plan", map[string]any{
		"product":   sampleproduct.ProductCode,
		"versionId": pv.ID,
		"bindings": []map[string]any{
			{"serviceName": "cfg-core", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
			{"serviceName": other, "hosts": []string{"ghost-offline-host"}, "replicas": 1},
		},
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": jdbcURL},
			{"key": "DB_USERNAME", "scope": "environment", "value": pgUser},
			{"key": "DB_PASSWORD", "scope": "environment", "value": pgPass, "sensitive": true},
			{"key": "SERVICE_PORT_BASE", "scope": "environment", "value": "18080"},
		},
	}, http.StatusOK, nil)

	// A project that only installs cfg-core from this version.
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,target_version_id,target_version,status)
 VALUES('d05-proj',$1,'只装配置中心',$2,'deploy',$3,'1.0.0','planned')`, h.EnvID, sampleproduct.ProductCode, pv.ID); err != nil {
		t.Fatal(err)
	}
	for i, row := range [][]string{{"cfg-core", "install"}, {other, "skip"}} {
		if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,seq,service_name,target_key,action,to_version,to_version_id)
 VALUES($1,'d05-proj',$2,$3,$4,$5,$6,'1.0.0',$7)`, "d05-item-"+row[0], h.EnvID, i, row[0], h.Agents[0].Name, row[1], pv.ID); err != nil {
			t.Fatal(err)
		}
	}
	return h, pv, other
}

// D-05: a precheck for one delivery project checks only the services that
// project deploys, so an offline host of another service does not hold it.
func TestPrecheckScopedToDeliveryProjectPostgres(t *testing.T) {
	ctx := t.Context()
	h, pv, other := scopedPrecheckPlan(t)

	var whole site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": pv.ID}, http.StatusCreated, &whole)
	if len(whole.Services) != 0 || !hasFailedNode(whole, "ghost-offline-host") {
		t.Fatalf("whole-version precheck should still check the ghost host: %+v", whole)
	}

	var scoped site.PrecheckRun
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks", map[string]any{"versionId": pv.ID, "projectId": "d05-proj"}, http.StatusCreated, &scoped)
	if scoped.ProjectID != "d05-proj" || !slices.Equal(scoped.Services, []string{"cfg-core"}) {
		t.Fatalf("project precheck scope = %q %v, want d05-proj [cfg-core]", scoped.ProjectID, scoped.Services)
	}
	for _, it := range scoped.Items {
		if it.TargetHost == "ghost-offline-host" || (it.ServiceName != "" && !strings.Contains(it.ServiceName, "cfg-core")) {
			t.Fatalf("project precheck checked something outside its services: %+v", it)
		}
	}

	// The project page reads the scoped run; the version page still reads the newest run.
	var latest site.PrecheckRun
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/site/prechecks/latest?versionId="+pv.ID+"&projectId=d05-proj", nil, http.StatusOK, &latest)
	if latest.ID != scoped.ID {
		t.Fatalf("latest for the project = %s, want the scoped run %s", latest.ID, scoped.ID)
	}

	svc := h.Server.Sites
	_, scopedViolations := svc.CheckServicesPrecheckGate(ctx, h.EnvID, pv.ID, []string{"cfg-core"})
	for _, v := range scopedViolations {
		if v.Target == "ghost-offline-host" {
			t.Fatalf("project gate held by another service's offline host: %+v", scopedViolations)
		}
	}
	// The whole-version gate does not accept a run that checked one service.
	ok, wholeViolations := svc.CheckServicesPrecheckGate(ctx, h.EnvID, pv.ID, nil)
	if ok || !slices.ContainsFunc(wholeViolations, func(v httpx.GateViolation) bool { return v.Target == "ghost-offline-host" }) {
		t.Fatalf("whole-version gate should use the whole run and see the ghost host: ok=%v %+v", ok, wholeViolations)
	}
	// A project that also deploys the other service is not covered by the cfg-core run.
	_, otherViolations := svc.CheckServicesPrecheckGate(ctx, h.EnvID, pv.ID, []string{"cfg-core", other})
	if !slices.ContainsFunc(otherViolations, func(v httpx.GateViolation) bool { return v.Target == "ghost-offline-host" }) {
		t.Fatalf("a wider project must not reuse the narrower run: %+v", otherViolations)
	}

	// An offline node can now be waived.
	for _, it := range whole.Items {
		if it.Category == "node_online" && it.Status == site.PrecheckFailed {
			h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/site/prechecks/"+whole.ID+"/items/"+it.ID+"/waive",
				map[string]any{"reason": "节点稍后上线"}, http.StatusOK, nil)
		}
	}
	// A gate must cover the actual capacity, resource requirements and
	// certificate status that were checked, not a later edit.
	api := "/api/v1/environments/" + h.EnvID + "/site/"
	checkStale := func(want bool, step string) {
		t.Helper()
		_, violations := svc.CheckServicesPrecheckGate(ctx, h.EnvID, pv.ID, []string{"cfg-core"})
		if got := slices.ContainsFunc(violations, func(v httpx.GateViolation) bool { return v.Code == "precheck_stale" }); got != want {
			t.Errorf("%s: stale=%t want %t", step, got, want)
		}
	}
	saveCert := func(service string, age time.Duration) site.SiteCertificate {
		t.Helper()
		var cert site.SiteCertificate
		h.API(http.MethodPost, api+"certificates", map[string]any{"name": "tls-" + service, "serviceName": service, "subject": "CN=sample.invalid", "expiresAt": time.Now().UTC().Add(age)}, http.StatusCreated, &cert)
		return cert
	}
	// 只安装主机服务的项目不使用集群或其他服务的清单。
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO env_integrations(scope,kind,enabled,config) VALUES ($1,'k8s_cluster',true,'{}')`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	checkStale(false, "host-only project, cluster configured")
	saveCert(other, -time.Hour)
	checkStale(false, "unrelated service certificate")
	cert := saveCert("cfg-core", 30*24*time.Hour+12*time.Hour)
	if cert.ExpiryStatus != "ok" || cert.DaysRemaining != 31 {
		t.Errorf("over 30 days: %s %d", cert.ExpiryStatus, cert.DaysRemaining)
	}
	checkStale(true, "new certificate")
	recheck := func() {
		h.API(http.MethodPost, api+"prechecks", map[string]any{"versionId": pv.ID, "projectId": "d05-proj"}, http.StatusCreated, &scoped)
		checkStale(false, "after recheck")
	}
	recheck()
	if updated := saveCert("cfg-core", -time.Hour); updated.ID != cert.ID || updated.ExpiryStatus != "expired" {
		t.Fatal("certificate change lost identity or expiry")
	}
	checkStale(true, "expired replacement")
	recheck()
	if !slices.ContainsFunc(scoped.Items, func(it site.PrecheckItem) bool {
		return it.ServiceName == "cfg-core" && it.Category == "certificate_expiry" && it.Status == site.PrecheckFailed && strings.Contains(string(it.Details), cert.ID)
	}) {
		t.Error("missing expired certificate reference in scoped result")
	}
	save := func(cpu string, count int) {
		h.API(http.MethodPut, api+"plan", map[string]any{"product": pv.Product, "versionId": pv.ID, "bindings": []site.ServiceBinding{{
			ServiceName: "cfg-core", Hosts: []string{h.Agents[0].Name}, Replicas: count, Spec: map[string]string{"cpu": cpu},
		}}}, http.StatusOK, nil)
	}
	save("250m", 1)
	checkStale(true, "CPU change")
	recheck()
	save("250m", 1)
	checkStale(false, "identical save")
	var before site.SitePlanView
	h.API(http.MethodGet, api+"plan?versionId="+pv.ID, nil, http.StatusOK, &before)
	var previous site.ServiceBinding
	for _, binding := range before.Bindings {
		if binding.ServiceName == "cfg-core" {
			previous = binding
		}
	}
	if previous.UpdatedAt.IsZero() {
		t.Fatal("missing saved revision")
	}
	save("250m", 3)
	h.API(http.MethodPut, api+"plan", site.SavePlanRequest{Product: pv.Product, VersionID: pv.ID, Bindings: []site.ServiceBinding{previous}}, http.StatusConflict, nil)
	h.API(http.MethodPut, api+"plan", site.SavePlanRequest{Product: "different-product", VersionID: pv.ID, Bindings: []site.ServiceBinding{previous}}, http.StatusUnprocessableEntity, nil)
	checkStale(true, "capacity change")
	var hist struct {
		Items []struct{ ID, OldValue, NewValue, Scope, ServiceName string }
	}
	path := "/api/v1/environments/" + h.EnvID + "/delivery/params/history?"
	for _, q := range []string{"category=spec&category=app", "serviceName=cfg-core&serviceName=other", "before=&before=x", "key=%zz", "limit=1&pageSize=20", "cursor=x"} {
		h.API(http.MethodGet, path+q, nil, http.StatusBadRequest, nil)
	}
	h.API(http.MethodGet, path+"category=spec&serviceName=cfg-core", nil, http.StatusOK, &hist)
	if len(hist.Items) != 3 {
		t.Fatalf("need 3 distinct capacity/spec revisions, got %d", len(hist.Items))
	}
	if hist.Items[0].Scope != pv.Product || hist.Items[0].OldValue != hist.Items[1].NewValue || !strings.Contains(hist.Items[0].NewValue, `"replicas":3`) || !strings.Contains(hist.Items[0].NewValue, `"cpu":"250m"`) {
		t.Fatal("unexpected specification history")
	}
}

func hasFailedNode(run site.PrecheckRun, host string) bool {
	for _, it := range run.Items {
		if it.Category == "node_online" && it.TargetHost == host && it.Status == site.PrecheckFailed {
			return true
		}
	}
	return false
}

// Other projects can run many narrower prechecks on the same version.
// Coverage, not a fixed page of recent runs, determines which one applies.
func TestPrecheckCoveringHistoryPostgres(t *testing.T) {
	h, pv, other := scopedPrecheckPlan(t)
	ctx, svc := t.Context(), h.Server.Sites
	run, err := svc.RunProjectPrecheck(ctx, h.EnvID, pv.ID, "d05-proj", "u", "操作员", "user")
	if err != nil {
		t.Fatal(err)
	}
	scope := []string{"cfg-core"}
	ok, issues := svc.CheckServicesPrecheckGate(ctx, h.EnvID, pv.ID, scope)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := h.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec("UPDATE delivery_precheck_runs SET created_at=now()-interval '5 min' WHERE id=$1", run.ID)
	exec(`INSERT INTO delivery_precheck_runs(id,environment_id,version_id,services,created_at)
 SELECT 'narrow-'||n,$1,$2,jsonb_build_array($3::text),now()-n*interval '1 second' FROM generate_series(1,75) n`, h.EnvID, pv.ID, other)
	latest := func(project, want string) {
		t.Helper()
		got, err := svc.GetLatestProjectPrecheck(ctx, h.EnvID, pv.ID, project)
		if err != nil || got.ID != want {
			t.Errorf("latest for %q = %q want %q err=%v", project, got.ID, want, err)
		}
	}
	latest("", "narrow-1")
	latest("d05-proj", run.ID)
	after, current := svc.CheckServicesPrecheckGate(ctx, h.EnvID, pv.ID, scope)
	if after != ok || !reflect.DeepEqual(issues, current) {
		t.Errorf("unrelated runs changed gate: passed=%v -> %v, violations=%d -> %d", ok, after, len(issues), len(current))
	}
	if _, violations := svc.CheckServicesPrecheckGate(ctx, h.EnvID, pv.ID, nil); len(violations) != 1 || violations[0].Code != "PRECHECK_REQUIRED" {
		t.Error("a partial scope must never cover the whole version")
	}
	// A more recent failed run covering both services supersedes the
	// older result even though it belongs to another project.
	exec(`INSERT INTO delivery_precheck_runs(id,environment_id,version_id,project_id,services,created_at)
 VALUES('wider',$1,$2,'other',jsonb_build_array($3::text,'cfg-core'),now()),
       ('other-env','different',$2,'other','[]',now()+interval '1 minute')`, h.EnvID, pv.ID, other)
	latest("d05-proj", "wider")
	if _, violations := svc.CheckServicesPrecheckGate(ctx, h.EnvID, pv.ID, scope); len(violations) != 1 || violations[0].Code != "precheck_stale" {
		t.Error("a newer stale run must not be bypassed")
	}
}

func TestPrecheckReadSnapshotPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_precheck_runs(id,environment_id,version_id,failed_count) VALUES('run',$1,'v1',1)`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_precheck_items(id,run_id,category,check_name,status) VALUES('i','run','node_online','在线','failed')`); err != nil {
		t.Fatal(err)
	}
	svc := h.Server.Sites
	writer, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback()
	if _, err := writer.ExecContext(ctx, `LOCK TABLE delivery_precheck_items IN ACCESS EXCLUSIVE MODE;
 UPDATE delivery_precheck_runs SET status='waived',gate_satisfied=true,failed_count=0,waived_count=1 WHERE id='run';
 UPDATE delivery_precheck_items SET status='waived' WHERE id='i'`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		run site.PrecheckRun
		err error
	}
	done := make(chan result, 1)
	go func() {
		r, e := svc.GetLatestProjectPrecheck(ctx, h.EnvID, "v1", "")
		done <- result{r, e}
	}()
	for {
		var waiting bool
		if err := writer.QueryRowContext(ctx, `SELECT EXISTS(SELECT FROM pg_locks
 WHERE relation='delivery_precheck_items'::regclass AND mode='AccessShareLock' AND NOT granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case early := <-done:
			t.Fatalf("read did not reach precheck items: %v", early.err)
		case <-time.After(10 * time.Millisecond):
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if err := writer.Commit(); err != nil {
		t.Fatal(err)
	}
	before := <-done
	if before.err != nil || len(before.run.Items) != 1 || before.run.GateSatisfied || before.run.FailedCount != 1 || before.run.Items[0].Status != "failed" {
		t.Errorf("reader mixed the pre-waiver summary with newer results: %v", before.err)
	}
	after, err := svc.GetLatestProjectPrecheck(ctx, h.EnvID, "v1", "")
	if err != nil || len(after.Items) != 1 || !after.GateSatisfied || after.WaivedCount != 1 || after.Items[0].Status != "waived" {
		t.Errorf("committed waiver not visible: %v", err)
	}
}

// A passing gate needs its summary, connection definitions and current
// inputs. It must not read the entire report or imported script bodies.
func TestPrecheckGateProjectionPostgres(t *testing.T) {
	h, pv, _ := scopedPrecheckPlan(t)
	svc, ctx := h.Server.Sites, t.Context()
	run, err := svc.RunProjectPrecheck(ctx, h.EnvID, pv.ID, "d05-proj", "u", "操作员", "user")
	if err != nil || !run.GateSatisfied {
		t.Fatalf("need a passing scoped run: failed=%d err=%v", run.FailedCount, err)
	}
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "LOCK TABLE delivery_precheck_items,delivery_version_scripts IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	scope := []string{"cfg-core"}
	if ok, issues := svc.CheckServicesPrecheckGate(short, h.EnvID, pv.ID, scope); !ok || short.Err() != nil {
		t.Fatalf("gate blocked on unrelated rows: context=%v issues=%v", short.Err(), issues)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	// An earlier success cannot make an unfinished import eligible.
	if _, err := h.DB.ExecContext(ctx, "UPDATE delivery_product_versions SET status='importing' WHERE id=$1", pv.ID); err != nil {
		t.Fatal(err)
	}
	if ok, issues := svc.CheckServicesPrecheckGate(ctx, h.EnvID, pv.ID, scope); ok || len(issues) != 1 || issues[0].Code != "PRECHECK_DIGEST_ERROR" {
		t.Error("old precheck approved an unfinished import")
	}
	if _, err := svc.RunProjectPrecheck(ctx, h.EnvID, pv.ID, "d05-proj", "u", "操作员", "user"); err == nil {
		t.Error("new precheck accepted an unfinished import")
	}
}
