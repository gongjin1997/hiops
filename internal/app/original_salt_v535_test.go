package app

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/node/saltjob"
)

func newMockSaltV535Master(t *testing.T, pingResults map[string]bool, wheelKeys map[string][]string) (*httptest.Server, *sync.Mutex, map[string][]byte) {
	t.Helper()
	var mu sync.Mutex
	files := map[string][]byte{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/login" {
			exp := float64(time.Now().Add(time.Hour).Unix())
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []map[string]any{{"token": "mock-v535-token", "expire": exp}}})
			return
		}
		var calls []struct {
			Client string         `json:"client"`
			Fun    string         `json:"fun"`
			Tgt    []string       `json:"tgt"`
			Arg    []string       `json:"arg"`
			Kwarg  map[string]any `json:"kwarg"`
			Match  string         `json:"match"`
		}
		if err := json.NewDecoder(r.Body).Decode(&calls); err != nil || len(calls) == 0 {
			w.WriteHeader(400)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		returns := make([]any, 0, len(calls))
		for _, c := range calls {
			switch c.Fun {
			case "test.ping":
				out := map[string]any{}
				for _, host := range c.Tgt {
					if ok, exists := pingResults[host]; exists {
						out[host] = ok
					} else {
						out[host] = true
					}
				}
				returns = append(returns, out)
			case "key.list_all":
				returns = append(returns, map[string]any{
					"data": map[string]any{
						"return": map[string]any{
							"minions":          wheelKeys["minions"],
							"minions_rejected": wheelKeys["minions_rejected"],
							"minions_denied":   wheelKeys["minions_denied"],
						},
					},
				})
			case "file.check_hash":
				p, expected := c.Arg[0], strings.TrimPrefix(c.Arg[1], "sha256:")
				data, ok := files[p]
				matched := false
				if ok {
					sum := sha256.Sum256(data)
					matched = hex.EncodeToString(sum[:]) == expected
				}
				returns = append(returns, map[string]any{c.Tgt[0]: matched})
			case "file.stats":
				p := c.Arg[0]
				if data, ok := files[p]; ok {
					sum := sha256.Sum256(data)
					returns = append(returns, map[string]any{
						c.Tgt[0]: map[string]any{
							"type":   "file",
							"target": p,
							"mode":   "0644",
							"size":   len(data),
							"sum":    hex.EncodeToString(sum[:]),
						},
					})
				} else {
					isDir := p == "/opt/hiops/files"
					if !isDir {
						prefix := p + "/"
						for fp := range files {
							if strings.HasPrefix(fp, prefix) {
								isDir = true
								break
							}
						}
					}
					if isDir {
						returns = append(returns, map[string]any{
							c.Tgt[0]: map[string]any{"type": "dir", "target": p, "mode": "0755"},
						})
					} else {
						returns = append(returns, map[string]any{c.Tgt[0]: map[string]any{}})
					}
				}
			case "hashutil.base64_encodefile":
				data := files[c.Arg[0]]
				returns = append(returns, map[string]any{c.Tgt[0]: base64.StdEncoding.EncodeToString(data)})
			case "file.makedirs":
				returns = append(returns, map[string]any{c.Tgt[0]: true})
			case "hashutil.base64_decodefile":
				decoded, err := base64.StdEncoding.DecodeString(c.Arg[0])
				if err != nil {
					w.WriteHeader(500)
					return
				}
				files[c.Arg[1]] = decoded
				returns = append(returns, map[string]any{c.Tgt[0]: true})
			default:
				returns = append(returns, map[string]any{})
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"return": returns})
	}))
	t.Cleanup(srv.Close)
	return srv, &mu, files
}

