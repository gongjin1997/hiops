package app

import (
	"bytes"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/node/salt"
	"hiops/internal/node/saltjob"
)

func TestSaltFilePresenceHTTPPostgres(t *testing.T) {
	// The production TLS client uses the system roots. Supply the fixed
	// httptest CA in a child so parallel packages never inherit fixture trust.
	const child = "HIOPS_TEST_SALT_PRESENCE_CHILD"
	if os.Getenv(child) != "1" {
		if os.Getenv("HIOPS_TEST_DATABASE_URL") == "" {
			t.Skip("requires the PostgreSQL integration database")
		}
		tls := httptest.NewTLSServer(nil)
		cert := tls.Certificate().Raw
		tls.Close()
		ca := filepath.Join(t.TempDir(), "ca.pem")
		if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), 0600); err != nil {
			t.Fatal(err)
		}
		binary, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), binary, "-test.run=^TestSaltFilePresenceHTTPPostgres$")
		cmd.Env = append(os.Environ(), child+"=1", "SSL_CERT_FILE="+ca)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("isolated HTTPS integration: %v\n%s", err, output)
		}
		return
	}

	const source, destination = "salt://file/service.conf", "/opt/hiops/files/service.conf"
	srv, h := projectionServer(t, Options{Delivery: wire.Options{CredentialKey: strings.Repeat("ab", 32)}})
	envDB := mainEnvDB(t, srv)
	cookie := loginProjectionUser(t, h, "admin")
	var actions atomic.Int32
	var changeRule atomic.Bool
	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/login" {
			fmt.Fprintf(w, `{"return":[{"token":"local-presence-test","expire":%d}]}`, time.Now().Add(time.Minute).Unix())
			return
		}
		var input []struct {
			Fun, Client string
			Arg, Tgt    []string
		}
		if r.URL.Path != "/" || r.Header.Get("X-Auth-Token") != "local-presence-test" || json.NewDecoder(r.Body).Decode(&input) != nil ||
			len(input) != 1 || input[0].Client != "local" || len(input[0].Tgt) != 1 || len(input[0].Arg) != 1 {
			t.Error("unscoped metadata request")
			w.WriteHeader(400)
			return
		}
		actions.Add(1)
		call := input[0]
		minion, path := call.Tgt[0], call.Arg[0]
		var value any
		switch {
		case call.Fun == "file.stats" && path == "/opt/hiops/files":
			value = httpx.PortalInput{"type": "dir", "target": path, "mode": "0755"}
		case call.Fun == "file.stats" && path == destination && minion == "salt-present":
			value = httpx.PortalInput{"type": "file", "target": path, "mode": "0644"}
			if changeRule.Swap(false) {
				if _, err := envDB.Exec("UPDATE node_salt_file_rules SET rule_version=gen_random_uuid() WHERE destination=$1 AND asset_id=(SELECT asset_id FROM node_salt_minion_bindings WHERE minion_id=$2)", destination, minion); err != nil {
					t.Error(err)
				}
			}
		case call.Fun == "file.stats" && path == destination:
			value = "ERROR: Path not found: " + path
		case call.Fun == "file.readdir" && path == "/opt/hiops/files" && minion == "salt-missing":
			value = []string{".", "..", "private-sibling.conf"}
		case call.Fun == "file.readdir" && path == "/opt/hiops/files" && minion == "salt-denied":
			value = "permission denied"
		default:
			t.Error("unexpected Salt operation or path")
			w.WriteHeader(400)
			return
		}
		json.NewEncoder(w).Encode(httpx.PortalInput{"return": []httpx.PortalInput{{minion: value}}})
	}))
	defer tls.Close()

	request := func(method, path, environment string, auth *http.Cookie, token string, body httpx.PortalInput, status int) httpx.PortalInput {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(method, path, bytes.NewReader(raw)).WithContext(t.Context())
		r.AddCookie(auth)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-HiOPS-Environment", environment)
		r.Header.Set("X-Auth-Token", token)
		out := httptest.NewRecorder()
		h.ServeHTTP(out, r)
		var result httpx.PortalInput
		if out.Code != status || json.Unmarshal(out.Body.Bytes(), &result) != nil {
			t.Fatalf("%s returned %d, expected %d: %s", path, out.Code, status, out.Body)
		}
		if bytes.Contains(out.Body.Bytes(), []byte("private-sibling.conf")) {
			t.Fatal("private sibling name leaked")
		}
		return result
	}
	save := func(method, path string, body httpx.PortalInput) httpx.PortalInput {
		t.Helper()
		res := request(method, path, "main", cookie, "", body, 200)
		if res["code"] != "200" && res["ret"] != float64(0) {
			t.Fatal(res)
		}
		return res
	}
	master := save("POST", salt.MasterConfigPath+"/saveSaltMaster", httpx.PortalInput{"masterApi": tls.URL, "masterIp": "127.0.0.1", "username": "presence-user", "password": "presence-fixture"})
	id := master["data"].(map[string]any)["id"]
	names := []string{"present", "missing", "denied", "no-rule"}
	versions := map[string]string{}
	grants := map[string]string{}
	for i, name := range names {
		host := save("POST", httpx.LegacyPrefix+"/cmdb/api/host/report", httpx.PortalInput{"host_name": name, "host_innerip": fmt.Sprintf("192.0.2.%d", i+210), "pip": fmt.Sprint(id)})
		asset := host["data"].([]any)[0].(map[string]any)["id"]
		bind := save("PUT", salt.SaltMinionBindingPath, httpx.PortalInput{"assetId": asset, "masterId": id, "minionId": "salt-" + name, "expectedVersion": ""})
		grants[name] = bind["data"].(map[string]any)["bindingVersion"].(string)
		if name != "no-rule" {
			rule := save("PUT", salt.SaltMinionFilesPath, httpx.PortalInput{"assetId": asset, "source": source, "destination": destination, "sha256": strings.Repeat("a", 64), "bindingVersion": grants[name], "expectedVersion": ""})
			versions[name] = rule["data"].(map[string]any)["ruleVersion"].(string)
		}
	}
	ticket := func(hosts []string) string {
		r := request("POST", saltjob.OriginalSaltAPI+"/login", "main", cookie, "", httpx.PortalInput{"type": "salt", "hostList": hosts}, 200)["return"].([]any)[0].(map[string]any)
		if !slices.Contains(r["perms"].([]any), any("file.file_exists")) {
			t.Fatal("login omitted scoped file existence")
		}
		return r["token"].(string)
	}
	broad, limited := ticket(names), ticket(names[:1])
	query := func(hosts ...string) httpx.PortalInput {
		return httpx.PortalInput{"type": "salt", "fun": "file.file_exists", "tgt_type": "list", "client": "local", "tgt": hosts, "arg": []string{destination}}
	}
	observe := func(token string, q httpx.PortalInput, status int) httpx.PortalInput {
		return request("POST", saltjob.OriginalSaltAPI, "main", cookie, token, q, status)
	}
	values := observe(broad, query("192.0.2.210", "missing"), 200)["return"].([]any)[0].(map[string]any)
	if len(values) != 2 || values["present"] != "true" || values["missing"] != "false" {
		t.Fatal(values)
	}
	values = observe(broad, query("present", "denied"), 502)["return"].([]any)[0].(map[string]any)
	if len(values) != 1 || values["present"] != "true" {
		t.Fatal("unconfirmed path reported as missing", values)
	}
	count := actions.Load()
	observe(limited, query("present", "missing"), 403)
	observe(broad, query("present", "no-rule"), 403)
	observe(broad, query("present", "192.0.2.210"), 422)
	otherPath := query("present")
	otherPath["arg"] = []string{"/opt/hiops/files/unregistered"}
	observe(broad, otherPath, 403)
	request("POST", saltjob.OriginalSaltAPI, "main", loginProjectionUser(t, h, "admin"), broad, query("present"), 401)
	otherEnv := createProjectionEnvironment(t, h, cookie, "Salt file presence environment")
	request("POST", saltjob.OriginalSaltAPI, otherEnv, cookie, broad, query("present"), 401)
	pinned := query("present")
	pinned["expectedBindingVersion"], pinned["expectedRuleVersion"] = grants["present"], versions["missing"]
	observe(broad, pinned, 409)
	if actions.Load() != count {
		t.Fatal("invalid or out-of-scope request contacted the master")
	}
	pinned["expectedRuleVersion"] = versions["present"]
	changeRule.Store(true)
	if out := observe(broad, pinned, 409); out["return"] != nil || out["data"] != nil || changeRule.Load() {
		t.Fatal("a rule changed while the master replied, yet a value escaped", out)
	}
}
