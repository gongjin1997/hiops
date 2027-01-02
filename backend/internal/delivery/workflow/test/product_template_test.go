package workflow_test

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/lib/pq"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	deploy "hiops/internal/deploy/api"
	"hiops/internal/execution"
	"hiops/internal/ops"
	"hiops/internal/testkit/sampleproduct"
)

// 与页面“从脚本生成”产出同一份普通模板。合成安装只在临时目录写入地址，
// 就绪检查第一次失败，重试时不可重装或提前发布地址。
func prepareDatabaseAddress(t *testing.T, h *sampleproduct.ClusterHarness) {
	t.Helper()
	env := snapshotPath(h)
	who, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "installed")
	type obj = map[string]any
	script := func(name, cmd string) obj {
		t.Helper()
		var reg ops.ScriptSummary
		h.API("POST", env+"/ops/scripts", obj{
			"scriptName": name, "executeUser": who.Username, "type": "shell",
			"uploadId":   h.UploadScript(fmt.Sprintf("set -eu\npath=%q\n%s\n", file, cmd)),
			"paramRules": map[string]string{"DB_HOST": "^[a-z][a-z0-9.-]{1,63}$"},
		}, 201, &reg)
		return obj{"key": name, "type": "script", "name": name, "config": obj{
			"scriptId": reg.ID, "scriptDigest": reg.Digest, "execUser": reg.ExecuteUser,
			"hosts": "${db.hosts}", "params": obj{"DB_HOST": "${DB_HOST}"},
		}}
	}
	install := script("install", `test ! -e "$path"
echo "$DB_HOST" >"$path"`)
	check := script("check", `test "$(cat "$path")" = "$DB_HOST"
if test ! -f "$path.attempt"; then touch "$path.attempt"; exit 1; fi`)
	check["dependsOn"] = []string{"install"}
	publish := obj{"key": "register", "type": "updateConfig", "name": "登记环境参数", "dependsOn": []string{"check"}, "config": obj{"configs": []obj{{"parameter": "DB_HOST"}}}}
	var tpl deploy.TemplateRecord
	h.API("POST", env+"/deploy/templates", obj{
		"name": "合成数据库准备", "parameters": []obj{
			{"key": "db.hosts", "type": "host", "required": true},
			{"key": "DB_HOST", "type": "string", "required": true},
		}, "steps": []obj{install, check, publish},
	}, 201, &tpl)
	var stack deploy.StackRecord
	base := env + "/deploy/stacks"
	h.API("POST", base, obj{"templateId": tpl.ID, "parameters": obj{"db.hosts": h.AgentNames(), "DB_HOST": "db.demo"}}, 202, &stack)
	if run := h.WaitJob(stack.ExecutionRunID); run.Status != execution.StatusFailed || run.ConfigChanges() != nil || len(run.Steps) != 3 || run.Steps[1].Status != execution.StatusFailed {
		t.Fatalf("expected check to block output: status %s, %s", run.Status, run.ErrorMessage)
	}
	var n int
	if err := h.DB.QueryRow("SELECT count(*) FROM config_items WHERE key='DB_HOST'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("premature parameter: count=%d err=%v", n, err)
	}
	path := base + "/" + stack.ID
	h.API("POST", path+"/actions/retry", obj{}, 200, &stack)
	if run := h.WaitJob(stack.ExecutionRunID); run.Status != execution.StatusSucceeded {
		t.Fatalf("environment retry: %s %s", run.Status, run.ErrorMessage)
	}
	var done deploy.StackRecord
	h.API("GET", path, nil, 200, &done)
	if done.ConfigChanges == nil || !slices.Equal(done.ConfigChanges.ParameterNames, []string{"DB_HOST"}) || done.ConfigChanges.Changed != 1 {
		t.Fatalf("environment receipt: %+v", done.ConfigChanges)
	}
}

