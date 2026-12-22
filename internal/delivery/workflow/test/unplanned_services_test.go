package workflow_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

// A service that runs on hosts stays in the plan when no host is planned for it:
// its row says so, and the project waits until it gets a host or is skipped (D80).
func TestPlanKeepsServicesWithoutHostPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	host := h.Agents[0].Name
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	defer healthy.Close()

	importVersion := func(ver string, services ...string) version.ProductVersion {
		t.Helper()
		files := map[string]string{}
		var arts, svcs, scripts []map[string]any
		for _, name := range services {
			conf, script := name+" "+ver+"\n", "#!/bin/sh\n# "+name+" "+ver+"\ntrue\n"
			files["/"+name+".conf"], files["/"+name+".sh"] = conf, script
			arts = append(arts, map[string]any{"id": name, "type": "package", "name": name + ".conf", "service_name": name,
				"version": ver, "path": "/" + name + ".conf", "checksum_sha256": sha256Hex(conf), "size": len(conf)})
			svcs = append(svcs, map[string]any{"name": name, "app": "base", "tier": "M1", "deployMode": "release", "artifactRefs": []string{name},
				"checks": []map[string]any{{"name": name, "kind": "http", "execution": "platform", "target": healthy.URL, "expectedCode": 200, "timeoutSeconds": 5}}})
			scripts = append(scripts, map[string]any{"name": name + "-install", "service": name, "action": "install", "type": "shell",
				"path": "/" + name + ".sh", "sha256": sha256Hex(script)})
		}
		rel := writeManifestFixture(t, h.KitRoot, "base/"+ver, map[string]any{"formatVersion": 2, "product": "base", "version": ver,
			"artifactory": arts, "services": svcs, "scripts": scripts}, files)
		var pv version.ProductVersion
		h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &pv)
		return pv
	}
	base := "/api/v1/environments/" + h.EnvID
	projects := base + "/delivery/projects/"
	get := func(id string) (p workflow.Project) {
		t.Helper()
		h.API(http.MethodGet, projects+id, nil, http.StatusOK, &p)
		return p
	}
	// rows describes a plan: service@host, and service! for a row that waits for a host.
	rows := func(items []workflow.PlanItem) []string {
		t.Helper()
		var out []string
		for _, it := range items {
			want := "服务 " + it.ServiceName + " 还没选目标主机，请在部署规划里选好，或在场景确认里取消勾选，再重新生成计划"
			switch {
			case it.TargetKind == "host" && it.TargetKey == "" && it.PlanIssue == want:
				out = append(out, it.ServiceName+"!")
			case it.TargetKey != "" && it.PlanIssue == "":
				out = append(out, it.ServiceName+"@"+it.TargetKey)
			default:
				t.Fatalf("unexpected row %+v", it)
			}
		}
		return out
	}
	planned := func(name string, pv version.ProductVersion, scenario string, selected []string, want ...string) string {
		t.Helper()
		plan := makeRegressionPlan(t, h, pv, name, scenario, selected...)
		if got := rows(plan.Items); !slices.Equal(got, want) {
			t.Fatalf("%s: plan is %v, want %v", name, got, want)
		}
		return plan.ProjectID
	}
	// state checks which services still wait for a host and whether the step is done.
	state := func(p workflow.Project, waiting ...string) {
		t.Helper()
		step, prepare := projectStep(t, p.StepTree, "site_plan_params"), projectStep(t, p.StepTree, "prepare")
		reason := ""
		if len(waiting) > 0 {
			reason = "服务 " + strings.Join(waiting, "、") + " 还没选目标主机"
		}
		if !slices.Equal(p.UnplannedServices, waiting) || step.GateSatisfied != (len(waiting) == 0) || step.GateReason != reason ||
			len(waiting) > 0 && (prepare.GateSatisfied || prepare.GateReason != reason) {
			t.Fatalf("waiting for %v: got %v, step %+v, prepare %+v", waiting, p.UnplannedServices, step, prepare)
		}
	}

	first := importVersion("1.0.0", "es", "kibana")
	var draft workflow.Project
	h.API(http.MethodPost, base+"/delivery/projects", map[string]any{"name": "draft", "product": "base", "scenario": workflow.ScenarioDeploy,
		"targetVersionId": first.ID}, http.StatusCreated, &draft)
	if step := projectStep(t, get(draft.ID).StepTree, "site_plan_params"); step.GateSatisfied || step.Status != workflow.StepStatusPending {
		t.Fatalf("nothing is planned yet, but the step says %+v", step)
	}

	id := planned("deploy", first, workflow.ScenarioDeploy, nil, "es!", "kibana!")
	p := get(id)
	state(p, "es", "kibana")
	if len(p.RolloutPolicies) != 0 || !slices.Contains(p.AllowedActions, "skip") {
		t.Fatalf("policies %+v, actions %v", p.RolloutPolicies, p.AllowedActions)
	}

	// Hosts picked now count at once; the plan uses them after it is generated again.
	h.API(http.MethodPut, base+"/site/plan", map[string]any{"product": "base", "versionId": first.ID,
		"bindings": []map[string]any{{"serviceName": "es", "hosts": []string{host}}}}, http.StatusOK, nil)
	state(get(id), "kibana")
	var plan workflow.DeliveryPlan
	h.API(http.MethodPost, projects+id+"/plan", map[string]any{}, http.StatusOK, &plan)
	if got := rows(plan.Items); !slices.Equal(got, []string{"es@" + host, "kibana!"}) {
		t.Fatalf("plan is %v", got)
	}
	var pre site.PrecheckRun
	h.API(http.MethodPost, base+"/site/prechecks", map[string]any{"versionId": first.ID, "projectId": id}, http.StatusCreated, &pre)
	if !pre.GateSatisfied {
		t.Fatalf("precheck failed: %+v", pre.Items)
	}
	state(get(id), "kibana")
	resp := h.DoRaw(http.MethodPost, projects+id+"/actions/start", map[string]any{}, nil)
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(string(raw), "服务 kibana 还没选目标主机") {
		t.Fatalf("start without a host for kibana: HTTP %d %s", resp.StatusCode, raw)
	}

	// A skipped service is neither installed nor checked, and the project can finish.
	h.API(http.MethodPost, projects+id+"/actions/skip", map[string]any{"planItemId": findPlanItem(t, plan.Items, "kibana", "").ID}, http.StatusOK, nil)
	p = get(id)
	state(p)
	if !projectStep(t, p.StepTree, "prepare").GateSatisfied || slices.Contains(p.AllowedActions, "skip") {
		t.Fatalf("after the skip: %+v, actions %v", projectStep(t, p.StepTree, "prepare"), p.AllowedActions)
	}
	h.API(http.MethodPost, projects+id+"/actions/start", map[string]any{}, http.StatusAccepted, nil)
	if done := waitProjectSettled(t, h, id, 30*time.Second); done.Status != workflow.StatusPendingAcceptance {
		t.Fatalf("the project ended as %s", done.Status)
	}
	p = verifyAndWaitSettled(t, h, id, 30*time.Second)
	var checked int
	if err := h.DB.QueryRow(`SELECT count(*) FROM exec_steps WHERE run_id=$1`, p.VerifyRunID).Scan(&checked); err != nil {
		t.Fatal(err)
	}
	if skipped := findPlanItem(t, p.PlanItems, "kibana", ""); checked != 1 || p.Status != workflow.StatusPendingAcceptance ||
		skipped.CheckStatus != "waived" || findPlanItem(t, p.PlanItems, "es", host).CheckStatus != "passed" {
		t.Fatalf("%d checks, project %s, skipped row %+v", checked, p.Status, skipped)
	}
	h.API(http.MethodPost, projects+id+"/actions/accept", map[string]any{}, http.StatusOK, nil)

	// An upgrade asks for a host for what it adds, not for what this site never
	// installed; a service the user picked always needs one.
	second := importVersion("1.1.0", "es", "kibana", "apm")
	planned("upgrade", second, workflow.ScenarioUpgrade, nil, "apm!", "es@"+host)
	planned("upgrade-picked", second, workflow.ScenarioUpgrade, []string{"es", "kibana"}, "es@"+host, "kibana!")
	planned("scale-out", first, workflow.ScenarioScaleOut, nil, "es@"+host)
	planned("scale-out-picked", first, workflow.ScenarioScaleOut, []string{"es", "kibana"}, "es@"+host, "kibana!")
}
