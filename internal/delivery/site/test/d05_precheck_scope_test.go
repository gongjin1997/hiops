package site_test

import (
	"net/http"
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
			{"serviceName": "cfg-core", "targetEnvironment": "staging", "hosts": []string{h.Agents[0].Name}, "replicas": 1},
			{"serviceName": other, "targetEnvironment": "staging", "hosts": []string{"ghost-offline-host"}, "replicas": 1},
		},
		"parameters": []map[string]any{
			{"key": "DB_JDBC_URL", "scope": "environment", "value": jdbcURL},
			{"key": "DB_USERNAME", "scope": "environment", "value": pgUser},
			{"key": "DB_PASSWORD", "scope": "environment", "value": pgPass, "sensitive": true},
			{"key": "SERVICE_PORT_BASE", "scope": "environment", "value": "18080"},
		},
	}, http.StatusOK, nil)

	// A project that only installs cfg-core from this version.
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_projects(id,env_id,name,product,scenario,target_version_id,target_version,status)
 VALUES('d05-proj',$1,'只装配置中心',$2,'deploy',$3,'1.0.0','planned')`, h.EnvID, sampleproduct.ProductCode, pv.ID); err != nil {
		t.Fatal(err)
	}
	for i, row := range [][]string{{"cfg-core", "install"}, {other, "skip"}} {
		if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_plan_items(id,project_id,env_id,seq,service_name,target_key,action,to_version,to_version_id)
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

	svc := h.Server.SiteService()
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
			ServiceName: "cfg-core", TargetEnvironment: "staging", Hosts: []string{h.Agents[0].Name}, Replicas: count, Spec: map[string]string{"cpuApply": cpu, "extension": "omit-from-history"},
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
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/delivery/params/history?category=spec&serviceName=cfg-core", nil, http.StatusOK, &hist)
	if len(hist.Items) != 3 {
		t.Fatalf("need 3 distinct capacity/spec revisions, got %d", len(hist.Items))
	}
	if hist.Items[0].Scope != pv.Product || hist.Items[0].OldValue != hist.Items[1].NewValue || !strings.Contains(hist.Items[0].NewValue, `"replicas":3`) || !strings.Contains(hist.Items[0].NewValue, "250m") || strings.Contains(hist.Items[0].NewValue, "omit-from-history") {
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