// 从环境准备、参数采用到真实节点上的产品安装。模板准备脚本故意在第一次执行失败。
func TestProductTemplatePreparationRetryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	env := "/api/v1/environments/" + h.EnvID
	prepareDatabaseAddress(t, h)
	v := importDualVersion(t, h, "1.0", true)
	var detail version.ProductVersion
	h.API(http.MethodGet, "/api/v1/system/product-versions/"+v.ID, nil, 200, &detail)
	for _, receipt := range []version.ProductVersion{v, detail} {
		summary := receipt.Templates["api"]
		if summary.Name != "订单部署" || summary.Version != "2.1" || !slices.Equal(summary.Steps, []string{"准备目录", "检查环境", "等待", "安装订单"}) {
			t.Fatalf("template preview: %+v", summary)
		}
		if len(receipt.Services[0].TemplateDoc) != 0 {
			t.Fatal("template inputs returned to viewer")
		}
	}
	product := v.Product
	var project workflow.Project
	h.API(http.MethodPost, env+"/delivery/projects", map[string]any{"product": product, "name": "模板交付", "selectedServices": []string{"api"}, "scenario": workflow.ScenarioDeploy, "targetVersionId": v.ID}, 201, &project)
	if project.CurrentStep != "site_plan_params" || project.StageNumber != 1 || projectStep(t, project.StepTree, "precheck").GateSatisfied {
		t.Fatalf("start the project with one planning step: %s stage %d", project.CurrentStep, project.StageNumber)
	}
	var view site.SitePlanView
	h.API("GET", env+"/site/plan?product="+product+"&versionId="+v.ID+"&projectId="+project.ID, nil, 200, &view)
	if len(view.Suggestions) != 1 || view.Suggestions[0].Key != "DB_HOST" || view.Suggestions[0].Value != "db.demo" {
		t.Fatalf("missing environment parameter: %+v", view.Suggestions)
	}
	choice := view.Suggestions[0]
	h.API(http.MethodPut, env+"/site/plan", site.SavePlanRequest{
		ProjectID: project.ID, Product: product, VersionID: v.ID,
		Bindings:   []site.ServiceBinding{{ServiceName: "api", TargetKind: "host", Hosts: h.AgentNames(), Replicas: 1}},
		Parameters: []site.ParamValueInput{{Key: choice.Key, Scope: choice.Scope, Service: choice.Service, ConfigSource: &choice.ConfigSource}},
	}, 200, nil)
	var proposed bool
	if err := h.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM delivery_k8s_manifest_revisions WHERE service_name='api')`).Scan(&proposed); err != nil || proposed {
		t.Fatalf("host route proposed a manifest: %v", err)
	}
	h.API(http.MethodPut, env+"/site/plan", map[string]any{"product": product, "versionId": v.ID,
		"bindings": []map[string]any{{"serviceName": "api", "targetKind": "container", "hosts": []string{h.Agents[0].Name}}}}, 422, nil)
	var pre site.PrecheckRun
	h.API(http.MethodPost, env+"/site/prechecks", map[string]any{"projectId": project.ID, "versionId": v.ID}, 201, &pre)
	if !pre.GateSatisfied {
		t.Fatalf("precheck %+v", pre.Items)
	}
	url := env + "/delivery/projects/" + project.ID
	var plan workflow.DeliveryPlan
	h.API(http.MethodPost, url+"/plan", map[string]any{}, 200, &plan)
	auth := site.LiveInventoryEntry{EnvID: h.EnvID, ServiceName: "auth", TargetKind: "container", TargetKey: "container:" + product + "/auth", Product: product, VersionID: v.ID, Version: v.Version}
	assertScope := func(action string, canRun bool) {
		t.Helper()
		var p workflow.Project
		h.API("GET", url, nil, 200, &p)
		deps := p.OutsideDependencies
		if len(deps) != 1 || deps[0].ServiceName != "auth" || !slices.Equal(deps[0].RequiredBy, []string{"api"}) || deps[0].InInventory != canRun || slices.Contains(p.AllowedActions, action) != canRun {
			t.Fatalf("dependencies before %s: %+v, actions=%v", action, deps, p.AllowedActions)
		}
		if action == "start" && projectStep(t, p.StepTree, "site_plan_params").GateSatisfied != canRun {
			t.Fatalf("scope gate disagrees with dependency status: %v", canRun)
		}
		if !canRun {
			body := doWFRequest(t, h, "POST", url+"/actions/"+action, map[string]any{}, 422)
			if !strings.Contains(string(body), "dependency_missing") {
				t.Fatalf("missing dependency should stop %s", action)
			}
		}
	}
	other := auth
	other.Product = "another-product"
	other.TargetKey = "container:" + other.Product + "/auth"
	h.SeedInventory(t, other)
	assertScope("start", false)
	planExec(t, h.DB, `DELETE FROM delivery_live_inventory WHERE product=$1 AND environment_id=$2`, other.Product, h.EnvID)
	h.SeedInventory(t, auth)
	assertScope("start", true)
	var planned workflow.Project
	h.API("GET", url, nil, 200, &planned)
	if planned.CurrentStep != "precheck" || planned.StageNumber != 2 || !projectStep(t, planned.StepTree, "precheck").GateSatisfied {
		t.Fatalf("expected precheck stage, got %s stage %d", planned.CurrentStep, planned.StageNumber)
	}
	if len(plan.Items) != 1 || plan.Items[0].TargetKind != "host" || plan.Items[0].TemplateVersion != "2.1" || len(plan.RolloutPolicies) != 1 ||
		!slices.Equal(plan.RolloutPolicies[0].Steps, detail.Templates["api"].Steps) {
		t.Fatalf("preview: %+v", plan.RolloutPolicies)
	}
	if len(plan.Items[0].TemplateDigest) != 64 {
		t.Fatal("missing template binding")
	}
	planExec(t, h.DB, `UPDATE delivery_site_service_bindings SET target_kind='container',hosts='{}' WHERE product=$1`, product)
	h.API(http.MethodPost, url+"/actions/start", map[string]any{}, 422, nil)
	planExec(t, h.DB, `UPDATE delivery_site_service_bindings SET target_kind='host',hosts=ARRAY[$2::text] WHERE product=$1`, product, h.Agents[0].Name)
	var frozen string
	if err := h.DB.QueryRow(`SELECT template_doc::text FROM delivery_version_services WHERE version_id=$1 AND service_name='api'`, v.ID).Scan(&frozen); err != nil {
		t.Fatal(err)
	}
	planExec(t, h.DB, `UPDATE delivery_version_services SET template_doc=jsonb_set(template_doc,'{steps,0,disable}','true') WHERE version_id=$1 AND service_name='api'`, v.ID)
	h.API(http.MethodPost, url+"/actions/start", map[string]any{}, 409, nil)
	planExec(t, h.DB, `UPDATE delivery_version_services SET template_doc=$2 WHERE version_id=$1 AND service_name='api'`, v.ID, frozen)
	h.API(http.MethodPost, url+"/actions/start", map[string]any{}, 202, nil)
	first := waitProjectSettled(t, h, project.ID, 45*time.Second)
	if first.Status != workflow.StatusFailed || len(first.PlanItems) != 1 || !strings.Contains(first.PlanItems[0].LastError, "检查环境") {
		t.Fatalf("preparation failure: %s %+v", first.Status, first.PlanItems)
	}
	var runs, live int
	if err := h.DB.QueryRow(`SELECT (SELECT count(*) FROM exec_runs WHERE source_ref=$1),(SELECT count(*) FROM delivery_live_inventory WHERE last_execution_id=$2)`, project.ID, first.ExecutionRunID).Scan(&runs, &live); err != nil || runs != 1 || live != 0 {
		t.Fatalf("before retry: %d runs, %d live, %v", runs, live, err)
	}
	// 上次预检仍通过，前置服务已下线。原执行的重试也要查现场。
	planExec(t, h.DB, `DELETE FROM delivery_live_inventory WHERE environment_id=$1 AND service_name='auth'`, h.EnvID)
	assertScope("retry", false)
	h.SeedInventory(t, auth)
	assertScope("retry", true)
	h.TakeFileDownloads()
	h.API(http.MethodPost, url+"/actions/retry", map[string]any{}, 202, nil)
	done := waitProjectSettled(t, h, project.ID, 45*time.Second)
	if done.Status != workflow.StatusPendingVerification || done.ExecutionRunID != first.ExecutionRunID || h.TakeFileDownloads() != 0 {
		t.Fatalf("unexpected retry outcome %s original=%t %+v", done.Status, done.ExecutionRunID == first.ExecutionRunID, done.PlanItems)
	}
	var valid bool
	err := h.DB.QueryRow(`SELECT count(*)=5 AND count(*) FILTER(WHERE s.executor_type='script')=3
        AND count(*) FILTER(WHERE s.executor_type='script' AND s.input_json->>'timeout'='90' AND t.attempt_count=1)=1
        AND count(*) FILTER(WHERE t.attempt_count=2 AND s.name LIKE '%检查环境%')=1
        AND bool_and(s.status='succeeded' AND s.input_json::text NOT LIKE '%db.demo%' AND s.input_json::text NOT LIKE '%scriptContent%')
        AND (SELECT count(*) FROM delivery_live_inventory WHERE last_execution_id=$1)=1
        FROM exec_steps s JOIN exec_targets t ON t.step_id=s.id WHERE s.run_id=$1`, done.ExecutionRunID).Scan(&valid)
	if err != nil || !valid {
		var evidence string
		if e := h.DB.QueryRow(`SELECT string_agg(concat_ws('/',s.executor_type,s.status,s.input_json->>'timeout',t.attempt_count,s.input_json::text LIKE '%db.demo%',s.input_json::text LIKE '%scriptContent%'),', ' ORDER BY s.position), (SELECT count(*) FROM delivery_live_inventory WHERE last_execution_id=$1) FROM exec_steps s JOIN exec_targets t ON t.step_id=s.id WHERE s.run_id=$1`, done.ExecutionRunID).Scan(&evidence, &live); e != nil {
			t.Fatal(e)
		}
		t.Errorf("expected one installation with snapshot references only: %v steps %s, live %d", err, evidence, live)
	}
	if done.CurrentStep != "verify" || !slices.Contains(done.AllowedActions, "verify") || slices.Contains(done.AllowedActions, "accept") || done.Summary == nil || done.Summary.CanAccept || done.Summary.ChecksPending != 1 {
		t.Fatalf("product health must be checked independently: %+v", done.Summary)
	}
	// 另一个工程可以为下批机器修改同一参数，不能改变本工程看到的记录。
	h.API("PUT", env+"/site/plan", site.SavePlanRequest{Product: product, VersionID: v.ID, Parameters: []site.ParamValueInput{{Key: "DB_HOST", Scope: "service", Service: "api", Value: "next.demo"}}}, 200, nil)
	var last site.SitePlanView
	h.API("GET", env+"/site/plan?versionId="+v.ID+"&projectId="+project.ID, nil, 200, &last)
	if last.Snapshot == nil || last.Snapshot.ID != done.ParamSnapshotID || len(last.Snapshot.Entries) != 1 || last.Snapshot.Entries[0].Value != "db.demo" || len(last.Suggestions) > 0 {
		t.Fatal("the project should show the parameters sent to the agent")
	}
	h.API("POST", url+"/actions/accept", map[string]any{}, 422, nil)
	checked := verifyAndWaitSettled(t, h, project.ID, 30*time.Second)
	if checked.Status != workflow.StatusPendingAcceptance || checked.CurrentStep != "accept" || checked.Summary == nil || !checked.Summary.CanAccept || checked.Summary.ChecksPassed != 1 {
		t.Fatalf("verification: %+v", checked.Summary)
	}
	var report workflow.AcceptanceReport
	h.API("POST", url+"/actions/accept", map[string]any{}, 200, &report)
	if report.ManifestDigest != v.ManifestSHA256 || report.PlanDigest != plan.PlanDigest {
		t.Fatalf("accepted a different version or plan")
	}
	var accepted workflow.Project
	h.API("GET", url, nil, 200, &accepted)
	if accepted.Status != workflow.StatusAccepted {
		t.Fatalf("final status %s", accepted.Status)
	}
}

func importDualVersion(t *testing.T, h *sampleproduct.ClusterHarness, release string, withAuth bool) version.ProductVersion {
	t.Helper()
	product := "order-demo"
	h.AllowLocalOutbound()
	ready := filepath.Join(t.TempDir(), "ready")
	svc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := os.Stat(ready); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("order-ready"))
	}))
	t.Cleanup(svc.Close)
	prelude := "set -eu\ncd \"$HIOPS_ARTIFACT_DIR\"\n"
	makeScript := func(key, name, body string) map[string]any {
		return map[string]any{"key": key, "name": name, "type": "script", "config": map[string]any{"scriptContent": prelude + body + "\n"}}
	}
	setup := makeScript("setup", "准备目录", "test -s app.jar\ntest ! -e setup\necho ready >setup")
	check := makeScript("check", "检查环境", "test -f setup\nif [ ! -f tried ]; then touch tried; exit 5; fi")
	install := makeScript("install", "安装订单", fmt.Sprintf("test -f tried\ntest ! -e installed\ntest \"$ENDPOINT\" = 'http://db.demo:5432'\ntouch installed %q", ready))
	install["config"].(map[string]any)["params"] = map[string]string{"ENDPOINT": "http://${DB_HOST}:5432"}
	install["policy"] = map[string]any{"timeoutSeconds": 90}
	raw, err := json.Marshal(map[string]any{
		"name": "订单部署", "version": "2.1", "parameters": []map[string]any{{"key": "DB_HOST", "type": "string", "required": true}},
		"steps": []map[string]any{setup, {"key": "disabled", "type": "startStep", "disable": true}, check, {"key": "pause", "name": "等待", "type": "sleepStep", "config": map[string]any{"millis": 5}}, install},
	})
	if err != nil {
		t.Fatal(err)
	}
	const payload = "package fixture\n"
	services := []map[string]any{{"name": "api", "app": "order", "templateRef": "init", "containerManifest": "app.yml", "deployTimeoutSeconds": 60, "artifactRefs": []string{"app"},
		"checks": []version.CheckSpec{{Name: "订单健康", Kind: "http", Execution: "platform", Target: svc.URL, ExpectedCode: 200, ExpectedContent: "order-ready", TimeoutSeconds: 5}},
	}}
	if withAuth {
		services[0]["dependsOn"] = []string{"auth"}
		services = append(services, map[string]any{"name": "auth", "app": "auth", "tier": "M1", "containerManifest": "auth.yml"})
	}
	rel := sampleproduct.WriteManifest(t, h.KitRoot, "order/"+release, map[string]any{
		"formatVersion": 2, "product": product, "version": release, "name": "订单服务",
		"services": services,
		"artifactory": []map[string]any{
			{"id": "art-init", "type": "file", "name": "init.json", "version": "1", "service_name": "api", "path": "init.json", "size": len(raw), "checksum_sha256": sampleproduct.Checksum(string(raw))},
			{"id": "app", "type": "package", "name": "app.jar", "version": "1", "service_name": "api", "path": "app.jar", "size": len(payload), "checksum_sha256": sampleproduct.Checksum(payload)},
		},
	}, map[string]string{"auth.yml": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: auth}\n", "app.yml": "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: api}\n", "app.jar": payload, "init.json": string(raw)})
	var v version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": rel}, 201, &v)
	if len(v.Services) != len(services) || !slices.ContainsFunc(v.Services, func(svc version.ServiceSpec) bool { return svc.Name == "api" && svc.DeployMode == "dual" }) || len(v.Scripts) != 3 || len(v.Parameters) != 1 || v.Parameters[0].Key != "DB_HOST" || v.Parameters[0].Service != "api" || v.Parameters[0].TargetKind != "host" {
		t.Fatalf("registration: scripts=%d params=%v", len(v.Scripts), v.Parameters)
	}
	return v
}

// Changing the next deployment does not relocate live instances or authorize an uninstall.
func TestProductTemplateTargetSwitchPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	v := importDualVersion(t, h, "1.0", false)
	env := "/api/v1/environments/" + h.EnvID
	host := h.Agents[0].Name
	h.SeedInventory(t, site.LiveInventoryEntry{EnvID: h.EnvID, Product: v.Product, VersionID: v.ID, Version: v.Version, ServiceName: "api", TargetKey: host, TargetKind: "host", RunningReplicas: 1})
	save := func(kind string) {
		h.API(http.MethodPut, env+"/site/plan", map[string]any{
			"product": v.Product, "versionId": v.ID, "bindings": []map[string]any{{"serviceName": "api", "targetKind": kind}},
		}, 200, nil)
	}
	plan := func(scenario string, status int) []workflow.PlanItem {
		name := "目标选择 " + scenario
		if status != http.StatusOK {
			name += " 草稿"
		}
		req := map[string]any{"product": v.Product, "name": name, "scenario": scenario, "selectedServices": []string{"api"}}
		if scenario == workflow.ScenarioDeploy {
			req["targetVersionId"] = v.ID
		}
		var project workflow.Project
		h.API(http.MethodPost, env+"/delivery/projects", req, 201, &project)
		var preview workflow.DeliveryPlan
		h.API(http.MethodPost, env+"/delivery/projects/"+project.ID+"/plan", map[string]any{}, status, &preview)
		return preview.Items
	}
	ctx := t.Context()
	// 主机上填写的参数应在切换到容器后从编辑、预检和下发中一起退出。
	params := map[string]any{"versionId": v.ID, "product": v.Product, "parameters": []map[string]any{{"key": "DB_HOST", "scope": "service", "service": "api", "value": "db.internal"}}}
	save("host")
	h.API(http.MethodPut, env+"/site/plan", params, 200, nil)
	plan(workflow.ScenarioDeploy, 422)
	save("container")
	h.API(http.MethodPut, env+"/site/plan", params, 422, nil)
	check := func(kind string) {
		t.Helper()
		view, err := h.Server.Sites.GetSitePlan(ctx, h.EnvID, site.PlanSelection{Product: v.Product, VersionID: v.ID})
		if err != nil || len(view.ValidationErrors) != 0 || (len(view.Parameters) == 1) != (kind == "host") {
			t.Fatalf("%s view: %d params %v err=%v", kind, len(view.Parameters), view.ValidationErrors, err)
		}
		tx, err := h.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		target := site.ParameterTarget{VersionID: v.ID, ServiceName: "api", TargetKind: kind}
		snap, err := h.Server.Sites.FreezeParametersTx(ctx, tx, h.EnvID, v.Product, []string{v.ID}, map[site.ParameterTarget]bool{target: true})
		if err != nil {
			t.Fatal(err)
		}
		hostInputs := site.ParamsForService(snap.Plain, v.ID, "api", "host")
		containerInputs := site.ParamsForService(snap.Plain, v.ID, "api", "container")
		if _, ok := containerInputs["DB_HOST"]; ok || (hostInputs["DB_HOST"] == "db.internal") != (kind == "host") || (len(snap.Entries) == 1) != (kind == "host") {
			t.Fatalf("wrong %s snapshot scope", kind)
		}
	}
	check("container")
	items := plan(workflow.ScenarioDeploy, 200)
	if len(items) != 2 || items[0].TargetKind != "container" || items[0].Action != workflow.ActionInstall || items[0].TemplateRef != "" ||
		items[1].TargetKey != host || items[1].Action != workflow.ActionSkip || !items[1].Warning || !strings.Contains(items[1].Reason, "保留") {
		t.Fatalf("switch preview: %+v", items)
	}
	for _, scenario := range []string{workflow.ScenarioDialingTest, workflow.ScenarioRollback} {
		items = plan(scenario, 200)
		if len(items) != 1 || items[0].TargetKey != host || items[0].TargetKind != "host" {
			t.Fatalf("%s should use live targets: %+v", scenario, items)
		}
	}
	save("host")
	check("host")
}

func TestProductTemplateRollbackInputsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	old := importDualVersion(t, h, "1.0", false)
	next := importDualVersion(t, h, "2.0", false)
	env := "/api/v1/environments/" + h.EnvID
	host := h.Agents[0].Name
	for _, v := range []version.ProductVersion{old, next} {
		h.SeedInventory(t, site.LiveInventoryEntry{EnvID: h.EnvID, Product: v.Product, VersionID: v.ID, Version: v.Version, ServiceName: "api", TargetKey: host, TargetKind: "host", RunningReplicas: 1})
	}
	save := func(kind string, params ...site.ParamValueInput) {
		t.Helper()
		h.API("PUT", env+"/site/plan", site.SavePlanRequest{Product: old.Product, VersionID: old.ID, Bindings: []site.ServiceBinding{{ServiceName: "api", TargetKind: kind, Replicas: 2}}, Parameters: params}, 200, nil)
	}
	save("container")
	plan := makeRegressionPlan(t, h, version.ProductVersion{Product: old.Product}, "按主机回滚", workflow.ScenarioRollback, "api")
	check := func(ok bool) {
		t.Helper()
		var run site.PrecheckRun
		h.API("POST", env+"/site/prechecks", map[string]any{"versionId": old.ID, "projectId": plan.ProjectID}, 201, &run)
		var checked, required bool
		for _, it := range run.Items {
			if strings.HasPrefix(it.Category, "k8s") {
				t.Fatal("checked future cluster while rolling back a host")
			}
			if it.Category == "params_valid" && it.Status == site.PrecheckFailed && strings.Contains(it.Message, "DB_HOST") {
				required = true
			}
			if it.Category == "node_online" && it.TargetHost == host && it.Status == site.PrecheckPassed {
				checked = true
			}
		}
		if !checked || required == ok || run.GateSatisfied != ok {
			t.Fatalf("host=%t required=%t approved=%t, want approval=%t", checked, required, run.GateSatisfied, ok)
		}
		checkStartGate(t, h, plan.ProjectID, ok)
	}
	check(false)
	save("host", site.ParamValueInput{Key: "DB_HOST", Scope: "service", Service: "api", Value: "db.demo"})
	save("container")
	check(true)
}

func TestProjectPlanningRevisionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 2)
	v := importDualVersion(t, h, "1.0", false)
	env := "/api/v1/environments/" + h.EnvID
	save := func(agent, replicas, port int, service string) {
		t.Helper()
		h.API(http.MethodPut, env+"/site/plan", map[string]any{"product": v.Product, "versionId": v.ID,
			"bindings":   []map[string]any{{"serviceName": service, "hosts": []string{h.Agents[agent].Name}, "replicas": replicas, "port": port}},
			"parameters": []map[string]any{{"key": "DB_HOST", "scope": "service", "service": "api", "value": "db.demo"}},
		}, 200, nil)
	}
	var created workflow.Project
	h.API(http.MethodPost, env+"/delivery/projects", map[string]any{"product": v.Product, "name": "核对交付范围", "scenario": workflow.ScenarioDeploy, "targetVersionId": v.ID, "selectedServices": []string{"api"}}, 201, &created)
	url := env + "/delivery/projects/" + created.ID
	regenerate := func() workflow.DeliveryPlan {
		t.Helper()
		var plan workflow.DeliveryPlan
		h.API(http.MethodPost, url+"/plan", map[string]any{}, 200, &plan)
		return plan
	}
	review := func(ready bool) {
		t.Helper()
		var run site.PrecheckRun
		h.API(http.MethodPost, env+"/site/prechecks", map[string]any{"projectId": created.ID, "versionId": v.ID}, 201, &run)
		if !run.GateSatisfied {
			t.Fatalf("expected a valid check for the new inputs: %+v", run.Items)
		}
		var detail workflow.Project
		h.API(http.MethodGet, url, nil, 200, &detail)
		if detail.NeedsReplan == ready || slices.Contains(detail.AllowedActions, "start") != ready {
			t.Errorf("start offered for stale inputs or suppressed for identical inputs: %v want ready=%t", detail.AllowedActions, ready)
		}
		if !ready {
			h.API(http.MethodPost, url+"/actions/start", map[string]any{}, 422, nil)
		}
	}
	save(0, 1, 0, "api")
	plan := regenerate()
	if len(plan.Items) != 1 || plan.Items[0].TargetKey != h.Agents[0].Name {
		t.Fatal("expected first target")
	}
	review(true)
	save(1, 1, 0, "api")
	review(false)
	plan = regenerate()
	if len(plan.Items) != 1 || plan.Items[0].TargetKey != h.Agents[1].Name {
		t.Fatal("expected new target")
	}
	review(true)
	save(1, 1, 0, "api")
	review(true)
	save(1, 2, 0, "api")
	review(false)
	regenerate()
	save(1, 2, 27319, "api")
	review(false)
	regenerate()
	save(0, 1, 0, "outside")
	review(true)
}

// 同名 JAR 在同一台主机下发。脚本可以共用，服务目录和参数必须独立。
func TestProductTemplateSharedJarPostgres(t *testing.T) {
	t.Run("template", func(t *testing.T) { checkSharedJar(t, true) })
	t.Run("script", func(t *testing.T) { checkSharedJar(t, false) })
}

func checkSharedJar(t *testing.T, bundled bool) {
	h := sampleproduct.NewClusterHarness(t, 1)
	marker := t.TempDir()
	base := "/api/v1/environments/" + h.EnvID
	const source = "portal/1.0.0"
	script := fmt.Sprintf(`#!/bin/sh
