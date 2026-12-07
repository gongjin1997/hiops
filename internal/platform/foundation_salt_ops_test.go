package platform

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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
	"sync"
	"testing"
	"time"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacydelivery"
	"liveops/internal/legacyobject"
)

func isolateSaltTestCA(t *testing.T, name string) bool {
	t.Helper()
	const child = "LIVEOPS_TEST_SALT_OPS_CHILD"
	if os.Getenv(child) == "1" {
		return false
	}
	if os.Getenv("LIVEOPS_TEST_DATABASE_URL") == "" {
		t.Skip("set LIVEOPS_TEST_DATABASE_URL")
	}
	srv := httptest.NewTLSServer(nil)
	cert := srv.Certificate().Raw
	srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert}), 0600); err != nil {
		t.Fatal(err)
	}
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), binary, "-test.run=^"+name+"$")
	cmd.Env = append(os.Environ(), child+"=1", "SSL_CERT_FILE="+ca)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("isolated HTTPS integration (%s): %v\n%s", name, err, output)
	}
	return true
}

type mockSaltFileAttr struct {
	owner, group, mode string
}

type mockSaltServer struct {
	server *httptest.Server
	mu     sync.Mutex
	jobs   map[string]any
	files  map[string][]byte
	attrs  map[string]mockSaltFileAttr
	hashes map[string]string
	seq    int
}

func newMockSaltServer(t *testing.T) *mockSaltServer {
	t.Helper()
	m := &mockSaltServer{
		jobs:   map[string]any{},
		files:  map[string][]byte{},
		attrs:  map[string]mockSaltFileAttr{},
		hashes: map[string]string{},
	}
	m.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/login" {
			exp := float64(time.Now().Add(time.Hour).Unix())
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []map[string]any{{"token": "mock-salt-token", "expire": exp}}})
			return
		}
		var calls []struct {
			Client string         `json:"client"`
			Fun    string         `json:"fun"`
			Tgt    []string       `json:"tgt"`
			Arg    []string       `json:"arg"`
			Kwarg  map[string]any `json:"kwarg"`
			JID    string         `json:"jid"`
		}
		if err := json.NewDecoder(r.Body).Decode(&calls); err != nil || len(calls) != 1 {
			w.WriteHeader(400)
			return
		}
		c := calls[0]
		m.mu.Lock()
		defer m.mu.Unlock()
		switch c.Fun {
		case "test.ping":
			out := map[string]any{}
			for _, host := range c.Tgt {
				out[host] = true
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{out}})
		case "cp.hash_file":
			h := m.hashes[c.Arg[0]]
			out := map[string]any{}
			if h != "" {
				out[c.Tgt[0]] = map[string]any{"hash_type": "sha256", "hsum": h}
			} else {
				out[c.Tgt[0]] = map[string]any{}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{out}})
		case "file.stats":
			targetPath := c.Arg[0]
			data, ok := m.files[targetPath]
			out := map[string]any{}
			if !ok {
				// Return dir stats for parent directories of any registered file.
				isDir := false
				prefix := strings.TrimSuffix(targetPath, "/") + "/"
				for p := range m.files {
					if strings.HasPrefix(p, prefix) {
						isDir = true
						break
					}
				}
				if isDir {
					out[c.Tgt[0]] = map[string]any{"type": "dir", "target": targetPath, "mode": "0755"}
				} else {
					out[c.Tgt[0]] = "ERROR: Path not found: " + targetPath
				}
			} else {
				sum := sha256.Sum256(data)
				at, hasAttr := m.attrs[targetPath]
				if !hasAttr {
					at = mockSaltFileAttr{owner: "root", group: "root", mode: "0644"}
				}
				st := map[string]any{
					"type": "file", "target": targetPath, "size": len(data),
					"mode": at.mode, "user": at.owner, "group": at.group,
				}
				if c.Kwarg["hash_type"] == "sha256" {
					st["sum"] = hex.EncodeToString(sum[:])
				}
				out[c.Tgt[0]] = st
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{out}})
		case "file.is_hardlink":
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{c.Tgt[0]: false}}})
		case "file.chown":
			at, hasAttr := m.attrs[c.Arg[0]]
			if !hasAttr {
				at = mockSaltFileAttr{owner: "root", group: "root", mode: "0644"}
			}
			at.owner, at.group = c.Arg[1], c.Arg[2]
			m.attrs[c.Arg[0]] = at
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{c.Tgt[0]: nil}}})
		case "file.set_mode":
			at, hasAttr := m.attrs[c.Arg[0]]
			if !hasAttr {
				at = mockSaltFileAttr{owner: "root", group: "root", mode: "0644"}
			}
			at.mode = c.Arg[1]
			m.attrs[c.Arg[0]] = at
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{c.Tgt[0]: at.mode}}})
		case "hashutil.base64_encodefile":
			data := m.files[c.Arg[0]]
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{c.Tgt[0]: base64.StdEncoding.EncodeToString(data) + "\n"}}})
		case "cp.push":
			m.seq++
			jid := fmt.Sprintf("20261205120000%06d", m.seq)
			m.jobs[jid] = map[string]any{c.Tgt[0]: true}
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{"jid": jid, "minions": c.Tgt}}})
		case "cmd.run_all", "cmd.script":
			stdout := "OK"
			if c.Fun == "cmd.run_all" {
				if c.Arg[0] == "uname -s" {
					stdout = "Linux\n"
				} else if stdin, _ := c.Kwarg["stdin"].(string); strings.Contains(stdin, "@liveops-output:") {
					// Simulate executing the output-framed IaC script!
					idx := strings.Index(stdin, "@liveops-output:")
					rest := stdin[idx:]
					marker, _, _ := strings.Cut(rest, " begin")
					stdout = "iac-log\n" + marker + " begin\nRESULT 11\nsalt-v96-ok\n" + marker + " end\n"
				} else if env, ok := c.Kwarg["env"].(map[string]any); ok && env["APP_ENV"] != nil {
					stdout = fmt.Sprintf("ENV=%v\n", env["APP_ENV"])
				}
			} else {
				stdout = "SCRIPT:" + c.Arg[0] + ":" + fmt.Sprint(c.Kwarg["args"]) + "\n"
			}
			res := map[string]any{"pid": 4242, "retcode": 0, "stdout": stdout, "stderr": ""}
			if c.Client == "local" {
				_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{c.Tgt[0]: res}}})
				return
			}
			m.seq++
			jid := fmt.Sprintf("20261205120000%06d", m.seq)
			m.jobs[jid] = map[string]any{c.Tgt[0]: res}
			_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{"jid": jid, "minions": c.Tgt}}})
		case "jobs.lookup_jid":
			if val, ok := m.jobs[c.JID]; ok {
				_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{val}})
			} else {
				_ = json.NewEncoder(w).Encode(map[string]any{"return": []any{map[string]any{}}})
			}
		default:
			w.WriteHeader(400)
		}
	}))
	t.Cleanup(m.server.Close)
	return m
}

