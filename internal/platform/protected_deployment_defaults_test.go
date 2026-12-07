package platform

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacydelivery"
)

func TestProtectedDeploymentDefaultsByEnvironmentAndWorker(t *testing.T) {
	const private = "synthetic-protected-default-fixture-value"
	s, h := projectionServer(t, Options{Delivery: legacydelivery.Options{CredentialKey: strings.Repeat("5d", 32)}})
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
	identityRequest(t, h, "PATCH", testNativeAPI+"/system/environments/main", portalInput{"localDeploymentParameters": true}, admin, 200, nil)
	for _, row := range []portalInput{{"key": "secret.default", "value": private, "encrypt": true}, {"key": "public.default", "value": "fixture-public"}} {
		row["appid"] = "main"
		reply(admin, "PUT", legacydelivery.GlobalParameterPath, row, "200")
	}
	model := func(name, input, output string) any {
		return reply(admin, "POST", legacyappmodel.Prefix+"/save", portalInput{"amName": name, "amVersion": "1", "amType": "app", "share": "N", "defaultFlageId": "global", "steps": []portalInput{
			{"stepName": "配置", "stepType": "syncIacConfigs", "configs": []portalInput{{"key": output, "inputParam": input, "encrypt": true}}},
			{"stepName": "结束", "stepType": "startStep", "fixture": "${" + input + "}"},
		}}, "200")["data"]
	}
	protected := model("protected default", "secret_default", "derived.secret")
	plain := model("public default", "public_default", "derived.public")
	deploy := func(model any, name, code string, explicit bool) any {
		body := portalInput{"amId": model, "jobName": name, "regions": "default", "timeOut": "300", "protectedDefaults": true}
		if explicit {
			body["inputParams"] = []portalInput{{"key": "secret_default", "type": "string", "value": "fixture-explicit", "protectedDefaults": true}}
		}
		return reply(operator, "POST", legacyappmodel.DeployPrefix+"/deployApp", body, code)["jobId"]
	}
	deploy(protected, "operator denied protected default", "201", false)
	explicitJob := deploy(protected, "explicit operator input", "200", true)
	plainJob := deploy(plain, "plain operator input", "200", false)
	setRole := func(role string) {
		identityRequest(t, h, "PUT", testNativeAPI+"/system/environments/main/members/"+actor.ID, portalInput{"role": role}, admin, 200, nil)
	}
	setRole("admin")
	protectedJob := deploy(protected, "protected before demotion", "200", false)
	setRole("operator")
	status := func(id any) string {
		t.Helper()
		var value string
		if err := s.DB.QueryRow("SELECT payload->>'status' FROM liveops_deployment_doc WHERE family='dp_appmodel_job_t' AND id=$1", id).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	advance := func() {
		t.Helper()
		if _, err := s.DB.Exec("UPDATE liveops_deployment_doc SET payload=payload-'controlCheckedAt' WHERE family='dp_appmodel_job_t'"); err != nil {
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
	if err := s.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE strpos(payload::text,$1)>0)
 OR EXISTS(SELECT 1 FROM liveops_appmodel_runtime_work WHERE strpos(encode(sealed_inputs,'escape'),$1)>0)`, private).Scan(&leaked); err != nil || leaked {
		t.Fatal("protected default escaped its encrypted snapshot", err)
	}
}

func TestProtectedRuntimeDefaultRechecksAdmissionAfterTLS(t *testing.T) {
	const private = "synthetic-runtime-protected-default-value"
	var reads atomic.Int32
	entered, release := make(chan struct{}), make(chan struct{})
	manager := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("appKey") != "read-defaults" || r.Header.Get("appid") != "target" {
			t.Error("unexpected Runtime operation")
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if reads.Add(1) == 1 {
			close(entered)
			<-release
		}
		_, _ = w.Write([]byte(`{"data":[{"appid":"target","key":"secret.default","value":"` + private + `","encrypt":true},
 {"appid":"target","key":"public.default","value":"fixture-public","encrypt":false}]}`))
	}))
	defer manager.Close()
	provider, err := legacyappmodel.NewRuntimeGlobalParameterProvider("main", legacyappmodel.RuntimeGlobalParameterConfig{
		Endpoint: manager.URL, LocalApp: "main", TargetApp: "target", ProviderApp: "caller", SetKey: "write-defaults", QueryKey: "read-defaults",
	}, manager.Client().Transport)
	if err != nil {
		t.Fatal(err)
	}
	s, h := projectionServer(t, Options{RuntimeGlobalParameterProviders: map[string]*legacyappmodel.RuntimeGlobalParameterProvider{"main": provider},
		Delivery: legacydelivery.Options{CredentialKey: strings.Repeat("3d", 32)}})
	admin := loginProjectionUser(t, h, "admin")
	actor := grantProjectionUser(t, h, admin, "main", "protected-runtime-owner", "admin")
	operator := loginProjectionUser(t, h, actor.Username)
	model := func(name, key string) any {
		out := startupStorageJSON(t, h, "POST", legacyappmodel.Prefix+"/save", portalInput{"amName": name, "amVersion": "1", "amType": "app", "share": "N", "defaultFlageId": "global", "steps": []portalInput{
			{"stepName": "开始", "stepType": "startStep", "fixture": "${" + key + "}"},
		}}, admin)
		if out["code"] != "200" {
			t.Fatal("could not configure the fixture template")
		}
		return out["data"]
	}
	protected := model("runtime protected", "secret_default")
	plain := model("runtime plain", "public_default")
	submit := func(model any, name string) map[string]any {
		return startupStorageJSON(t, h, "POST", legacyappmodel.DeployPrefix+"/deployApp", portalInput{"amId": model, "jobName": name, "regions": "default", "timeOut": "300"}, operator)
	}
	result := make(chan map[string]any, 1)
	go func() { result <- submit(protected, "demote while reading TLS") }()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("Runtime default request was not attempted")
	}
	identityRequest(t, h, "PUT", testNativeAPI+"/system/environments/main/members/"+actor.ID, portalInput{"role": "operator"}, admin, 200, nil)
	close(release)
	if out := <-result; out["code"] != "201" || out["jobId"] != nil || strings.Contains(portalText(out, "message"), private) || strings.Contains(portalText(out, "msg"), private) {
		t.Fatalf("Runtime TLS response bypassed the latest administrator authorization (code %v, has job %t)", out["code"], out["jobId"] != nil)
	}
	if out := submit(plain, "unrelated protected Runtime row"); out["code"] != "200" || reads.Load() != 2 {
		t.Fatal("unrelated protected Runtime row prevented an ordinary deployment")
	}
	var leaked bool
	if err := s.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM liveops_deployment_doc WHERE strpos(payload::text,$1)>0)", private).Scan(&leaked); err != nil || leaked {
		t.Fatal("Runtime default reached the public document", err)
	}
}