set -eu
cd "$HIOPS_ARTIFACT_DIR"
test "$(cat app.jar)" = "$HIOPS_SERVICE"
printf '%%s' "$PROFILE" >%q/"$HIOPS_SERVICE"
`, marker)
	template, err := json.Marshal(map[string]any{
		"name": "Java 服务", "version": "1.0",
		"parameters": []map[string]any{{"key": "PROFILE", "type": "string", "required": true}},
		"steps":      []map[string]any{{"key": "launch", "type": "script", "name": "启动服务", "config": map[string]any{"scriptContent": script}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{"gateway/app.jar": "gateway", "iam/app.jar": "iam"}
	wantFiles, wantTemplates := 2, 0
	var ref, rev string
	if bundled {
		files["template.json"] = string(template)
		wantFiles, wantTemplates, ref, rev = 3, 2, "template.json", "1.0"
	} else {
		files["install.sh"] = script
		files["parameters.json"] = `[
			{"key":"PROFILE","type":"string","scope":"service","service":"iam","required":true},
			{"key":"PROFILE","type":"string","scope":"service","service":"gateway","required":true}
		]`
	}
	root := sampleproduct.WriteKitFiles(t, h.KitRoot, source, files)
	var pv version.ProductVersion
	h.API("POST", "/api/v1/system/product-versions/import", version.ImportRequest{SourcePath: source}, 201, &pv)
	if len(pv.Artifacts) != wantFiles || len(pv.Scripts) != 2 || len(pv.Parameters) != 2 || len(pv.Templates) != wantTemplates {
		t.Fatalf("files=%d scripts=%d parameters=%d templates=%d", len(pv.Artifacts), len(pv.Scripts), len(pv.Parameters), len(pv.Templates))
	}
	if err = os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	req := site.SavePlanRequest{Product: pv.Product, VersionID: pv.ID}
	names := []string{"gateway", "iam"}
	for _, name := range names {
		if bundled && pv.Templates[name].Name != "Java 服务" {
			t.Fatalf("missing %s template", name)
		}
		req.Bindings = append(req.Bindings, site.ServiceBinding{ServiceName: name, Hosts: h.AgentNames(), TargetKind: "host", Replicas: 1})
		req.Parameters = append(req.Parameters, site.ParamValueInput{Scope: "service", Service: name, Key: "PROFILE", Value: "config-" + name})
	}
	h.API("PUT", base+"/site/plan", req, 200, nil)
	plan := makeRegressionPlan(t, h, pv, "shared", workflow.ScenarioDeploy)
	h.API("POST", base+"/site/prechecks", site.RunPrecheckRequest{ProjectID: plan.ProjectID, VersionID: pv.ID}, 201, nil)
	runRegressionAction(t, h, plan.ProjectID, "start", map[string]any{})
	result := waitProjectSettled(t, h, plan.ProjectID, 25*time.Second)
	if result.Status != workflow.StatusPendingAcceptance || len(result.PlanItems) != 2 {
		t.Fatalf("project=%s items=%+v", result.Status, result.PlanItems)
	}
	for _, name := range names {
		data, err := os.ReadFile(filepath.Join(marker, name))
		if err != nil || string(data) != "config-"+name {
			t.Errorf("wrong parameters for %s: %s %v", name, data, err)
		}
		it := findPlanItem(t, result.PlanItems, name, h.AgentNames()[0])
		if it.ExecutionStatus != "succeeded" || it.TemplateRef != ref || it.TemplateVersion != rev {
			t.Errorf("%s: %s %s %s", name, it.ExecutionStatus, it.TemplateRef, it.TemplateVersion)
		}
	}
	var links, distinct int
	if err := h.DB.QueryRow(`SELECT count(*),count(DISTINCT ops_script_id) FROM delivery_version_script_links WHERE environment_id=$1 AND version_id=$2`, h.EnvID, pv.ID).Scan(&links, &distinct); err != nil || links != 2 || distinct != 1 {
		t.Fatalf("registrations=%d links=%d: %v", distinct, links, err)
	}
	h.API("POST", base+"/delivery/projects/"+plan.ProjectID+"/actions/accept", map[string]any{}, 200, nil)
}

// 已通过的预检和原执行的重试都不能把另一个产品的 api 当成本次目标。
func TestDeliveryHostOwnerPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	host := h.AgentNames()[0]
	const source = "tenant/1.0"
	sampleproduct.WriteKitFiles(t, h.KitRoot, source, map[string]string{
		"api/install.sh": "#!/bin/sh\nset -eu\ncd \"$HIOPS_ARTIFACT_DIR\"\nif ! test -f tried; then touch tried; exit 3; fi\n",
		"api/app.jar":    "host scope sample",
	})
	base := "/api/v1/environments/" + h.EnvID
	var pv version.ProductVersion
	h.API("POST", "/api/v1/system/product-versions/import", version.ImportRequest{SourcePath: source}, 201, &pv)
	h.API("PUT", base+"/site/plan", site.SavePlanRequest{Product: pv.Product, VersionID: pv.ID, Bindings: []site.ServiceBinding{
		{ServiceName: "api", Hosts: []string{host}, TargetKind: "host", Replicas: 1},
	}}, 200, nil)
	plan := makeRegressionPlan(t, h, pv, "主机归属", workflow.ScenarioDeploy)
	url := base + "/delivery/projects/" + plan.ProjectID + "/actions/"
	check := func(pass bool) {
		t.Helper()
		var pre site.PrecheckRun
		h.API("POST", base+"/site/prechecks", site.RunPrecheckRequest{ProjectID: plan.ProjectID, VersionID: pv.ID}, 201, &pre)
		n := 0
		for _, it := range pre.Items {
			if it.Category == "planning_hosts" && it.ServiceName == "api" && it.TargetHost == host && !it.Waivable && strings.Contains(it.Message, "another") {
				n++
			}
		}
		if pre.GateSatisfied != pass || pass && n != 0 || !pass && n != 1 {
			t.Fatalf("预检 pass=%t want %t, conflicts=%d: %+v", pre.GateSatisfied, pass, n, pre.Items)
		}
	}
	other := site.LiveInventoryEntry{EnvID: h.EnvID, ServiceName: "api", Product: "another", TargetKey: "other-host"}
	h.SeedInventory(t, other)
	other.ServiceName, other.TargetKey = "another-service", host
	h.SeedInventory(t, other)
	check(true)
	other.ServiceName = "api"
	h.SeedInventory(t, other)
	h.API("POST", url+"start", map[string]any{}, 422, nil)
	check(false)
	planExec(t, h.DB, `DELETE FROM delivery_live_inventory WHERE environment_id=$1 AND service_name='api' AND target_key=$2`, h.EnvID, host)
	check(true)

	// 另一个工程已经完成同产品的首次安装。即使预检通过也不能沿用原先的“首次安装”。
	same := site.LiveInventoryEntry{EnvID: h.EnvID, Product: pv.Product, ServiceName: "api", TargetKey: host, VersionID: pv.ID, Version: pv.Version, LastExecutionID: "newer-run"}
	h.SeedInventory(t, same)
	check(true)
	review := func(id string, stale bool) {
		t.Helper()
		var p workflow.Project
		h.API("GET", base+"/delivery/projects/"+id, nil, 200, &p)
		if p.NeedsReplan != stale {
			t.Errorf("%s needsReplan=%t, want %t", id, p.NeedsReplan, stale)
		}
	}
	review(plan.ProjectID, true)
	reinstall := makeRegressionPlan(t, h, pv, "覆盖安装", workflow.ScenarioDeploy)
	planExec(t, h.DB, `UPDATE delivery_live_inventory SET last_check_status='passed',last_check_at=now(),updated_at=now() WHERE environment_id=$1 AND product=$2`, h.EnvID, pv.Product)
	review(reinstall.ProjectID, false)
	same.LastExecutionID = "another-run"
	h.SeedInventory(t, same)
	review(reinstall.ProjectID, true)
	h.API("POST", url+"start", map[string]any{}, 422, nil)
	planExec(t, h.DB, `DELETE FROM delivery_live_inventory WHERE environment_id=$1 AND product=$2 AND service_name='api' AND target_key=$3`, h.EnvID, pv.Product, host)
	review(reinstall.ProjectID, true)
	review(plan.ProjectID, false)
	check(true)
	// 在内核取得实例锁后制造冲突。事务撤销也必须清除新执行、快照和锁。
	conflict := func(action, product string) {
		t.Helper()
		planExec(t, h.DB, `CREATE OR REPLACE FUNCTION claim_host_service() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
 INSERT INTO delivery_live_inventory(environment_id,product,service_name,target_key)
 VALUES(NEW.environment_id,TG_ARGV[0],NEW.service_name,NEW.target_key);
 RETURN NEW;
 END $$;
 CREATE TRIGGER late_host_owner AFTER INSERT ON exec_target_locks FOR EACH ROW EXECUTE FUNCTION claim_host_service(`+pq.QuoteLiteral(product)+`)`)
		before := planState(t, h)
		h.API("POST", url+action, map[string]any{}, 409, nil)
		if after := planState(t, h); after != before {
			t.Fatal(action + ": conflicting request left state behind")
		}
		planExec(t, h.DB, `DROP TRIGGER late_host_owner ON exec_target_locks`)
	}
	conflict("start", "another")
	conflict("start", pv.Product)
	start := runRegressionAction(t, h, plan.ProjectID, "start", map[string]any{})
	var valid bool
	if err := h.DB.QueryRow(`SELECT
  (SELECT count(*)=1 AND bool_and(service_name='api' AND target_key=$2) FROM exec_target_locks WHERE run_id=$1)
  AND (SELECT count(*)=2 AND bool_and(service_name='api' AND target_key=$2) FROM exec_targets WHERE run_id=$1)`, start.ExecutionRunID, host).Scan(&valid); err != nil || !valid {
		t.Fatalf("artifact and script targets: %t %v", valid, err)
	}
	if first := waitProjectSettled(t, h, plan.ProjectID, 25*time.Second); first.Status != workflow.StatusFailed {
		t.Fatalf("status=%s", first.Status)
	}
	conflict("retry", "another")
	conflict("retry", pv.Product)
	runRegressionAction(t, h, plan.ProjectID, "retry", map[string]any{})
	done := waitProjectSettled(t, h, plan.ProjectID, 25*time.Second)
	if done.Status != workflow.StatusPendingAcceptance || done.ExecutionRunID != start.ExecutionRunID {
		t.Fatalf("retry: %s %s", done.Status, done.ExecutionRunID)
	}
}

func TestDeliveryHostPortPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 1)
	h.AllowLocalOutbound()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/shop/api" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("ready"))
	}))
	t.Cleanup(srv.Close)
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	base := "/api/v1/environments/" + h.EnvID
	script := fmt.Sprintf(`#!/bin/sh
