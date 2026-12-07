package legacyappmodel

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAppModelStandaloneEC2OriginalMasterDirectory(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in document
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || r.Method != http.MethodPost || r.URL.Path != "/runtime" ||
			r.Header.Get("appid") != "master-service" || r.Header.Get("appkey") != "master-query" ||
			r.Header.Get("userid") != "actor" || in.string("status") != "ok" || in.string("enterprise") != "owned" {
			t.Error("incorrect original Master directory query")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(document{"list": []document{
			{"id": "foreign", "enterprise": "different", "masterIp": "192.0.2.1", "securityArea": "target"},
			{"id": "fallback", "enterprise": "owned", "masterIp": "192.0.2.2", "securityArea": "other"},
			{"id": "target", "enterprise": "owned", "masterIp": "192.0.2.3", "securityArea": "target"},
		}})
	}))
	defer server.Close()
	provider, err := WithCloudRuntime(nil, server.URL+"/runtime", "token", CloudCatalogSettings{
		EC2MasterQueryKey: "master-query", EC2MasterAppID: "master-service",
	})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = server.Client().Transport
	lookup := service{provider: provider}
	task := document{"managedLifecycle": true, "createdBy": "actor", "enterprise": "owned", "securityArea": "target"}
	if err := lookup.selectEC2Master(t.Context(), task); err != nil || task.string("masterId") != "target" || task.string("masterIp") != "192.0.2.3" {
		t.Fatal("matching enterprise and security area did not select original master", task.string("masterId"), err)
	}
	task["masterId"] = "foreign"
	if err := lookup.selectEC2Master(t.Context(), task); err == nil {
		t.Fatal("foreign master was accepted")
	}
	task["masterId"], task["securityArea"] = "", "no-exact-area"
	if err := lookup.selectEC2Master(t.Context(), task); err != nil || task.string("masterId") != "fallback" {
		t.Fatal("original enterprise fallback was not selected", task.string("masterId"), err)
	}
}
