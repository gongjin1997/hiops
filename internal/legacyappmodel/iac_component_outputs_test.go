package legacyappmodel

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestIACScriptOutputNameRegistry(t *testing.T) {
	const script = "RESULT=ready"
	entry := saltCommandRegistration{Project: "env-a", AppID: "owner", ExecUser: "fixtureuser",
		Content: script, SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(script)))}
	for _, tc := range []struct {
		label string
		names []string
		valid bool
	}{
		{"omitted", nil, true},
		{"registered", []string{"RESULT", "_second_value"}, true},
		{"duplicate", []string{"RESULT", "RESULT"}, false},
		{"interpolation", []string{"RESULT$(printf unsafe)"}, false},
		{"empty", []string{""}, false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			entry.Outputs = tc.names
			raw, err := json.Marshal([]saltCommandRegistration{entry})
			if err != nil {
				t.Fatal(err)
			}
			registry, err := parseSaltCommandRegistry(string(raw))
			if (err == nil) != tc.valid || tc.valid && len(registry) != 1 {
				t.Fatal("unexpected registry validation", registry, err)
			}
		})
	}
}

func TestIACScriptOutputEpilogue(t *testing.T) {
	const subID = "b726501750554ce0ad12d8354fb8ac204"
	bindings := document{"alias": "RESULT", "second": "RESULT", "empty": "EMPTY"}
	const multiline = "  中文 %s \\ `literal`\nother\n"
	const script = "printf '%s\\n' 'export RESULT=ignored'; RESULT='" + multiline + "'; EMPTY=''"
	for _, tc := range []struct {
		label, script string
		code          int
		outputs       bool
	}{
		{"values", script, 0, true},
		{"nonzero last command", script + "; (exit 9)", 9, false},
		{"early success exit", script + "; exit 0", 0, false},
		{"undefined variable", script + "; unset EMPTY", 2, false},
	} {
		t.Run(tc.label, func(t *testing.T) {
			generated := compileIACScriptOutputs(tc.script, subID, bindings)
			if !strings.HasPrefix(generated, tc.script) || strings.Contains(generated, "alias") || strings.Count(generated, "'RESULT'") != 1 {
				t.Fatal("epilogue diverged from the approved source or emitted a duplicate variable")
			}
			for _, shell := range []string{"/bin/sh", "/bin/bash"} {
				if _, err := os.Stat(shell); err != nil {
					continue
				}
				cmd := exec.Command(shell, "-c", generated)
				cmd.Env = []string{"LC_ALL=C.UTF-8"}
				stdout, err := cmd.Output()
				code := 0
				if err != nil {
					var exit *exec.ExitError
					if !errors.As(err, &exit) {
						t.Fatal(err)
					}
					code = exit.ExitCode()
				}
				// Bash returns 1 and dash returns 2 for an unset ${VAR?...}.
				if code != tc.code && !(tc.label == "undefined variable" && code == 1) {
					t.Fatalf("%s returned %d, expected %d", shell, code, tc.code)
				}
				log, values := parseIACScriptOutputs(strings.TrimSpace(string(stdout)), subID, []string{"EMPTY", "RESULT"})
				if tc.outputs && (!reflect.DeepEqual(values, map[string]string{"RESULT": multiline, "EMPTY": ""}) || strings.TrimSpace(log) != "export RESULT=ignored") {
					t.Fatalf("%s parsed incorrect results: %q %#v", shell, log, values)
				}
				if tc.outputs {
					_, values = parseIACScriptOutputs(string(stdout)+string(stdout), subID, []string{"EMPTY", "RESULT"})
				}
				if values != nil {
					t.Fatalf("%s accepted incomplete or duplicate results: %#v", shell, values)
				}
			}
		})
	}
}