set -eu
test "$HIOPS_PORT" = "%d"
test "$HIOPS_PRODUCT" = "shop"
test "$HIOPS_SERVICE" = "api"
test "$ENDPOINT" = "%s/shop/api"
if [ "$HIOPS_VERSION" = "2.0" ]; then test "$EDITION" = "second"; else test "${EDITION-unset}" = "unset"; fi
`, port, srv.URL)
	type obj = map[string]any
	makeVersion := func(label string) version.ProductVersion {
		t.Helper()
		// 启动脚本内容完全相同，只有新版多传一个参数。回滚仍须使用原登记。
		params := obj{"ENDPOINT": "http://127.0.0.1:${HIOPS_PORT}/${HIOPS_PRODUCT}/${HIOPS_SERVICE}"}
		if label == "2.0" {
			params["EDITION"] = "second"
		}
		template, err := json.Marshal(obj{"name": "Java", "version": label, "steps": []obj{
			{"type": "script", "key": "prepare", "config": obj{"scriptContent": `test "$HIOPS_ACTION" != "rollback"`}},
			{"type": "script", "key": "start", "dependsOn": []string{"prepare"}, "config": obj{"scriptContent": script, "params": params}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		rel := sampleproduct.WriteManifest(t, h.KitRoot, "shop/"+label, obj{
			"formatVersion": 2, "product": "shop", "version": label, "name": "商品",
			"services": []obj{{"name": "api", "app": "shop", "templateRef": "boot", "deployTimeoutSeconds": 20, "checks": []version.CheckSpec{
				{Name: "实例健康", Kind: "http", Execution: "platform", Target: "http://127.0.0.1:${HIOPS_PORT}/${HIOPS_PRODUCT}/${HIOPS_SERVICE}", ExpectedCode: 200, ExpectedContent: "ready", TimeoutSeconds: 4},
			}}},
			"artifactory": []obj{{"id": "art-boot", "type": "file", "name": "boot.json", "version": label, "service_name": "api", "path": "boot.json", "size": len(template), "checksum_sha256": sampleproduct.Checksum(string(template))}},
		}, map[string]string{"boot.json": string(template)})
		var pv version.ProductVersion
		h.API("POST", "/api/v1/system/product-versions/import", version.ImportRequest{SourcePath: rel}, 201, &pv)
		return pv
	}
	save := func(pv version.ProductVersion, n int) {
		t.Helper()
		h.API("PUT", base+"/site/plan", site.SavePlanRequest{Product: pv.Product, VersionID: pv.ID, Bindings: []site.ServiceBinding{
			{ServiceName: "api", Hosts: h.AgentNames(), Port: n, TargetKind: "host", Replicas: 1},
		}}, 200, nil)
	}
	run := func(pv version.ProductVersion, scenario string) {
		t.Helper()
		if scenario == workflow.ScenarioDeploy {
			save(pv, port)
		}
		plan := makeRegressionPlan(t, h, pv, scenario+" port "+pv.Version, scenario)
		if len(plan.Items) != 1 || plan.Items[0].Port != port {
			t.Fatalf("plan %s %+v", scenario, plan.Items)
		}
		var pre site.PrecheckRun
		h.API("POST", base+"/site/prechecks", site.RunPrecheckRequest{ProjectID: plan.ProjectID, VersionID: pv.ID}, 201, &pre)
		if !pre.GateSatisfied {
			t.Fatalf("precheck %s: %+v", scenario, pre.Items)
		}
		runRegressionAction(t, h, plan.ProjectID, "start", obj{})
		// 下个工程改动规划，不得改变本批次的启动参数或验证地址。
		save(pv, 1)
		done := waitProjectSettled(t, h, plan.ProjectID, 20*time.Second)
		if done.Status != workflow.StatusPendingVerification {
			t.Fatalf("deployment %s: %s %+v", scenario, done.Status, done.PlanItems)
		}
		verified := verifyAndWaitSettled(t, h, plan.ProjectID, 20*time.Second)
		if verified.Status != workflow.StatusPendingAcceptance {
			t.Fatalf("verification %s: %s %+v", scenario, verified.Status, verified.PlanItems)
		}
		live, err := h.Server.Sites.ListLiveInventory(t.Context(), h.EnvID, pv.Product, "api")
		if err != nil || len(live) != 1 || live[0].Port != port || live[0].VersionID != pv.ID || live[0].LastCheckStatus != "passed" {
			t.Fatalf("live=%+v err=%v", live, err)
		}
		h.API("POST", base+"/delivery/projects/"+plan.ProjectID+"/actions/accept", obj{}, 200, nil)
	}
	first := makeVersion("1.0")
	save(first, 0)
	var missing site.PrecheckRun
	h.API("POST", base+"/site/prechecks", site.RunPrecheckRequest{VersionID: first.ID}, 201, &missing)
	if missing.GateSatisfied || !slices.ContainsFunc(missing.Items, func(i site.PrecheckItem) bool {
		return i.Category == "planning_hosts" && strings.Contains(i.Message, "HIOPS_PORT")
	}) {
		t.Fatalf("missing service port: %+v", missing.Items)
	}
	run(first, workflow.ScenarioDeploy)
	run(makeVersion("2.0"), workflow.ScenarioDeploy)
	run(first, workflow.ScenarioRollback)
	changed := makeRegressionPlan(t, h, first, "port-only", workflow.ScenarioUpgrade)
	if len(changed.Items) != 1 || changed.Items[0].Action != workflow.ActionUpgrade || changed.Items[0].Port != 1 {
		t.Fatalf("port-only upgrade skipped: %+v", changed.Items)
	}
}
