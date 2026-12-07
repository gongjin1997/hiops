package legacyappmodel

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestAppModelIACManagedScript(t *testing.T) {
	var pings, runs atomic.Int32
	var offline, revoked atomic.Bool
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body document
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Header.Get("appid") != "owner" ||
			r.Header.Get("userid") == "" || r.Header.Get("appkey") != "salt-api" || r.URL.Path != "/runtime" {
			t.Error("unexpected Salt Runtime request")
			http.Error(w, "", 400)
			return
		}
		if body.string("tgt_type") != "list" || body.string("client") != "local" || fmt.Sprint(body["tgt"]) != "[managed]" {
			t.Error("request targeted anything other than the registered host")
		}
		out := document{}
		switch body.string("fun") {
		case "test.ping":
			pings.Add(1)
			out["return"] = []document{{"managed": !offline.Load()}}
			out["masterIds"] = document{"master": "salt-controller"}
		case "cmd.run":
			runs.Add(1)
			if fmt.Sprint(body["arg"]) != "[printf verified timeout=100 runas=root]" ||
				objectField(body, "hostsPIP").string("master") != "salt-controller" {
				t.Error("original Salt execution contract changed")
			}
			out["return"] = []document{{"managed": "verified", "other": "private"}}
		default:
			t.Error("unexpected Runtime operation")
			http.Error(w, "", 400)
			return
		}
		_ = json.NewEncoder(w).Encode(document{"code": "200", "data": out})
	}))
	defer endpoint.Close()
	registry, err := json.Marshal([]saltCommandRegistration{{
		Project: "env-a", AppID: "owner", ExecUser: "root", Content: "printf verified",
		SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte("printf verified"))),
	}})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := WithCloudRuntime(nil, endpoint.URL+"/runtime", "", CloudCatalogSettings{SaltAPIKey: "salt-api", SaltCommands: string(registry)})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = endpoint.Client().Transport
	mux := http.NewServeMux()
	wrap := func(handler http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			project := "env-a"
			if r.URL.Query().Get("fixture") == "other" {
				project = "env-b"
			}
			r.SetPathValue("project", project)
			handler.ServeHTTP(w, r)
		})
	}
	RegisterWithStorageSources(mux, nil, wrap, nil, provider, StorageSources{
		CheckManagedTargets: func(r *http.Request, hosts []string) (bool, error) {
			if revoked.Load() && pings.Load() > 1 {
				return false, nil
			}
			return appID(r) == "owner" && len(hosts) == 1 && hosts[0] == "managed", nil
		},
	})
	call := appDeployFixture(t, mux)
	const path = IACJobPrefix + "/exec/script"
	const request = "{\"hosts\":[\"managed\"],\"command\":\"printf verified\"}"
	call("POST", path, "foreign", request, "201")
	call("POST", path+"?fixture=other", "owner", request, "201")
	call("POST", path, "owner", `{"hosts":["managed"],"command":"printf different"}`, "201")
	call("POST", path, "owner", `{"hosts":["managed"],"command":"printf verified; printf extra"}`, "201")
	call("POST", path, "owner", "{\"hosts\":[\"unmanaged\"],\"command\":\"printf verified\"}", "201")
	call("POST", path, "owner", "{\"hosts\":[\"managed\",\"managed\"],\"command\":\"printf verified\"}", "201")
	if pings.Load() != 0 || runs.Load() != 0 {
		t.Fatal("an unapproved target reached the Runtime")
	}
	offline.Store(true)
	call("POST", path, "owner", request, "201")
	offline.Store(false)
	revoked.Store(true)
	call("POST", path, "owner", request, "201")
	if pings.Load() != 2 || runs.Load() != 0 {
		t.Fatal("an offline host or a revoked action reached command execution")
	}
	revoked.Store(false)
	output := objectField(call("POST", path, "owner", request, "200"), "data")
	if output.string("managed") != "verified" || output["other"] != nil || pings.Load() != 3 || runs.Load() != 1 {
		t.Fatal("real result was not scoped to the requested host", output)
	}
}
