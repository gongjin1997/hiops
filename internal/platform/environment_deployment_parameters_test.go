package platform

import (
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacydelivery"
)

func TestEnvironmentDeploymentParameterJobUsesPinnedStore(t *testing.T) {
	ctx := t.Context()
	var calls atomic.Int32
	provider, err := legacyappmodel.NewRuntimeGlobalParameterProvider("main", legacyappmodel.RuntimeGlobalParameterConfig{
		Endpoint: "https://registration.invalid/api", LocalApp: "main", TargetApp: "registered-owner", ProviderApp: "caller", SetKey: "write",
	}, probeRuntimeSubmission{sent: &calls})
	if err != nil {
		t.Fatal(err)
	}
	s, h := projectionServer(t, Options{RuntimeGlobalParameterProviders: map[string]*legacyappmodel.RuntimeGlobalParameterProvider{"main": provider},
		Delivery: legacydelivery.Options{CredentialKey: strings.Repeat("4b", 32)}})
	admin := loginProjectionUser(t, h, "admin")
	other := createProjectionEnvironment(t, h, admin, "独立参数环境")
	selectEnv := func(env string) {
		t.Helper()
		identityRequest(t, h, "POST", testNativeAPI+"/session/environment", portalInput{"environmentId": env}, admin, 200, nil)
	}
	setLocal := func(env string, enabled bool) {
		t.Helper()
		var v systemEnvironmentView
		identityRequest(t, h, "PATCH", testNativeAPI+"/system/environments/"+env, portalInput{"localDeploymentParameters": enabled}, admin, 200, &v)
		if v.LocalDeploymentParameters != enabled {
			t.Fatal("system environment did not persist selected parameter destination")
		}
	}
	reply := func(cookie *http.Cookie, method, path string, body any, expected string) map[string]any {
		t.Helper()
		out := startupStorageJSON(t, h, method, path, body, cookie)
		if out["code"] != expected {
			t.Fatalf("%s %s: expected business %s, got %v (message %v)", method, path, expected, out["code"], out["message"])
		}
		return out
	}
	selectEnv("main")
	setLocal("main", true)
	worker := grantProjectionUser(t, h, admin, "main", "parameter-writer", "operator")
	operator := loginProjectionUser(t, h, worker.Username)
	selectEnv("main")
	identityRequest(t, h, "POST", testNativeAPI+"/session/environment", portalInput{"environmentId": "main"}, operator, 200, nil)
	model := reply(operator, "POST", legacyappmodel.Prefix+"/save", portalInput{"amName": "操作员参数写入", "amVersion": "1", "amType": "app", "share": "N", "steps": []portalInput{
		{"stepName": "保存", "stepType": "syncIacConfigs", "configs": []portalInput{
			{"key": "stage.key", "inputParam": "secret", "encrypt": true},
			{"key": "stage.key", "inputParam": "mask"},
			{"key": "stage.key", "inputParam": "empty-hosts"},
			{"key": "public.key", "inputParam": "plain"},
		}},
	}}, "200")["data"]
	const secret = "synthetic-internal-parameter"
	const public = "fixture-env-main"
	args := portalInput{"amId": model, "jobName": "同一环境参数作业", "timeOut": "300", "regions": "global", "inputParams": []portalInput{
		{"key": "secret", "type": "string", "value": secret}, {"key": "mask", "type": "string", "value": "********"},
		{"key": "empty-hosts", "type": "hosts", "value": []any{}}, {"key": "plain", "type": "string", "value": public},
	}}
	job := reply(operator, "POST", legacyappmodel.DeployPrefix+"/deployApp", args, "200")["jobId"]
	var status, plugin, binding string
	if err := s.DB.QueryRow(`SELECT payload->>'status',payload->>'pluginType',w.binding FROM liveops_deployment_doc d
 JOIN liveops_appmodel_runtime_work w ON (w.family,w.job_id)=(d.family,d.id) WHERE d.id=$1`, job).Scan(&status, &plugin, &binding); err != nil || status != "create" || plugin != "local-environment" || binding != "environment:main/main" {
		t.Fatal("local admission did not pin an asynchronous environment job", err)
	}
	setLocal("main", false)
	identityRequest(t, h, "PUT", testNativeAPI+"/system/environments/main/members/"+worker.ID, portalInput{"role": "viewer"}, admin, 200, nil)
	tick := func() error {
		if _, e := s.DB.Exec(`UPDATE liveops_deployment_doc SET payload=payload-'controlCheckedAt' WHERE family='dp_appmodel_job_t' AND id=$1`, job); e != nil {
			return e
		}
		return s.ReconcileLegacyAppDeploy(ctx)
	}
	count := func(query string, params ...any) int {
		t.Helper()
		var v int
		if err := s.DB.QueryRow(query, params...).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	audits := func() int {
		return count("SELECT count(*) FROM audit_events WHERE project_id='main' AND actor=$1 AND action='model.global-parameter.PUT'", worker.ID)
	}
	if err := tick(); err != nil || audits() != 0 {
		t.Fatal("revoked writer changed a parameter", err)
	}
	identityRequest(t, h, "PUT", testNativeAPI+"/system/environments/main/members/"+worker.ID, portalInput{"role": "operator"}, admin, 200, nil)
	if _, err = s.DB.Exec(`ALTER TABLE liveops_deployment_doc ADD CONSTRAINT fail_environment_cursor
 CHECK(family<>'dp_appmodel_task_t' OR payload->>'configPhase' IS DISTINCT FROM 'stored') NOT VALID`); err != nil {
		t.Fatal(err)
	}
	if err := tick(); err == nil {
		t.Fatal("injected cursor storage failure was not observed")
	}
	if audits() != 0 || count("SELECT count(*) FROM legacy_deploy_parameter_version WHERE key_name='stage.key'") != 0 {
		t.Fatal("failed task commit left a parameter or receipt behind")
	}
	if _, err = s.DB.Exec("ALTER TABLE liveops_deployment_doc DROP CONSTRAINT fail_environment_cursor"); err != nil {
		t.Fatal(err)
	}
	for round := 0; round < 7; round++ {
		var group sync.WaitGroup
		errors := make(chan error, 2)
		for range 2 {
			group.Go(func() { errors <- tick() })
		}
		group.Wait()
		close(errors)
		for e := range errors {
			if e != nil {
				t.Fatal(e)
			}
		}
	}
	if err = s.DB.QueryRow("SELECT payload->>'status' FROM liveops_deployment_doc WHERE family='dp_appmodel_job_t' AND id=$1", job).Scan(&status); err != nil || status != "success" || audits() != 4 || calls.Load() != 0 {
		t.Fatalf("local terminal=%s receipt count=%d, remote calls=%d: %v", status, audits(), calls.Load(), err)
	}
	if count("SELECT count(*) FROM liveops_deployment_doc WHERE family IN ('dp_appmodel_job_t','dp_appmodel_task_t','dp_appmodel_tasklog_t') AND strpos(payload::text,$1)>0", secret) != 0 {
		t.Fatal("public work documents contain the private input")
	}
	if count("SELECT count(*) FROM legacy_deploy_parameter_version WHERE key_name='stage.key' AND encrypt_tag='1' AND key_value LIKE 'liveops:v1:%'") != 1 {
		t.Fatal("later writes downgraded a protected parameter")
	}
	path := legacydelivery.GlobalParameterPath + "?extAppids=main&key=stage.key&decrypt=true"
	got := reply(admin, "GET", path, nil, "200")["data"].([]any)
	if len(got) != 1 || got[0].(map[string]any)["value"] != "********" {
		t.Fatal("the literal asterisks or an omitted value lost the last confirmed input")
	}
	got = reply(admin, "GET", legacydelivery.GlobalParameterPath+"?extAppids=main&key=public.key", nil, "200")["data"].([]any)
	if len(got) != 1 || got[0].(map[string]any)["value"] != public {
		t.Fatal("normal global parameter API did not see the stored deployment result")
	}
	selectEnv(other)
	got = reply(admin, "GET", path, nil, "200")["data"].([]any)
	if len(got) != 0 {
		t.Fatal("environment global read exposed another store")
	}
}
