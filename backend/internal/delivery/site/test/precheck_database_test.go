package site_test

import (
	"encoding/json"
	"strings"
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/testkit/sampleproduct"
)

// Use the harness's isolated database. A SQL service must explicitly name its connection.
func TestPrecheckDatabaseDefaultsPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	ctx := t.Context()
	jdbc, user, password, _ := h.PGTargetSchema()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := h.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO delivery_product_versions(id,product,version,manifest_sha256,connections)
 VALUES('defaults','checkout','1.0','sample','[{"name":"orders","type":"postgres","urlParam":"LOCATION","userParam":"LOGIN","passwordParam":"PASS"}]');
 INSERT INTO delivery_version_services(id,version_id,service_name,connection_name,sql_file,sql_version,position) VALUES
 ('a','defaults','writer','orders','/init.sql','1.0',0),
 ('b','defaults','reader','','/read.sql','1.0',1);
 INSERT INTO delivery_version_files(id,version_id,service_name,kind,rel_path,sha256,content)
 SELECT id,version_id,service_name,'sql',sql_file,encode(sha256('SELECT 1'::bytea),'hex'),'SELECT 1'
 FROM delivery_version_services WHERE version_id='defaults'`)
	exec(`INSERT INTO delivery_version_params(id,version_id,param_key,param_type,required,default_value) VALUES
 ('location','defaults','LOCATION','jdbc',true,$1),
 ('login','defaults','LOGIN','string',true,$2),
 ('pass','defaults','PASS','secret',false,$3)`, jdbc, user, password)
	run := func(wantService string) {
		t.Helper()
		svc := h.Server.Sites
		r, err := svc.RunProjectPrecheck(ctx, h.EnvID, "defaults", "", "operator", "operator", "user")
		if err != nil {
			t.Fatal(err)
		}
		digest, err := svc.PrecheckInputDigestForTest(ctx, h.EnvID, "defaults")
		if err != nil || digest == "" || digest != r.InputDigest {
			t.Fatal("gate and precheck used different inputs")
		}
		raw, err := json.Marshal(r)
		if err != nil || strings.Contains(string(raw), jdbc) || strings.Contains(string(raw), "invalid-location") || len(password) > 8 && strings.Contains(string(raw), password) {
			t.Fatal("a connection value was exposed in the report")
		}
		passed, failed := 0, 0
		for _, it := range r.Items {
			if it.Category == "params_valid" && it.Status != site.PrecheckPassed {
				t.Fatal("valid version defaults did not satisfy required fields")
			}
			if it.Category != "connectivity_db" {
				continue
			}
			switch it.Status {
			case site.PrecheckPassed:
				passed++
			case site.PrecheckFailed:
				failed++
				if it.ServiceName != wantService {
					t.Errorf("database failure assigned to %q, want %q", it.ServiceName, wantService)
				}
			}
		}
		if passed == 0 || (wantService == "" && failed != 0) || (wantService != "" && failed != 1) {
			t.Errorf("expected only %q to be blocked, passed=%d failed=%d", wantService, passed, failed)
		}
	}
	// Even a single declaration cannot substitute for a missing service binding.
	run("reader")
	exec(`UPDATE delivery_version_services SET connection_name='orders' WHERE id='b'`)
	run("")
	if _, err := h.Server.Sites.SaveSitePlan(ctx, h.EnvID, site.SavePlanRequest{
		Product: "checkout", VersionID: "defaults", Parameters: []site.ParamValueInput{
			{Scope: "environment", Key: "PASS", Value: password, Sensitive: true},
		},
	}, "operator", "operator", "user"); err != nil {
		t.Fatal(err)
	}
	// A service value shadows the environment even when blank. A service
	// default only fills a blank value in the same service scope.
	exec(`INSERT INTO delivery_site_param_values(id,environment_id,product,scope,service_name,param_key,value_text) VALUES
 ('global',$1,'checkout','environment','','LOCATION',$2),
 ('user',$1,'checkout','environment','','LOGIN',$3),
 ('override',$1,'checkout','service','reader','LOCATION','invalid-location')`, h.EnvID, jdbc, user)
	run("reader")
	exec(`UPDATE delivery_site_param_values SET value_text='' WHERE id='override'`)
	run("reader")
	exec(`INSERT INTO delivery_version_params(id,version_id,param_key,param_type,scope,service_name,default_value) VALUES
 ('local','defaults','LOCATION','jdbc','service','reader',$1)`, jdbc)
	run("")
	exec(`UPDATE delivery_site_param_values SET service_name='writer',value_text='invalid-location' WHERE id='override'`)
	run("writer")
	// An incomplete stored declaration never falls back to similarly named parameters.
	exec(`UPDATE delivery_product_versions SET connections='[]' WHERE id='defaults';
 UPDATE delivery_version_services SET connection_name='' WHERE version_id='defaults';
 UPDATE delivery_site_param_values SET param_key='DB_JDBC_URL' WHERE product='checkout' AND param_key='LOCATION'`)
	r, err := h.Server.Sites.RunProjectPrecheck(ctx, h.EnvID, "defaults", "", "operator", "operator", "user")
	if err != nil {
		t.Fatal(err)
	}
	blocked := 0
	for _, item := range r.Items {
		if item.Category == "connectivity_db" && item.Status == site.PrecheckFailed && strings.Contains(item.Message, "交付清单") {
			blocked++
		}
	}
	if r.GateSatisfied || blocked != 2 {
		t.Fatal("undeclared databases must block both services")
	}
}
