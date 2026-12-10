package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"hiops/internal/agent"
	"hiops/internal/agentproto"
	"hiops/internal/delivery"
	"hiops/internal/httpx"
	"hiops/internal/software"
	"hiops/internal/store"
)

func TestBasicJobsInstallCollectAndObserveEnrolledNodes(t *testing.T) {
	db := environmentTestDB(t)
	s, e := New(t.Context(), db, Options{
		AdminPassword:  testEnvironmentPassword,
		EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"),
		Delivery:       delivery.Options{CredentialKey: strings.Repeat("4b", 32)},
	})
	if e != nil {
		t.Fatal(e)
	}
	h := s.Handler(nil)
	defer closeProjectionScopes(s)
	admin := loginProjectionUser(t, h, "admin")
	exec := func(q string, args ...any) {
		t.Helper()
		if _, e := db.Exec(q, args...); e != nil {
			t.Fatal(e)
		}
	}
	contents := bytes.Repeat([]byte("actual exchange file\n"), 110000)
	exec(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,filename,storage_location,version,source) VALUES('input','main','main','manual_upload','service.cfg','service.cfg','main/ManualUpload/9/service.cfg','9','ManualUpload')`)
	exec(`INSERT INTO `+store.LegacyTablePrefix+`transfer_file(appid,pathname,contents,sha256,owner_id) VALUES('main','/main/ManualUpload/9/service.cfg',$1,sha256($1),'initial-admin')`, contents)
	targets := []basicServer{{HostName: "edge1", Address: "192.0.2.31"}, {HostName: "edge2", Address: "节点收发地址"}}
	nodes := []string{"enrolled-1", "enrolled-2"}
	tokens := []string{strings.Repeat("a1", 24), strings.Repeat("2b", 24)}
	roots := []string{t.TempDir(), t.TempDir()}
	const source = "printf 'registered observation %s\\n' \"$label\"\n"
	current := strconv.Itoa(os.Geteuid())
	rules := filepath.Join(t.TempDir(), "operations.json")
	script := filepath.Join(filepath.Dir(rules), "observe.sh")
	if e = os.WriteFile(script, []byte(source), 0600); e != nil {
		t.Fatal(e)
	}
	spec, _ := json.Marshal([]portalInput{{"application": "main", "environment": "staging", "executeUser": current, "sha256": releaseHash([]byte(source)), "scriptType": "shell", "file": script, "parameters": portalInput{"label": "[A-Za-z0-9-]{1,20}"}}})
	if e = os.WriteFile(rules, spec, 0600); e != nil {
		t.Fatal(e)
	}
	for i, host := range targets {
		exec("INSERT INTO nodes(id,project_id,name,environment,address,token_hash) VALUES($1,'main',$2,'staging',$3,$4)", nodes[i], host.HostName, host.Address, releaseHash([]byte(tokens[i])))
	}
	api := httptest.NewServer(h)
	defer api.Close()
	agentCtx, stop := context.WithCancel(t.Context())
	done := make(chan error, 2)
	running := 0
	start := func(i int) {
		running++
		go func() {
			done <- agent.Run(agentCtx, agent.Options{Root: roots[i], ServerURL: api.URL, NodeID: nodes[i], Token: tokens[i], OperationsFile: rules, PollInterval: 15 * time.Millisecond})
		}()
	}
	defer func() {
		stop()
		for i := 0; i < running; i++ {
			select {
			case e := <-done:
				if e != nil {
					t.Error(e)
				}
			case <-time.After(4 * time.Second):
				t.Error("agent did not stop")
			}
		}
	}()
	trueValue := true
	serial := 1
	in := basicJobInput{Name: "归档文件", Type: "sendfile", Mode: &serial, Servers: targets, Parameters: basicParameters{Replace: &trueValue, Mode: "0640", Source: "ManualUpload", Name: "service.cfg", Package: "input", Destination: "/opt/hiops/files/config"}}
	call := func(kind, key string, body basicJobInput, code string) string {
		t.Helper()
		data, _ := json.Marshal(body)
		data = bytes.Replace(data, []byte(`"applyType":0`), []byte(`"applyType":"0"`), 1)
		req := httptest.NewRequest("POST", httpx.LegacyPrefix+"/foundation/api/basicom/"+kind+"/start", bytes.NewReader(data))
		req.AddCookie(admin)
		req.Header.Set("Idempotency-Key", key)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var out portalInput
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out["code"] != code {
			t.Fatalf("%s %d: %s", kind, w.Code, w.Body.String())
		}
		id, _ := out["data"].(string)
		return id
	}
	wait := func(job, status string) portalInput {
		t.Helper()
		timer := time.NewTimer(15 * time.Second)
		defer timer.Stop()
		for {
			var result portalInput
			identityRequest(t, h, "GET", httpx.LegacyPrefix+"/foundation/api/basicom/job/log?jobOid="+job, nil, admin, 200, &result)
			data, ok := result["data"].(map[string]any)
			if !ok {
				t.Fatal(result)
			}
			if data["status"] == status {
				return data
			}
			if data["status"] == "fail" {
				t.Fatal(data["taskList"])
			}
			select {
			case <-timer.C:
				t.Fatal("timed out waiting for", job, data)
			case <-time.After(30 * time.Millisecond):
			}
		}
	}
	for _, root := range roots {
		f := filepath.Join(root, "exchange/main/staging/config/service.cfg")
		if e = os.MkdirAll(filepath.Dir(f), 0700); e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(f, []byte("previous file"), 0600); e != nil {
			t.Fatal(e)
		}
	}
	bad := in
	bad.Servers = append([]basicServer{targets[0]}, basicServer{HostName: "foreign", Address: "192.0.2.100"})
	call("sendfile", "broken", bad, "201")
	var count int
	if e = db.QueryRow("SELECT count(*) FROM ops_job_t WHERE job_name=$1", in.Name).Scan(&count); e != nil || count != 0 {
		t.Fatal("partial job escaped rollback", count, e)
	}
	job := call("sendfile", "install", in, "200")
	if id := call("sendfile", "install", in, "200"); id != job {
		t.Fatal("duplicate job", id)
	}
	probe := func(i int) portalInput {
		t.Helper()
		req := httptest.NewRequest("POST", agentproto.OperationPrefix+"claim", nil)
		req.Header.Set("X-Node-ID", nodes[i])
		req.Header.Set("Authorization", "Bearer "+tokens[i])
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var v portalInput
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		return v
	}
	if probe(1)["work"] != nil {
		t.Fatal("second serial node could claim early")
	}
	start(1)
	start(0)
	detail := wait(job, "success")
	if len(detail["taskList"].([]any)) != 2 {
		t.Fatal(detail)
	}
	for _, root := range roots {
		name := filepath.Join(root, "exchange/main/staging/config/service.cfg")
		got, e := os.ReadFile(name)
		if e != nil || !bytes.Equal(got, contents) {
			t.Fatal("node bytes mismatch", len(got), e)
		}
		info, e := os.Stat(name)
		if e != nil || info.Mode().Perm() != 0640 {
			t.Fatal(info, e)
		}
		backups, _ := filepath.Glob(name + ".backup-*")
		if len(backups) != 1 {
			t.Fatal(backups)
		}
		old, e := os.ReadFile(backups[0])
		if e != nil || string(old) != "previous file" {
			t.Fatal("backup", e)
		}
	}
	parallel := 0
	in.Mode = &parallel
	in.Type = "pushfile"
	in.Parameters = basicParameters{Path: "/opt/hiops/files/config/service.cfg"}
	for i, root := range roots {
		if e = os.WriteFile(filepath.Join(root, "exchange/main/staging/config/service.cfg"), []byte("node observation "+strconv.Itoa(i)), 0640); e != nil {
			t.Fatal(e)
		}
	}
	job = call("pushfile", "collect", in, "200")
	detail = wait(job, "success")
	tasks := detail["taskList"].([]any)
	if len(tasks) != 1 {
		t.Fatal("expected one parallel task")
	}
	entries := tasks[0].(map[string]any)["taskLogList"].([]any)
	if len(entries) != 2 {
		t.Fatal(entries)
	}
	for _, entry := range entries {
		row := entry.(map[string]any)
		receipt := row["executedResult"].([]any)[0].(map[string]any)
		w := identityRequest(t, h, "POST", software.TransferPrefix+"downLoadFile", portalInput{"tagerFilePath": receipt["message"]}, admin, 200, nil)
		expected := "node observation 0"
		if row["serverName"] == "edge2" {
			expected = "node observation 1"
		}
		if w.Body.String() != expected || receipt["sha256"] != releaseHash([]byte(expected)) {
			t.Fatal("collected file mismatch", receipt)
		}
		for _, suffix := range []string{"", "&type=basement"} {
			w = identityRequest(t, h, "GET", httpx.LegacyPrefix+"/opsSalt/api/salt/downLoadMasterFile?hostName="+row["serverName"].(string)+"&targetFile=/opt/hiops/files/config/service.cfg"+suffix, nil, admin, 200, nil)
			if w.Body.String() != expected {
				t.Fatal("original host download mismatch", w.Body.Len())
			}
		}
	}
	in.Servers = targets[:1]
	in.Type = "runscript"
	in.Parameters = basicParameters{ScriptType: "shell", Script: "hostname"}
	job = call("runscript", "inspect", in, "200")
	detail = wait(job, "success")
	names, e := os.Hostname()
	if e != nil {
		t.Fatal(e)
	}
	logs := detail["taskList"].([]any)[0].(map[string]any)["taskLogList"].([]any)
	if logs[0].(map[string]any)["executedResult"].([]any)[0].(map[string]any)["message"] != names {
		t.Fatal("node did not run registered check", logs)
	}
	in.Parameters.Script = "unregistered-check"
	call("runscript", "unknown", in, "201")
	in.User = current
	in.Parameters = basicParameters{ScriptType: "shell", Script: source, Parameters: []basicScriptParameter{{Key: "label", Value: "service-name"}}}
	call("runscript", "missing-library", in, "201")
	// Blank/NULL script_status ("unconfirmed") must NOT be treated as approved (Issue 12).
	exec("INSERT INTO ops_script_t(id,appid,script_name,type,content,parameters) VALUES('inspection','main','巡检','shell',$1,'[]')", source)
	call("runscript", "unconfirmed-library", in, "201")
	// Configure parameter rule & execute user, submit and approve via workflow, then wait for node sync.
	identityRequest(t, h, "PUT", "/api/v1/environments/main/ops/scripts/inspection", map[string]any{
		"scriptName":  "巡检",
		"type":        "shell",
		"content":     source,
		"executeUser": current,
		"grade":       "ordinary",
		"paramRules":  map[string]string{"label": "[A-Za-z0-9-]{1,20}"},
	}, admin, 200, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/ops/scripts/inspection/actions/submit", map[string]any{"comment": "提交审批"}, admin, 200, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/ops/scripts/inspection/actions/approve", map[string]any{"comment": "审批通过"}, admin, 200, nil)
	wantDigest := releaseHash([]byte(source))
	syncDeadline := time.Now().Add(8 * time.Second)
	for {
		var synced bool
		_ = db.QueryRow(`SELECT synced_digests ? $1 FROM ops_node_script_sync WHERE node_id=$2`, wantDigest, nodes[0]).Scan(&synced)
		if synced {
			break
		}
		if time.Now().After(syncDeadline) {
			t.Fatal("timed out waiting for enrolled-1 to sync approved inspection script")
		}
		time.Sleep(25 * time.Millisecond)
	}
	job = call("runscript", "registered", in, "200")
	detail = wait(job, "success")
	logs = detail["taskList"].([]any)[0].(map[string]any)["taskLogList"].([]any)
	if logs[0].(map[string]any)["executedResult"].([]any)[0].(map[string]any)["message"] != "registered observation service-name" {
		t.Fatal(logs)
	}
	in.Parameters.Parameters[0].Value = "invalid value!"
	wait(call("runscript", "bad-param", in, "200"), "fail")
	in.Parameters.Parameters[0].Value = "valid"
	// Modifying the approved script resets its approval back to draft, rejecting execution.
	exec("UPDATE ops_script_t SET content='echo updated unapproved script' WHERE id='inspection'")
	call("runscript", "changed-source", in, "201")
	exec("INSERT INTO config_dictionaries(id,namespace,code,parent_code,name,ext_value1) VALUES('d_no_check','platform','no-observation','script_risk_patterns','巡检暂时停用','registered observation')")
	call("runscript", "risk-rule", in, "201")
	in.Type = "pushfile"
	in.Parameters = basicParameters{Path: "/outside/exchange/file"}
	wait(call("pushfile", "outside", in, "200"), "fail")
	in.Parameters.Path = "/opt/hiops/files/config/service.cfg"
	// A target that never sends a receipt must acquire a terminal failure after timeout.
	exec("INSERT INTO nodes(id,project_id,name,environment,address,token_hash) VALUES('offline','main','offline','staging','192.0.2.99','offline')")
	in.Servers = []basicServer{{HostName: "offline", Address: "192.0.2.99"}}
	job = call("pushfile", "lost", in, "200")
	exec("UPDATE "+store.LegacyTablePrefix+"basic_jobs SET deadline=clock_timestamp()-interval '1 second' WHERE job=$1", job)
	if work, e := s.expireBasicJob(t.Context()); !work || e != nil {
		t.Fatal(work, e)
	}
	wait(job, "fail")
	var other systemEnvironmentView
	identityRequest(t, h, "POST", testSystemEnvironments, portalInput{"name": "其他文件环境", "class": "staging"}, admin, 201, &other)
	identityRequest(t, h, "POST", testNativeAPI+"/session/environment", portalInput{"environmentId": other.ID}, admin, 200, nil)
	var denied portalInput
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/opsSalt/api/salt/downLoadMasterFile?hostName=edge1&targetFile=/opt/hiops/files/config/service.cfg", nil, admin, 200, &denied)
	if denied["code"] != "201" {
		t.Fatal("another environment read the file", denied)
	}
	in.Servers = targets[:1]
	call("pushfile", "wrong-environment", in, "201")
	var foreign catalogNodeCredential
	identityRequest(t, h, "POST", testNativeAPI+"/environments/"+other.ID+"/nodes", portalInput{"name": "edge1", "address": targets[0].Address, "environment": other.DefaultTarget}, admin, 201, &foreign)
	job = call("pushfile", "new-environment", in, "200")
	foreignClaim := func(token string, want int) portalInput {
		t.Helper()
		req := httptest.NewRequest("POST", agentproto.OperationPrefix+"claim", nil)
		req.Header.Set("X-Node-ID", foreign.ID)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var value portalInput
		if w.Code != want || json.Unmarshal(w.Body.Bytes(), &value) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		return value
	}
	foreignClaim(tokens[0], 401)
	w := foreignClaim(foreign.Token, 200)["work"].(map[string]any)
	if w["kind"] != "pushfile" || w["application"] != other.ID || w["environment"] != other.DefaultTarget {
		t.Fatal("wrong environment work", job, w["application"])
	}
}
