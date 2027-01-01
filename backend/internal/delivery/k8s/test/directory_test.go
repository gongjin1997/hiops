package k8s_test

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/testkit/sampleproduct"
)

// 同一个交付目录，第一次走 PostgreSQL 和真实节点，第二次换到集群接口。
// 不再读取交付源，不要求重发数据库、清理旧主机或重复登记脚本。
func TestDirectoryDeploymentTargetsPostgres(t *testing.T) {
	type obj = map[string]any
	h := sampleproduct.NewClusterHarness(t, 1)
	h.AllowLocalOutbound()
	env := "/api/v1/environments/" + h.EnvID
	_, _, schema := h.RegisterProductConnection(h.EnvID, "orders-db")
	marker := filepath.Join(t.TempDir(), "orders-installed")
	const source = "orders/1.0.0"
	const payload = "orders-demo-1"
	script := fmt.Sprintf(`#!/bin/sh
set -eu
cd "$HIOPS_ARTIFACT_DIR"
test "$(cat orders.jar)" = 'orders-demo-1'
test "$SITE_NAME" = "orders-site"
test "$JAVA_PROFILE" = "onsite"
test -z "${IMAGE_TAG+x}"
test ! -e %[1]q
printf 'ready' >%[1]q
`, marker)
	root := sampleproduct.WriteKitFiles(t, h.KitRoot, source, map[string]string{
		"parameters.json": `[
           {"key":"SITE_NAME","scope":"environment","type":"string","required":true},
           {"key":"JAVA_PROFILE","scope":"service","service":"api","targetKind":"host","type":"string","required":true},
           {"key":"IMAGE_TAG","scope":"service","service":"api","targetKind":"container","type":"string","required":true}
        ]`,
		"orders-db/init.sql":     "CREATE TABLE delivery_probe AS SELECT 17 AS value;",
		"orders-db/rollback.sql": "DROP TABLE delivery_probe;",
		"api/orders.jar":         payload, "api/install.sh": script,
		"api/checks.json": `[{"name":"订单工作负载","kind":"workload"}]`,
		"api/deployment.yaml": `apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: orders
  namespace: backend
spec:
  replicas: 1
  selector:
    matchLabels: {app: orders}
  template:
    metadata:
      labels: {app: orders}
    spec:
      containers:
        - name: api
          image: example.org/orders/api:${IMAGE_TAG}
`,
	})
	var v version.ProductVersion
	h.API("POST", "/api/v1/system/product-versions/import", version.ImportRequest{SourcePath: source}, 201, &v)
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	cluster := sampleproduct.NewKubernetes(t, "test-orders")
	deliver := func(binding site.ServiceBinding, services []string) {
		t.Helper()
		var p workflow.Project
		h.API("POST", env+"/delivery/projects", obj{"name": "订单 " + binding.TargetKind, "product": v.Product, "scenario": workflow.ScenarioDeploy, "targetVersionId": v.ID, "selectedServices": services}, 201, &p)
		project := env + "/delivery/projects/" + p.ID
		params := []site.ParamValueInput{
			{Key: "SITE_NAME", Scope: "environment", Value: "orders-site"},
			{Key: "JAVA_PROFILE", Scope: "service", Service: "api", Value: "onsite"},
		}
		if binding.TargetKind == "container" {
			params = []site.ParamValueInput{{Key: "IMAGE_TAG", Scope: "service", Service: "api", Value: "orders-v1"}}
		}
		h.API("PUT", env+"/site/plan", site.SavePlanRequest{
			Parameters: params,
			ProjectID:  p.ID, Product: v.Product, VersionID: v.ID, Bindings: []site.ServiceBinding{binding},
		}, 200, nil)
		if binding.TargetKind == "container" {
			adoptLatestPendingManifest(t, h, h.EnvID, "orders", "api")
		}
		var plan workflow.DeliveryPlan
		h.API("POST", project+"/plan", obj{}, 200, &plan)
		if len(plan.Items) != 2 {
			t.Fatalf("%s items: %+v", binding.TargetKind, plan.Items)
		}
		if binding.TargetKind == "host" && (plan.Items[0].TargetKind != "database" || plan.Items[1].TargetKind != "host") {
			t.Fatalf("expected database then host: %+v", plan.Items)
		}
		if binding.TargetKind == "container" && (plan.Items[0].TargetKind != "container" || plan.Items[1].TargetKind != "host" || plan.Items[1].Action != workflow.ActionSkip) {
			t.Fatalf("expected container, keep previous host: %+v", plan.Items)
		}
		var report site.PrecheckRun
		h.API("POST", env+"/site/prechecks", obj{"projectId": p.ID, "versionId": v.ID}, 201, &report)
		if !report.GateSatisfied {
			t.Fatalf("precheck: %+v", report.Items)
		}
		if slices.ContainsFunc(report.Items, func(row site.PrecheckItem) bool { return row.Category == "artifact_stage" }) != (binding.TargetKind == "host") {
			t.Fatalf("staging scope for %s", binding.TargetKind)
		}
		h.API("POST", project+"/actions/start", obj{}, 202, nil)
		result := advanceUntilProjectSettled(t, h, h.EnvID, p.ID, 30*time.Second)
		h.API("GET", project, nil, 200, &p)
		if binding.TargetKind == "container" {
			if p.Status != workflow.StatusPendingVerification || p.Summary == nil || p.Summary.ChecksPending != 1 {
				t.Fatalf("workload status=%s summary=%+v", p.Status, p.Summary)
			}
			h.API("POST", project+"/actions/verify", obj{}, 202, nil)
			advanceUntilProjectSettled(t, h, h.EnvID, p.ID, 15*time.Second)
			h.API("GET", project, nil, 200, &p)
			d := p.PlanItems[0].CheckDetails
			if p.Status != workflow.StatusPendingAcceptance || p.Summary == nil || p.Summary.ChecksPassed != 1 ||
				d == nil || len(d.Checks) != 1 || d.Checks[0].Target != "StatefulSet/backend/orders" || !d.Checks[0].Passed {
				t.Fatalf("checks status=%s result=%+v", p.Status, d)
			}
		} else {
			if result["status"] != workflow.StatusPendingAcceptance || p.CurrentStep != "accept" || p.Summary == nil || !p.Summary.CanAccept ||
				p.Summary.ChecksUnconfig != len(services) || p.Summary.ChecksPassed != 0 || p.Summary.ChecksPending != 0 ||
				p.VerifyRunID != "" || slices.Contains(p.AllowedActions, "verify") || !slices.Contains(p.AllowedActions, "accept") {
				t.Fatalf("%s no checks: %s, current=%s, actions=%v, summary=%+v", binding.TargetKind, p.Status, p.CurrentStep, p.AllowedActions, p.Summary)
			}
			h.API("POST", project+"/actions/verify", obj{}, 409, nil)
		}
		var receipt workflow.AcceptanceReport
		h.API("POST", project+"/actions/accept", obj{}, 200, &receipt)
		t.Logf("%s delivery accepted, version=%s", binding.TargetKind, v.Version)
	}
	deliver(site.ServiceBinding{ServiceName: "api", TargetKind: "host", Hosts: h.AgentNames(), Replicas: 1}, []string{"orders-db", "api"})
	if data, err := os.ReadFile(marker); err != nil || string(data) != "ready" {
		t.Fatalf("agent marker: %v", err)
	}
	var value int
	if err := h.DB.QueryRow(`SELECT value FROM "` + schema + `".delivery_probe`).Scan(&value); err != nil || value != 17 {
		t.Fatalf("database: %d %v", value, err)
	}
	h.API("PUT", env+"/integrations/k8s_cluster", obj{"enabled": true, "config": obj{
		"apiServer": cluster.URL(), "namespace": "orders", "rolloutTimeoutSeconds": 10,
	}, "credentials": obj{"bearerToken": "test-orders"}}, 200, nil)
	deliver(site.ServiceBinding{ServiceName: "api", TargetKind: "container", Replicas: 2}, []string{"api"})
	if deployed, ok := cluster.Object("StatefulSet", "backend", "orders"); !ok || !strings.Contains(fmt.Sprint(deployed["spec"]), "example.org/orders/api:orders-v1") {
		t.Fatal("expected StatefulSet with environment image tag")
	}
	var kinds string
	if err := h.DB.QueryRow(`SELECT string_agg(target_kind,',' ORDER BY target_kind) FROM delivery_live_inventory WHERE environment_id=$1 AND product=$2 AND version_id=$3`, h.EnvID, v.Product, v.ID).Scan(&kinds); err != nil || kinds != "container,database,host" {
		t.Fatalf("inventory: %q %v", kinds, err)
	}
	// 独立调测复用现网下发结果。主机与数据库不应有检查，容器异常先失败，恢复后可重测。
	var dial workflow.Project
	h.API("POST", env+"/delivery/projects", obj{"name": "订单复查", "product": v.Product, "scenario": workflow.ScenarioDialingTest}, 201, &dial)
	path := env + "/delivery/projects/" + dial.ID
	h.API("POST", path+"/plan", obj{}, 200, nil)
	for _, stalled := range []bool{true, false} {
		cluster.SetStallName("orders", stalled)
		h.API("POST", path+"/actions/verify", obj{}, 202, nil)
		advanceUntilProjectSettled(t, h, h.EnvID, dial.ID, 15*time.Second)
		var current workflow.Project
		h.API("GET", path, nil, 200, &current)
		sum := current.Summary
		if sum == nil || sum.ChecksUnconfig != 2 || stalled && (current.Status != workflow.StatusVerifyFailed || sum.ChecksFailed != 1) ||
			!stalled && (current.Status != workflow.StatusPendingAcceptance || sum.ChecksPassed != 1) {
			t.Fatalf("recheck stalled=%t status=%s summary=%+v items=%+v", stalled, current.Status, sum, current.PlanItems)
		}
	}
}

