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

	exec(`INSERT INTO delivery_v2_param_snapshots(id,project_id,created_at,digest,values_enc) VALUES('s2','p2',clock_timestamp(),'d2','-')`)
	exec(`UPDATE delivery_live_inventory SET param_snapshot_digest='d2' WHERE environment_id=$1 AND service_name='web'`, h.EnvID)
	exec(`UPDATE delivery_live_inventory SET param_snapshot_digest='d2',version_id='v2',version='2' WHERE environment_id=$1 AND target_key='app-02'`, h.EnvID)
	check("一个服务重新部署过，另一个只换了一台", map[string]string{"api": ":HOST "})
}
