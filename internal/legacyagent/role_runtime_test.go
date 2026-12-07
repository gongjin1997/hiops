package legacyagent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSiteRoleRuntimeHTTPSPostgres(t *testing.T) {
	db := heartbeatTestDB(t)
	if _, err := db.Exec(RoleRuntimeSchema + `
INSERT INTO ap_router_t(id,app_id,host_name,host_ip,parent_id,state,version) VALUES
(30,'scoped','router-target','192.0.2.30',40,1,'preserve'),(40,'scoped','router-parent','192.0.2.40',-1,0,'preserve'),
(41,'scoped','master-parent','192.0.2.41',-1,0,'preserve'),(42,'scoped','agent-router','192.0.2.42',-1,0,'preserve'),
(43,'scoped','isolated-root','192.0.2.43',-1,0,'preserve'),(44,'scoped','parallel-root','192.0.2.44',-1,0,'preserve');
INSERT INTO ap_master_t(id,app_id,host_name,host_ip,router_id,state,version) VALUES
(20,'scoped','master-target','192.0.2.20',41,1,'preserve'),(21,'scoped','agent-parent','192.0.2.21',42,0,'preserve');
INSERT INTO ap_agent_t(id,app_id,host_name,host_ip,master_id,router_id,state,version) VALUES
(10,'scoped','agent-target','192.0.2.10','21','42',1,'preserve');
`); err != nil {
		t.Fatal(err)
	}
	const pass = "synthetic-host-password"
	secret := filepath.Join(t.TempDir(), "ssh-secret")
	if err := os.WriteFile(secret, []byte(pass+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	type sample struct {
		role             string
		id, state        int
		host, ip, parent string
		parentID         int
	}
	cases := []sample{
		{"agent", 10, 1, "agent-target", "192.0.2.10", "agent-parent", 21},
		{"master", 20, 1, "master-target", "192.0.2.20", "master-parent", 41},
		{"router", 30, 1, "router-target", "192.0.2.30", "router-parent", 40},
	}
	type call struct {
		key, token string
		body       map[string]any
	}
	calls := make(chan call, 32)
	var mode atomic.Int32
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	manager := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/runtime" || r.URL.RawQuery != "" || r.Method != http.MethodPost ||
			r.Header.Get("Content-Type") != "application/json" || r.Header.Get("appid") != "scoped" ||
			r.Header.Get("userid") != "operator" || r.Header.Get("Idempotency-Key") != "" {
			t.Error("invalid Runtime request scope or headers")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		key, token := r.Header.Get("appKey"), r.Header.Get("X-Auth-Token")
		calls <- call{key, token, body}
		switch key {
		case "login":
			_, _ = io.WriteString(w, `{"return":[{"token":"refreshed","expire":"fixture"}]}`)
			return
		case "start", "stop":
			if token == "expired" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		default:
			t.Error("unregistered operation")
		}
		switch mode.Load() {
		case 1:
			_, _ = io.WriteString(w, `{"status":1,"msg":"failed synthetic-host-password and refreshed"}`)
		case 2:
			_, _ = io.WriteString(w, `{"msg":"empty acknowledgment"}`)
		case 3:
			w.WriteHeader(http.StatusGatewayTimeout)
		case 4:
			entered <- struct{}{}
			select {
			case <-release:
			case <-r.Context().Done():
			}
			_, _ = io.WriteString(w, `{"status":0,"msg":"ok"}`)
		default:
			_, _ = io.WriteString(w, `{"status":0,"msg":"ok"}`)
		}
	}))
	defer manager.Close()
	var releaseOnce sync.Once
	releaseAll := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseAll()
	targets := []RoleRuntimeTarget{
		{Role: "router", DirectoryID: 40, HostName: "router-parent", HostIP: "192.0.2.40", ParentID: -1},
		{Role: "router", DirectoryID: 43, HostName: "isolated-root", HostIP: "192.0.2.43", ParentID: -1},
		{Role: "router", DirectoryID: 44, HostName: "parallel-root", HostIP: "192.0.2.44", ParentID: -1},
	}
	for _, scenario := range cases {
		targets = append(targets, RoleRuntimeTarget{Role: scenario.role, DirectoryID: scenario.id, HostName: scenario.host,
			HostIP: scenario.ip, ParentID: scenario.parentID, ParentHostName: scenario.parent, ArchType: "x86_64", SSHPort: 2222, PasswordFile: secret})
	}
	provider, err := NewHeartbeatProvider(HeartbeatProviderConfig{
		Project: "managed", AppID: "scoped", URL: manager.URL + "/runtime", Token: "expired", LoginKey: "login", LoginAuth: "synthetic-login",
		RoleRuntime: &RoleRuntimeConfig{StartKey: "start", StopKey: "stop", Targets: targets},
	})
	if err != nil {
		t.Fatal(err)
	}
	provider.client.Transport = manager.Client().Transport
	s := Service{db: db, heartbeats: provider}
	send := func(ctx context.Context, role, action string, id int, key string) doc {
		t.Helper()
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "/local", strings.NewReader(`{"hostIp":"unauthorized","passWord":"browser-value","softwareType":"unbound"}`))
		r.SetPathValue("project", "managed")
		r.Header.Set("ops-appid", "scoped")
		r.Header.Set("userid", "operator")
		if key != "" {
			r.Header.Set("Idempotency-Key", key)
		}
		out, matched, err := s.siteRoleLifecycle(r, role, action, id)
		if err != nil || !matched {
			t.Errorf("unexpected site result: %+v %v %v", out, matched, err)
		}
		return out
	}
	assertCall := func(key, token string, expected map[string]any) {
		t.Helper()
		select {
		case actual := <-calls:
			if actual.key != key || actual.token != token || !reflect.DeepEqual(actual.body, expected) {
				t.Fatalf("wrong original Runtime contract: %+v", actual)
			}
		case <-time.After(time.Second):
			t.Fatalf("missing Runtime call %s", key)
		}
	}
	first := true
	for _, scenario := range cases {
		for _, action := range []string{"start", "stop"} {
			key := scenario.role + "-" + action
			out := send(t.Context(), scenario.role, action, scenario.id, key)
			if out["code"] != "200" || out["status"] != "succeeded" || out["requestId"] == "" {
				t.Fatalf("%s: %+v", key, out)
			}
			want := map[string]any{"softwareType": scenario.role, "sync": true}
			newState := 1
			switch {
			case action == "start":
				newState = 0
				want["routerName"], want["ip"] = scenario.parent, scenario.ip
				want["account"], want["passWord"], want["sshPort"], want["archType"] = "root", pass, float64(2222), "x86_64"
			case scenario.role == "agent":
				want["agents"] = []any{scenario.host}
			case scenario.role == "master":
				want["routerName"] = scenario.parent
			default:
				want["routerName"] = scenario.host
			}
			if first {
				assertCall(action, "expired", want)
				assertCall("login", "", map[string]any{"auth": "synthetic-login", "eauth": "privetkey"})
				first = false
			}
			assertCall(action, "refreshed", want)
			assertHeartbeatCount(t, db, 1, "SELECT count(*) FROM "+siteRoleTable(scenario.role)+" WHERE id=$1 AND state=$2 AND version='preserve'", scenario.id, newState)
			assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_operate_log_t WHERE app_id='scoped' AND created_by='operator'
 AND target_type=$1 AND target_id=$2 AND operate_type=$3 AND operate_result='success' AND operate_log='ok'
 AND host_ip=$4 AND host_name=$5 AND plugin_name='base_'||$1`,
				scenario.role, scenario.id, action, scenario.ip, scenario.host)
			if got := send(t.Context(), scenario.role, action, scenario.id, key); !reflect.DeepEqual(out, got) {
				t.Fatalf("same request did not replay original outcome: %+v / %+v", out, got)
			}
			if got := send(t.Context(), scenario.role, action, scenario.id, key+"-renewed"); got["code"] != "201" {
				t.Fatalf("same-state action repeated: %+v", got)
			}
		}
	}

	if got := send(t.Context(), "master", "start", 20, "agent-start"); got["code"] != "201" {
		t.Fatalf("cross-target key reuse: %+v", got)
	}
	agentKey := siteRoleID{"agent", 10}
	original := provider.siteRoles[agentKey]
	modified := original
	modified.ParentHostName = "new-binding"
	provider.siteRoles[agentKey] = modified
	if got := send(t.Context(), "agent", "start", 10, "agent-start"); got["code"] != "201" || !strings.Contains(fmt.Sprint(got["message"]), "请求标识") {
		t.Fatalf("configuration rebind did not conflict with original replay: %+v", got)
	}
	provider.siteRoles[agentKey] = original
	if got := send(t.Context(), "router", "start", 40, "root-start"); got["code"] != "201" {
		t.Fatalf("root start: %+v", got)
	}
	if _, err := db.Exec(`UPDATE ap_router_t SET state=0 WHERE id=30; INSERT INTO ap_router_t(id,app_id,parent_id,state) VALUES(36,'scoped',30,1)`); err != nil {
		t.Fatal(err)
	}
	if got := send(t.Context(), "router", "stop", 30, "occupied"); got["code"] != "201" || !strings.Contains(fmt.Sprint(got["message"]), "子路由") {
		t.Fatalf("occupied Router stop: %+v", got)
	}
	if _, err := db.Exec(`UPDATE ap_master_t SET state=1 WHERE id=21`); err != nil {
		t.Fatal(err)
	}
	if got := send(t.Context(), "agent", "start", 10, "parent-down"); got["code"] != "201" || !strings.Contains(fmt.Sprint(got["message"]), "父级状态") {
		t.Fatalf("abnormal parent Agent start: %+v", got)
	}
	if _, err := db.Exec(`UPDATE ap_master_t SET state=0 WHERE id=21`); err != nil {
		t.Fatal(err)
	}

	if _, err := db.Exec(`CREATE TABLE nodes(project_id text,name text,address text);
 INSERT INTO nodes VALUES('managed','agent-target','192.0.2.210')`); err != nil {
		t.Fatal(err)
	}
	if got := send(t.Context(), "agent", "start", 10, "newly-native"); got["code"] != "201" || !strings.Contains(fmt.Sprint(got["message"]), "受管节点") {
		t.Fatalf("native registry added before dispatch: %+v", got)
	}
	if _, err := db.Exec(`DELETE FROM nodes`); err != nil {
		t.Fatal(err)
	}
	mode.Store(1)
	got := send(t.Context(), "agent", "start", 10, "failed")
	if got["code"] != "201" || got["status"] != "failed" {
		t.Fatalf("explicit failure: %+v", got)
	}
	<-calls
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_operate_log_t
 WHERE target_type='agent' AND target_id=10 AND operate_result='fail' AND operate_log='failed [已隐藏] and [已隐藏]'`)
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_agent_t WHERE id=10 AND state=1`)
	if again := send(t.Context(), "agent", "start", 10, "failed"); !reflect.DeepEqual(got, again) {
		t.Fatalf("failed result replay: %+v", again)
	}
	implicit := send(t.Context(), "agent", "start", 10, "")
	if implicit["status"] != "failed" {
		t.Fatalf("legacy request without explicit key: %+v", implicit)
	}
	<-calls
	if again := send(t.Context(), "agent", "start", 10, ""); !reflect.DeepEqual(implicit, again) {
		t.Fatalf("unkeyed failure repeated against unchanged directory: %+v", again)
	}
	mode.Store(2)
	got = send(t.Context(), "agent", "start", 10, "ambiguous")
	if got["status"] != "unknown" {
		t.Fatalf("empty receipt counted as success: %+v", got)
	}
	<-calls
	if again := send(t.Context(), "agent", "start", 10, "retry-ambiguous"); !reflect.DeepEqual(got, again) {
		t.Fatalf("unknown result was dispatched again: %+v", again)
	}
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_agent_t WHERE id=10 AND state=1`)

	mode.Store(4)
	result := make(chan doc, 1)
	go func() { result <- send(t.Context(), "master", "start", 20, "slow") }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight start did not reach fixture")
	}
	inflight := send(t.Context(), "master", "start", 20, "slow")
	if inflight["code"] != "202" || inflight["requestId"] == "" || inflight["action"] != "start" {
		t.Errorf("parallel replay: %+v", inflight)
	}
	if opposite := send(t.Context(), "master", "stop", 20, "opposite"); opposite["code"] != "201" ||
		opposite["conflict"] != true || opposite["action"] != "start" || opposite["role"] != "master" ||
		opposite["directoryId"] != 20 || opposite["requestId"] != inflight["requestId"] {
		t.Errorf("in-flight opposite action was misidentified: %+v", opposite)
	}
	other := make(chan doc, 1)
	go func() { other <- send(t.Context(), "router", "stop", 44, "parallel-stop") }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("independent Router stop never reached HTTPS while Master start was in flight")
	}
	assertHeartbeatCount(t, db, 2, `SELECT count(*) FROM liveops_role_runtime WHERE environment_id='managed'
 AND app_id='scoped' AND outcome='dispatched' AND ((role='master' AND directory_id=20) OR (role='router' AND directory_id=44))`)
	if _, err := db.Exec(`UPDATE ap_master_t SET description='changed during dispatch' WHERE id=20`); err != nil {
		t.Error(err)
	}
	releaseAll()
	if finished := <-result; finished["status"] != "unknown" || finished["requestId"] != inflight["requestId"] {
		t.Fatalf("changed directory promoted a remote success: %+v", finished)
	}
	<-calls
	<-calls
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_master_t WHERE id=20 AND state=1`)
	if done := <-other; done["code"] != "200" || done["action"] != "stop" || done["requestId"] == inflight["requestId"] {
		t.Fatalf("independent Router stop did not complete: %+v", done)
	}
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_router_t WHERE id=44 AND state=1`)

	mode.Store(3)
	got = send(t.Context(), "router", "stop", 43, "gateway-timeout")
	if got["status"] != "unknown" || got["requestId"] == "" {
		t.Fatalf("timeout response was not retained as unknown: %+v", got)
	}
	<-calls
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_router_t WHERE id=43 AND state=0`)
	if again := send(t.Context(), "router", "stop", 43, "gateway-timeout-retry"); !reflect.DeepEqual(got, again) {
		t.Fatalf("router with unknown stop was dispatched again: %+v", again)
	}
	select {
	case unexpected := <-calls:
		t.Fatalf("rejected or replayed request performed an extra call: %+v", unexpected)
	default:
	}
}

func TestSiteRoleRuntimeBinding(t *testing.T) {
	fixture := HeartbeatProviderConfig{
		Project: "site", AppID: "registered", URL: "https://127.0.0.1/runtime", Token: "token",
		RoleRuntime: &RoleRuntimeConfig{
			StartKey: "site-start", StopKey: "site-stop",
			Targets: []RoleRuntimeTarget{{Role: "router", DirectoryID: 43, HostName: "root", HostIP: "192.0.2.43", ParentID: -1}},
		},
	}
	p, err := NewHeartbeatProvider(fixture)
	if err != nil {
		t.Fatal(err)
	}
	fixture.RoleRuntime.Targets[0].HostName = "changed"
	fixture.RoleRuntime.StartKey = "unbound"
	if target := p.siteRoles[siteRoleID{"router", 43}]; target.HostName != "root" || p.config.RoleRuntime.StartKey != "site-start" {
		t.Fatal("validated Runtime binding changed through caller aliases")
	}
	s := Service{heartbeats: p}
	r := httptest.NewRequest(http.MethodPost, "/local", nil)
	r.Header.Set("ops-appid", "registered")
	r.Header.Set("userid", "operator")
	r.SetPathValue("project", "different")
	if _, matched, err := s.siteRoleLifecycle(r, "router", "stop", 43); matched || err != nil {
		t.Fatalf("other environment matched site policy: %v %v", matched, err)
	}
	r.SetPathValue("project", "site")
	if _, matched, err := s.siteRoleLifecycle(r, "master", "start", 43); matched || err != nil {
		t.Fatalf("unregistered role matched site policy: %v %v", matched, err)
	}
	if _, matched, err := s.siteRoleLifecycle(r, "router", "uninstall", 43); matched || err != nil {
		t.Fatalf("unsupported action matched site policy: %v %v", matched, err)
	}

	for _, raw := range []string{`{}`, `{"status":null}`, `{"status":0,"status":1}`, `{"status":0}{"status":1}`,
		`{"data":{"status":0}}`, `{"status":true}`, `[]`} {
		if _, _, valid := decodeSiteRoleResult([]byte(raw)); valid {
			t.Fatalf("invalid response accepted: %s", raw)
		}
	}
	if status, message, valid := decodeSiteRoleResult([]byte(`{"status":"0","msg":"explicit"}`)); !valid || status != 0 || message != "explicit" {
		t.Fatalf("unexpected original status: %d %s %v", status, message, valid)
	}
}

func TestSiteRoleMaintenanceHTTPSPostgres(t *testing.T) {
	db := heartbeatTestDB(t)
	if _, err := db.Exec(RoleRuntimeSchema + "\n" + RoleRuntimeMaintenanceSchema + `
