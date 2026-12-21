package saltapi_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/httpx"
	"hiops/internal/keyring"
	"hiops/internal/keyring/rotate"
	"hiops/internal/node/salt"
	"hiops/internal/node/saltjob"
	"hiops/internal/testkit/sampleproduct"
)

type p609MockSaltMaster struct {
	mu           sync.Mutex
	username     string
	password     string
	token        string
	denyLogin    bool
	fileDigest   string
	loginCount   atomic.Int32
	pingCount    atomic.Int32
	fileCheckCnt atomic.Int32
}

func (m *p609MockSaltMaster) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if r.URL.Path == "/login" {
		m.loginCount.Add(1)
		var in map[string]string
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		m.mu.Lock()
		wantUser, wantPass, deny, tok := m.username, m.password, m.denyLogin, m.token
		m.mu.Unlock()
		if deny || in["eauth"] != "pam" || in["username"] != wantUser || in["password"] != wantPass {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = fmt.Fprintf(w, `{"return":[{"token":%q,"expire":%d}]}`, tok, time.Now().Add(5*time.Minute).Unix())
		return
	}
	if r.URL.Path != "/" {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	m.mu.Lock()
	wantTok, digest := m.token, m.fileDigest
	m.mu.Unlock()
	if r.Header.Get("X-Auth-Token") != wantTok {
		w.WriteHeader(http.StatusUnauthorized)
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
	if json.NewDecoder(r.Body).Decode(&calls) != nil || len(calls) == 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	reply := func(items ...any) {
		_ = json.NewEncoder(w).Encode(map[string]any{"return": items})
	}
	first := calls[0]
	if first.Fun == "test.ping" && len(first.Tgt) == 1 {
		m.pingCount.Add(1)
		minion := first.Tgt[0]
		if len(calls) == 2 && calls[1].Fun == "key.list_all" {
			reply(
				map[string]any{minion: true},
				map[string]any{"data": map[string]any{"return": map[string]any{"minions": []string{minion}}}},
			)
			return
		}
		reply(map[string]any{minion: true})
		return
	}
	if len(first.Tgt) == 1 && len(first.Arg) == 1 {
		minion := first.Tgt[0]
		targetPath := first.Arg[0]
		m.fileCheckCnt.Add(1)
		switch first.Fun {
		case "file.is_hardlink":
			reply(map[string]any{minion: false})
			return
		case "file.stats":
			st := map[string]any{"target": targetPath, "mode": "0644", "type": "file"}
			if targetPath == "/opt/hiops/files" || targetPath == "/opt/hiops/files/p609" {
				st["type"] = "dir"
				st["mode"] = "0755"
			} else if first.Kwarg["hash_type"] == "sha256" {
				st["sum"] = digest
			}
			reply(map[string]any{minion: st})
			return
		}
	}
	w.WriteHeader(http.StatusBadRequest)
}

func p609DoWithAuth(t *testing.T, baseURL string, client *http.Client, session, csrf *http.Cookie, method, path string, body any, extra map[string]string) (int, []byte) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, baseURL+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if session != nil {
		req.AddCookie(session)
	}
	if csrf != nil {
		req.AddCookie(csrf)
		if method != http.MethodGet && method != http.MethodHead {
			req.Header.Set("X-CSRF-Token", csrf.Value)
		}
	}
	for k, v := range extra {
		req.Header.Set(k, v)
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	return resp.StatusCode, raw
}

func p609RandomHexKey(t *testing.T) string {
	t.Helper()
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b[:])
}

func TestP609SaltV1MasterCompatAndBindingSyncPostgres(t *testing.T) {
	const childEnv = "HIOPS_TEST_P609_SALT_COMPAT_CHILD"
	if os.Getenv(childEnv) != "1" {
		if os.Getenv("HIOPS_TEST_DATABASE_URL") == "" {
			t.Skip("requires HIOPS_TEST_DATABASE_URL")
		}
		probeTLS := httptest.NewTLSServer(nil)
		certDER := probeTLS.Certificate().Raw
		probeTLS.Close()
		caFile := filepath.Join(t.TempDir(), "p609-ca.pem")
		if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER}), 0o600); err != nil {
			t.Fatal(err)
		}
		bin, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), bin, "-test.v", "-test.run=^TestP609SaltV1MasterCompatAndBindingSyncPostgres$")
		cmd.Env = append(os.Environ(), childEnv+"=1", "SSL_CERT_FILE="+caFile)
		out, err := cmd.CombinedOutput()
		t.Logf("%s", string(out))
		if err != nil {
			t.Fatalf("isolated TLS child failed: %v", err)
		}
		return
	}

	h := sampleproduct.NewPreviousClusterHarness(t, 0)
	h.AllowLocalOutbound()
	envA := h.EnvID
	envADB := h.EnvDB()

	// Create a second isolated environment envB to verify cross-environment isolation.
	var envBResp struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":  "P6-09 Isolated Env B",
		"class": "staging",
	}, http.StatusCreated, &envBResp)
	envB := envBResp.ID

	goodSum := sha256.Sum256([]byte("p609-good-config=1\n"))
	goodDigest := hex.EncodeToString(goodSum[:])
	badSum := sha256.Sum256([]byte("p609-tampered-config=1\n"))
	badDigest := hex.EncodeToString(badSum[:])

	mock1 := &p609MockSaltMaster{
		username:   "p609saltv1",
		password:   "P609-V1-Master-Pass!",
		token:      "p609-tok-m1",
		fileDigest: badDigest,
	}
	srv1 := httptest.NewTLSServer(mock1)
	defer srv1.Close()

	mock2 := &p609MockSaltMaster{
		username:   "p609saltv2",
		password:   "P609-V2-Master-Pass!",
		token:      "p609-tok-m2",
		fileDigest: goodDigest,
	}
	srv2 := httptest.NewTLSServer(mock2)
	defer srv2.Close()

	mockLegacy := &p609MockSaltMaster{
		username:   "p609legacy",
		password:   "P609-Legacy-Pass!",
		token:      "p609-tok-legacy",
		fileDigest: goodDigest,
	}
	srvLegacy := httptest.NewTLSServer(mockLegacy)
	defer srvLegacy.Close()

	t.Run("console-revision-credential-and-probe", func(t *testing.T) {
		base := "/api/v1/environments/" + envA + "/salt/masters"
		var master struct{ ID int64 }
		h.API("POST", base, obj{"endpoint": srv1.URL, "address": "127.0.0.9", "username": mock1.username, "password": mock1.password}, 201, &master)
		url := fmt.Sprintf("%s/%d", base, master.ID)
		check := func(rev int, want string) {
			t.Helper()
			var got struct {
				ID, Revision    int64
				Status, Running string
			}
			h.API("POST", url+"/scan", obj{"revision": rev}, 200, &got)
			if got.ID != master.ID || got.Revision != int64(rev) || got.Status != want || got.Running != want {
				t.Fatalf("probe %d status %s", rev, got.Status)
			}
		}
		check(1, "ok")
		in := obj{"revision": 1, "endpoint": srv1.URL, "address": "127.0.0.9", "username": mock1.username}
		var updated obj
		h.API("PUT", url, in, 200, &updated)
		if updated["revision"] != float64(2) || updated["hasPassword"] != true || updated["password"] != nil || updated["running"] != "unknown" {
			t.Fatalf("invalid edit revision=%v saved=%v running=%v", updated["revision"], updated["hasPassword"], updated["running"])
		}
		check(2, "ok")
		prior := mock1.loginCount.Load()
		h.API("POST", url+"/scan", obj{"revision": 1}, 409, nil)
		h.API("PUT", url, in, 409, nil)
		if mock1.loginCount.Load() != prior {
			t.Fatal("stale scan contacted the master")
		}
		in["revision"] = 2
		in["endpoint"] = srv2.URL
		in["username"] = mock2.username
		h.API("PUT", url, in, 422, nil)
		in["address"] = "127.0.0.8"
		in["password"] = mock2.password
		h.API("PUT", url, in, 200, &updated)
		check(3, "ok")
		mock2.mu.Lock()
		mock2.denyLogin = true
		mock2.mu.Unlock()
		check(3, "fail")
		mock2.mu.Lock()
		mock2.denyLogin = false
		mock2.mu.Unlock()
		in["endpoint"] = "http://169.254.169.254"
		in["revision"] = 3
		h.API("PUT", url, in, 422, nil)
		h.API("DELETE", url, nil, 200, nil)
		h.API("POST", url+"/scan", obj{"revision": 3}, 404, nil)
		mock1.loginCount.Store(0)
		mock2.loginCount.Store(0)
	})
	// 1. Create CMDB hosts strictly through formal /api/v1/environments/{env}/hosts.
	type hostResp struct {
		ID           string `json:"id"`
		HostName     string `json:"hostName"`
		Address      string `json:"address"`
		ChannelType  string `json:"channelType"`
		SaltMasterID int64  `json:"saltMasterId"`
		SaltMinionID string `json:"saltMinionId"`
	}
	createHost := func(env, name, addr string) hostResp {
		t.Helper()
		var out hostResp
		h.API(http.MethodPost, "/api/v1/environments/"+env+"/hosts", map[string]any{
			"hostName": name,
			"address":  addr,
		}, http.StatusCreated, &out)
		return out
	}
	hostA := createHost(envA, "p609-salt-a", "192.0.2.61")
	hostB := createHost(envA, "p609-salt-b", "192.0.2.62")
	hostRetired := createHost(envA, "p609-retired", "192.0.2.63")
	hostGo := createHost(envA, "p609-go-node", "192.0.2.64")
	hostLegacy := createHost(envA, "p609-legacy-h", "192.0.2.65")
	hostOtherEnv := createHost(envB, "p609-envb-host", "192.0.2.66")
	hostWithPip := createHost(envA, "p609-pip-pre", "192.0.2.67")

	// Retire hostRetired through formal lifecycle API.
	h.API(http.MethodPut, fmt.Sprintf("/api/v1/environments/%s/hosts/%s/lifecycle", envA, hostRetired.ID), map[string]any{
		"status": "retired",
		"reason": "P6-09 retirement guard test",
	}, http.StatusOK, nil)

	// Register a Go Agent in envA for hostGo, and a same-name/same-IP Go Agent in envB for hostA (must NOT conflict across envs).
	h.API(http.MethodPost, "/api/v1/environments/"+envA+"/nodes", map[string]any{
		"name":        hostGo.HostName,
		"environment": "staging",
		"address":     hostGo.Address,
	}, http.StatusCreated, nil)
	h.API(http.MethodPost, "/api/v1/environments/"+envB+"/nodes", map[string]any{
		"name":        hostA.HostName,
		"environment": "staging",
		"address":     hostA.Address,
	}, http.StatusCreated, nil)

	// 2. Register v1 Salt masters strictly through formal POST /api/v1/environments/{envA}/salt/masters.
	type masterResp struct {
		ID       int64  `json:"id"`
		Endpoint string `json:"endpoint"`
		Address  string `json:"address"`
		Status   string `json:"status"`
	}
	createV1Master := func(endpoint, addr, user, pass string) masterResp {
		t.Helper()
		var out masterResp
		h.API(http.MethodPost, "/api/v1/environments/"+envA+"/salt/masters", map[string]any{
			"endpoint": endpoint,
			"address":  addr,
			"username": user,
			"password": pass,
		}, http.StatusCreated, &out)
		return out
	}
	m1 := createV1Master(srv1.URL, "127.0.0.1", mock1.username, mock1.password)
	m2 := createV1Master(srv2.URL, "127.0.0.1", mock2.username, mock2.password)
	mHTTP := createV1Master("http://127.0.0.1:18080", "127.0.0.1", "p609http", "P609-HTTP-Only-Pass!")

	// Verify initial state is configured/unknown.
	readMasters := func() map[int64]struct{ Status, Running string } {
		t.Helper()
		var list struct {
			Items []struct {
				ID      int64  `json:"id"`
				Status  string `json:"status"`
				Running string `json:"running"`
			} `json:"items"`
		}
		h.API(http.MethodGet, "/api/v1/environments/"+envA+"/salt/masters", nil, http.StatusOK, &list)
		out := map[int64]struct{ Status, Running string }{}
		for _, it := range list.Items {
			out[it.ID] = struct{ Status, Running string }{it.Status, it.Running}
		}
		return out
	}
	if st := readMasters()[m1.ID]; st.Status != "configured" || st.Running != "unknown" {
		t.Fatalf("initial v1 master state = %+v, want configured/unknown", st)
	}

	envHeader := map[string]string{httpx.CanonicalEnvHeader: envA}
	doAdmin := func(method, path string, body any, extra map[string]string) (int, []byte) {
		return p609DoWithAuth(t, h.HTTP.URL, h.HTTP.Client(), h.AdminCookie, h.CSRFCookie, method, path, body, extra)
	}

	// 3. Subtest: v1 PUT /salt/bindings guard rejections (missing/cross-env/retired/Go-Agent/HTTP-master/mismatch/bad-minion).
	t.Run("v1-binding-guards", func(t *testing.T) {
		bindingsPath := "/api/v1/environments/" + envA + "/salt/bindings"
		cases := []struct {
			name   string
			body   map[string]any
			status int
		}{
			{
				name:   "missing-asset",
				body:   map[string]any{"assetId": "no-such-asset", "hostName": "ghost", "hostIp": "192.0.2.99", "masterId": m1.ID, "minionId": "minion-ghost"},
				status: http.StatusConflict,
			},
			{
				name:   "cross-env-asset",
				body:   map[string]any{"assetId": hostOtherEnv.ID, "hostName": hostOtherEnv.HostName, "hostIp": hostOtherEnv.Address, "masterId": m1.ID, "minionId": "minion-envb"},
				status: http.StatusConflict,
			},
			{
				name:   "retired-host",
				body:   map[string]any{"assetId": hostRetired.ID, "hostName": hostRetired.HostName, "hostIp": hostRetired.Address, "masterId": m1.ID, "minionId": "minion-ret"},
				status: http.StatusConflict,
			},
			{
				name:   "go-agent-conflict",
				body:   map[string]any{"assetId": hostGo.ID, "hostName": hostGo.HostName, "hostIp": hostGo.Address, "masterId": m1.ID, "minionId": "minion-go"},
				status: http.StatusConflict,
			},
			{
				name:   "non-https-master",
				body:   map[string]any{"assetId": hostA.ID, "hostName": hostA.HostName, "hostIp": hostA.Address, "masterId": mHTTP.ID, "minionId": "minion-http"},
				status: http.StatusConflict,
			},
			{
				name:   "host-identity-mismatch",
				body:   map[string]any{"assetId": hostA.ID, "hostName": "wrong-name", "hostIp": hostA.Address, "masterId": m1.ID, "minionId": "minion-wrong"},
				status: http.StatusConflict,
			},
			{
				name:   "minion-id-too-long",
				body:   map[string]any{"assetId": hostA.ID, "hostName": hostA.HostName, "hostIp": hostA.Address, "masterId": m1.ID, "minionId": strings.Repeat("m", 129)},
				status: http.StatusUnprocessableEntity,
			},
			{
				name:   "invalid-minion-id",
				body:   map[string]any{"assetId": hostA.ID, "hostName": hostA.HostName, "hostIp": hostA.Address, "masterId": m1.ID, "minionId": "bad*minion"},
				status: http.StatusUnprocessableEntity,
			},
		}
		for _, tc := range cases {
			code, raw := doAdmin(http.MethodPut, bindingsPath, tc.body, nil)
			if code != tc.status {
				t.Errorf("%s: got HTTP %d, want %d (body=%s)", tc.name, code, tc.status, string(raw))
			}
		}
	})

	// 4. Bind hostA -> m1 through formal v1 PUT /salt/bindings (despite same-name Go Agent in envB!).
	var bindA struct {
		BindingVersion string `json:"bindingVersion"`
	}
	h.API(http.MethodPut, "/api/v1/environments/"+envA+"/salt/bindings", map[string]any{
		"assetId":  hostA.ID,
		"hostName": hostA.HostName,
		"hostIp":   hostA.Address,
		"masterId": m1.ID,
		"minionId": "minion-p609-a",
	}, http.StatusOK, &bindA)
	if bindA.BindingVersion == "" {
		t.Fatal("expected non-empty bindingVersion")
	}

	readCMDBHostFields := func(assetID string) (pip, ch, minion string, masterID int64) {
		t.Helper()
		var mid sql.NullInt64
		if err := envADB.QueryRowContext(t.Context(), `SELECT coalesce(payload->>'pip',''), coalesce(payload->>'channel_type',''),
 coalesce(payload->>'salt_minion_id',''), NULLIF(payload->>'salt_master_id','')::bigint
 FROM cmdb_instances WHERE kind='cmdb_host_t' AND id=$1`, assetID).Scan(&pip, &ch, &minion, &mid); err != nil {
			t.Fatal(err)
		}
		return pip, ch, minion, mid.Int64
	}

	// 5. Subtest: CMDB channel fields & pip synchronized on v1 PUT /salt/bindings.
	t.Run("v1-binding-syncs-cmdb-and-pip", func(t *testing.T) {
		pip, ch, minion, mid := readCMDBHostFields(hostA.ID)
		wantMID := strconv.FormatInt(m1.ID, 10)
		if ch != "salt" || mid != m1.ID || minion != "minion-p609-a" || !slices.Contains(strings.Split(pip, ","), wantMID) {
			t.Errorf("CMDB host not synced after v1 binding: channel=%q masterId=%d minion=%q pip=%q (want salt, %d, minion-p609-a, pip containing %s)",
				ch, mid, minion, pip, m1.ID, wantMID)
		}
		var gotHost hostResp
		h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/hosts/%s", envA, hostA.ID), nil, http.StatusOK, &gotHost)
		if gotHost.ChannelType != "salt" || gotHost.SaltMasterID != m1.ID || gotHost.SaltMinionID != "minion-p609-a" {
			t.Errorf("GET /hosts/{id} view mismatch: %+v", gotHost)
		}
	})

	// 6. Subtest: Formal POST /salt/inspect works directly on v1-registered master + v1-bound host (candidates -> check -> mismatch -> match).
	var firstInspectBinding string
	t.Run("v1-inspect-candidates-and-file-recovery", func(t *testing.T) {
		var cand struct {
			Items []struct {
				AssetID       string `json:"assetId"`
				Channel       string `json:"channel"`
				MasterID      int64  `json:"masterId"`
				MinionID      string `json:"minionId"`
				Binding       string `json:"binding"`
				BlockedReason string `json:"blockedReason"`
			} `json:"items"`
		}
		h.API(http.MethodPost, "/api/v1/environments/"+envA+"/salt/inspect", map[string]any{
			"mode":     "candidates",
			"channel":  "salt",
			"masterId": m1.ID,
		}, http.StatusOK, &cand)
		var found bool
		for _, it := range cand.Items {
			if it.AssetID != hostA.ID {
				continue
			}
			found = true
			if it.BlockedReason != "" || len(it.Binding) != 64 || it.Channel != "salt" || it.MinionID != "minion-p609-a" {
				t.Fatalf("v1-bound host blocked in inspect candidates: %+v", it)
			}
			firstInspectBinding = it.Binding
		}
		if !found {
			t.Fatalf("hostA %s not found in salt inspect candidates: %+v", hostA.ID, cand.Items)
		}

		// Register managed file rule via formal v1 API.
		var rule struct {
			RuleVersion string `json:"ruleVersion"`
		}
		h.API(http.MethodPut, "/api/v1/environments/"+envA+"/salt/managed-files", map[string]any{
			"assetId":     hostA.ID,
			"source":      "salt://file/p609/app.conf",
			"destination": "/opt/hiops/files/p609/app.conf",
			"sha256":      goodDigest,
		}, http.StatusOK, &rule)

		// First check sees tampered digest -> status=ok, fileStatus=mismatch.
		var check1 struct {
			Items []struct {
				Status     string `json:"status"`
				FileStatus string `json:"fileStatus"`
				Reason     string `json:"reason"`
			} `json:"items"`
		}
		h.API(http.MethodPost, "/api/v1/environments/"+envA+"/salt/inspect", map[string]any{
			"mode":    "check",
			"targets": []map[string]any{{"assetId": hostA.ID, "binding": firstInspectBinding}},
			"file":    map[string]any{"ruleVersion": rule.RuleVersion},
		}, http.StatusOK, &check1)
		if len(check1.Items) != 1 || check1.Items[0].Status != "ok" || check1.Items[0].FileStatus != "mismatch" {
			t.Fatalf("expected ok/mismatch before recovery, got %+v", check1.Items)
		}

		// Simulate file recovery on Minion and single-host re-check -> ok/match.
		mock1.mu.Lock()
		mock1.fileDigest = goodDigest
		mock1.mu.Unlock()
		var check2 struct {
			Items []struct {
				Status     string `json:"status"`
				FileStatus string `json:"fileStatus"`
			} `json:"items"`
		}
		h.API(http.MethodPost, "/api/v1/environments/"+envA+"/salt/inspect", map[string]any{
			"mode":    "check",
			"targets": []map[string]any{{"assetId": hostA.ID, "binding": firstInspectBinding}},
			"file":    map[string]any{"ruleVersion": rule.RuleVersion},
		}, http.StatusOK, &check2)
		if len(check2.Items) != 1 || check2.Items[0].Status != "ok" || check2.Items[0].FileStatus != "match" {
			t.Fatalf("expected ok/match after recovery, got %+v", check2.Items)
		}
	})

	// 7. Subtest: Execution login + test.ping works on v1-registered master (SaltTargets + SaltBackend.fetch AAD compat).
	t.Run("v1-master-execution-login-and-ping", func(t *testing.T) {
		// 7a. Pre-populate pip on hostWithPip and bind via v1 PUT /bindings so we isolate the v1 AAD defect independently of pip sync!
		if _, err := envADB.ExecContext(t.Context(), `UPDATE cmdb_instances SET payload = payload || jsonb_build_object('pip',$2::text) WHERE kind='cmdb_host_t' AND id=$1`,
			hostWithPip.ID, strconv.FormatInt(m1.ID, 10)); err != nil {
			t.Fatal(err)
		}
		h.API(http.MethodPut, "/api/v1/environments/"+envA+"/salt/bindings", map[string]any{
			"assetId":  hostWithPip.ID,
			"hostName": hostWithPip.HostName,
			"hostIp":   hostWithPip.Address,
			"masterId": m1.ID,
			"minionId": "minion-p609-pip",
		}, http.StatusOK, nil)
		codePip, rawPip := doAdmin(http.MethodPost, saltjob.OriginalSaltAPI+"/login", map[string]any{
			"type":     "salt",
			"hostList": []string{hostWithPip.HostName},
		}, envHeader)
		if codePip != http.StatusOK {
			t.Errorf("opsSalt/api/salt/login on v1 master (hostWithPip with pre-set pip) failed: HTTP %d body=%s", codePip, string(rawPip))
		}

		// 7b. Formal v1-created + v1-bound hostA (no manual SQL pip patch!) must also log in and test.ping!
		code, raw := doAdmin(http.MethodPost, saltjob.OriginalSaltAPI+"/login", map[string]any{
			"type":     "salt",
			"hostList": []string{hostA.HostName},
		}, envHeader)
		if code != http.StatusOK {
			t.Fatalf("opsSalt/api/salt/login on v1 master (hostA) failed: HTTP %d body=%s", code, string(raw))
		}
		var loginOut struct {
			Return []struct {
				Token string   `json:"token"`
				Perms []string `json:"perms"`
			} `json:"return"`
		}
		if err := json.Unmarshal(raw, &loginOut); err != nil || len(loginOut.Return) != 1 || loginOut.Return[0].Token == "" {
			t.Fatalf("unexpected salt login response: %s", string(raw))
		}
		pCode, pRaw := doAdmin(http.MethodPost, saltjob.OriginalSaltAPI, map[string]any{
			"type":   "salt",
			"client": "local",
			"fun":    "test.ping",
			"tgt":    []string{hostA.HostName},
			"token":  loginOut.Return[0].Token,
		}, envHeader)
		if pCode != http.StatusOK {
			t.Fatalf("opsSalt/api/salt test.ping on v1 master failed: HTTP %d body=%s", pCode, string(pRaw))
		}
	})

	// 8. Subtest: Probing v1-registered master via scanMaster, ProbeRegisteredMaster, and test/connection updates status configured -> ok -> fail -> ok.
	t.Run("v1-master-probe-and-status-transitions", func(t *testing.T) {
		code, raw := doAdmin(http.MethodPost, salt.MasterConfigPath+"/scanMaster", map[string]any{
			"ids": []int64{m1.ID},
		}, envHeader)
		var scanOut map[string]any
		_ = json.Unmarshal(raw, &scanOut)
		if code != http.StatusOK || scanOut["code"] != "200" {
			t.Errorf("scanMaster on v1 master failed: HTTP %d body=%s", code, string(raw))
		} else if st := readMasters()[m1.ID]; st.Status != "ok" || st.Running != "ok" {
			t.Errorf("after scanMaster ok: state=%+v, want ok/ok", st)
		}

		// Deny login -> transitions ok -> fail.
		mock1.mu.Lock()
		mock1.denyLogin = true
		mock1.mu.Unlock()
		code, raw = doAdmin(http.MethodPost, salt.MasterConfigPath+"/scanMaster", map[string]any{
			"ids": []int64{m1.ID},
		}, envHeader)
		_ = json.Unmarshal(raw, &scanOut)
		if code != http.StatusOK || scanOut["code"] != "200" {
			t.Errorf("scanMaster(deny) failed: HTTP %d body=%s", code, string(raw))
		} else if st := readMasters()[m1.ID]; st.Status != "fail" || st.Running != "fail" {
			t.Errorf("after scanMaster fail: state=%+v, want fail/fail", st)
		}

		// Restore login -> ProbeRegisteredMaster transitions fail -> ok.
		mock1.mu.Lock()
		mock1.denyLogin = false
		mock1.mu.Unlock()
		okProbe, err := salt.ProbeRegisteredMaster(t.Context(), envADB, envA, strings.Repeat("7c", 32), m1.ID, 1)
		if err != nil || !okProbe {
			t.Errorf("ProbeRegisteredMaster on v1 master failed: ok=%v err=%v", okProbe, err)
		} else if st := readMasters()[m1.ID]; st.Status != "ok" || st.Running != "ok" {
			t.Errorf("after ProbeRegisteredMaster: state=%+v, want ok/ok", st)
		}

		// Formal HTTP connection probe endpoint (/api/legacy/foundation/api/test/connection).
		u1, err := url.Parse(srv1.URL)
		if err != nil {
			t.Fatal(err)
		}
		port1, _ := strconv.Atoi(u1.Port())
		connCode, connRaw := doAdmin(http.MethodPost, httpx.LegacyPrefix+"/foundation/api/test/connection", map[string]any{
			"sourceIp": []string{"platform"},
			"targetIp": []map[string]any{{"ip": "127.0.0.1", "port": port1}},
		}, envHeader)
		if connCode != http.StatusOK || !strings.Contains(string(connRaw), `"code":0`) {
			t.Errorf("test/connection platform probe on v1 master failed: HTTP %d body=%s", connCode, string(connRaw))
		}
	})

	// 9. Subtest: Legacy master compatibility, legacy edit re-seal, strict no-cross-AAD fallback, and key rotation.
	t.Run("legacy-data-edit-strict-aad-and-key-rotation", func(t *testing.T) {
		// 9a. Register legacy master via saveSaltMaster (AAD master/<env>/<id>).
		lCode, lRaw := doAdmin(http.MethodPost, salt.MasterConfigPath+"/saveSaltMaster", map[string]any{
			"masterApi": srvLegacy.URL,
			"masterIp":  "127.0.0.1",
			"username":  mockLegacy.username,
			"password":  mockLegacy.password,
		}, envHeader)
		var lOut struct {
			Code string `json:"code"`
			Data struct {
				ID int64 `json:"id"`
			} `json:"data"`
		}
		if lCode != http.StatusOK || json.Unmarshal(lRaw, &lOut) != nil || lOut.Code != "200" || lOut.Data.ID <= 0 {
			t.Fatalf("legacy saveSaltMaster failed: HTTP %d body=%s", lCode, string(lRaw))
		}
		legacyID := lOut.Data.ID

		// Pre-populate hostLegacy with multi-master legacy pip and verify v1 binding preserves existing pip entries!
		origPip := fmt.Sprintf("%d,%d", legacyID, m1.ID)
		if _, err := envADB.ExecContext(t.Context(), `UPDATE cmdb_instances SET payload = payload || jsonb_build_object('pip',$2::text) WHERE kind='cmdb_host_t' AND id=$1`, hostLegacy.ID, origPip); err != nil {
			t.Fatal(err)
		}
		h.API(http.MethodPut, "/api/v1/environments/"+envA+"/salt/bindings", map[string]any{
			"assetId":  hostLegacy.ID,
			"hostName": hostLegacy.HostName,
			"hostIp":   hostLegacy.Address,
			"masterId": legacyID,
			"minionId": "minion-legacy-h",
		}, http.StatusOK, nil)
		pipAfter, _, _, _ := readCMDBHostFields(hostLegacy.ID)
		if pipAfter != origPip {
			t.Errorf("legacy multi-master pip was overwritten: got %q, want %q", pipAfter, origPip)
		}
		// Legacy master works on opsSalt login + scanMaster.
		code, raw := doAdmin(http.MethodPost, saltjob.OriginalSaltAPI+"/login", map[string]any{
			"type":     "salt",
			"hostList": []string{hostLegacy.HostName},
		}, envHeader)
		if code != http.StatusOK {
			t.Errorf("legacy master login failed: HTTP %d body=%s", code, string(raw))
		}

		// 9b. Edit v1 master m2 password via legacy PUT /edit -> properties.source must be cleared so readers use master/<env>/<id>!
		newM2Pass := "P609-V2-Edited-Pass!"
		mock2.mu.Lock()
		mock2.password = newM2Pass
		mock2.mu.Unlock()
		eCode, eRaw := doAdmin(http.MethodPut, salt.MasterConfigPath+"/edit", map[string]any{
			"id":        m2.ID,
			"masterApi": srv2.URL,
			"masterIp":  "127.0.0.1",
			"username":  mock2.username,
			"password":  newM2Pass,
		}, envHeader)
		var eOut map[string]any
		_ = json.Unmarshal(eRaw, &eOut)
		if eCode != http.StatusOK || eOut["code"] != "200" {
			t.Fatalf("legacy edit on v1 master m2 failed: HTTP %d body=%s", eCode, string(eRaw))
		}
		var m2Source string
		if err := envADB.QueryRowContext(t.Context(), `SELECT coalesce(properties->>'source','') FROM node_salt_masters WHERE id=$1`, m2.ID).Scan(&m2Source); err != nil {
			t.Fatal(err)
		}
		if m2Source == "api_v1" {
			t.Errorf("legacy edit re-sealed m2 under master/<env>/<id> but left stale properties.source=%q", m2Source)
		}
		sCode, sRaw := doAdmin(http.MethodPost, salt.MasterConfigPath+"/scanMaster", map[string]any{"ids": []int64{m2.ID}}, envHeader)
		var sOut map[string]any
		_ = json.Unmarshal(sRaw, &sOut)
		if sCode != http.StatusOK || sOut["code"] != "200" {
			t.Errorf("scanMaster after legacy edit on m2 failed: HTTP %d body=%s", sCode, string(sRaw))
		}
		if st := readMasters()[m2.ID]; st.Status != "ok" || st.Running != "ok" {
			t.Errorf("m2 state after legacy edit + scanMaster = %+v, want ok/ok", st)
		}

		// 9c. Strict AAD non-fallback check: corrupting source on a v1-sealed master MUST fail closed (never try second AAD).
		badMaster := createV1Master("https://127.0.0.1:19443", "127.0.0.1", "p609strict", "P609-Strict-Pass!")
		if _, err := envADB.ExecContext(t.Context(), `UPDATE node_salt_masters SET properties='{}'::jsonb WHERE id=$1`, badMaster.ID); err != nil {
			t.Fatal(err)
		}
		if ok, err := salt.ProbeRegisteredMaster(t.Context(), envADB, envA, strings.Repeat("7c", 32), badMaster.ID, 1); err == nil || ok {
			t.Errorf("strict AAD violated: ProbeRegisteredMaster succeeded despite mismatched source (ok=%v err=%v)", ok, err)
		}
		h.API(http.MethodDelete, fmt.Sprintf("/api/v1/environments/%s/salt/masters/%d", envA, badMaster.ID), nil, http.StatusOK, nil)

		// 9d. Key rotation VerifyAll & RotateAll must handle BOTH api_v1 (m1) and legacy (legacyID, m2) masters!
		curKey := strings.Repeat("7c", 32)
		nextKey := p609RandomHexKey(t)
		krCur, err := keyring.ParseSpec(curKey)
		if err != nil {
			t.Fatal(err)
		}
		vr, err := rotate.VerifyAll(t.Context(), h.DB, krCur, "main")
		if err != nil || !vr.OK() {
			t.Errorf("rotate.VerifyAll failed with v1+legacy Salt masters present: err=%v failed=%d stores=%+v", err, vr.FailedCount, vr.Stores)
		}
		krDual, err := keyring.New("k2", map[string]string{keyring.DefaultKeyID: curKey, "k2": nextKey}, keyring.DefaultKeyID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rotate.RotateAll(t.Context(), h.DB, krDual, "main", 10); err != nil {
			t.Errorf("rotate.RotateAll failed with v1+legacy Salt masters present: %v", err)
		}
		krNext, err := keyring.New("k2", map[string]string{"k2": nextKey}, "")
		if err != nil {
			t.Fatal(err)
		}
		if vr2, err := rotate.VerifyAll(t.Context(), h.DB, krNext, "main"); err != nil || !vr2.OK() {
			t.Errorf("rotate.VerifyAll after rotation failed: err=%v failed=%d", err, vr2.FailedCount)
		}
		// Rotate back to curKey so server.CredentialKey continues working for remaining subtests.
		krBack, err := keyring.New(keyring.DefaultKeyID, map[string]string{keyring.DefaultKeyID: curKey, "k2": nextKey}, keyring.DefaultKeyID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rotate.RotateAll(t.Context(), h.DB, krBack, "main", 10); err != nil {
			t.Errorf("rotate back to curKey: %v", err)
		}
	})

	// 10. Subtest: Rebind drift 409, v1 DELETE /salt/bindings CMDB cleanup, and DELETE /salt/masters/{id} cascade CMDB cleanup.
	t.Run("rebind-unbind-and-master-delete-cmdb-cleanup", func(t *testing.T) {
		// Rebind hostA from m1 -> m2: old inspection binding MUST return 409.
		h.API(http.MethodPut, "/api/v1/environments/"+envA+"/salt/bindings", map[string]any{
			"assetId":  hostA.ID,
			"hostName": hostA.HostName,
			"hostIp":   hostA.Address,
			"masterId": m2.ID,
			"minionId": "minion-p609-a2",
		}, http.StatusOK, nil)
		if firstInspectBinding != "" {
			code, raw := doAdmin(http.MethodPost, "/api/v1/environments/"+envA+"/salt/inspect", map[string]any{
				"mode":    "check",
				"targets": []map[string]any{{"assetId": hostA.ID, "binding": firstInspectBinding}},
			}, nil)
			if code != http.StatusConflict {
				t.Errorf("stale binding after rebind: got HTTP %d, want 409 (body=%s)", code, string(raw))
			}
		}
		pipA, chA, minA, midA := readCMDBHostFields(hostA.ID)
		if chA != "salt" || midA != m2.ID || minA != "minion-p609-a2" || !slices.Contains(strings.Split(pipA, ","), strconv.FormatInt(m2.ID, 10)) {
			t.Errorf("CMDB after rebind mismatch: ch=%q mid=%d min=%q pip=%q", chA, midA, minA, pipA)
		}

		// Delete binding via formal v1 DELETE /salt/bindings?assetId=... -> CMDB host channel cleared to "none".
		h.API(http.MethodDelete, fmt.Sprintf("/api/v1/environments/%s/salt/bindings?assetId=%s", envA, hostA.ID), nil, http.StatusOK, nil)
		_, chAfterDel, minAfterDel, midAfterDel := readCMDBHostFields(hostA.ID)
		if chAfterDel != "none" || midAfterDel != 0 || minAfterDel != "" {
			t.Errorf("CMDB host stale after v1 DELETE /salt/bindings: channel=%q masterId=%d minion=%q", chAfterDel, midAfterDel, minAfterDel)
		}
		var hostViewAfterDel hostResp
		h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/hosts/%s", envA, hostA.ID), nil, http.StatusOK, &hostViewAfterDel)
		if hostViewAfterDel.ChannelType != "none" || hostViewAfterDel.SaltMasterID != 0 || hostViewAfterDel.SaltMinionID != "" {
			t.Errorf("GET /hosts/{id} stale after v1 DELETE /salt/bindings: %+v", hostViewAfterDel)
		}

		// Bind hostB -> m2, then delete master m2 -> cascade deletes binding AND clears hostB CMDB channel + prunes m2 from pip!
		h.API(http.MethodPut, "/api/v1/environments/"+envA+"/salt/bindings", map[string]any{
			"assetId":  hostB.ID,
			"hostName": hostB.HostName,
			"hostIp":   hostB.Address,
			"masterId": m2.ID,
			"minionId": "minion-p609-b",
		}, http.StatusOK, nil)
		if _, chBPre, _, _ := readCMDBHostFields(hostB.ID); chBPre != "salt" {
			t.Fatal("hostB not synced before master deletion")
		}
		h.API(http.MethodDelete, fmt.Sprintf("/api/v1/environments/%s/salt/masters/%d", envA, m2.ID), nil, http.StatusOK, nil)
		if pip, ch, minion, mid := readCMDBHostFields(hostA.ID); pip != strconv.FormatInt(m1.ID, 10) || ch != "none" || minion != "" || mid != 0 {
			t.Errorf("deleted master must be pruned from unbound host without losing m1: %q %q %q %d", pip, ch, minion, mid)
		}
		pipB, chB, minB, midB := readCMDBHostFields(hostB.ID)
		if chB != "none" || midB != 0 || minB != "" || slices.Contains(strings.Split(pipB, ","), strconv.FormatInt(m2.ID, 10)) {
			t.Errorf("CMDB hostB stale after DELETE /salt/masters/{id}: channel=%q masterId=%d minion=%q pip=%q", chB, midB, minB, pipB)
		}
		var hostBView hostResp
		h.API(http.MethodGet, fmt.Sprintf("/api/v1/environments/%s/hosts/%s", envA, hostB.ID), nil, http.StatusOK, &hostBView)
		if hostBView.ChannelType != "none" || hostBView.SaltMasterID != 0 || hostBView.SaltMinionID != "" {
			t.Errorf("GET /hosts/{hostB} stale after DELETE /salt/masters/{id}: %+v", hostBView)
		}
	})
}

func TestP609SaltWritePermissionsAndEnvIsolationPostgres(t *testing.T) {
	if os.Getenv("HIOPS_TEST_DATABASE_URL") == "" {
		t.Skip("requires HIOPS_TEST_DATABASE_URL")
	}
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	envA := h.EnvID

	var envBResp struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]any{
		"name":  "P6-09 Perm Isolation Env B",
		"class": "staging",
	}, http.StatusCreated, &envBResp)
	envB := envBResp.ID

	type userSession struct {
		id      string
		session *http.Cookie
		csrf    *http.Cookie
	}
	provisionUser := func(username, envID, level string) userSession {
		t.Helper()
		var created struct {
			Account struct {
				ID string `json:"id"`
			} `json:"account"`
			TemporaryPassword string `json:"temporaryPassword"`
		}
		h.API(http.MethodPost, "/api/v1/accounts", map[string]any{
			"username": username,
			"name":     username,
		}, http.StatusCreated, &created)
		// Complete first-login forced password change.
		const finalPass = "P609-User-Pass!2026"
		loginCode, loginRaw := p609DoWithAuth(t, h.HTTP.URL, h.HTTP.Client(), nil, nil, http.MethodPost, "/api/v1/login", map[string]any{
			"username": username,
			"password": created.TemporaryPassword,
		}, nil)
		if loginCode != http.StatusOK {
			t.Fatalf("temp login %s: HTTP %d %s", username, loginCode, string(loginRaw))
		}
		// Extract cookies from a fresh request using http.Client.
		req, _ := http.NewRequest(http.MethodPost, h.HTTP.URL+"/api/v1/login", bytes.NewReader([]byte(fmt.Sprintf(`{"username":%q,"password":%q}`, username, created.TemporaryPassword))))
		req.Header.Set("Content-Type", "application/json")
		resp, err := h.HTTP.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var tmpSess, tmpCSRF *http.Cookie
		for _, c := range resp.Cookies() {
			if c.Name == httpx.SessionCookieName {
				tmpSess = c
			}
			if c.Name == httpx.CSRFCookieName {
				tmpCSRF = c
			}
		}
		_ = resp.Body.Close()
		chCode, chRaw := p609DoWithAuth(t, h.HTTP.URL, h.HTTP.Client(), tmpSess, tmpCSRF, http.MethodPost, "/api/v1/me/password", map[string]any{
			"current": created.TemporaryPassword,
			"new":     finalPass,
		}, nil)
		if chCode != http.StatusOK {
			t.Fatalf("change password %s: HTTP %d %s", username, chCode, string(chRaw))
		}
		// Grant env membership level.
		h.API(http.MethodPut, fmt.Sprintf("/api/v1/system/environments/%s/members/%s", envID, created.Account.ID), map[string]any{
			"level": level,
		}, http.StatusOK, nil)
		// Sign in with final password.
		req2, _ := http.NewRequest(http.MethodPost, h.HTTP.URL+"/api/v1/login", bytes.NewReader([]byte(fmt.Sprintf(`{"username":%q,"password":%q}`, username, finalPass))))
		req2.Header.Set("Content-Type", "application/json")
		resp2, err := h.HTTP.Client().Do(req2)
		if err != nil {
			t.Fatal(err)
		}
		var out userSession
		out.id = created.Account.ID
		for _, c := range resp2.Cookies() {
			if c.Name == httpx.SessionCookieName {
				out.session = c
			}
			if c.Name == httpx.CSRFCookieName {
				out.csrf = c
			}
		}
		_ = resp2.Body.Close()
		if out.session == nil || out.csrf == nil {
			t.Fatalf("missing cookies for %s", username)
		}
		return out
	}

	viewer := provisionUser("p609viewer", envA, "read")
	operator := provisionUser("p609operator", envA, "operate")
	manager := provisionUser("p609manager", envA, "manage")
	outsider := provisionUser("p609outsider", envB, "manage")

	// Seed one host and one master in envA.
	var hostA struct {
		ID       string `json:"id"`
		HostName string `json:"hostName"`
		Address  string `json:"address"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+envA+"/hosts", map[string]any{
		"hostName": "p609-perm-host",
		"address":  "192.0.2.71",
	}, http.StatusCreated, &hostA)
	var masterA struct {
		ID int64 `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/environments/"+envA+"/salt/masters", map[string]any{
		"endpoint": "https://127.0.0.1:18443",
		"address":  "127.0.0.1",
		"username": "p609perm",
		"password": "P609-Perm-Master-Pass!",
	}, http.StatusCreated, &masterA)

	callAs := func(u userSession, method, path string, body any, extra map[string]string) (int, []byte) {
		return p609DoWithAuth(t, h.HTTP.URL, h.HTTP.Client(), u.session, u.csrf, method, path, body, extra)
	}

	// Verify /me/permissions reflects node.salt:write ONLY for manage, NOT for operate (even though operate has cmdb.asset:write).
	checkPerm := func(u userSession, wantSaltWrite, wantCMDBWrite, wantInspect bool) {
		t.Helper()
		code, raw := callAs(u, http.MethodGet, "/api/v1/me/permissions?environment="+envA, nil, nil)
		if code != http.StatusOK {
			t.Fatalf("me/permissions HTTP %d: %s", code, string(raw))
		}
		var resp struct {
			EnvPermissions []string `json:"envPermissions"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatal(err)
		}
		if got := slices.Contains(resp.EnvPermissions, "node.salt:write"); got != wantSaltWrite {
			t.Errorf("user %s node.salt:write=%v, want %v", u.id, got, wantSaltWrite)
		}
		if got := slices.Contains(resp.EnvPermissions, "cmdb.asset:write"); got != wantCMDBWrite {
			t.Errorf("user %s cmdb.asset:write=%v, want %v", u.id, got, wantCMDBWrite)
		}
		if got := slices.Contains(resp.EnvPermissions, "node.inspect:execute"); got != wantInspect {
			t.Errorf("user %s node.inspect:execute=%v, want %v", u.id, got, wantInspect)
		}
	}
	checkPerm(viewer, false, false, false)
	checkPerm(operator, false, true, true)
	checkPerm(manager, true, true, true)

	// Verify canonical /api/v1 Salt write/read/inspect permission matrix.
	base := "/api/v1/environments/" + envA + "/salt"
	digest := strings.Repeat("b", 64)
	t.Run("v1-node-salt-write-matrix", func(t *testing.T) {
		// Read routes: viewer/operator/manager=200, outsider=404.
		for _, sub := range []string{"/masters", "/bindings", "/managed-files"} {
			for _, tc := range []struct {
				name string
				u    userSession
				want int
			}{
				{"viewer", viewer, http.StatusOK},
				{"operator", operator, http.StatusOK},
				{"manager", manager, http.StatusOK},
				{"outsider", outsider, http.StatusNotFound},
			} {
				if code, raw := callAs(tc.u, http.MethodGet, base+sub, nil, nil); code != tc.want {
					t.Errorf("GET %s as %s: got %d want %d (%s)", sub, tc.name, code, tc.want, string(raw))
				}
			}
		}

		// Inspect route: viewer=403, operator=200, manager=200, outsider=404.
		for _, tc := range []struct {
			name string
			u    userSession
			want int
		}{
			{"viewer", viewer, http.StatusForbidden},
			{"operator", operator, http.StatusOK},
			{"manager", manager, http.StatusOK},
			{"outsider", outsider, http.StatusNotFound},
		} {
			if code, raw := callAs(tc.u, http.MethodPost, base+"/inspect", map[string]any{"mode": "candidates"}, nil); code != tc.want {
				t.Errorf("POST /inspect as %s: got %d want %d (%s)", tc.name, code, tc.want, string(raw))
			}
		}

		// Write routes: viewer=403, operator=403 (despite cmdb.asset:write!), outsider=404.
		writeCalls := []struct {
			name, method, sub string
			body              any
		}{
			{"create-master", http.MethodPost, "/masters", map[string]any{"endpoint": "https://127.0.0.1:18444", "address": "127.0.0.1", "username": "p609op", "password": "P609-Denied-Pass!"}},
			{"delete-master", http.MethodDelete, fmt.Sprintf("/masters/%d", masterA.ID), nil},
			{"upsert-binding", http.MethodPut, "/bindings", map[string]any{"assetId": hostA.ID, "hostName": hostA.HostName, "hostIp": hostA.Address, "masterId": masterA.ID, "minionId": "minion-op"}},
			{"delete-binding", http.MethodDelete, "/bindings?assetId=" + hostA.ID, nil},
			{"upsert-file", http.MethodPut, "/managed-files", map[string]any{"assetId": hostA.ID, "source": "salt://file/a.conf", "destination": "/opt/hiops/files/a.conf", "sha256": digest}},
			{"edit-master", http.MethodPut, fmt.Sprintf("/masters/%d", masterA.ID), obj{"revision": 1}},
			{"scan-master", http.MethodPost, fmt.Sprintf("/masters/%d/scan", masterA.ID), obj{"revision": 1}},
			{"dispatch", http.MethodPost, "/managed-files/dispatch", map[string]any{}},
			{"query-job", http.MethodGet, "/managed-files/jobs/" + strings.Repeat("a", 32), nil},
			{"delete-file", http.MethodDelete, "/managed-files?assetId=" + hostA.ID + "&ruleVersion=00000000-0000-4000-8000-000000000001", nil},
		}
		for _, wc := range writeCalls {
			for _, tc := range []struct {
				name string
				u    userSession
				want int
			}{
				{"viewer", viewer, http.StatusForbidden},
				{"operator", operator, http.StatusForbidden},
				{"outsider", outsider, http.StatusNotFound},
			} {
				if code, raw := callAs(tc.u, wc.method, base+wc.sub, wc.body, nil); code != tc.want {
					t.Errorf("%s as %s: got %d want %d (%s)", wc.name, tc.name, code, tc.want, string(raw))
				}
			}
		}

		// Manager (env LevelManage) succeeds on full Salt write lifecycle.
		var mgrMaster struct {
			ID int64 `json:"id"`
		}
		if code, raw := callAs(manager, http.MethodPost, base+"/masters", map[string]any{
			"endpoint": "https://127.0.0.1:18445",
			"address":  "127.0.0.1",
			"username": "p609mgr",
			"password": "P609-Manager-Pass!",
		}, nil); code != http.StatusCreated || json.Unmarshal(raw, &mgrMaster) != nil {
			t.Fatalf("manager create master failed: HTTP %d %s", code, string(raw))
		}
		if code, raw := callAs(manager, http.MethodPut, base+"/bindings", map[string]any{
			"assetId": hostA.ID, "hostName": hostA.HostName, "hostIp": hostA.Address, "masterId": mgrMaster.ID, "minionId": "minion-mgr",
		}, nil); code != http.StatusOK {
			t.Fatalf("manager upsert binding failed: HTTP %d %s", code, string(raw))
		}
		var mgrRule struct {
			BindingVersion string
			MasterRevision int64
			RuleVersion    string `json:"ruleVersion"`
		}
		if code, raw := callAs(manager, http.MethodPut, base+"/managed-files", map[string]any{
			"assetId": hostA.ID, "source": "salt://file/mgr.conf", "destination": "/opt/hiops/files/mgr.conf", "sha256": digest,
		}, nil); code != http.StatusOK || json.Unmarshal(raw, &mgrRule) != nil {
			t.Fatalf("manager upsert managed-file failed: HTTP %d %s", code, string(raw))
		}
		// A dispatch has stronger authority than a read-only probe. Replays
		// and worker claims after downgrade must not use a cached decision.
		in := obj{"backup": false, "targets": []obj{{"assetId": hostA.ID, "bindingVersion": mgrRule.BindingVersion, "masterRevision": mgrRule.MasterRevision, "ruleVersion": mgrRule.RuleVersion}}}
		key := map[string]string{httpx.IdempotencyKeyHeader: "manager-only"}
		code, data := callAs(manager, "POST", base+"/managed-files/dispatch", in, key)
		var job saltjob.ManagedFileJob
		if code != 202 || json.Unmarshal(data, &job) != nil || len(job.JobID) != 32 {
			t.Fatalf("management admission %d", code)
		}
		url := base + "/managed-files/jobs/" + job.JobID
		setLevel := func(level string) {
			t.Helper()
			if _, err := h.DB.ExecContext(t.Context(), `UPDATE iam_memberships SET level=$1 WHERE project_id=$2 AND user_id=$3`, level, envA, manager.id); err != nil {
				t.Fatal(err)
			}
		}
		setLevel("operate")
		if c, _ := callAs(manager, "GET", url, nil, nil); c != 403 {
			t.Fatalf("read after downgrade %d", c)
		}
		if c, _ := callAs(manager, "POST", base+"/managed-files/dispatch", in, key); c != 403 {
			t.Fatalf("replay after downgrade %d", c)
		}
		if done, err := h.EnvServer().NodeService().ProcessSaltFiles(t.Context()); err != nil || !done {
			t.Fatal("revoked worker", err)
		}
		setLevel("manage")
		code, data = callAs(manager, "GET", url, nil, nil)
		if code != 200 || json.Unmarshal(data, &job) != nil || job.Status != "failed" || len(job.Items) != 1 || !strings.Contains(job.Items[0].Reason, "授权") {
			t.Fatalf("revoked worker receipt %d", code)
		}
		if code, raw := callAs(manager, http.MethodDelete, fmt.Sprintf("%s/managed-files?assetId=%s&ruleVersion=%s", base, hostA.ID, mgrRule.RuleVersion), nil, nil); code != http.StatusOK {
			t.Fatalf("manager delete managed-file failed: HTTP %d %s", code, string(raw))
		}
		if code, raw := callAs(manager, http.MethodDelete, fmt.Sprintf("%s/bindings?assetId=%s", base, hostA.ID), nil, nil); code != http.StatusOK {
			t.Fatalf("manager delete binding failed: HTTP %d %s", code, string(raw))
		}
		if code, raw := callAs(manager, http.MethodDelete, fmt.Sprintf("%s/masters/%d", base, mgrMaster.ID), nil, nil); code != http.StatusOK {
			t.Fatalf("manager delete master failed: HTTP %d %s", code, string(raw))
		}
	})

	// The old paths are gone. The current binding API uses level even if the stored role drifts.
	t.Run("legacy-salt-z3-level-enforcement", func(t *testing.T) {
		envHdr := map[string]string{httpx.CanonicalEnvHeader: envA}
		// The retired routes cannot expose or change master or binding data.
		for _, tc := range []struct {
			method, path string
			body         any
		}{
			{http.MethodPost, salt.MasterConfigPath + "/search", map[string]any{"withoutScan": 1}},
			{http.MethodPost, salt.MasterConfigPath + "/scanMaster", map[string]any{"ids": []int64{masterA.ID}}},
			{http.MethodPut, salt.SaltMinionBindingPath, map[string]any{"assetId": hostA.ID, "masterId": masterA.ID, "minionId": "m-op"}},
			{http.MethodGet, salt.SaltMinionBindingPath, nil},
		} {
			code, raw := callAs(operator, tc.method, tc.path, tc.body, envHdr)
			if code != http.StatusNotFound {
				t.Errorf("legacy %s %s as operator: got HTTP %d want 404 (%s)", tc.method, tc.path, code, string(raw))
			}
		}

		// Simulate Z3 single-source level drift: manager has level='manage' while role='operator' (stale role column).
		if _, err := h.DB.ExecContext(t.Context(), `UPDATE iam_memberships SET role='operator' WHERE project_id=$1 AND user_id=$2`, envA, manager.id); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = h.DB.ExecContext(context.Background(), `UPDATE iam_memberships SET role='admin' WHERE project_id=$1 AND user_id=$2`, envA, manager.id)
		})
		if code, _ := callAs(manager, http.MethodGet, salt.SaltMinionBindingPath, nil, envHdr); code != 404 {
			t.Fatalf("retired bindings returned %d", code)
		}
		if code, _ := callAs(operator, http.MethodPut, base+"/bindings", map[string]any{}, nil); code != 403 {
			t.Fatalf("operator binding write returned %d", code)
		}
		// Same input reaches validation only for the manager, with no state change.
		if code, _ := callAs(manager, http.MethodPut, base+"/bindings", map[string]any{}, nil); code != 422 {
			t.Fatalf("manager binding validation returned %d", code)
		}
		code, raw := callAs(manager, http.MethodGet, base+"/bindings", nil, nil)
		var out map[string]any
		if code != 200 || json.Unmarshal(raw, &out) != nil || out["items"] == nil {
			t.Fatalf("level=manage with stale role could not list bindings: %d", code)
		}
	})
}