func seedSaltHostFixture(t *testing.T, s *Server, key, endpoint, app, asset, host, ip, minion string) string {
	t.Helper()
	secret, err := legacyobject.SealCredential(key, "master/main/701", "salt-pass")
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []struct {
		q    string
		args []any
	}{
		{`INSERT INTO liveops_master_configs(id,endpoint,address,username,secret,properties,creator,updater) OVERRIDING SYSTEM VALUE
 VALUES(701,$1,'127.0.0.1','saltuser',$2,'{"eauth":"pam"}','initial-admin','initial-admin')`, []any{endpoint, secret}},
		{`INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES('cmdb_host_t',$1,jsonb_build_object(
 'id',$1::text,'appid',$2::text,'host_name',$3::text,'host_innerip',$4::text,'pip','701'))`, []any{asset, app, host, ip}},
		{`INSERT INTO liveops_salt_minion_bindings(app_id,asset_id,host_name,host_ip,master_id,minion_id,actor)
 VALUES($1,$2,$3,$4,701,$5,'initial-admin')`, []any{app, asset, host, ip, minion}},
	} {
		if _, err := s.DB.Exec(stmt.q, stmt.args...); err != nil {
			t.Fatal(err)
		}
	}
	var grant string
	if err := s.DB.QueryRow(`SELECT grant_id::text FROM liveops_salt_minion_bindings WHERE app_id=$1 AND asset_id=$2`, app, asset).Scan(&grant); err != nil {
		t.Fatal(err)
	}
	return grant
}