func TestAppModelIACScriptOutputBindingsPostgres(t *testing.T) {
	db := modelDB(t)
	root := t.TempDir()
	const approved = "#!/bin/sh\nVERSION=$FIXTURE_HOST\nEMPTY=''\nSIBLING=$FIXTURE_HOST\nprintf '%s\\n' 'export VERSION=incidental-output'"
	const first, second = "node", "node.dc.example"
	const project, app, user = "env-a", "owner", "fixtureuser"
	var mode atomic.Int32
	var calls, submissions atomic.Int32
	var holdAfterFirst atomic.Bool
	var results sync.Map
	endpoint := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var body document
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || r.Header.Get("appid") != "salt-system" {
			t.Error("invalid Salt request", err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		response := document{}
		if r.Header.Get("appkey") == "login" {
			if holdAfterFirst.Load() {
				http.Error(w, "fixture interruption before the second dispatch", http.StatusServiceUnavailable)
				return
			}
			response["return"] = []document{{"token": "fixture-salt-token", "perms": []string{"version=3000"}}}
		} else {
			switch body.string("fun") {
			case "test.ping":
				response["return"] = []document{{first: true, second: true}}
			case "cmd.script":
				submissions.Add(1)
				targets, _ := body["tgt"].([]any)
				args, _ := body["arg"].([]any)
				if len(targets) != 1 || len(args) != 2 || args[1] != "runas="+user {
					t.Error("incorrect async script contract", body)
					http.Error(w, "invalid script request", http.StatusBadRequest)
					return
				}
				host := fmt.Sprint(targets[0])
				filename := filepath.Base(fmt.Sprint(args[0]))
				staged := filepath.Join(root, filename)
				script, err := os.ReadFile(staged)
				if err != nil || !bytes.HasPrefix(script, []byte(approved)) ||
					host == first && bytes.Contains(script, []byte("${SIBLING?")) ||
					host == second && bytes.Contains(script, []byte("${EMPTY?")) {
					t.Error("staged script contains wrong host declaration or source", err)
					http.Error(w, "invalid staged content", http.StatusBadRequest)
					return
				}
				cmd := exec.Command("/bin/sh", staged)
				cmd.Env = []string{"FIXTURE_HOST=" + host}
				stdout, err := cmd.Output()
				if err != nil {
					t.Error("fixture failed to execute compiled shell", err)
					http.Error(w, "fixture script failed", http.StatusInternalServerError)
					return
				}
				jid := strings.TrimSuffix(filename, ".sh")
				result := document{"retcode": 0, "stdout": string(stdout)}
				if host == second {
					switch mode.Load() {
					case 1:
						result = document{"retcode": 9, "stdout": string(stdout)}
					case 2:
						result = document{"retcode": "0", "stderr": string(stdout), "stdout": "output report absent"}
					case 3:
						result = nil
					}
				}
				receipts := document{host: result}
				if result == nil {
					// Even a completed response for another member of the job cannot
					// complete a missing receipt for this host.
					receipts = document{first: document{"retcode": 0, "stdout": string(stdout)}}
				}
				results.Store(jid, receipts)
				response["return"] = []document{{"jid": jid, "minions": []string{host}}}
				if host == first && mode.Load() == 4 {
					holdAfterFirst.Store(true)
				}
			case "jobs.lookup_jid":
				row, ok := results.Load(body.string("jid"))
				if !ok {
					t.Error("unexpected Salt job lookup")
					http.Error(w, "unknown job", http.StatusBadRequest)
					return
				}
				response["return"] = []document{row.(document)}
			default:
				t.Error("unexpected Salt operation", body.string("fun"))
				http.Error(w, "invalid operation", http.StatusBadRequest)
				return
			}
		}
		_ = json.NewEncoder(w).Encode(document{"code": "200", "data": response})
	}))
	defer endpoint.Close()
	registry, err := json.Marshal([]saltCommandRegistration{{Project: project, AppID: app, ExecUser: user, Content: approved,
		SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(approved))), Outputs: []string{"VERSION", "EMPTY", "SIBLING"}}})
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
	wrap := func(h http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.SetPathValue("project", project)
			h.ServeHTTP(w, r)
		})
	}
	RegisterWithStorageSources(mux, db, wrap, nil, provider, StorageSources{CheckManagedTargets: func(r *http.Request, hosts []string) (bool, error) {
		return appID(r) == app && r.PathValue("project") == project && slices.Equal(hosts, []string{first, second}), nil
	}})
	call := appDeployFixture(t, mux)
	const create = IACJobPrefix + "/create"
	request := document{"appid": app, "type": "script", "execUser": user, "agent": "saltstack", "hosts": []string{first, second},
		"timeout": 30, "script": approved}
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	body := func(outputs string) string {
		return strings.TrimSuffix(string(raw), "}") + `,"outputs":` + outputs + "}"
	}
	for _, invalid := range []string{
		`{"release":"node.NOT_REGISTERED"}`,
		`{"release":"node.dc.VERSION"}`,
		`{"release":"different.node.dc.example.VERSION"}`,
		`{"release":"node.VERSION","\u0072elease":"node.dc.example.VERSION"}`,
		`{"release":"node.VERSION"},"outputs":{"different":"node.dc.example.VERSION"}`,
		`{" ":"node.VERSION"}`,
		`{"release":"node.VERSION;printf injected"}`,
		`{"release":null}`,
	} {
		call("POST", create, app, body(invalid), "201")
	}
	if calls.Load() != 0 {
		t.Fatal("invalid output request reached the provider")
	}
	const bindings = `{"release":"node.VERSION","release_copy":"node.VERSION","empty":"node.EMPTY","region":"node.dc.example.SIBLING","different":"node.dc.example.VERSION"}`
	for _, tc := range []struct {
		name, status string
		mode         int32
	}{
		{"success", "success", 0},
		{"nonzero", "fail", 1},
		{"missing stdout", "fail", 2},
		{"interrupted", "running", 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mode.Store(tc.mode)
			id := objectField(call("POST", create, app, body(bindings), "200"), "data").string("jobId")
			const firstOnly = `{"empty":"","release":"node","release_copy":"node"}`
			const all = `{"different":"node.dc.example","empty":"","region":"node.dc.example","release":"node","release_copy":"node"}`
			want := firstOnly
			if tc.mode == 0 {
				want = all
			}
			path := IACJobPrefix + "/logs/" + id
			checkResult := func(status, want string) document {
				t.Helper()
				result := objectField(call("GET", path, app, "", "200"), "data")
				got, err := json.Marshal(result["outputs"])
				if err != nil || string(got) != want || result.string("status") != status {
					t.Fatalf("wrong aggregation: status=%s outputs=%s; want %s %s", result.string("status"), got, status, want)
				}
				return result
			}
			result := checkResult(tc.status, want)
			logs := objectField(result, "logs").objects(second)
			if tc.mode == 0 && (len(logs) != 2 || logs[1].string("logText") != "export VERSION=incidental-output") {
				t.Fatal("protocol records entered the successful log", logs)
			}
			if tc.mode == 2 && !strings.Contains(logs[len(logs)-1].string("logText"), "IaC 脚本输出缺失或格式无效") {
				t.Fatal("missing report was not logged", logs)
			}
			if tc.mode == 3 {
				_, err := db.Exec(`UPDATE liveops_deployment_doc SET payload=jsonb_set(payload,'{scriptDeadline}','"2000-01-01T00:00:00Z"')
				 WHERE family=$1 AND id=$2`, iacJobFamily, id)
				if err != nil {
					t.Fatal(err)
				}
				checkResult("timeout", firstOnly)
			}
		})
	}
	t.Run("partial dispatch resumes only remaining host", func(t *testing.T) {
		before := submissions.Load()
		mode.Store(4)
		id := objectField(call("POST", create, app, body(bindings), "200"), "data").string("jobId")
		holdAfterFirst.Store(false)
		mode.Store(0)
		var firstState, secondState, secondJID string
		if err := db.QueryRow(`SELECT payload->>'status' FROM liveops_deployment_doc WHERE family=$1 AND payload->>'parentJobId'=$2 AND payload->>'host'=$3`, iacSubJobFamily, id, first).Scan(&firstState); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRow(`SELECT payload->>'status', coalesce(payload->>'jid','') FROM liveops_deployment_doc
 WHERE family=$1 AND payload->>'parentJobId'=$2 AND payload->>'host'=$3`, iacSubJobFamily, id, second).Scan(&secondState, &secondJID); err != nil {
			t.Fatal(err)
		}
		if firstState != "running" || secondState != "queued" || secondJID != "" || submissions.Load() != before+1 {
			t.Fatal("did not preserve the undispatched host independently", firstState, secondState, secondJID, submissions.Load()-before)
		}
		path := IACJobPrefix + "/logs/" + id
		result := objectField(call("GET", path, app, "", "200"), "data")
		if result.string("status") != "running" || objectField(result, "outputs").string("release") != first {
			t.Fatal("missing first host result while resuming second host", result)
		}
		result = objectField(call("GET", path, app, "", "200"), "data")
		if result.string("status") != "success" || objectField(result, "outputs").string("different") != second || submissions.Load() != before+2 {
			t.Fatal("second host was not resumed exactly once", result)
		}
	})
	if submissions.Load() != 10 {
		t.Fatalf("expected one submission per host and request, got %d", submissions.Load())
	}
}
