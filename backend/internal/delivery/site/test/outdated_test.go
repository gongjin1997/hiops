package site_test

import (
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/testkit/sampleproduct"
)

// 部署以后又改了参数，规划里要写明哪些服务还在用旧值；改回原值、重新部署过、别的产品改的都不算。
func TestSitePlanOutdatedServicesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := h.DB.ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	save := func(product string, params ...site.ParamValueInput) {
		t.Helper()
		if _, err := h.Server.Sites.SaveSitePlan(t.Context(), h.EnvID, site.SavePlanRequest{Product: product, Parameters: params}, "u", "u", "user"); err != nil {
			t.Fatal(err)
		}
	}
	check := func(step string, want map[string]string) {
		t.Helper()
		var view site.SitePlanView
		h.API("GET", "/api/v1/environments/"+h.EnvID+"/site/plan?product=erp", nil, 200, &view)
		got := map[string]string{}
		for _, s := range view.Outdated {
			for _, key := range s.Changed {
				got[s.Service] += s.VersionID + ":" + key + " "
			}
		}
		if len(got) != len(want) {
			t.Fatalf("%s: got %v, want %v", step, got, want)
		}
		for service, keys := range want {
			if got[service] != keys {
				t.Fatalf("%s: got %v, want %v", step, got, want)
			}
		}
	}
	param := func(key, value, service string) site.ParamValueInput {
		scope := "environment"
		if service != "" {
			scope = "service"
		}
		return site.ParamValueInput{Key: key, Value: value, Scope: scope, Service: service}
	}
	secret := param("TOKEN", "one", "web")
	secret.Sensitive = true

	save("erp", param("HOST", "a", ""), param("PORT", "1", "api"), secret)
	check("没有部署过", nil)
	exec(`INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status)
 VALUES('p1',$1,'one','erp','deploy','accepted'),('p2',$1,'two','erp','deploy','accepted'),('other','main','x','erp','deploy','accepted')`, h.EnvID)
	exec(`INSERT INTO delivery_v2_param_snapshots(id,project_id,created_at,digest,values_enc)
 VALUES('s1','p1',clock_timestamp(),'d1','-'),('foreign','other',now()+interval '1 day','d1','-')`)
	exec(`INSERT INTO delivery_live_inventory(environment_id,service_name,target_key,target_kind,product,version,version_id,param_snapshot_digest)
 VALUES($1,'api','app-01','host','erp','1','v1','d1'),($1,'api','app-02','host','erp','1','v1','d1'),
 ($1,'web','app-01','host','erp','1','v1','d1'),($1,'old','app-01','host','erp','1','v1','')`, h.EnvID)
	exec(`INSERT INTO exec_runs(id,environment_id,kind,source_ref,status)
 VALUES('run1',$1,'delivery_plan','p1','succeeded'),('run2',$1,'delivery_plan','p2','succeeded')`, h.EnvID)
	// 只更新本次执行覆盖的实例，其他实例继续指向上一批次。
	deploy := func(run string) {
		t.Helper()
		exec(`UPDATE delivery_live_inventory SET last_execution_id=$2
 WHERE environment_id=$1 AND param_snapshot_digest=CASE $2 WHEN 'run1' THEN 'd1' ELSE 'd2' END`, h.EnvID, run)
		exec(`INSERT INTO delivery_v2_plan_items(id,project_id,environment_id,service_name,target_key,target_kind,action,
 to_version_id,execution_id,param_snapshot_id,execution_status)
 SELECT x.id||l.service_name||l.target_key,x.source_ref,l.environment_id,l.service_name,l.target_key,l.target_kind,'install',
 l.version_id,x.id,s.id,'succeeded'
 FROM delivery_live_inventory l JOIN exec_runs x ON x.id=l.last_execution_id AND x.environment_id=l.environment_id
 JOIN delivery_v2_param_snapshots s ON s.project_id=x.source_ref AND s.digest=l.param_snapshot_digest
 WHERE l.environment_id=$1 AND x.id=$2`, h.EnvID, run)
	}
	deploy("run1")
	check("刚部署完", nil)

	save("erp", param("PORT", "2", "api"))
	save("other", param("HOST", "z", ""))
	check("只改了一个服务的参数", map[string]string{"api": "v1:PORT "})
	save("erp", param("PORT", "1", "api"))
	check("改回原值", nil)
	save("erp", param("HOST", "b", ""), param("PORT", "1", "api"))
	check("环境参数影响每个服务", map[string]string{"api": "v1:HOST ", "web": "v1:HOST "})
	secret.Value = "two"
	save("erp", secret)
	check("敏感参数改过就算", map[string]string{"api": "v1:HOST ", "web": "v1:HOST v1:TOKEN "})

	exec(`INSERT INTO delivery_v2_param_snapshots(id,project_id,created_at,digest,values_enc)
 VALUES('unused','p2',clock_timestamp(),'d1','-')`)
	check("别的工程产生相同摘要，不能抹掉尚未部署的参数", map[string]string{"api": "v1:HOST ", "web": "v1:HOST v1:TOKEN "})

	save("erp", param("HOST", "fixed", "web"))
	exec(`INSERT INTO delivery_v2_param_snapshots(id,project_id,created_at,digest,values_enc)
 VALUES('s2','p2',clock_timestamp(),'d2','-')`)
	exec(`UPDATE delivery_live_inventory SET param_snapshot_digest='d2' WHERE environment_id=$1 AND service_name='web'`, h.EnvID)
	exec(`UPDATE delivery_live_inventory SET param_snapshot_digest='d2',version_id='v2',version='2' WHERE environment_id=$1 AND target_key='app-02'`, h.EnvID)
	deploy("run2")
	check("一个服务重新部署过，另一个只换了一台", map[string]string{"api": ":HOST "})
	save("erp", param("HOST", "a", ""))
	check("改回第一批的值后，第二批仍需部署，服务自有参数覆盖同名环境参数", map[string]string{"api": ":HOST "})
	save("erp", param("HOST", "b", ""))
	check("改回第二批的值后，第一批仍需部署", map[string]string{"api": ":HOST "})
	exec(`INSERT INTO delivery_product_versions(id,product,version,manifest_sha256) VALUES('v1','erp','1','manifest');
 INSERT INTO delivery_version_services(id,version_id,service_name) VALUES ('web','v1','web');
 INSERT INTO delivery_version_params(id,version_id,param_key,scope,service_name,target_kind)
 VALUES('image','v1','IMAGE_TAG','service','web','container');
 INSERT INTO delivery_version_params(id,version_id,param_key,scope,default_value)
 VALUES('lang','v1','LANG','environment','zh-CN')`)
	save("erp", param("LANG", "zh-CN", ""), param("IMAGE_TAG", "new", "web"))
	check("显式保存同一个版本默认值与修改容器专用参数不影响 web 的主机部署", map[string]string{"api": ":HOST :LANG "})
	var selected site.SitePlanView
	h.API("GET", "/api/v1/environments/"+h.EnvID+"/site/plan?versionId=v1", nil, 200, &selected)
	if len(selected.Outdated) > 0 {
		t.Fatalf("所选版本中不能带出混合版本或其他方式的实例：%+v", selected.Outdated)
	}
	save("erp", param("LANG", "en", ""))
	h.API("GET", "/api/v1/environments/"+h.EnvID+"/site/plan?versionId=v1", nil, 200, &selected)
	if len(selected.Outdated) != 1 || selected.Outdated[0].Service != "web" || len(selected.Outdated[0].Changed) != 1 || selected.Outdated[0].Changed[0] != "LANG" {
		t.Fatalf("所选版本没有准确列出已变化的参数：%+v", selected.Outdated)
	}
}