INSERT INTO ap_router_t(id,app_id,host_name,host_ip,parent_id,tcp_port,state,version) VALUES
(30,'scoped','router-target','192.0.2.30',40,5672,1,'preserve'),
(40,'scoped','router-parent','192.0.2.40',-1,5670,0,'preserve'),
(41,'scoped','master-parent','192.0.2.41',-1,5671,0,'preserve'),
(42,'scoped','agent-router','192.0.2.42',-1,5673,0,'preserve'),
(43,'scoped','isolated-root','192.0.2.43',-1,5674,0,'preserve');
INSERT INTO ap_master_t(id,app_id,host_name,host_ip,router_id,pub_port,rep_port,state,version) VALUES
(20,'scoped','master-target','192.0.2.20',41,4505,4506,1,'preserve'),
(21,'scoped','agent-parent','192.0.2.21',42,4515,4516,0,'preserve');
INSERT INTO ap_agent_t(id,app_id,host_name,host_ip,master_id,router_id,tcp_port,state,version) VALUES
(10,'scoped','agent-target','192.0.2.10','21','42',8009,1,'preserve');
`); err != nil {
		t.Fatal(err)
	}
	const pass = "synthetic-install-password"
	secret := filepath.Join(t.TempDir(), "ssh-secret")
	if err := os.WriteFile(secret, []byte(pass+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	type call struct {
		key, token string
		body       map[string]any
	}
	calls := make(chan call, 64)
	var responseMode atomic.Int32
	manager := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/runtime" || r.Method != http.MethodPost ||
			r.Header.Get("Content-Type") != "application/json" || r.Header.Get("appid") != "scoped" ||
			r.Header.Get("userid") != "operator" {
			t.Errorf("unexpected request headers/path: %s %+v", r.URL.Path, r.Header)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		key, token := r.Header.Get("appKey"), r.Header.Get("X-Auth-Token")
		calls <- call{key, token, body}
		switch key {
		case "login":
			_, _ = io.WriteString(w, `{"return":[{"token":"fresh-token","expire":"fixture"}]}`)
			return
		case "report-host":
			_, _ = io.WriteString(w, `{"status":200,"ret":0,"data":{"id":"cmdb-1","appid":"scoped","host_name":"agent-target","host_innerip":"192.0.2.10"}}`)
			return
		case "install-op", "upgrade-op", "uninstall-op":
			if token == "expired" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		default:
			t.Errorf("unregistered appKey %q", key)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch responseMode.Load() {
		case 1:
			_, _ = io.WriteString(w, `{"status":0,"msg":"ok","data":{}}`)
		case 2:
			_, _ = io.WriteString(w, `{"status":0,"msg":"ok","data":{"master-target":"success","extra":"success"}}`)
		case 3:
			_, _ = io.WriteString(w, `{"status":0,"msg":"ok","data":{"wrong-host":"success"}}`)
		case 4:
			_, _ = io.WriteString(w, `{"status":0,"msg":"ok","data":{"master-target":"installing synthetic-install-password install-op"}}`)
		case 5:
			_, _ = io.WriteString(w, `{"status":1,"msg":"bad synthetic-install-password fresh-token upgrade-op"}`)
		default:
			if key == "install-op" {
				switch body["softwareType"] {
				case "master":
					_, _ = io.WriteString(w, `{"status":0,"msg":"ok","data":{"master-target":"SUCCESS"}}`)
					return
				case "router":
					_, _ = io.WriteString(w, `{"status":0,"msg":"ok","data":{"router-target":"success"}}`)
					return
				}
			}
			_, _ = io.WriteString(w, `{"status":0,"msg":"ok"}`)
		}
	}))
	defer manager.Close()

	targets := []RoleRuntimeTarget{
		{Role: "router", DirectoryID: 40, HostName: "router-parent", HostIP: "192.0.2.40", ParentID: -1},
		{Role: "router", DirectoryID: 43, HostName: "isolated-root", HostIP: "192.0.2.43", ParentID: -1},
		{Role: "agent", DirectoryID: 10, HostName: "agent-target", HostIP: "192.0.2.10", ParentID: 21, ParentHostName: "agent-parent", SSHPort: 2222, ArchType: "x86_64", PasswordFile: secret},
		{Role: "master", DirectoryID: 20, HostName: "master-target", HostIP: "192.0.2.20", ParentID: 41, ParentHostName: "master-parent", SSHPort: 2222, ArchType: "x86_64", PasswordFile: secret},
		{Role: "router", DirectoryID: 30, HostName: "router-target", HostIP: "192.0.2.30", ParentID: 40, ParentHostName: "router-parent", SSHPort: 2222, ArchType: "x86_64", PasswordFile: secret},
	}
	provider, err := NewHeartbeatProvider(HeartbeatProviderConfig{
		Project: "managed", AppID: "scoped", URL: manager.URL + "/runtime",
		Token: "expired", LoginKey: "login", LoginAuth: "synthetic-login", ReportKey: "report-host",
		RoleRuntime: &RoleRuntimeConfig{
			StartKey: "start-op", StopKey: "stop-op",
			InstallKey: "install-op", UpgradeKey: "upgrade-op", UninstallKey: "uninstall-op",
			Targets: targets,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	provider.client.Transport = manager.Client().Transport
	s := Service{db: db, heartbeats: provider}

	send := func(role, action string, id int, key string) doc {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/local", nil)
		r.SetPathValue("project", "managed")
		r.Header.Set("ops-appid", "scoped")
		r.Header.Set("userid", "operator")
		if key != "" {
			r.Header.Set("Idempotency-Key", key)
		}
		out, matched, err := s.siteRoleLifecycle(r, role, action, id)
		if err != nil || !matched {
			t.Fatalf("%s/%s unexpected site result: out=%+v matched=%v err=%v", role, action, out, matched, err)
		}
		return out
	}
	assertCall := func(key, token string, expected map[string]any) {
		t.Helper()
		select {
		case actual := <-calls:
			if actual.key != key || actual.token != token || !reflect.DeepEqual(actual.body, expected) {
				t.Fatalf("wire mismatch:\ngot  key=%s token=%s body=%+v\nwant key=%s token=%s body=%+v",
					actual.key, actual.token, actual.body, key, token, expected)
			}
		case <-time.After(time.Second):
			t.Fatalf("missing Runtime call %s", key)
		}
	}

	// 1. Install all 3 roles (exact Java wire bodies, 401 token refresh on first, CMDB report on agent/install)
	out := send("agent", "install", 10, "agent-install-1")
	if out["code"] != "200" || out["status"] != "succeeded" {
		t.Fatalf("agent install: %+v", out)
	}
	wantAgentInstall := map[string]any{
		"softwareType": "agent", "sync": true, "routerName": "agent-parent",
		"ip": "192.0.2.10", "account": "root", "passWord": pass, "sshPort": float64(2222), "archType": "x86_64",
		"agentLoginAddr": "192.0.2.21:4516", "agentFilePort": "8009",
	}
	assertCall("install-op", "expired", wantAgentInstall)
	assertCall("login", "", map[string]any{"auth": "synthetic-login", "eauth": "privetkey"})
	assertCall("install-op", "fresh-token", wantAgentInstall)
	assertCall("report-host", "", map[string]any{"host_name": "agent-target", "host_innerip": "192.0.2.10"})
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_agent_t WHERE id=10 AND state=0 AND version='preserve'`)
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_operate_log_t WHERE app_id='scoped' AND target_type='agent' AND target_id=10 AND operate_type='reportHost' AND operate_result='accepted'`)
	if replay := send("agent", "install", 10, "agent-install-1"); !reflect.DeepEqual(out, replay) {
		t.Fatalf("agent install replay mismatch: %+v vs %+v", out, replay)
	}

	out = send("master", "install", 20, "master-install-1")
	if out["code"] != "200" || out["status"] != "succeeded" {
		t.Fatalf("master install: %+v", out)
	}
	assertCall("install-op", "fresh-token", map[string]any{
		"softwareType": "master", "sync": true, "routerName": "master-parent",
		"ip": "192.0.2.20", "account": "root", "passWord": pass, "sshPort": float64(2222), "archType": "x86_64",
		"masterPubPort": "4505", "masterRepPort": "4506",
	})
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_master_t WHERE id=20 AND state=0 AND version='preserve'`)
	if denied := send("master", "install", 20, "master-install-already-normal"); denied["code"] != "201" {
		t.Fatalf("normal master install not rejected: %+v", denied)
	}

	out = send("router", "install", 30, "router-install-1")
	if out["code"] != "200" || out["status"] != "succeeded" {
		t.Fatalf("router install: %+v", out)
	}
	assertCall("install-op", "fresh-token", map[string]any{
		"softwareType": "router", "sync": true, "routerName": "router-parent",
		"ip": "192.0.2.30", "account": "root", "passWord": pass, "sshPort": float64(2222), "archType": "x86_64",
		"routerMqPort": "5672",
	})
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_router_t WHERE id=30 AND state=0 AND version='preserve'`)

	// Root router install must be rejected (both when state=0 and when state=1).
	if denied := send("router", "install", 43, "root-install-normal"); denied["code"] != "201" || !strings.Contains(fmt.Sprint(denied["message"]), "无需安装") {
		t.Fatalf("normal root router install not rejected: %+v", denied)
	}
	if _, err := db.Exec(`UPDATE ap_router_t SET state=1 WHERE id=43`); err != nil {
		t.Fatal(err)
	}
	if denied := send("router", "install", 43, "root-install"); denied["code"] != "201" || !strings.Contains(fmt.Sprint(denied["message"]), "根路由") {
		t.Fatalf("root router install not rejected: %+v", denied)
	}
	if _, err := db.Exec(`UPDATE ap_router_t SET state=0 WHERE id=43`); err != nil {
		t.Fatal(err)
	}

	// 2. Upgrade all 3 roles (preserving state=0, agent/upgrade sends router's host_name!)
	for _, tc := range []struct {
		role string
		id   int
		want map[string]any
	}{
		{"agent", 10, map[string]any{"softwareType": "agent", "sync": true, "routerName": "agent-router", "agents": []any{"agent-target"}}},
		{"master", 20, map[string]any{"softwareType": "master", "sync": true, "routerName": "master-parent"}},
		{"router", 30, map[string]any{"softwareType": "router", "sync": true, "routerName": "router-target"}},
	} {
		res := send(tc.role, "upgrade", tc.id, tc.role+"-upgrade-1")
		if res["code"] != "200" || res["status"] != "succeeded" {
			t.Fatalf("%s upgrade: %+v", tc.role, res)
		}
		assertCall("upgrade-op", "fresh-token", tc.want)
		assertHeartbeatCount(t, db, 1, "SELECT count(*) FROM "+siteRoleTable(tc.role)+" WHERE id=$1 AND state=0 AND version='preserve'", tc.id)
		assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_operate_log_t WHERE app_id='scoped' AND target_type=$1 AND target_id=$2 AND operate_type='upgrade' AND operate_result='success'`, tc.role, tc.id)
	}

	// Secret redaction on failed upgrade
	responseMode.Store(5)
	failRes := send("router", "upgrade", 43, "root-upgrade-fail")
	if failRes["code"] != "201" || failRes["status"] != "failed" {
		t.Fatalf("failed upgrade: %+v", failRes)
	}
	<-calls
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_operate_log_t WHERE target_type='router' AND target_id=43 AND operate_type='upgrade' AND operate_result='fail' AND operate_log='bad synthetic-install-password [已隐藏] [已隐藏]'`)
	responseMode.Store(0)

	// 3. Uninstall all 3 roles (sets state=1)
	for _, tc := range []struct {
		role string
		id   int
		want map[string]any
	}{
		{"agent", 10, map[string]any{"softwareType": "agent", "sync": true, "agents": []any{"agent-target"}}},
		{"master", 20, map[string]any{"softwareType": "master", "sync": true, "routerName": "master-parent"}},
		{"router", 30, map[string]any{"softwareType": "router", "sync": true, "routerName": "router-target"}},
	} {
		res := send(tc.role, "uninstall", tc.id, tc.role+"-uninstall-1")
		if res["code"] != "200" || res["status"] != "succeeded" {
			t.Fatalf("%s uninstall: %+v", tc.role, res)
		}
		assertCall("uninstall-op", "fresh-token", tc.want)
		assertHeartbeatCount(t, db, 1, "SELECT count(*) FROM "+siteRoleTable(tc.role)+" WHERE id=$1 AND state=1", tc.id)
	}
	// Router uninstall rejects already-abnormal router
	if denied := send("router", "uninstall", 30, "router-uninstall-abnormal"); denied["code"] != "201" {
		t.Fatalf("abnormal router uninstall not rejected: %+v", denied)
	}
	// Occupancy guard on router uninstall
	if denied := send("router", "uninstall", 40, "router-uninstall-occupied"); denied["code"] != "201" || !strings.Contains(fmt.Sprint(denied["message"]), "子路由") {
		t.Fatalf("occupied router uninstall not rejected: %+v", denied)
	}

	// 4. Master install nested data map edge cases: empty -> fail, multi -> fail, wrong host -> unknown, in-progress -> unknown + review
	responseMode.Store(1)
	if res := send("master", "install", 20, "master-install-empty"); res["status"] != "failed" {
		t.Fatalf("empty data map: %+v", res)
	}
	<-calls
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_operate_log_t WHERE target_type='master' AND target_id=20 AND operate_result='fail' AND operate_log='安装结果为空'`)

	responseMode.Store(2)
	if res := send("master", "install", 20, "master-install-multi"); res["status"] != "failed" {
		t.Fatalf("multi data map: %+v", res)
	}
	<-calls
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_operate_log_t WHERE target_type='master' AND target_id=20 AND operate_result='fail' AND operate_log='安装结果非法'`)

	responseMode.Store(4)
	inprog := send("master", "install", 20, "master-install-inprog")
	if inprog["status"] != "unknown" || inprog["needsReview"] != true {
		t.Fatalf("in-progress install should require review: %+v", inprog)
	}
	<-calls
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_master_t WHERE id=20 AND state=1`)
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_operate_log_t WHERE target_type='master' AND target_id=20 AND operate_result='unknown' AND operate_log='installing [已隐藏] [已隐藏]'`)

	// Wrong host on router install -> unknown, host_name must NOT be overwritten
	responseMode.Store(3)
	wrongHost := send("router", "install", 30, "router-install-wrong-host")
	if wrongHost["status"] != "unknown" || wrongHost["needsReview"] != true {
		t.Fatalf("wrong host install should be unknown: %+v", wrongHost)
	}
	<-calls
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_router_t WHERE id=30 AND host_name='router-target' AND state=1`)

	// Review the unknown master install; port change must cause ErrSiteRoleReviewConflict!
	if _, err := db.Exec(`UPDATE ap_master_t SET pub_port=9999 WHERE id=20`); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReviewSiteRoleLifecycle(t.Context(), tx, provider, "managed", "scoped", fmt.Sprint(inprog["requestId"]), "admin", SiteRoleReviewInput{State: "active", Note: "port changed"}); err != ErrSiteRoleReviewConflict {
		t.Fatalf("expected conflict after port change, got %v", err)
	}
	_ = tx.Rollback()
	if _, err := db.Exec(`UPDATE ap_master_t SET pub_port=4505 WHERE id=20`); err != nil {
		t.Fatal(err)
	}
	tx, err = db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	reviewed, err := ReviewSiteRoleLifecycle(t.Context(), tx, provider, "managed", "scoped", fmt.Sprint(inprog["requestId"]), "admin", SiteRoleReviewInput{State: "active", Note: "现场确认主节点进程已启动"})
	if err != nil || reviewed.NeedsReview || reviewed.Review == nil || reviewed.Review.State != "active" {
		t.Fatalf("review failed: %+v %v", reviewed, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_master_t WHERE id=20 AND state=0`)

	// Invalid port rejected before HTTPS call
	if _, err := db.Exec(`UPDATE ap_agent_t SET tcp_port=0 WHERE id=10`); err != nil {
		t.Fatal(err)
	}
	if badPort := send("agent", "install", 10, "agent-install-bad-port"); badPort["code"] != "201" || !strings.Contains(fmt.Sprint(badPort["message"]), "端口") {
		t.Fatalf("invalid port not rejected: %+v", badPort)
	}
	select {
	case unexpected := <-calls:
		t.Fatalf("unexpected remote call: %+v", unexpected)
	default:
	}
}
