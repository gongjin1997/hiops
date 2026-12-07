package platform

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"liveops/internal/legacyappmodel"
)

func TestSubscriptionIdentityThroughPlatformEntry(t *testing.T) {
	s, initial := projectionServer(t, Options{})
	admin := loginProjectionUser(t, initial, "admin")
	env := createProjectionEnvironment(t, initial, admin, "服务订购隔离环境")
	const mainToken = "installed-environment-subscription-test-token"
	const childToken = "child-environment-subscription-test-token"
	const service = "catalog"
	var bindings []portalInput
	for _, scope := range []struct{ env, app, token string }{
		{s.legacyProject(), s.legacyAppID(), mainToken}, {env, env, childToken},
	} {
		bindings = append(bindings, portalInput{"project": scope.env, "appId": scope.app, "actor": "catalog-worker", "service": service, "scope": "subscribe", "sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(scope.token)))})
	}
	encoded, err := json.Marshal(bindings)
	if err != nil {
		t.Fatal(err)
	}
	s.options.AppDeploy, err = legacyappmodel.WithSubscriptionIngress(nil, string(encoded))
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(http.NotFoundHandler())
	for _, id := range []string{s.legacyProject(), env} {
		identityRequest(t, h, "POST", testNativeAPI+"/session/environment", portalInput{"environmentId": id}, admin, 200, nil)
		var model, config portalInput
		identityRequest(t, h, "POST", legacyappmodel.Prefix+"/save", portalInput{"amName": "订购入口", "amVersion": "1", "amType": "app", "share": "N", "steps": []portalInput{{"stepType": "startStep", "stepName": "启动"}}}, admin, 200, &model)
		if model["code"] != "200" {
			t.Fatal(model)
		}
		identityRequest(t, h, "POST", legacyappmodel.SubscribePrefix+"/config/save", portalInput{"service": service, "serviceName": "订购", "projectId": "project", "amId": model["data"]}, admin, 200, &config)
		if config["code"] != "200" {
			t.Fatal(config)
		}
	}
	const path = "/liveops/opsAppDeploy/catalog/subcribe"
	call := func(route, token, app, order string, cookie *http.Cookie, status int, code string) {
		t.Helper()
		input := portalInput{"data": []portalInput{{"type": "subscribe", "attributes": portalInput{"subscription_id": "fixture-order", "sub_subscription_id": order, "service_project_id": app, "project_id": "consumer", "enterprise_id": "corp", "private_attrs": portalInput{}}}}}
		body, _ := json.Marshal(input)
		req := httptest.NewRequest("POST", route, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("userid", "forged-user")
		req.Header.Set("appid", "forged-app")
		if cookie != nil {
			req.AddCookie(cookie)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s got HTTP %d, want %d: %s", route, w.Code, status, w.Body.String())
		}
		if code != "" {
			var got portalInput
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got["code"] != code {
				t.Fatalf("%s business result %v %v", route, got, err)
			}
		}
	}
	call(path, mainToken, s.legacyAppID(), "same-order", nil, 200, "200")
	call(path, childToken, env, "same-order", nil, 200, "200")
	call(path, childToken, env, "same-order", nil, 200, "200")
	call(path, childToken, s.legacyAppID(), "foreign-app", nil, 200, "201")
	call(strings.Replace(path, "catalog", "different", 1), childToken, env, "wrong-service", nil, 200, "201")
	call(legacyappmodel.ResourceStackPrefix+"/v2.0/createService", childToken, env, "wrong-scope", nil, 200, "201")
	call(path, "wrong-test-token-of-sufficient-length", env, "no-fallback", admin, 401, "")
	call(path, "", env, "no-login", nil, 401, "")
	call(legacyappmodel.Prefix+"/save", childToken, env, "unrelated-route", nil, 401, "")
	// Disable the environment source after both services have successfully submitted.
	if _, err := s.DB.Exec(`INSERT INTO liveops_environment_bindings(env,source,source_name,name,enabled,creator,updater)
 VALUES ($1,'disabled-source','隔离测试','隔离测试',false,'fixture','fixture')`, env); err != nil {
		t.Fatal(err)
	}
	call(path, childToken, env, "disabled-source", nil, 403, "")
	call(path, mainToken, s.legacyAppID(), "same-order", nil, 200, "200")
	child, err := s.legacyEnvironment(t.Context(), env)
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range []*Server{s, child.server} {
		var count int
		err := scope.DB.QueryRow("SELECT count(*) FROM liveops_deployment_doc WHERE family='dp_subcribe_data' AND payload->>'appId'=$1 AND payload->>'ingressActor'='catalog-worker'", scope.legacyAppID()).Scan(&count)
		if err != nil || count != 1 {
			t.Fatalf("scope %s got %d subscriptions %v", scope.legacyProject(), count, err)
		}
	}
}
