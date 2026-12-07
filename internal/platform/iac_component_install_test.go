package platform

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"liveops/internal/legacyappmodel"
	"liveops/internal/legacycmdb"
	"liveops/internal/nodeagent"
	"liveops/internal/nodeprovision"
)

func TestIACInstallMinionManagedSupervisorPostgres(t *testing.T) {
	t.Run("saltstack-existing-asset", func(t *testing.T) {
		testIACInstallMinionManagedSupervisor(t, "saltstack", true)
	})
	t.Run("go-first-registration", func(t *testing.T) {
		testIACInstallMinionManagedSupervisor(t, "go", false)
	})
}

func testIACInstallMinionManagedSupervisor(t *testing.T, agent string, existingAsset bool) {
	t.Helper()
	t.Setenv("LIVEOPS_AGENT_REPORT_INVENTORY", "0")
	s, handler := projectionServer(t, Options{})
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	admin := loginProjectionUser(t, handler, "admin")
	env := createProjectionEnvironment(t, handler, admin, "IaC managed installation")
	scope, err := s.legacyEnvironment(ctx, env)
	if err != nil {
		t.Fatal(err)
	}
	const node, name, addr, master = "iac-minion-fixture", "managed-target", "192.0.2.11", "192.0.2.20"
	const missingName, missingAddr = "no-supervisor", "192.0.2.12"
	const token = "iac-install-isolated-fixture-token"
	const legacyPassword = "iac-install-legacy-password-fixture"
	path := legacyappmodel.IACJobPrefix
	envQuery := "?viewEnvironment=" + env
	logsPath := path + "/logs/"

	if _, err := s.DB.ExecContext(ctx, `INSERT INTO nodes(id,project_id,name,environment,address,token_hash)
 VALUES($1,$2,$3,'staging',$4,$5),('missing-supervisor',$2,$6,'staging',$7,$5)`,
		node, env, name, addr, releaseHash([]byte(token)), missingName, missingAddr); err != nil {
		t.Fatal(err)
	}
	if _, err := scope.db.ExecContext(ctx, `INSERT INTO liveops_master_configs(endpoint,address,username,secret,properties,creator,updater)
 VALUES('https://192.0.2.20',$1,'fixture','fixture'::bytea,'{}','fixture','fixture')`, master); err != nil {
		t.Fatal(err)
	}
	if _, err := scope.db.ExecContext(ctx, `INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES
 ('cmdb_host_t','missing-asset',jsonb_build_object('id','missing-asset','appid',$1::text,'host_name',$4::text,'host_innerip',$5::text,'status',false)),
 ('cmdb_host_t','other-app',jsonb_build_object('id','other-app','appid','foreign-app','host_name',$2::text,'host_innerip',$3::text,'status',false))`,
		env, name, addr, missingName, missingAddr); err != nil {
		t.Fatal(err)
	}
	if existingAsset {
		if _, err := scope.db.ExecContext(ctx, `INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES
 ('cmdb_host_t','matching-asset',jsonb_build_object('id','matching-asset','appid',$1::text,'host_name',$2::text,'host_innerip',$3::text,'status',false,'pip','prior'))`, env, name, addr); err != nil {
			t.Fatal(err)
		}
	}
	countAssets := func(want int) {
		t.Helper()
		var n int
		if err := scope.db.QueryRowContext(ctx, `SELECT count(*) FROM legacy_cmdb_documents WHERE kind='cmdb_host_t'
 AND payload->>'appid'=$1 AND (payload->>'host_name'=$2 OR payload->>'host_innerip'=$3)`, env, name, addr).Scan(&n); err != nil || n != want {
			t.Fatalf("local CMDB assets: got %d, want %d: %v", n, want, err)
		}
	}
	root, state, releases := t.TempDir(), t.TempDir(), t.TempDir()
	releaseDir := filepath.Join(releases, "1.0.0")
	if err := os.Mkdir(releaseDir, 0700); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(releaseDir, "liveops-agent")
	build := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", "-o", binary, "./cmd/liveops-agent")
	build.Dir = "../.."
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("agent build: %v\n%s", err, out)
	}
	file, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	candidate := nodeprovision.Candidate{Version: "1.0.0", Digest: releaseHash(file)}
	for name, value := range map[string]any{"release.json": candidate, "trust.json": map[string]string{candidate.Version: candidate.Digest}} {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(releases, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	postAgent := func(path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("X-Node-ID", node)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		return w
	}
	postAgent(nodeprovision.CandidatePath, candidate)
	type createResponse struct {
		Code string
		Msg  string
		Data struct{ JobID string }
	}
	postCreate := func(cookie *http.Cookie, requestedApp, masterIP string, targets ...portalInput) createResponse {
		t.Helper()
		payload := portalInput{"appid": requestedApp, "type": "installMinion", "execUser": "root", "agent": agent,
			"masterIp": masterIP, "timeout": 30, "hosts": targets}
		var out createResponse
		w := identityRequest(t, handler, http.MethodPost, path+"/create"+envQuery, payload, cookie, 200, &out)
		if strings.Contains(w.Body.String(), legacyPassword) {
			t.Fatal("installation response exposed the legacy password")
		}
		return out
	}
	target := portalInput{"name": name, "ip": addr, "pwd": legacyPassword}
	for _, rejected := range []createResponse{
		postCreate(admin, "foreign-app", master, target),
		postCreate(admin, env, "192.0.2.99", target),
		postCreate(admin, env, master, portalInput{"name": name, "ip": missingAddr, "pwd": legacyPassword}),
		postCreate(admin, env, master, target, portalInput{"name": missingName, "ip": missingAddr}),
		postCreate(admin, env, master, portalInput{"name": "bare-host", "ip": "192.0.2.19"}),
	} {
		if rejected.Code != "201" || rejected.Data.JobID != "" {
			t.Fatalf("unexpected acceptance: %+v", rejected)
		}
	}
	operator := grantProjectionUser(t, handler, admin, env, "iac-install-operator", "operator")
	if out := postCreate(loginProjectionUser(t, handler, operator.Username), env, master, target); out.Code != "201" {
		t.Fatalf("operator was admitted to native installation: %+v", out)
	}
	var count int
	if err := s.DB.QueryRowContext(ctx, "SELECT count(*) FROM relay_node_agent_installs WHERE project_id=$1", env).Scan(&count); err != nil || count != 0 {
		t.Fatalf("rejected admission left native work: %d %v", count, err)
	}
	type logResponse struct {
		Code string
		Data struct {
			Status string
			Logs   map[string][]struct{ LogType string }
		}
	}
	checkLogs := func(id, query string) logResponse {
		t.Helper()
		var out logResponse
		w := identityRequest(t, handler, http.MethodGet, logsPath+id+query, nil, admin, 200, &out)
		if strings.Contains(w.Body.String(), legacyPassword) {
			t.Fatal("installation logs exposed the legacy password")
		}
		return out
	}

	bound := postCreate(admin, env, master, target)
	if bound.Code != "200" || bound.Data.JobID == "" {
		t.Fatalf("initial admission for binding check: %+v", bound)
	}
	if _, err := scope.db.ExecContext(ctx, "UPDATE liveops_master_configs SET revision=revision+1"); err != nil {
		t.Fatal(err)
	}
	if claim := postAgent(nodeprovision.ClaimPath, nil); !strings.Contains(claim.Body.String(), `"work":null`) {
		t.Fatal("claimed installation after original Master binding changed")
	}
	if out := checkLogs(bound.Data.JobID, envQuery); out.Code != "200" || out.Data.Status != "fail" {
		t.Fatalf("changed binding did not fail the job: %+v", out)
	}

	if !existingAsset {
		countAssets(0)

		// A suitably scoped actor might be revoked before a node takes work.
		temporary := grantProjectionUser(t, handler, admin, env, "iac-install-temp-admin", "admin")
		temporaryCookie := loginProjectionUser(t, handler, temporary.Username)
		revoked := postCreate(temporaryCookie, env, master, target)
		if revoked.Code != "200" {
			t.Fatalf("temporary admin admission: %+v", revoked)
		}
		identityRequest(t, handler, http.MethodPut, testSystemEnvironments+"/"+env+"/members/"+temporary.ID,
			portalInput{"role": "operator"}, admin, 200, nil)
		if claim := postAgent(nodeprovision.ClaimPath, nil); !strings.Contains(claim.Body.String(), `"work":null`) {
			t.Fatal("node obtained work after admission authority was revoked")
		}
		if out := checkLogs(revoked.Data.JobID, envQuery); out.Code != "200" || out.Data.Status != "fail" {
			t.Fatalf("revoked admission did not fail: %+v", out)
		}
		countAssets(0)

		occupied := postCreate(admin, env, master, target)
		if occupied.Code != "200" {
			t.Fatalf("admission for collision check: %+v", occupied)
		}
		// A second CMDB writer may publish an address in equivalent notation.
		catalogWrite, err := scope.db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer catalogWrite.Rollback()
		if err := legacycmdb.LockIACInstallCatalog(ctx, catalogWrite, env); err != nil {
			t.Fatal(err)
		}
		if claim := postAgent(nodeprovision.ClaimPath, nil); !strings.Contains(claim.Body.String(), `"work":null`) {
			t.Fatal("node obtained a lease while a CMDB transaction owned the application directory")
		}
		if _, err := catalogWrite.ExecContext(ctx, `INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES
 ('cmdb_host_t','competing-asset',jsonb_build_object('id','competing-asset','appid',$1::text,'host_name','another-target',
 'host_innerip','::ffff:192.0.2.11','status',false))`, env); err != nil {
			t.Fatal(err)
		}
		if err := catalogWrite.Commit(); err != nil {
			t.Fatal(err)
		}
		if claim := postAgent(nodeprovision.ClaimPath, nil); !strings.Contains(claim.Body.String(), `"work":null`) {
			t.Fatal("node obtained work after a competing CMDB asset took its address")
		}
		if out := checkLogs(occupied.Data.JobID, envQuery); out.Code != "200" || out.Data.Status != "fail" {
			t.Fatalf("asset collision did not fail: %+v", out)
		}
		if rejected := postCreate(admin, env, master, target); rejected.Code != "201" {
			t.Fatalf("admitted a competing CMDB address: %+v", rejected)
		}
		if _, err := scope.db.ExecContext(ctx, "DELETE FROM legacy_cmdb_documents WHERE id='competing-asset' AND payload->>'status'='false'"); err != nil {
			t.Fatal(err)
		}
		if _, err := scope.db.ExecContext(ctx, `INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES
 ('cmdb_host_t','competing-name',jsonb_build_object('id','competing-name','appid',$1::text,'host_name',upper($2::text),
 'host_innerip','192.0.2.31','status',false))`, env, name); err != nil {
			t.Fatal(err)
		}
		if rejected := postCreate(admin, env, master, target); rejected.Code != "201" {
			t.Fatalf("admitted an existing CMDB name under a different spelling: %+v", rejected)
		}
		if _, err := scope.db.ExecContext(ctx, "DELETE FROM legacy_cmdb_documents WHERE id='competing-name' AND payload->>'status'='false'"); err != nil {
			t.Fatal(err)
		}
		countAssets(0)
	}

	res := postCreate(admin, env, master, target)
	if res.Code != "200" || res.Data.JobID == "" {
		t.Fatalf("native admission: %+v", res)
	}
	id := res.Data.JobID
	var savedAgent string
	if err := scope.db.QueryRowContext(ctx, "SELECT payload->>'agent' FROM liveops_deployment_doc WHERE family='iac_job_t' AND id=$1", id).
		Scan(&savedAgent); err != nil || savedAgent != agent {
		t.Fatalf("agent marker persisted as %q, want %q: %v", savedAgent, agent, err)
	}
	if out := checkLogs(id, envQuery); out.Code != "200" || out.Data.Status != "running" {
		t.Fatalf("admission was treated as a completion: %+v", out)
	}
	if out := checkLogs(id, "?viewEnvironment=main"); out.Code != "201" {
		t.Fatalf("foreign environment read installation: %+v", out)
	}
	var raw string
	if err := scope.db.QueryRowContext(ctx, `SELECT string_agg(payload::text,' ') FROM liveops_deployment_doc
 WHERE family IN('iac_job_t','iac_sub_job_t')`).Scan(&raw); err != nil || strings.Contains(raw, legacyPassword) || strings.Contains(raw, `"pwd"`) {
		t.Fatalf("legacy credential was persisted or records unreadable: %v", err)
	}

	var allowHeartbeat atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/liveops/api/v1/agent/claim" && !allowHeartbeat.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	defer server.Close()
	agentCtx, stopAgent := context.WithCancel(ctx)
	agentDone := make(chan error, 1)
	go func() {
		agentDone <- nodeagent.RunSupervisor(agentCtx, nodeagent.SupervisorOptions{
			StateDir: state, ReleasesDir: releases, TrustFile: filepath.Join(releases, "trust.json"),
			Agent: nodeagent.Options{ServerURL: server.URL, NodeID: node, Token: token, Root: root, PollInterval: 100 * time.Millisecond},
		})
	}()
	defer func() {
		stopAgent()
		select {
		case err := <-agentDone:
			if err != nil {
				t.Errorf("supervisor shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("supervisor did not stop")
		}
	}()
	deadline := time.After(20 * time.Second)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		out := checkLogs(id, envQuery)
		if out.Code != "200" || out.Data.Status != "running" {
			t.Fatalf("job finished before authenticated post-boot heartbeat: %+v", out)
		}
		entries := out.Data.Logs[name]
		if len(entries) > 0 && entries[len(entries)-1].LogType == "pingE4x" {
			break
		}
		select {
		case <-deadline:
			t.Fatal("supervisor did not produce a verified native receipt")
		case <-ticker.C:
		}
	}
	if !existingAsset {
		countAssets(0)
	}
	allowHeartbeat.Store(true)
	for {
		out := checkLogs(id, envQuery)
		if out.Data.Status == "success" {
			entries := out.Data.Logs[name]
			if len(entries) < 2 || entries[len(entries)-1].LogType != "saveMinionOk" {
				t.Fatalf("missing per-host terminal report log: %+v", out)
			}
			break
		}
		if out.Code != "200" || out.Data.Status != "running" {
			t.Fatalf("installation unexpectedly stopped: %+v", out)
		}
		select {
		case <-deadline:
			t.Fatal("supervisor did not produce a verified installation and heartbeat")
		case <-ticker.C:
		}
	}
	var nativeStatus, expectedDigest, observedDigest string
	if err := s.DB.QueryRowContext(ctx, `SELECT status,digest,observed_digest FROM relay_node_agent_installs
 WHERE project_id=$1 AND node_id=$2 AND status='succeeded'`, env, node).Scan(&nativeStatus, &expectedDigest, &observedDigest); err != nil ||
		nativeStatus != "succeeded" || expectedDigest != candidate.Digest || observedDigest != expectedDigest {
		t.Fatalf("native receipt mismatch: %q %v", nativeStatus, err)
	}
	countAssets(1)
	var assetUpdated bool
	expectedMaster := master
	if existingAsset {
		expectedMaster = "prior"
	}
	if err := scope.db.QueryRowContext(ctx, `SELECT count(*)=2 AND bool_and(CASE WHEN payload->>'appid'=$1
 THEN payload @> '{"status":true,"agent":true,"agent_status":"true"}' AND payload->>'pip'=$4
 ELSE payload @> '{"status":false}' END) FROM legacy_cmdb_documents
 WHERE kind='cmdb_host_t' AND payload->>'host_name'=$2 AND payload->>'host_innerip'=$3`, env, name, addr, expectedMaster).
		Scan(&assetUpdated); err != nil || !assetUpdated {
		t.Fatalf("CMDB did not report the exact scope and expected Master metadata: %v", err)
	}
}
