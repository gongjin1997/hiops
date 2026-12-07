package legacyappmodel

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"liveops/internal/legacyobject"
)

func TestAppModelCloudRuntimeRoleList(t *testing.T) {
	db := modelDB(t)
	const credential, token = "fixture-password", "fixture-access-token"
	var roleCalls, tokenCalls atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body document
		err := json.NewDecoder(r.Body).Decode(&body)
		if err != nil || r.Method != "POST" || r.URL.Path != "/runtime" || r.Header.Get("appid") != "cloud-project" {
			t.Error("unexpected cloud request")
			http.Error(w, "", 400)
			return
		}
		switch r.Header.Get("appKey") {
		case "token":
			attrs := objectField(objectField(body, "data"), "attributes")
			if attrs.string("secret") != credential || attrs.string("account") != "cloud-account" ||
				attrs.string("enterprise") != "cloud-enterprise" || attrs.string("project") != "cloud-project" {
				t.Error("cloud connection credentials or scope did not match the saved account")
			}
			tokenCalls.Add(1)
			_, _ = fmt.Fprintf(w, `{"access_token":%q}`, token)
		case "roles":
			if len(body) != 0 || r.Header.Get("Authorization") != token || r.Header.Get("project") != "cloud-project" {
				t.Error("unexpected role query contract")
			}
			if roleCalls.Add(1) == 2 {
				_, _ = fmt.Fprintf(w, `{"code":"400","message":%q}`, token)
				return
			}
			_, _ = w.Write([]byte(`{"code":"200","data":{"data":[
{"attributes":{"account_name":"other","role_name":"Manager"}},
{"attributes":{"account_name":"cloud-account","role_name":"Other"}},
{"attributes":{"account_name":"cloud-account","role_name":"Owner"}},
{"attributes":{"account_name":"cloud-account","role_name":"Owner"}}
]}}`))
		default:
			t.Error("request used an unconfigured Runtime operation")
			http.Error(w, "", 400)
		}
	}))
	defer upstream.Close()

	provider, err := WithCloudRuntime(nil, upstream.URL+"/runtime", "token", CloudCatalogSettings{RoleListKey: "roles"})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = upstream.Client().Transport
	mux := http.NewServeMux()
	RegisterWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, provider, legacyobject.ObjectStore{}, strings.Repeat("19", 32))
	call := appDeployFixture(t, mux)
	target := objectField(call("POST", CloudAccountPrefix+"/save", "owner",
		fmt.Sprintf(`{"useCommission":false,"account":"cloud-account","enterprise":"cloud-enterprise","project":"cloud-project","secret":%q}`, credential), "200"), "data")
	const route = CloudAccountPrefix + "/queryRoleCommissions"
	byID := fmt.Sprintf(`{"id":%q}`, target.string("id"))
	call("POST", route, "other", byID, "201")
	call("POST", route, "owner", fmt.Sprintf(`{"id":%q,"project":"other"}`, target.string("id")), "201")
	if tokenCalls.Load() != 0 {
		t.Fatal("a foreign or mismatched account reached the provider")
	}
	result := call("POST", route, "owner", `{"enterprise":"cloud-enterprise","project":"cloud-project","account":"cloud-account","secret":"must-be-ignored"}`, "200")
	if fmt.Sprint(result["data"]) != "[Owner]" {
		t.Fatalf("unexpected public roles %v", result["data"])
	}
	result = call("POST", route, "owner", byID, "1001")
	if strings.Contains(fmt.Sprint(result), token) || fmt.Sprint(result["data"]) != "[]" || roleCalls.Load() != 2 || tokenCalls.Load() != 2 {
		t.Fatal("cloud error disclosed private state or lacked an explicit failure")
	}
}

func TestAppModelCloudUnsavedRolePreflight(t *testing.T) {
	db := modelDB(t)
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body document
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Header.Get("appid") != "project" {
			t.Error("unexpected cloud role preflight contract")
			http.Error(w, "", 400)
			return
		}
		switch r.Header.Get("appkey") {
		case "token":
			attrs := objectField(objectField(body, "data"), "attributes")
			if attrs.string("account") != "new-account" || attrs.string("secret") != "candidate-password" {
				t.Error("preflight did not use the intended candidate account")
			}
			_, _ = w.Write([]byte(`{"access_token":"fixture-token"}`))
		case "roles":
			if r.Header.Get("authorization") != "fixture-token" {
				t.Error("role query missing provider token")
			}
			_, _ = w.Write([]byte(`{"data":{"data":[{"attributes":{"account_name":"new-account","role_name":"Manager"}}]}}`))
		default:
			t.Error("unexpected Runtime operation")
		}
	}))
	defer server.Close()
	provider, err := WithCloudRuntime(nil, server.URL+"/runtime", "token", CloudCatalogSettings{
		RoleListKey: "roles", RolePreflight: `[{"environment":"env","appId":"owner","enterprise":"enterprise","project":"project"}]`,
	})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = server.Client().Transport
	mux := http.NewServeMux()
	RegisterWithStorage(mux, db, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			scope := "env"
			if r.URL.Query().Get("test") == "other" {
				scope = "other"
			}
			r.SetPathValue("project", scope)
			next.ServeHTTP(w, r)
		})
	}, nil, provider, legacyobject.ObjectStore{}, strings.Repeat("15", 32))
	call := appDeployFixture(t, mux)
	const endpoint = CloudAccountPrefix + "/queryRoleCommissions"
	const body = `{"useCommission":false,"enterprise":"enterprise","project":"project","account":"new-account","secret":"candidate-password"}`
	call("POST", endpoint+"?test=other", "owner", body, "201")
	call("POST", endpoint, "outside", body, "201")
	call("POST", endpoint, "owner", strings.Replace(body, "enterprise\"", "enterprise-other\"", 2), "201")
	if calls.Load() != 0 {
		t.Fatal("unauthorized preflight reached the Runtime")
	}
	result := call("POST", endpoint, "owner", body, "200")
	if fmt.Sprint(result["data"]) != "[Manager]" || strings.Contains(fmt.Sprint(result), "candidate-password") || calls.Load() != 2 {
		t.Fatal("preflight did not return only the permitted role", result)
	}
	var count int
	if err := db.QueryRow("SELECT count(*) FROM liveops_deployment_doc WHERE family=$1", cloudAccountFamily).Scan(&count); err != nil || count != 0 {
		t.Fatal("preflight unexpectedly persisted candidate credential data", count, err)
	}
}
