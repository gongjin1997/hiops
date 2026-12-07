package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"liveops/internal/nodeagent"
	"liveops/internal/nodeprovision"
)

func TestNodeSupervisorInstallsUpgradesRollsBackPostgres(t *testing.T) {
	db := environmentTestDB(t)
	t.Setenv("LIVEOPS_AGENT_REPORT_INVENTORY", "1")
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	s, err := New(ctx, db, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatal(err)
	}
	const secret = "provision-fixture-node-token"
	if _, err = db.Exec(`INSERT INTO nodes(id,project_id,name,environment,address,token_hash)
 VALUES('provision-fixture','main','provision-node','staging','127.0.0.8',$1)`, releaseHash([]byte(secret))); err != nil {
		t.Fatal(err)
	}
	var legacyID int
	if err = db.QueryRow(`INSERT INTO ap_agent_t(app_id,host_name,host_ip,state)
 VALUES('main','provision-node','127.0.0.8',1) RETURNING id`).Scan(&legacyID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO legacy_cmdb_documents(kind,id,payload)
VALUES ('cmdb_host_t','provision-asset','{"id":"provision-asset","appid":"main","host_name":"provision-node","host_innerip":"127.0.0.8"}')`); err != nil {
		t.Fatal(err)
	}
	router := s.Handler(nil)
	server := httptest.NewServer(router)
	defer server.Close()
	admin := loginProjectionUser(t, router, "admin")
	root, state := t.TempDir(), t.TempDir()
	releases := t.TempDir()
	trust := map[string]string{}
	digest := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(data)
		return hex.EncodeToString(sum[:])
	}
	for _, build := range []struct{ version, flags, target string }{
		{"1.0.0", "", "./cmd/liveops-agent"}, {"2.0.0", "-s -w", "./cmd/liveops-agent"},
		{"3.0.0", "-s -w", "fixture-failing-go-binary"},
	} {
		dir := filepath.Join(releases, build.version)
		if err = os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
		artifact := filepath.Join(dir, "liveops-agent")
		target := build.target
		if target == "fixture-failing-go-binary" {
			target = filepath.Join(t.TempDir(), "main.go")
			if err = os.WriteFile(target, []byte("package main\nimport \"os\"\nfunc main(){os.Exit(2)}\n"), 0600); err != nil {
				t.Fatal(err)
			}
		}
		args := []string{"build", "-buildvcs=false", "-o", artifact}
		if build.flags != "" {
			args = append(args, "-ldflags", build.flags)
		}
		args = append(args, target)
		command := exec.CommandContext(ctx, "go", args...)
		command.Dir = "../.."
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("isolated agent binary build: %v\n%s", err, out)
		}
		trust[build.version] = digest(artifact)
	}
	if trust["1.0.0"] == trust["2.0.0"] {
		t.Fatal("test releases must have different digests")
	}
	writeJSONFile := func(name string, value any) {
		t.Helper()
		payload, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		tm := name + ".new"
		if err = os.WriteFile(tm, payload, 0600); err != nil {
			t.Fatal(err)
		}
		if err = os.Rename(tm, name); err != nil {
			t.Fatal(err)
		}
	}
	policy := filepath.Join(releases, "trust.json")
	writeJSONFile(policy, trust)
	stage := func(version string) {
		writeJSONFile(filepath.Join(releases, "release.json"), nodeprovision.Candidate{Version: version, Digest: trust[version]})
	}
	stage("1.0.0")
	agentCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		done <- nodeagent.RunSupervisor(agentCtx, nodeagent.SupervisorOptions{StateDir: state, ReleasesDir: releases, TrustFile: policy,
			Agent: nodeagent.Options{ServerURL: server.URL, NodeID: "provision-fixture", Token: secret, Root: root, PollInterval: 100 * time.Millisecond}})
	}()
	defer func() {
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("supervisor shutdown: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Error("supervisor did not shut down")
		}
	}()
	wait := func(label string, check func() bool) {
		t.Helper()
		local, stop := context.WithTimeout(ctx, 15*time.Second)
		defer stop()
		ticker := time.NewTicker(80 * time.Millisecond)
		defer ticker.Stop()
		for !check() {
			select {
			case <-local.Done():
				t.Fatal("timed out waiting for " + label)
			case <-ticker.C:
			}
		}
	}
	awaitCandidate := func(version string) {
		t.Helper()
		wait("candidate "+version, func() bool {
			var actual string
			return db.QueryRowContext(ctx, `SELECT digest FROM relay_node_agent_candidates WHERE node_id='provision-fixture' AND version=$1`, version).Scan(&actual) == nil &&
				actual == trust[version]
		})
	}
	submit := func(action, version string) string {
		t.Helper()
		body := portalInput{"agentId": legacyID}
		if version != "" {
			body["version"] = version
		}
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest("POST", "/liveops/foundation/api/agent/"+action, bytes.NewReader(raw))
		req.Header.Set("Content-Type", "application/json")
		req.AddCookie(admin)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		var out portalInput
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out["code"] != "200" {
			t.Fatalf("%s: %d %s", action, w.Code, w.Body)
		}
		var id string
		if err := db.QueryRowContext(ctx, `SELECT id FROM relay_node_agent_installs
 WHERE node_id='provision-fixture' AND action=$1 AND coalesce(version,'')=$2 ORDER BY created_at DESC LIMIT 1`, action, version).Scan(&id); err != nil {
			t.Fatal("original operation did not create a scoped task", err)
		}
		return id
	}

	awaitReceipt := func(id, want, version string) {
		t.Helper()
		wait(want+" "+version, func() bool {
			var status, observed string
			err := db.QueryRowContext(ctx, `SELECT status,coalesce(observed_digest,'') FROM relay_node_agent_installs WHERE id=$1`, id).Scan(&status, &observed)
			if err != nil {
				t.Fatal(err)
			}
			if status == "queued" || status == "leased" {
				return false
			}
			if status != want || observed != trust[version] {
				t.Fatalf("want %s/%s got %s/%s", want, trust[version], status, observed)
			}
			return true
		})
	}
	awaitCandidate("1.0.0")
	const hostInstall = "/liveops/cmdb/api/host/installAgent"
	type agentInstallResponse struct {
		Code int `json:"code"`
		Data struct {
			RequestID string `json:"requestId"`
			Status    string `json:"status"`
		} `json:"data"`
	}
	viewer := grantProjectionUser(t, router, admin, "main", "provision-viewer", "viewer")
	observer := loginProjectionUser(t, router, viewer.Username)
	body := portalInput{"hostName": "provision-node", "hostIp": "127.0.0.8", "pwd": "fixture-not-forwarded"}
	var install agentInstallResponse
	identityRequest(t, router, "POST", hostInstall, body, observer, 403, nil)
	identityRequest(t, router, "POST", hostInstall, portalInput{"hostName": "provision-node", "hostIp": "127.0.0.18"}, admin, 200, &install)
	if install.Code != 201 || install.Data.RequestID != "" {
		t.Fatalf("install outside the registered asset: %+v", install)
	}
	identityRequest(t, router, "POST", hostInstall, body, admin, 200, &install)
	if install.Code != 200 || install.Data.RequestID == "" || install.Data.Status != "queued" {
		t.Fatalf("CMDB did not queue the enrolled supervisor's trusted binary: %+v", install)
	}
	awaitReceipt(install.Data.RequestID, "succeeded", "1.0.0")
	wait("local inventory from installed Go Agent", func() bool {
		var state string
		return db.QueryRowContext(ctx, `SELECT coalesce(payload->>'agent_status','')
FROM legacy_cmdb_documents WHERE kind='cmdb_host_t' AND id='provision-asset'`).Scan(&state) == nil && state == "true"
	})
	var installed agentInstallResponse
	identityRequest(t, router, "POST", hostInstall, body, admin, 200, &installed)
	if installed.Code != 200 || installed.Data.Status != "online" || installed.Data.RequestID != "" {
		t.Fatalf("enrolled Go Agent was queued again: %+v", installed)
	}
	active := filepath.Join(state, "liveops-agent")
	if digest(active) != trust["1.0.0"] {
		t.Fatal("first real executable absent")
	}
	stage("2.0.0")
	awaitCandidate("2.0.0")
	assertMaintenanceProjection := func(id, operation, result, version string, state int) {
		t.Helper()
		var known bool
		err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM relay_legacy_agent_maintenance b
 JOIN ap_agent_t a ON a.app_id=b.app_id AND a.id=b.directory_id
 JOIN ap_operate_log_t l ON l.app_id=b.app_id AND l.id=b.log_id
 WHERE b.job_id=$1 AND a.id=$2 AND a.version=$3 AND a.state=$4 AND l.operate_type=$5 AND l.operate_result=$6)`,
			id, legacyID, version, state, operation, result).Scan(&known)
		if err != nil || !known {
			t.Fatalf("completed real %s did not project directory and audit: %t (%v)", operation, known, err)
		}
	}
	upgraded := submit("upgrade", "2.0.0")
	awaitReceipt(upgraded, "succeeded", "2.0.0")
	assertMaintenanceProjection(upgraded, "upgrade", "success", "2.0.0", 0)
	if digest(active) != trust["2.0.0"] {
		t.Fatal("second real executable absent")
	}
	stage("3.0.0")
	awaitCandidate("3.0.0")
	rolledBack := submit("upgrade", "3.0.0")
	awaitReceipt(rolledBack, "rolled_back", "2.0.0")
	assertMaintenanceProjection(rolledBack, "upgrade", "fail", "2.0.0", 0)
	refreshAgent := func(wantVersion string, wantState int) {
		t.Helper()
		var out portalInput
		identityRequest(t, router, "POST", "/liveops/foundation/api/agent/refresh", portalInput{}, admin, 200, &out)
		if portalText(out, "code") != "200" {
			t.Fatal(out)
		}
		var version string
		var state int
		err := db.QueryRowContext(ctx, "SELECT coalesce(version,''),state FROM ap_agent_t WHERE id=$1", legacyID).Scan(&version, &state)
		if err != nil || version != wantVersion || state != wantState {
			t.Fatal(version, state, err)
		}
	}
	if _, err = db.ExecContext(ctx, "UPDATE ap_agent_t SET version='old-directory' WHERE id=$1", legacyID); err != nil {
		t.Fatal(err)
	}
	refreshAgent("2.0.0", 0)
	if digest(active) != trust["2.0.0"] {
		t.Fatal("previous executable was not restored")
	}
	uninstalled := submit("uninstall", "")
	awaitReceipt(uninstalled, "succeeded", "")
	assertMaintenanceProjection(uninstalled, "uninstall", "success", "2.0.0", 1)
	refreshAgent("2.0.0", 1)
	if _, err = os.Stat(active); !os.IsNotExist(err) {
		t.Fatal("uninstalled node still has an active executable", err)
	}
	stage("2.0.0")
	reinstalled := submit("install", "2.0.0")
	awaitReceipt(reinstalled, "succeeded", "2.0.0")
	assertMaintenanceProjection(reinstalled, "install", "success", "2.0.0", 0)
	if digest(active) != trust["2.0.0"] {
		t.Fatal("real Agent was not reinstalled from the original directory")
	}
	var observations int
	if err = db.QueryRowContext(ctx, `SELECT count(*) FROM relay_node_agent_boot_observations WHERE node_id='provision-fixture'`).Scan(&observations); err != nil || observations != 4 {
		t.Fatal("not all four real process starts were observed", observations, err)
	}
}