func TestFoundationSaltScriptAndPushEndToEndPostgres(t *testing.T) {
	if isolateSaltTestCA(t, t.Name()) {
		return
	}
	const app = "salt-ops-app"
	credKey := strings.Repeat("42", 32)
	mock := newMockSaltServer(t)
	s, h := projectionServer(t, Options{
		LegacyAppID: app,
		Delivery:    legacydelivery.Options{CredentialKey: credKey},
	})
	admin := loginProjectionUser(t, h, "admin")
	seedSaltHostFixture(t, s, credKey, mock.server.URL, app, "salt-asset-1", "salt-host-1", "192.0.2.81", "salt-minion-1")

	// Register a script in ops_script_t.
	scriptBody := "echo ENV=$APP_ENV\n"
	if _, err := s.DB.Exec(`INSERT INTO ops_script_t(id,appid,script_name,type,content,created_by,created_date,last_updated_by,last_updated_date)
 VALUES('scr-1',$1,'deploy-check','shell',$2,'initial-admin',now(),'initial-admin',now())`, app, scriptBody); err != nil {
		t.Fatal(err)
	}

	post := func(path string, body any) portalInput {
		t.Helper()
		var out portalInput
		identityRequest(t, h, "POST", path, body, admin, 200, &out)
		return out
	}

	// 1. Built-in check on Salt Minion via runscript/start
	res := post("/liveops/foundation/api/basicom/runscript/start", map[string]any{
		"jobName": "salt-check", "taskExeType": "script", "jobType": 0, "timeout": 120,
		"serverList":    []map[string]any{{"hostName": "salt-host-1", "ip1": "192.0.2.81"}},
		"jobParameters": map[string]any{"scriptType": "sh", "script": "uname -s"},
	})
	if res["code"] != "200" || res["data"] == "" {
		t.Fatalf("salt builtin check admission: %+v", res)
	}
	checkJob := res["data"].(string)
	for range 4 {
		if _, err := s.processFoundationSaltOp(t.Context()); err != nil {
			t.Fatal(err)
		}
		_, _ = s.DB.Exec(`UPDATE liveops_basic_salt_ops SET next_attempt=clock_timestamp()-interval '1 second' WHERE phase<>'finished'`)
	}
	var status, logText string
	if err := s.DB.QueryRow(`SELECT o.status, l.executed_result FROM ops_job_t o
 JOIN ops_task_t tk ON tk.job_oid=o.job_oid AND tk.task_type='script'
 JOIN ops_task_log_t l ON l.task_oid=tk.id AND l.status='success'
 WHERE o.job_oid=$1`, checkJob).Scan(&status, &logText); err != nil || status != "success" || !strings.Contains(logText, "Linux") {
		t.Fatalf("salt builtin check result: status=%q log=%q err=%v", status, logText, err)
	}

	// 2. Registered script with named parameter on Salt Minion
	res = post("/liveops/foundation/api/basicom/runscript/start", map[string]any{
		"jobName": "salt-script-1", "taskExeType": "script", "jobType": 0, "timeout": 120,
		"serverList": []map[string]any{{"hostName": "salt-host-1", "ip1": "192.0.2.81"}},
		"jobParameters": map[string]any{
			"scriptType": "shell", "script": scriptBody,
			"parameter": []map[string]any{{"key": "APP_ENV", "value": "prod"}},
		},
	})
	if res["code"] != "200" {
		t.Fatalf("salt registered script admission: %+v", res)
	}
	scriptJob := res["data"].(string)
	for range 4 {
		if _, err := s.processFoundationSaltOp(t.Context()); err != nil {
			t.Fatal(err)
		}
		_, _ = s.DB.Exec(`UPDATE liveops_basic_salt_ops SET next_attempt=clock_timestamp()-interval '1 second' WHERE phase<>'finished'`)
	}
	if err := s.DB.QueryRow(`SELECT o.status, l.executed_result FROM ops_job_t o
 JOIN ops_task_t tk ON tk.job_oid=o.job_oid AND tk.task_type='script'
 JOIN ops_task_log_t l ON l.task_oid=tk.id AND l.status='success'
 WHERE o.job_oid=$1`, scriptJob).Scan(&status, &logText); err != nil || status != "success" || !strings.Contains(logText, "ENV=prod") {
		t.Fatalf("salt script result: status=%q log=%q err=%v", status, logText, err)
	}

	// 3. Reverse file collection (pushfile/start) + GET downLoadMasterFile
	const collectPath = "/liveops/files/app/config.yaml"
	collectBytes := []byte("mode: salt-collected-v96\n")
	mock.mu.Lock()
	mock.files[collectPath] = collectBytes
	mock.mu.Unlock()
	res = post("/liveops/foundation/api/basicom/pushfile/start", map[string]any{
		"jobName": "salt-push-1", "taskExeType": "push", "jobType": 0, "timeout": 120,
		"serverList":    []map[string]any{{"hostName": "salt-host-1", "ip1": "192.0.2.81"}},
		"jobParameters": map[string]any{"fileUrl": collectPath},
	})
	if res["code"] != "200" {
		t.Fatalf("salt pushfile admission: %+v", res)
	}
	pushJob := res["data"].(string)
	for range 3 {
		if _, err := s.processFoundationSaltOp(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DB.QueryRow(`SELECT status FROM ops_job_t WHERE job_oid=$1`, pushJob).Scan(&status); err != nil || status != "success" {
		t.Fatalf("salt pushfile status=%q err=%v", status, err)
	}
	dlReq := httptest.NewRequest("GET", "/liveops/opsSalt/api/salt/downLoadMasterFile?hostName=salt-host-1&targetFile="+collectPath, nil)
	dlReq.AddCookie(admin)
	dlRec := httptest.NewRecorder()
	h.ServeHTTP(dlRec, dlReq)
	if dlRec.Code != 200 || !bytes.Equal(dlRec.Body.Bytes(), collectBytes) {
		t.Fatalf("downLoadMasterFile: HTTP %d body=%q", dlRec.Code, dlRec.Body.String())
	}
	// Revoking the Salt binding blocks subsequent downloads!
	if _, err := s.DB.Exec(`DELETE FROM liveops_salt_minion_bindings WHERE asset_id='salt-asset-1'`); err != nil {
		t.Fatal(err)
	}
	dlRec2 := httptest.NewRecorder()
	h.ServeHTTP(dlRec2, dlReq)
	if dlRec2.Code == 200 && bytes.Equal(dlRec2.Body.Bytes(), collectBytes) {
		t.Fatalf("revoked Salt host file remained downloadable")
	}
}

func TestOriginalSaltOpsAndHistoricalJIDPostgres(t *testing.T) {
	if isolateSaltTestCA(t, t.Name()) {
		return
	}
	const app = "salt-api-ops"
	credKey := strings.Repeat("51", 32)
	mock := newMockSaltServer(t)
	s, h := projectionServer(t, Options{
		LegacyAppID: app,
		Delivery:    legacydelivery.Options{CredentialKey: credKey},
	})
	admin := loginProjectionUser(t, h, "admin")
	grant := seedSaltHostFixture(t, s, credKey, mock.server.URL, app, "salt-api-asset", "salt-api-host", "192.0.2.82", "salt-api-minion")

	scriptBody := "#!/bin/sh\necho ok\n"
	sum := sha256.Sum256([]byte(scriptBody))
	scriptDigest := hex.EncodeToString(sum[:])
	if _, err := s.DB.Exec(`INSERT INTO ops_script_t(id,appid,script_name,type,content,created_by,created_date,last_updated_by,last_updated_date)
 VALUES('scr-api-1',$1,'api-script','sh',$2,'initial-admin',now(),'initial-admin',now())`, app, scriptBody); err != nil {
		t.Fatal(err)
	}
	const scriptSrc = "salt://script/ops/run.sh"
	const fileDest = "/liveops/files/ops/app.conf"
	fileBytes := []byte("key=value\n")
	fileSum := sha256.Sum256(fileBytes)
	fileDigest := hex.EncodeToString(fileSum[:])
	mock.mu.Lock()
	mock.hashes[scriptSrc] = scriptDigest
	mock.files[fileDest] = fileBytes
	mock.mu.Unlock()
	if _, err := s.DB.Exec(`INSERT INTO liveops_salt_file_rules(app_id,asset_id,source,destination,sha256,grant_id,master_revision,actor)
 VALUES($1,'salt-api-asset','salt://file/ops/app.conf',$2,$3,$4,1,'initial-admin')`, app, fileDest, fileDigest, grant); err != nil {
		t.Fatal(err)
	}

	var loginOut portalInput
	identityRequest(t, h, "POST", originalSaltAPI+"/login", portalInput{"type": "salt", "hostList": []string{"salt-api-host"}}, admin, 200, &loginOut)
	entry := loginOut["return"].([]any)[0].(map[string]any)
	token := entry["token"].(string)
	rawPerms := entry["perms"].([]any)
	var perms []string
	for _, p := range rawPerms {
		perms = append(perms, p.(string))
	}
	for _, want := range []string{"cmd.script", "cp.push", "file.chown", "file.set_mode", "jobs.lookup_jid"} {
		if !slices.Contains(perms, want) {
			t.Fatalf("missing perm %s in %v", want, perms)
		}
	}

	// 1. cmd.script sync
	var syncOut portalInput
	identityRequest(t, h, "POST", originalSaltAPI, portalInput{
		"type": "salt", "client": "local", "fun": "cmd.script", "tgt": []string{"salt-api-host"},
		"arg": []string{scriptSrc, "arg1"}, "token": token,
	}, admin, 200, &syncOut)
	syncHost := syncOut["return"].([]any)[0].(map[string]any)["salt-api-host"].(map[string]any)
	if syncHost["retcode"] != float64(0) || !strings.Contains(syncHost["stdout"].(string), "arg1") {
		t.Fatalf("cmd.script sync: %+v", syncOut)
	}

	// 2. cmd.script async + worker + jobs.lookup_jid
	var asyncOut portalInput
	identityRequest(t, h, "POST", originalSaltAPI, portalInput{
		"type": "salt", "client": "local_async", "fun": "cmd.script", "tgt": []string{"salt-api-host"},
		"arg": []string{scriptSrc, "arg2"}, "token": token,
	}, admin, 200, &asyncOut)
	scriptJID := asyncOut["return"].([]any)[0].(map[string]any)["jid"].(string)
	for range 3 {
		_, _ = s.processOriginalSaltOp(t.Context())
		_, _ = s.DB.Exec(`UPDATE liveops_salt_op_targets SET next_attempt=clock_timestamp()-interval '1 second' WHERE job=$1`, scriptJID)
	}
	var lookupOut portalInput
	identityRequest(t, h, "POST", originalSaltAPI, portalInput{
		"type": "salt", "client": "runner", "fun": "jobs.lookup_jid", "jid": scriptJID, "token": token,
	}, admin, 200, &lookupOut)
	asyncHost := lookupOut["return"].([]any)[0].(map[string]any)["salt-api-host"].(map[string]any)
	if asyncHost["retcode"] != float64(0) || !strings.Contains(asyncHost["stdout"].(string), "arg2") {
		t.Fatalf("cmd.script lookup: %+v", lookupOut)
	}

	// 3. cp.push async + worker + jobs.lookup_jid
	var pushOut portalInput
	identityRequest(t, h, "POST", originalSaltAPI, portalInput{
		"type": "salt", "client": "local_async", "fun": "cp.push", "tgt": []string{"salt-api-host"},
		"arg": []string{fileDest}, "token": token,
	}, admin, 200, &pushOut)
	pushJID := pushOut["return"].([]any)[0].(map[string]any)["jid"].(string)
	for range 3 {
		_, _ = s.processOriginalSaltOp(t.Context())
		_, _ = s.DB.Exec(`UPDATE liveops_salt_op_targets SET next_attempt=clock_timestamp()-interval '1 second' WHERE job=$1`, pushJID)
	}
	identityRequest(t, h, "POST", originalSaltAPI, portalInput{
		"type": "salt", "client": "runner", "fun": "jobs.lookup_jid", "jid": pushJID, "token": token,
	}, admin, 200, &lookupOut)
	if lookupOut["return"].([]any)[0].(map[string]any)["salt-api-host"] != true {
		t.Fatalf("cp.push lookup: %+v", lookupOut)
	}

	// 4. file.chown & file.set_mode on registered destination only
	var attrOut portalInput
	identityRequest(t, h, "POST", originalSaltAPI, portalInput{
		"type": "salt", "client": "local", "fun": "file.chown", "tgt": []string{"salt-api-host"},
		"arg": []string{fileDest, "appuser", "appgrp"}, "token": token,
	}, admin, 200, &attrOut)
	if attrOut["return"].([]any)[0].(map[string]any)["salt-api-host"] != true {
		t.Fatalf("file.chown: %+v", attrOut)
	}
	identityRequest(t, h, "POST", originalSaltAPI, portalInput{
		"type": "salt", "client": "local", "fun": "file.set_mode", "tgt": []string{"salt-api-host"},
		"arg": []string{fileDest, "0640"}, "token": token,
	}, admin, 200, &attrOut)
	if attrOut["return"].([]any)[0].(map[string]any)["salt-api-host"] != true {
		t.Fatalf("file.set_mode: %+v", attrOut)
	}
	// Unregistered destination rejected with 403!
	identityRequest(t, h, "POST", originalSaltAPI, portalInput{
		"type": "salt", "client": "local", "fun": "file.set_mode", "tgt": []string{"salt-api-host"},
		"arg": []string{"/etc/passwd", "0640"}, "token": token,
	}, admin, 403, nil)

	// 5. Historical 20-digit disk JID lookup filters strictly to authorized scope hosts
	histDir := t.TempDir()
	const histJID = "20250101010203000001"
	if err := os.WriteFile(filepath.Join(histDir, histJID+".jid"),
		[]byte(`{"salt-api-host":{"retcode":0,"stdout":"hist-ok"},"other-host":{"retcode":0,"stdout":"secret"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LIVEOPS_SALT_HISTORICAL_JID_DIR", histDir)
	identityRequest(t, h, "POST", originalSaltAPI, portalInput{
		"type": "salt", "client": "runner", "fun": "jobs.lookup_jid", "jid": histJID, "token": token,
	}, admin, 200, &lookupOut)
	histMap := lookupOut["return"].([]any)[0].(map[string]any)
	if histMap["salt-api-host"] == nil || histMap["other-host"] != nil {
		t.Fatalf("historical JID leaked unauthorized host or missed authorized host: %+v", histMap)
	}
}

func TestIACSaltScriptWithOutputsPostgres(t *testing.T) {
	if isolateSaltTestCA(t, t.Name()) {
		return
	}
	const app = "iac-salt-app"
	credKey := strings.Repeat("63", 32)
	mock := newMockSaltServer(t)
	scriptBody := "RESULT=salt-v96-ok\n"
	sum := sha256.Sum256([]byte(scriptBody))
	scriptDigest := hex.EncodeToString(sum[:])
	rulesJSON, _ := json.Marshal([]legacyappmodel.IACScriptRule{{
		Environment: "main", App: app, User: "appuser", Type: "sh", Digest: scriptDigest, Outputs: []string{"RESULT"},
	}})
	rules, err := legacyappmodel.ParseIACScriptRegistry(string(rulesJSON))
	if err != nil {
		t.Fatal(err)
	}
	s, h := projectionServer(t, Options{
		LegacyAppID:    app,
		Delivery:       legacydelivery.Options{CredentialKey: credKey},
		IACScriptRules: rules,
	})
	admin := loginProjectionUser(t, h, "admin")
	seedSaltHostFixture(t, s, credKey, mock.server.URL, app, "iac-salt-asset", "iac-salt-host", "192.0.2.83", "iac-salt-minion")

	var createOut portalInput
	identityRequest(t, h, "POST", "/liveops/opsAppDeploy/api/iac/job/create", portalInput{
		"appid": app, "type": "script", "agent": "saltstack", "execUser": "appuser",
		"script": scriptBody, "hosts": []string{"iac-salt-host"},
		"outputs": map[string]string{"out_val": "iac-salt-host.RESULT"},
	}, admin, 200, &createOut)
	if createOut["code"] != "200" {
		t.Fatalf("iac salt script create: %+v", createOut)
	}
	jobID := createOut["data"].(map[string]any)["jobId"].(string)
	for range 4 {
		if _, err := s.processFoundationSaltOp(t.Context()); err != nil {
			t.Fatal(err)
		}
		_, _ = s.DB.Exec(`UPDATE liveops_basic_salt_ops SET next_attempt=clock_timestamp()-interval '1 second' WHERE phase<>'finished'`)
	}
	if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
		t.Fatal(err)
	}
	var detail portalInput
	identityRequest(t, h, "GET", "/liveops/opsAppDeploy/api/iac/job/logs/"+jobID, nil, admin, 200, &detail)
	data := detail["data"].(map[string]any)
	outputs := data["outputs"].(map[string]any)
	if data["status"] != "success" || outputs["out_val"] != "salt-v96-ok" {
		t.Fatalf("iac salt script outputs: %+v", detail)
	}
}
