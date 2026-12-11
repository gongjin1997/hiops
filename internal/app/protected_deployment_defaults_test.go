package app

import (
	"net/http"
	"strings"
	"testing"

	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/wire"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
)

func TestProtectedDeploymentDefaultsByEnvironmentAndWorker(t *testing.T) {
	const private = "synthetic-protected-default-fixture-value"
	s, h := projectionServer(t, Options{Delivery: wire.Options{CredentialKey: strings.Repeat("5d", 32)}})
	envDB := mainEnvDB(t, s)
	if _, err := envDB.Exec(`INSERT INTO config_labels(id,payload) VALUES
 ('lbl-default','{"confId":"lbl-default","labelName":"lbl-default","appId":"main","attribute":"fixture"}'::jsonb);
INSERT INTO config_items(id,payload) VALUES
 ('param-default','{"paramsId":"param-default","confId":"lbl-default","key":"derived","name":"Derived","type":"string","value":"old","createdBy":"fixture","lastUpdatedBy":"fixture","version":1}'::jsonb)`); err != nil {
		t.Fatal(err)
	}
	admin := loginProjectionUser(t, h, "admin")
	actor := grantProjectionUser(t, h, admin, "main", "protected-default-operator", "operator")
	operator := loginProjectionUser(t, h, actor.Username)
	reply := func(cookie *http.Cookie, method, path string, body any, code string) map[string]any {
		t.Helper()
		out := startupStorageJSON(t, h, method, path, body, cookie)
		if out["code"] != code {
			t.Fatalf("%s %s returned code %v, want %s (message %v)", method, path, out["code"], code, out["message"])
		}
		return out
	}
	identityRequest(t, h, "PATCH", testNativeAPI+"/system/environments/main", httpx.PortalInput{"localDeploymentParameters": true}, admin, 200, nil)
	for _, row := range []httpx.PortalInput{{"key": "secret.default", "value": private, "encrypt": true}, {"key": "public.default", "value": "fixture-public"}} {
		row["appid"] = "main"
		reply(admin, "PUT", parameter.GlobalParameterPath, row, "200")
	}
	model := func(name, input string) any {
		return reply(admin, "POST", contract.Prefix+"/save", httpx.PortalInput{"amName": name, "amVersion": "1", "amType": "app", "share": "N", "defaultFlageId": "global", "steps": []httpx.PortalInput{
			{"stepName": "配置", "stepType": "updateConfig", "configs": []httpx.PortalInput{{"pid": "param-default", "name": "Derived", "key": "derived", "type": "string", "value": "${" + input + "}"}}},
			{"stepName": "结束", "stepType": "startStep", "fixture": "${" + input + "}"},
		}}, "200")["data"]
	}
	protected := model("protected default", "secret_default")
	plain := model("public default", "public_default")
	deploy := func(model any, name, code string, explicit bool) any {
		body := httpx.PortalInput{"amId": model, "jobName": name, "regions": "default", "timeOut": "300", "protectedDefaults": true}
		if explicit {
			body["inputParams"] = []httpx.PortalInput{{"key": "secret_default", "type": "string", "value": "fixture-explicit", "protectedDefaults": true}}
		}
		return reply(operator, "POST", contract.DeployPrefix+"/deployApp", body, code)["jobId"]
	}
	deploy(protected, "operator denied protected default", "201", false)
	explicitJob := deploy(protected, "explicit operator input", "200", true)
	plainJob := deploy(plain, "plain operator input", "200", false)
	setRole := func(role string) {
		identityRequest(t, h, "PUT", testNativeAPI+"/system/environments/main/members/"+actor.ID, httpx.PortalInput{"role": role}, admin, 200, nil)
	}
	setRole("admin")
	protectedJob := deploy(protected, "protected before demotion", "200", false)
	setRole("operator")
	status := func(id any) string {
		t.Helper()
		var value string
		if err := envDB.QueryRow("SELECT payload->>'status' FROM deploy_stacks WHERE family='dp_appmodel_job_t' AND id=$1", id).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	advance := func() {
		t.Helper()
		if _, err := envDB.Exec("UPDATE deploy_stacks SET payload=payload-'controlCheckedAt' WHERE family='dp_appmodel_job_t'"); err != nil {
			t.Fatal(err)
		}
		if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for range 3 {
		advance()
	}
	if status(explicitJob) != "success" || status(plainJob) != "success" || status(protectedJob) != "create" {
		t.Fatal("worker did not restrict protected provenance while preserving ordinary and explicit work")
	}
	setRole("admin")
	for range 3 {
		advance()
	}
	if status(protectedJob) != "success" {
		t.Fatal("restored environment administrator could not continue the admitted job")
	}
	var leaked bool
	if err := envDB.QueryRow(`SELECT EXISTS(SELECT 1 FROM deploy_stacks WHERE strpos(payload::text,$1)>0)
 OR EXISTS(SELECT 1 FROM deploy_stack_tasks WHERE strpos(payload::text,$1)>0)
 OR EXISTS(SELECT 1 FROM deploy_stack_logs WHERE strpos(payload::text,$1)>0)
 OR EXISTS(SELECT 1 FROM deploy_templates WHERE strpos(payload::text,$1)>0)
 OR EXISTS(SELECT 1 FROM deploy_runtime_works WHERE strpos(encode(sealed_inputs,'escape'),$1)>0)`, private).Scan(&leaked); err != nil || leaked {
		t.Fatal("protected default escaped its encrypted snapshot", err)
	}
}