func TestV535SaltCheckFileHashAndCrossMasterRemoteCopyPostgres(t *testing.T) {
	if isolateSaltTestCA(t, t.Name()) {
		return
	}
	const app = "v535-salt-app"
	credKey := strings.Repeat("85", 32)

	masterA, muA, filesA := newMockSaltV535Master(t,
		map[string]bool{"minion-a": true},
		map[string][]string{"minions": {"minion-a"}},
	)
	masterB, muB, filesB := newMockSaltV535Master(t,
		map[string]bool{"minion-b": true, "minion-timeout": false},
		map[string][]string{"minions": {"minion-b", "minion-timeout"}},
	)

	payload := []byte("hiops-535-cross-master-payload\nline-2\n")
	sumBytes := sha256.Sum256(payload)
	payloadSHA := hex.EncodeToString(sumBytes[:])
	muA.Lock()
	filesA["/opt/hiops/files/release/app.conf"] = payload
	muA.Unlock()

	s, h := projectionServer(t, Options{
		LegacyAppID: app,
		Delivery:    wire.Options{CredentialKey: credKey},
	})
	admin := loginProjectionUser(t, h, "admin")

	envDB := mainEnvDB(t, s)
	seedMasterHost := func(masterID int, endpoint, asset, host, ip, minion string) {
		t.Helper()
		secret, err := keyring.SealCredential(credKey, "master/main/"+strings.TrimSpace(string(rune('0'+masterID/100))+string(rune('0'+(masterID/10)%10))+string(rune('0'+masterID%10))), "salt-pass")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := envDB.Exec(`INSERT INTO node_salt_masters(id,endpoint,address,username,secret,properties,creator,updater) OVERRIDING SYSTEM VALUE
 VALUES($1,$2,'127.0.0.1','saltuser',$3,'{"eauth":"pam"}','initial-admin','initial-admin') ON CONFLICT (id) DO NOTHING`, masterID, endpoint, secret); err != nil {
			t.Fatal(err)
		}
		if _, err := envDB.Exec(`INSERT INTO cmdb_instances(kind,id,payload) VALUES('cmdb_host_t',$1,jsonb_build_object(
 'id',$1::text,'appid',$2::text,'host_name',$3::text,'host_innerip',$4::text,'pip',$5::text))`, asset, app, host, ip, masterID); err != nil {
			t.Fatal(err)
		}
		if _, err := envDB.Exec(`INSERT INTO node_salt_minion_bindings(app_id,asset_id,host_name,host_ip,master_id,minion_id,actor)
 VALUES($1,$2,$3,$4,$5,$6,'initial-admin')`, app, asset, host, ip, masterID, minion); err != nil {
			t.Fatal(err)
		}
	}
	seedMasterHost(801, masterA.URL, "asset-a", "host-a", "192.0.2.101", "minion-a")
	seedMasterHost(802, masterB.URL, "asset-b", "host-b", "192.0.2.102", "minion-b")
	seedMasterHost(802, masterB.URL, "asset-timeout", "host-timeout", "192.0.2.103", "minion-timeout")

	// Login to obtain a scoped token covering all 3 Salt hosts across 2 distinct masters.
	var loginOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsSalt/api/salt/login", httpx.PortalInput{
		"type":     "salt",
		"hostList": []string{"host-a", "host-b", "host-timeout"},
	}, admin, 200, &loginOut)
	token := loginOut["return"].([]any)[0].(map[string]any)["token"].(string)

	// 1. test.check: aggregates ok / timeout across both Salt masters and unregistered for unknown host.
	var checkOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsSalt/api/salt", httpx.PortalInput{
		"type":  "salt",
		"fun":   "test.check",
		"tgt":   []string{"host-a", "host-timeout", "ghost-host"},
		"token": token,
	}, admin, 200, &checkOut)
	retMap := checkOut["return"].(map[string]any)
	hostAStatus := retMap["host-a"].(map[string]any)
	hostTimeoutStatus := retMap["host-timeout"].(map[string]any)
	ghostStatus := retMap["ghost-host"].(map[string]any)
	foundAOK := false
	for _, v := range hostAStatus {
		if v == "ok" {
			foundAOK = true
		}
	}
	foundTimeout := false
	for _, v := range hostTimeoutStatus {
		if v == "timeout" {
			foundTimeout = true
		}
	}
	if !foundAOK || !foundTimeout || ghostStatus["local"] != "unregistered" {
		t.Fatalf("unexpected test.check result: %+v", retMap)
	}

	// 2. file.check_hash: matches true on host-a, false on wrong hash, rejects traversal outside /opt/hiops/files/.
	var hashOK httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsSalt/api/salt", httpx.PortalInput{
		"type":  "salt",
		"fun":   "file.check_hash",
		"tgt":   []string{"host-a", "host-b"},
		"arg":   []string{"/opt/hiops/files/release/app.conf", "sha256:" + payloadSHA},
		"token": token,
	}, admin, 200, &hashOK)
	hashRes := hashOK["return"].([]any)[0].(map[string]any)
	if hashRes["host-a"] != true || hashRes["host-b"] != false {
		t.Fatalf("expected host-a=true host-b=false before copy, got: %+v", hashRes)
	}

	// Reject disallowed path outside /opt/hiops/files/
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsSalt/api/salt", httpx.PortalInput{
		"type":  "salt",
		"fun":   "file.check_hash",
		"tgt":   []string{"host-a"},
		"arg":   []string{"/etc/passwd", "sha256:" + payloadSHA},
		"token": token,
	}, admin, 422, nil)

	// 3. file.remote_copy: async cross-master copy from host-a (Master A) -> host-b (Master B).
	var copyOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsSalt/api/salt", httpx.PortalInput{
		"type":        "salt",
		"fun":         "file.remote_copy",
		"src":         "host-a",
		"tgt":         []string{"host-b"},
		"srcFileName": "/opt/hiops/files/release/app.conf",
		"tgtFileName": "/opt/hiops/files/deployed/app.conf",
		"token":       token,
	}, admin, 200, &copyOut)
	copyRet := copyOut["return"].([]any)[0].(map[string]any)
	jid, _ := copyRet["jid"].(string)
	if len(jid) != 32 {
		t.Fatalf("expected 32-hex jid, got: %+v", copyOut)
	}

	// Verify cross-master copy is durably queued in scheduler_tasks (stays Running
	// until unified scheduler executes it, surviving restarts; Issue 20).
	var pendingOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsSalt/api/salt", httpx.PortalInput{
		"type":   "salt",
		"client": "runner",
		"fun":    "jobs.lookup_jid",
		"jid":    jid,
		"token":  token,
	}, admin, 200, &pendingOut)
	if st, _ := pendingOut["return"].([]any)[0].(map[string]any)["host-b"].(string); st != "Running" {
		t.Fatalf("expected remote copy to remain Running until scheduler claims task, got %q", st)
	}
	if worked, err := s.SchedulerRunner().ProcessKindOnce(t.Context(), saltjob.KindSaltRemoteCopy); err != nil || !worked {
		t.Fatalf("scheduler failed to execute %s task: worked=%t err=%v", saltjob.KindSaltRemoteCopy, worked, err)
	}

	var lookOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsSalt/api/salt", httpx.PortalInput{
		"type":   "salt",
		"client": "runner",
		"fun":    "jobs.lookup_jid",
		"jid":    jid,
		"token":  token,
	}, admin, 200, &lookOut)
	status, _ := lookOut["return"].([]any)[0].(map[string]any)["host-b"].(string)
	if status != "Success" {
		t.Fatalf("expected remote copy status=Success on host-b, got %q", status)
	}

	// Verify exact bytes landed on Master B and file.check_hash now returns true on host-b!
	muB.Lock()
	gotBytes := append([]byte(nil), filesB["/opt/hiops/files/deployed/app.conf"]...)
	muB.Unlock()
	if string(gotBytes) != string(payload) {
		t.Fatalf("Master B bytes mismatch: got %q want %q", string(gotBytes), string(payload))
	}

	var hashAfter httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsSalt/api/salt", httpx.PortalInput{
		"type":  "salt",
		"fun":   "file.check_hash",
		"tgt":   []string{"host-b"},
		"arg":   []string{"/opt/hiops/files/deployed/app.conf", "sha256:" + payloadSHA},
		"token": token,
	}, admin, 200, &hashAfter)
	if hashAfter["return"].([]any)[0].(map[string]any)["host-b"] != true {
		t.Fatalf("expected file.check_hash true on host-b after remote_copy, got: %+v", hashAfter)
	}
}