// 同一个版本里的两个双模式服务，分别用主机和容器。只改另一边的文件、检查项不能导致重发。
func TestUpgradeByDeploymentTargetPostgres(t *testing.T) {
	type obj = map[string]any
	h := sampleproduct.NewClusterHarness(t, 1)
	h.AllowLocalOutbound()
	env := "/api/v1/environments/" + h.EnvID
	cluster := sampleproduct.NewKubernetes(t, "test-orders")
	h.API("PUT", env+"/integrations/k8s_cluster", obj{"enabled": true, "config": obj{"apiServer": cluster.URL(), "namespace": "orders"}, "credentials": obj{"bearerToken": "test-orders"}}, 200, nil)
	const manifest = `apiVersion: apps/v1
kind: Deployment
metadata:
  name: %s
spec:
  replicas: 1
  selector:
    matchLabels:
      app: orders
  template:
    metadata:
      labels:
        app: orders
    spec:
      containers:
      - name: api
        image: example.org/orders/api:%s
`
	install := "#!/bin/sh\nexit 0\n"
	load := func(release, file, apiJar string) version.ProductVersion {
		source := "orders/" + release
		sampleproduct.WriteKitFiles(t, h.KitRoot, source, map[string]string{
			"parameters.json": `[{"key":"IMAGE_TAG","scope":"service","service":"web","targetKind":"container","type":"string","required":true},{"key":"OTHER","scope":"environment","type":"string"}]`,
			"api/" + file:     apiJar, "api/install.sh": install,
			"api/deployment.yaml": fmt.Sprintf(manifest, "api", release),
			"api/checks.json":     fmt.Sprintf(`[{"name":"检查 %s","kind":"workload"}]`, release),
			"web/web.jar":         release, "web/install.sh": install + "# " + release,
			"web/deployment.yaml": fmt.Sprintf(manifest, "web", "${IMAGE_TAG}"),
			"web/checks.json":     fmt.Sprintf(`[{"name":"检查 %s","kind":"tcp","targetKind":"host","target":"localhost:8080"}]`, release),
		})
		var v version.ProductVersion
		h.API("POST", "/api/v1/system/product-versions/import", version.ImportRequest{SourcePath: source}, 201, &v)
		return v
	}
	v1, v2, v3 := load("1.0", "api.jar", "jar-1"), load("1.1", "api.jar", "jar-1"), load("1.2", "api.jar", "jar-2")
	bind := func(v version.ProductVersion, replicas int, tag string) {
		h.API("PUT", env+"/site/plan", site.SavePlanRequest{Product: v.Product, VersionID: v.ID,
			Bindings:   []site.ServiceBinding{{ServiceName: "api", TargetKind: "host", Hosts: h.AgentNames(), Replicas: 1}, {ServiceName: "web", TargetKind: "container", Replicas: replicas}},
			Parameters: []site.ParamValueInput{{Scope: "service", Service: "web", Key: "IMAGE_TAG", Value: tag}},
		}, 200, nil)
	}
	seq := 0
	var projectPath string
	plan := func(v version.ProductVersion, force ...string) map[string]workflow.PlanItem {
		t.Helper()
		var p workflow.Project
		seq++
		h.API("POST", env+"/delivery/projects", obj{"name": fmt.Sprintf("升级 %s-%d", v.Version, seq), "product": v.Product, "scenario": workflow.ScenarioUpgrade, "targetVersionId": v.ID, "forceReinstallServices": append([]string{}, force...)}, 201, &p)
		var result workflow.DeliveryPlan
		projectPath = env + "/delivery/projects/" + p.ID
		h.API("POST", projectPath+"/plan", obj{}, 200, &result)
		out := map[string]workflow.PlanItem{}
		for _, it := range result.Items {
			if it.PlanIssue != "" {
				t.Fatal(it.PlanIssue)
			}
			out[it.ServiceName] = it
		}
		if len(out) != 2 {
			t.Fatal(len(out))
		}
		return out
	}
	bind(v1, 1, "first")
	adoptLatestPendingManifest(t, h, h.EnvID, v1.Product, "web")
	start := plan(v1)
	for _, it := range start {
		if it.Action != workflow.ActionInstall || it.ArtifactDigest == "" {
			t.Fatalf("%s: %s %s", it.ServiceName, it.Action, it.Reason)
		}
		h.SeedInventory(t, site.LiveInventoryEntry{EnvID: h.EnvID, Product: v1.Product, ServiceName: it.ServiceName, TargetKey: it.TargetKey, TargetKind: it.TargetKind, VersionID: v1.ID, Version: v1.Version, ArtifactDigest: it.ArtifactDigest, RunningReplicas: 1})
	}
	for _, v := range []version.ProductVersion{v1, v2} {
		for _, it := range plan(v) {
			if it.Action != workflow.ActionSkip || len(it.DiffCategories) > 0 {
				t.Errorf("%s/%s unchanged: %s %s", v.Version, it.ServiceName, it.Action, it.Reason)
			}
		}
	}
	// 未执行的跳过项仍是本次决策的一部分。改动实际影响渲染的值才要求重算。
	review := func(want bool) {
		t.Helper()
		var p workflow.Project
		h.API("GET", projectPath, nil, 200, &p)
		if p.NeedsReplan != want {
			t.Errorf("needsReplan=%t, want %t", p.NeedsReplan, want)
		}
	}
	review(false)
	h.API("PUT", env+"/site/plan", site.SavePlanRequest{Product: v2.Product, VersionID: v2.ID, Parameters: []site.ParamValueInput{{Scope: "environment", Key: "OTHER", Value: "unused"}}}, 200, nil)
	review(false)
	bind(v2, 1, "other")
	review(true)
	var report site.PrecheckRun
	h.API("POST", env+"/site/prechecks", obj{"projectId": strings.TrimPrefix(projectPath, env+"/delivery/projects/"), "versionId": v2.ID}, 201, &report)
	if !report.GateSatisfied {
		t.Fatalf("precheck: %+v", report.Items)
	}
	resp := h.DoRaw("POST", projectPath+"/actions/start", obj{}, nil)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 422 || !strings.Contains(string(body), "plan_stale") {
		t.Errorf("stale skip: %d %s", resp.StatusCode, body)
	}
	bind(v2, 1, "first")
	review(false)
	renamed := plan(load("1.3", "orders.jar", "jar-1"))
	if it := renamed["api"]; it.Action != workflow.ActionUpgrade || !slices.Equal(it.DiffCategories, []string{"制品"}) || renamed["web"].Action != workflow.ActionSkip {
		t.Fatalf("rename: %s %s, web %s", it.Action, it.Reason, renamed["web"].Action)
	}
	for _, it := range plan(v2, "api", "web") {
		if it.Action != workflow.ActionUpgrade || !it.Reinstall {
			t.Errorf("%s not forced: %s", it.ServiceName, it.Action)
		}
	}
	for _, r := range []struct {
		count int
		tag   string
	}{{2, "first"}, {1, "next"}} {
		bind(v3, r.count, r.tag)
		changed := plan(v3)
		if it := changed["api"]; it.Action != workflow.ActionUpgrade || !slices.Equal(it.DiffCategories, []string{"制品"}) {
			t.Errorf("API upgrade: %s %s", it.Action, it.Reason)
		}
		if it := changed["web"]; it.Action != workflow.ActionUpgrade || it.RenderDigest == start["web"].RenderDigest || !slices.Equal(it.DiffCategories, []string{"容器渲染结果"}) {
			t.Errorf("web upgrade: %s %s", it.Action, it.Reason)
		}
	}
}
