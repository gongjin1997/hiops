package deploy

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

	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/store"
)

func TestAppModelStackManagedScript(t *testing.T) {
	db, root := modelDB(t), t.TempDir()
	const source = "#!/bin/sh\nprintf stack-result\n"
	const configBytes, configSelector, configPath = "listen=443\n", "cfg-1 relay.conf", "/opt" + httpx.LegacyPrefix + "/relay.conf"
	key := strings.Repeat("19", 32)
	if _, err := db.Exec(`CREATE TABLE ` + store.LegacyTablePrefix + `config_file (id text PRIMARY KEY, appid text NOT NULL,
file_name text NOT NULL, current_version integer NOT NULL);
CREATE TABLE ` + store.LegacyTablePrefix + `config_revision (file_id text NOT NULL, revision integer NOT NULL,
contents bytea NOT NULL, PRIMARY KEY(file_id,revision));
INSERT INTO ` + store.LegacyTablePrefix + `config_file VALUES ('cfg-1','owner','source.conf',1)`); err != nil {
		t.Fatal(err)
	}
	sealed, err := objectstore.SealCredential(key, "config/cfg-1", configBytes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO "+store.LegacyTablePrefix+"config_revision VALUES ('cfg-1',1,$1)", sealed); err != nil {
		t.Fatal(err)
	}
	var submissions, transfers, calls atomic.Int32
	providerServer := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body document
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Header.Get("appid") != "salt-system" {
			t.Error("wrong Salt runtime contract")
			http.Error(w, "", 400)
			return
		}
		out := document{}
		if r.Header.Get("appkey") == "login" {
			out["return"] = []document{{"token": "fixture", "perms": []string{"version=3000"}}}
		} else {
			switch body.string("fun") {
			case "test.ping":
				out["return"] = []document{{"managed": true}}
			case "cmd.script":
				submissions.Add(1)
				args := body["arg"].([]any)
				file := fmt.Sprint(args[0])
				actual, err := os.ReadFile(filepath.Join(root, filepath.Base(file)))
				if fmt.Sprint(body["tgt"]) != "[managed]" || body.string("type") != "saltstack" ||
					args[1] != "runas=operator" || !strings.HasPrefix(file, "salt://script/stack-") || err != nil || string(actual) != source {
					t.Error("wrong registered stack command")
				}
				out["return"] = []document{{"jid": "stack-jid", "minions": []string{"managed"}}}
			case "cp.get_file":
				transfers.Add(1)
				args := body["arg"].([]any)
				file := fmt.Sprint(args[0])
				actual, err := os.ReadFile(filepath.Join(root, filepath.Base(file)))
				if fmt.Sprint(body["tgt"]) != "[managed]" || args[1] != configPath ||
					!strings.HasPrefix(file, "salt://file/stack-") || err != nil || string(actual) != configBytes {
					t.Error("configuration transfer did not use the approved version and target")
				}
				out["return"] = []document{{"jid": "configuration-jid", "minions": []string{"managed"}}}
			case "jobs.lookup_jid":
				switch body.string("jid") {
				case "stack-jid":
					out["return"] = []document{{"managed": document{"retcode": 0, "stdout": "runtime-stack-result"}}}
				case "configuration-jid":
					out["return"] = []document{{"managed": configPath}}
				default:
					t.Error("lookup did not reference actual JID")
				}
			default:
				t.Error("unrecognized request")
				http.Error(w, "", 400)
				return
			}
		}
		_ = json.NewEncoder(w).Encode(document{"code": "200", "data": out})
	}))
	defer providerServer.Close()
	registry, err := json.Marshal([]saltCommandRegistration{{
		Project: "env", AppID: "owner", ExecUser: "operator", Content: source, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(source))),
	}, {
		Project: "env", AppID: "owner", ExecUser: "operator", Content: configSelector, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(configSelector))),
		StackConfig: &saltStackConfigRegistration{ConfigID: "cfg-1", Target: configPath, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(configBytes)))},
	}})
	if err != nil {
		t.Fatal(err)
	}
	provider, err := WithCloudRuntime(nil, providerServer.URL+"/runtime", "", CloudCatalogSettings{
		SaltAPIKey: "salt", SaltLoginKey: "login", SaltMasterAppID: "salt-system", SaltScriptRoot: root, SaltFileRoot: root, SaltCommands: string(registry),
	})
	if err != nil {
		t.Fatal(err)
	}
	provider.cloudRuntime.client.Transport = providerServer.Client().Transport
	mux := http.NewServeMux()
	RegisterWithStorageSources(mux, db, func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.SetPathValue("project", "env")
			h.ServeHTTP(w, r)
		})
	}, nil, provider, StorageSources{CredentialKey: key, CheckManagedTargets: func(r *http.Request, hosts []string) (bool, error) {
		return appID(r) == "owner" && len(hosts) == 1 && hosts[0] == "managed", nil
	}})
	call := appDeployFixture(t, mux)
	body := func(data document) string {
		bytes, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		return string(bytes)
	}
	model := call("POST", Prefix+"/save", "owner", body(document{"amName": "模板", "amVersion": "1", "amType": "app", "share": "N",
		"steps": []document{{"stepType": "startStep", "stepName": "继续"}}}), "200").string("data")
	group := objectField(call("POST", StackPrefix+"/addGroup", "owner", body(document{"groupName": "堆栈", "appModelId": model, "appStackId": []string{}}), "200"), "data")
	stack := call("POST", StackPrefix+"/addStack", "owner", body(document{
		"hostName": "managed", "hostIp": "192.0.2.8", "port": "443", "runUser": "operator", "groupId": group.string("groupId"), "workPath": "/opt" + httpx.LegacyPrefix,
		"command": []document{
			{"name": "run", "type": "script", "script": source},
			{"name": "publish-config", "type": "config", "script": configSelector},
			{"name": "different", "type": "script", "script": source + "\nprintf unexpected\n"},
		},
	}), "200").string("data")
	const route = StackPrefix + "/deployStack"
	run := body(document{"stackId": stack, "exceType": "run"})
	call("POST", route, "outside", run, "201")
	call("POST", route, "owner", body(document{"stackId": stack, "exceType": "different"}), "201")
	if calls.Load() != 0 {
		t.Fatal("foreign or unregistered command reached Runtime")
	}
	id := call("POST", route, "owner", run, "200").string("jobId")
	call("POST", route, "owner", run, "201")
	if id == "" || submissions.Load() != 1 {
		t.Fatal("stack operation not accepted or repeated while running")
	}
	query := body(document{"stackId": stack, "stackLogId": id})
	logs := call("POST", StackPrefix+"/queryStackLog", "owner", query, "200").objects("data")
	if len(logs) != 1 || logs[0].string("status") != "success" || logs[0].string("jid") != "stack-jid" ||
		logs[0].objects("execResult")[1].string("text") != "runtime-stack-result" || strings.Contains(fmt.Sprint(logs), source) {
		t.Fatal("stack log does not contain scoped provider feedback", logs)
	}
	if _, err := os.Stat(filepath.Join(root, "stack-"+id+".sh")); !os.IsNotExist(err) {
		t.Fatal("finished stack file not cleaned", err)
	}
	publish := body(document{"stackId": stack, "exceType": "publish-config"})
	call("POST", route, "outside", publish, "201")
	configJobID := call("POST", route, "owner", publish, "200").string("jobId")
	if configJobID == "" || transfers.Load() != 1 {
		t.Fatal("managed configuration transfer did not start")
	}
	configQuery := body(document{"stackId": stack, "stackLogId": configJobID})
	logs = call("POST", StackPrefix+"/queryStackLog", "owner", configQuery, "200").objects("data")
	if len(logs) != 1 || logs[0].string("status") != "success" || logs[0].string("configurationVersion") != "1" ||
		strings.Contains(fmt.Sprint(logs), configBytes) {
		t.Fatal("configuration confirmation or private data isolation incorrect", logs)
	}
	replacement, err := objectstore.SealCredential(key, "config/cfg-1", "listen=80\n")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("UPDATE "+store.LegacyTablePrefix+"config_revision SET contents=$1 WHERE file_id='cfg-1'", replacement); err != nil {
		t.Fatal(err)
	}
	call("POST", route, "owner", publish, "201")
	if transfers.Load() != 1 {
		t.Fatal("changed configuration reached the provider")
	}
}
