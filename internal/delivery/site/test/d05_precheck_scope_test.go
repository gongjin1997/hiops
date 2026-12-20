package site_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
	"hiops/internal/testkit/sampleproduct"
)

// D-05: a precheck for one delivery project checks only the services that
// project deploys, so an offline host of another service does not hold it.
func TestPrecheckScopedToDeliveryProjectPostgres(t *testing.T) {
	ctx := context.Background()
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
	ok, wholeViolations := svc.CheckPrecheckGate(ctx, h.EnvID, pv.ID)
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
}

func hasFailedNode(run site.PrecheckRun, host string) bool {
	for _, it := range run.Items {
		if it.Category == "node_online" && it.TargetHost == host && it.Status == site.PrecheckFailed {
			return true
		}
	}
	return false
}
