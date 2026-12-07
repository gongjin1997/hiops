package legacyappmodel

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAppModelIACStoredScriptJob(t *testing.T) {
	db := modelDB(t)
	root := t.TempDir()
	const approved = "#!/bin/sh\nprintf verified\n"
	var submissions, lookups, calls atomic.Int32
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var request document
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || r.Header.Get("appid") != "salt-system" ||
			r.Header.Get("userid") != "" || r.URL.Path != "/runtime" {
			t.Error("incorrect Salt master call")
			http.Error(w, "", 400)
			return
		}
		out := document{}
		if r.Header.Get("appkey") == "login" {
			out["return"] = []document{{"token": "fixture-salt-token", "perms": []string{"version=3000"}}}
		} else {
			if r.Header.Get("appkey") != "salt" || request.string("tgt_type") != "list" {
				t.Error("incorrect Salt async call tag")
			}
			switch request.string("fun") {
			case "test.ping":
				if request.string("type") != "saltstack" || fmt.Sprint(request["tgt"]) != "[managed]" {
					t.Error("incorrect registered host health check")
				}
				out["return"] = []document{{"managed": true}}
			case "cmd.script":
				submissions.Add(1)
				args := request["arg"].([]any)
				path := fmt.Sprint(args[0])
				if request.string("client") != "local_async" || request.string("type") != "script" ||
					fmt.Sprint(request["tgt"]) != "[managed]" || args[1] != "runas=fixtureuser" || !strings.HasPrefix(path, "salt://script/liveops-") {
					t.Error("incorrect async script contract")
				}
				staged, err := os.ReadFile(filepath.Join(root, filepath.Base(path)))
				if err != nil || string(staged) != approved {
					t.Error("script bytes differ from registered content", err)
				}
				out["return"] = []document{{"jid": "salt-jid", "minions": []string{"managed"}}}
			case "jobs.lookup_jid":
				if request.string("client") != "runner" || request.string("jid") != "salt-jid" {
					t.Error("incorrect Salt job lookup")
				}
				if lookups.Add(1) == 1 {
					out["return"] = []document{{}}
				} else {
					out["return"] = []document{{"managed": document{"retcode": 0, "stdout": "actual-host-result"}}}
				}
			default:
				t.Error("unrecognized async operation")
				http.Error(w, "", 400)
				return
			}
		}
		_ = json.NewEncoder(w).Encode(document{"code": "200", "data": out})
	}))
	defer endpoint.Close()
	registry, err := json.Marshal([]saltCommandRegistration{{
		Project: "env-a", AppID: "owner", ExecUser: "fixtureuser", Content: approved,
		SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(approved))),
	}})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := WithCloudRuntime(nil, endpoint.URL+"/runtime", "", CloudCatalogSettings{
		SaltAPIKey: "salt", SaltLoginKey: "login", SaltMasterAppID: "salt-system", SaltScriptRoot: root, SaltCommands: string(registry),
	})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = endpoint.Client().Transport
	mux := http.NewServeMux()
	sources := StorageSources{CheckManagedTargets: func(r *http.Request, hosts []string) (bool, error) {
		return r.PathValue("project") == "env-a" && appID(r) == "owner" && len(hosts) == 1 && hosts[0] == "managed", nil
	}}
	wrap := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			project := "env-a"
			if r.URL.Query().Get("fixture") == "other" {
				project = "env-b"
			}
			r.SetPathValue("project", project)
			h.ServeHTTP(w, r)
		})
	}
	RegisterWithStorageSources(mux, db, wrap, nil, provider, sources)
	call := appDeployFixture(t, mux)
	request := document{"appid": "owner", "type": "script", "execUser": "fixtureuser", "agent": "saltstack", "hosts": []string{"managed"}, "timeout": 10}
	body := func() string {
		wire, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		return string(wire)
	}
	const create = IACJobPrefix + "/create"
	request["script"] = approved + "\nprintf additional\n"
	call("POST", create, "owner", body(), "201")
	request["script"] = approved
	call("POST", create+"?fixture=other", "owner", body(), "201")
	request["outputs"] = document{"output": "managed.TOKEN"}
	call("POST", create, "owner", body(), "201")
	delete(request, "outputs")
	if calls.Load() != 0 {
		t.Fatal("unregistered content or scope reached the provider")
	}
	out := objectField(call("POST", create, "owner", body(), "200"), "data")
	id := out.string("jobId")
	if id == "" || submissions.Load() != 1 {
		t.Fatal("parent job was not saved or external script dispatch was missing")
	}
	var sub, jid string
	if err := db.QueryRow("SELECT id,payload->>'jid' FROM liveops_deployment_doc WHERE family=$1 AND payload->>'parentJobId'=$2", iacSubJobFamily, id).Scan(&sub, &jid); err != nil || jid != "salt-jid" {
		t.Fatal("missing durable host job receipt", err)
	}
	path := IACJobPrefix + "/logs/" + id
	call("GET", path, "other", "", "201")
	if lookups.Load() != 0 {
		t.Fatal("foreign read accessed the provider")
	}
	result := objectField(call("GET", path, "owner", "", "200"), "data")
	if result.string("status") != "running" {
		t.Fatal("empty provider status completed the job", result)
	}
	result = objectField(call("GET", path, "owner", "", "200"), "data")
	logs := objectField(result, "logs").objects("managed")
	if result.string("status") != "success" || len(logs) != 2 || logs[1].string("logText") != "actual-host-result" {
		t.Fatal("actual hosted result missing", result)
	}
	if _, err := os.Stat(filepath.Join(root, "liveops-"+sub+".sh")); !os.IsNotExist(err) {
		t.Fatal("completed shared file was not removed", err)
	}
}
