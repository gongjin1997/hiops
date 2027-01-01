package workflow_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/environment/dbconn"
	"hiops/internal/testkit/sampleproduct"
)

func TestSiteDatabasePlanPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	base := "/api/v1/environments/" + h.EnvID
	const (
		first  = "现场/甲"
		second = "现场乙"
		name   = "业务库"
	)
	h.RegisterProductConnection("main", "不能用")
	_, _, a := h.RegisterProductConnection(h.EnvID, first)
	_, _, b := h.RegisterProductConnection(h.EnvID, second)
	build := func(product, v string) version.ProductVersion {
		t.Helper()
		files := map[string]string{}
		var artifacts, services []map[string]any
		for i, svc := range []string{"orders", "stock", "summary"} {
			conn := name
			if i == 2 {
				conn = "报表库"
			}
			up, down := svc+".sql", svc+"-undo.sql"
			files[up] = fmt.Sprintf("CREATE TABLE IF NOT EXISTS changes(s text,v text); INSERT INTO changes VALUES ('%s','%s');", svc, v)
			files[down] = fmt.Sprintf("DELETE FROM changes WHERE s='%s' AND v='%s';", svc, v)
			artifacts = append(artifacts, map[string]any{"id": svc, "type": "sql", "name": up, "service_name": svc, "version": v, "path": up, "checksum_sha256": sampleproduct.Checksum(files[up]), "size": len(files[up])})
			services = append(services, map[string]any{"name": svc, "app": product, "tier": "M1", "connection": conn, "artifactRefs": []string{svc}, "sqlFile": up, "sqlVersion": v, "sqlRollbackFile": down,
				"checks": []map[string]any{{"name": "连通检查", "kind": "connection", "execution": "platform", "timeoutSeconds": 5}}})
		}
		rel := sampleproduct.WriteManifest(t, h.KitRoot, product+"/"+v, map[string]any{
			"formatVersion": 2, "product": product, "version": v, "name": "数据库选择",
			"connections": []map[string]string{{"name": name}, {"name": "报表库"}},
			"services":    services, "artifactory": artifacts,
		}, files)
		var pv version.ProductVersion
		h.API("POST", "/api/v1/system/product-versions/import", map[string]string{"sourcePath": rel}, 201, &pv)
		return pv
	}
	v1, v2 := build("warehouse", "1.0.0"), build("warehouse", "1.1.0")
	selectDB := func(p string, logical, actual string, rev int64, want int) site.SitePlanView {
		t.Helper()
		var view site.SitePlanView
		req := site.SavePlanRequest{ProjectID: p, Product: v1.Product, VersionID: v1.ID, Databases: []site.DatabaseChoice{{Name: logical, Connection: actual, Revision: rev}}}
		if want == 200 {
			h.API("PUT", base+"/site/plan", req, want, &view)
		} else {
			h.API("PUT", base+"/site/plan", req, want, nil)
		}
		return view
	}
	selected := []string{"orders", "stock"}
	stale := makeRegressionPlan(t, h, v1, "stale", workflow.ScenarioDeploy, selected...)
	selectDB(stale.ProjectID, name, "不能用", 0, 422)
	selectDB(stale.ProjectID, "报表库", first, 0, 422)
	view := selectDB(stale.ProjectID, name, first, 0, 200)
	if len(view.Databases) != 1 || view.Databases[0].Connection != first || !view.Databases[0].Registered || view.Databases[0].Revision != 1 {
		t.Fatalf("shared database: %+v", view.Databases)
	}
	selectDB("", name, second, 0, 409)
	selectDB("", name, second, 2, 409)
	batch := func(another site.DatabaseChoice, code int) {
		t.Helper()
		h.API("PUT", base+"/site/plan", site.SavePlanRequest{Product: v1.Product, VersionID: v1.ID, Databases: []site.DatabaseChoice{
			{Name: "报表库", Connection: second}, another,
		}}, code, nil)
	}
	batch(site.DatabaseChoice{Name: "报表库", Connection: first}, 422)
	batch(site.DatabaseChoice{Name: name, Connection: second}, 409)
	batch(site.DatabaseChoice{Name: name, Connection: first, Revision: 1}, 200)
	other := build("other", "1.0.0")
	h.RegisterProductConnection("main", name) // 另一个环境的同名登记不能补齐本环境。
	view = site.SitePlanView{}
	h.API("GET", base+"/site/plan?versionId="+other.ID, nil, 200, &view)
	if len(view.Databases) != 2 || view.Databases[0].Revision != 0 || view.Databases[0].Registered {
		t.Fatal("product selection leaked")
	}
	check := func(plan workflow.DeliveryPlan, pv version.ProductVersion, expected ...string) {
		t.Helper()
		var report site.PrecheckRun
		h.API("POST", base+"/site/prechecks", site.RunPrecheckRequest{VersionID: pv.ID, ProjectID: plan.ProjectID}, 201, &report)
		var actual []string
		for _, item := range report.Items {
			if item.Category == "connectivity_db" {
				actual = append(actual, item.CheckName)
			}
		}
		for i, s := range expected {
			expected[i] = "数据库连接检查（" + s + "）"
		}
		slices.Sort(expected)
		slices.Sort(actual)
		if !report.GateSatisfied || !slices.Equal(actual, expected) {
			t.Fatalf("checks %v, expected %v, gate=%v", actual, expected, report.GateSatisfied)
		}
	}
	check(stale, v1, first)
	var conflict struct{ Error struct{ Code string } }
	h.API("POST", base+"/delivery/projects/"+stale.ProjectID+"/actions/start", map[string]any{}, 422, &conflict)
	if conflict.Error.Code != "plan_stale" {
		t.Fatal(conflict.Error.Code)
	}
	execute := func(pv version.ProductVersion, title, scenario string, targets ...string) {
		t.Helper()
		plan := makeRegressionPlan(t, h, pv, title, scenario, selected...)
		check(plan, pv, slices.Clone(targets)...)
		if plan.ExecutableCount != len(selected)*len(targets) {
			t.Fatalf("%s executable: %d", title, plan.ExecutableCount)
		}
		runRegressionAction(t, h, plan.ProjectID, "start", map[string]any{})
		p := waitProjectSettled(t, h, plan.ProjectID, 20*time.Second)
		if p.Status != workflow.StatusPendingVerification {
			t.Fatalf("%s deploy: %s", title, p.Status)
		}
		if title == "甲升级" {
			selectDB("", name, second, 2, 200)
		}
		p = verifyAndWaitSettled(t, h, p.ID, 20*time.Second)
		if p.Status != workflow.StatusPendingAcceptance {
			t.Fatalf("%s verify: %s", title, p.Status)
		}
		seen := map[string]bool{}
		for _, target := range targets {
			for _, svc := range selected {
				it := findPlanItem(t, p.PlanItems, svc, dbconn.TargetKey(pv.Product, target))
				if it.ExecutionStatus != "succeeded" || it.CheckStatus != "passed" || len(it.Attempts) != 1 || it.ExecutionStepID == "" || seen[it.ExecutionStepID] {
					t.Fatalf("%s/%s/%s: %s %s attempts=%d", title, svc, target, it.ExecutionStatus, it.CheckStatus, len(it.Attempts))
				}
				seen[it.ExecutionStepID] = true
			}
		}
		h.API("POST", base+"/delivery/projects/"+p.ID+"/actions/accept", map[string]any{}, 200, nil)
	}
	count := func(schema string, want int) {
		t.Helper()
		var n int
		if err := h.DB.QueryRow(`SELECT count(*) FROM ` + schema + `.changes`).Scan(&n); err != nil || n != want {
			t.Fatalf("rows=%d expected=%d: %v", n, want, err)
		}
	}
	// 从规划登记一次即可执行两个服务。无需另存映射，原产品的显式选择仍然优先。
	_, _, shared := h.RegisterProductConnection(h.EnvID, name)
	view = site.SitePlanView{}
	h.API("GET", base+"/site/plan?versionId="+other.ID, nil, 200, &view)
	if len(view.Databases) != 2 || view.Databases[0].Name != name || view.Databases[0].Connection != name || view.Databases[0].Revision != 0 || !view.Databases[0].Registered || view.Databases[1].Registered {
		t.Fatalf("unexpected connection choices after registration: %+v", view.Databases)
	}
	execute(other, "同名部署", workflow.ScenarioDeploy, name)
	count(shared, 2)
	execute(v1, "甲部署", workflow.ScenarioDeploy, first)
	execute(v2, "甲升级", workflow.ScenarioUpgrade, first)
	count(a, 4)
	execute(v1, "乙部署", workflow.ScenarioDeploy, second)
	execute(v2, "乙升级", workflow.ScenarioUpgrade, second)
	count(a, 4)
	count(b, 4)
	execute(v1, "两库回退", workflow.ScenarioRollback, first, second)
	count(a, 2)
	count(b, 2)
	count(shared, 2)
}
