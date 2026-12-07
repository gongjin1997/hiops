package legacyappmodel

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAppModelSubscriptionServiceIdentity(t *testing.T) {
	db := modelDB(t)
	seed := http.NewServeMux()
	Register(seed, db, func(next http.Handler) http.Handler { return next }, nil)
	fixture := appDeployFixture(t, seed)
	model := fixture("POST", Prefix+"/save", "owner",
		`{"amName":"订购入口","amVersion":"1","amType":"app","share":"N","steps":[{"stepType":"startStep","stepName":"启动"}]}`, "200").string("data")
	fixture("POST", SubscribePrefix+"/config/save", "owner",
		fmt.Sprintf(`{"service":"catalog","serviceName":"订购","projectId":"project","amId":%q}`, model), "200")
	const token, resourceToken = "test-subscription-identity-credential", "test-resource-stack-service-credential"
	registry, err := json.Marshal([]subscriptionIngressBinding{
		{Project: "env-a", AppID: "owner", Actor: "catalog-system", Scope: "subscribe", Service: "catalog", Digest: fmt.Sprintf("%x", sha256.Sum256([]byte(token)))},
		{Project: "env-a", AppID: "owner", Actor: "resource-system", Scope: "resource-open", Service: "catalog", Digest: fmt.Sprintf("%x", sha256.Sum256([]byte(resourceToken)))},
	})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := WithSubscriptionIngress(nil, string(registry))
	if err != nil {
		t.Fatal(err)
	}
	userOnly := func(_ http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "session required", http.StatusUnauthorized)
		})
	}
	build := func(environment string) http.Handler {
		mux := http.NewServeMux()
		RegisterWithStorageSources(mux, db, userOnly, nil, provider, StorageSources{IngressProject: environment, IngressAppID: "owner"})
		return mux
	}
	correct, wrong := build("env-a"), build("env-b")
	const route = "/liveops/opsAppDeploy/catalog/subcribe"
	const request = `{"data":[{"type":"subscribe","attributes":{"subscription_id":"order-service","sub_subscription_id":"sub-service","service_project_id":"owner","project_id":"consumer","enterprise_id":"corp","private_attrs":{}}}]}`
	call := func(m http.Handler, path, bearer, body string, status int, code string) document {
		t.Helper()
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set("Authorization", bearer)
		req.Header.Set("appid", "forged")
		req.Header.Set("userid", "forged-user")
		req.Header.Set("LiveOps-Role", "admin")
		resp := httptest.NewRecorder()
		m.ServeHTTP(resp, req)
		if resp.Code != status {
			t.Fatalf("unexpected service response %d: %s", resp.Code, resp.Body.String())
		}
		if code == "" {
			return nil
		}
		out, err := decodeDocument(resp.Body.Bytes())
		if err != nil || out.string("code") != code {
			t.Fatalf("expected legacy code %s: %v (%v)", code, out, err)
		}
		return out
	}
	call(wrong, route, "Bearer "+token, request, 401, "")
	call(correct, route, "Bearer anonymous-unconfigured-test-key", request, 401, "")
	call(correct, "/liveops/opsAppDeploy/unknown/subcribe", "Bearer "+token, request, 200, "201")
	call(correct, SubscribePrefix+"/config/save", "Bearer "+token, request, 401, "")
	call(correct, route, "Bearer "+resourceToken, request, 200, "201")
	call(correct, route, "Bearer "+token, strings.Replace(request, `"service_project_id":"owner"`, `"service_project_id":"forged"`, 1), 200, "201")
	open := ResourceStackPrefix + "/v2.0/createService"
	const otherService = `{"enterpriseId":"corp","hwcloud":"cloud","hwProjectId":"tenant-project","serviceName":"other"}`
	res := call(correct, open, resourceToken, otherService, 200, "201")
	if res.string("msg") != "当前服务身份不可开通该服务" {
		t.Fatal("resource identity was not scoped to its service", res)
	}
	call(correct, route, "Bearer "+token, request, 200, "200")
	call(correct, route, token, request, 200, "200")
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM liveops_deployment_doc WHERE family=$1
 AND payload->>'appId'='owner' AND payload->>'createdBy'='catalog-system' AND payload->>'subSubscriptionId'='sub-service'`,
		subscriptionFamily).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatal("service identity did not bind the stored order actor and idempotency")
	}
	if err := db.QueryRow(`SELECT count(*) FROM liveops_deployment_doc
 WHERE family=$1 AND payload->>'appId'='owner' AND payload->>'createBy'='catalog-system' AND payload->>'subSubscribeId'='sub-service'
 AND payload->>'status'='success'`, modelJobFamily).Scan(&count); err != nil || count != 1 {
		t.Fatal("service identity did not run one actual app job", count, err)
	}
}
