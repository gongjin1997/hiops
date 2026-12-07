package platform

import (
	"crypto/tls"
	"crypto/x509"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"liveops/internal/legacyagent"
	"liveops/internal/legacycmdb"
	"liveops/internal/nodeinventory"
)

func TestManagedAgentRefreshCMDBPostgres(t *testing.T) {
	f := newLifecycleDBFixture(t)
	s, app, ctx := f.server, f.server.legacyAppID(), t.Context()
	root2 := f.seed("router", "root-second", "192.0.2.85", 13, lifecycleFixtureNode{}, lifecycleFixtureNode{})
	master2 := f.seed("master", "master-second", "192.0.2.86", 22, root2, lifecycleFixtureNode{})
	path := testNativeAPI + "/environments/main/nodes/" + f.agent.id + "/agent-topology"
	request := func(method string, body any, want int) legacyagent.AgentTopologyView {
		t.Helper()
		var out legacyagent.AgentTopologyView
		identityRequest(t, f.handler, method, path, body, f.cookie, want, &out)
		return out
	}
	refresh := func(prefix, role, code string) {
		t.Helper()
		var out portalInput
		identityRequest(t, f.handler, "POST", prefix+role+"/refresh", portalInput{"appid": "foreign-app", "hostName": "fake-request-host"}, f.cookie, 200, &out)
		if out["code"] != code {
			t.Fatalf("%s refresh gave %+v, want %s", role, out, code)
		}
	}
	count := func(want int, query string, args ...any) {
		t.Helper()
		var got int
		if err := s.DB.QueryRowContext(ctx, query, args...).Scan(&got); err != nil || got != want {
			t.Fatalf("got %d rows, want %d (%v)", got, want, err)
		}
	}
	const foundation = "/liveops/foundation/api/"
	const browser = "/liveops/agent-platform/api/"
	view := request("GET", nil, 200)
	if view.Status != "unbound" || view.Environment != "staging" || len(view.Masters) != 2 || view.MasterID != nil || view.DirectoryMasterID != strconv.Itoa(f.master.directory) {
		t.Fatalf("unexpected original topology view: %+v", view)
	}
	identityRequest(t, f.handler, "PUT", path, portalInput{"masterId": 99999}, f.cookie, 409, nil)
	identityRequest(t, f.handler, "GET", path, nil, nil, 401, nil)
	other := createProjectionEnvironment(t, f.handler, f.cookie, "Other Agent scope")
	identityRequest(t, f.handler, "PUT", testNativeAPI+"/environments/"+other+"/nodes/"+f.agent.id+"/agent-topology", portalInput{"masterId": f.master.directory}, f.cookie, 404, nil)
	otherScope, err := s.legacyEnvironment(ctx, other)
	if err != nil {
		t.Fatal(err)
	}

	// Recover the same authorized Router ID if its legacy projection is absent.
	f.exec("DELETE FROM ap_router_t WHERE app_id=$1 AND id=$2", app, f.leaf.directory)
	refresh(foundation, "router", "200")
	refresh(browser, "router", "200")
	count(1, `SELECT count(*) FROM ap_router_t WHERE app_id=$1 AND id=$2 AND host_name=$3 AND host_ip=$4
 AND tcp_port=18081 AND parent_id=$5 AND version='installed-v1' AND state=0`, app, f.leaf.directory, f.leaf.id, f.leaf.addr, f.root.directory)

	// A normal Go Agent keeps operating with no Master assignment.
	f.exec("DELETE FROM ap_agent_t WHERE app_id=$1 AND id=$2", app, f.agent.directory)
	f.nodeCall(f.agent, "/liveops/api/v1/agent/inventory", nodeinventory.Snapshot{
		Hostname: "reported-os-host", OS: "linux", Arch: "amd64", CPUCount: 4, MemoryBytes: 8589934592,
	}, nil, 200, nil)
	refresh(foundation, "agent", "201")
	count(0, "SELECT count(*) FROM ap_agent_t WHERE app_id=$1", app)
	count(0, "SELECT count(*) FROM liveops_agent_cmdb_report")

	view = request("PUT", portalInput{"masterId": master2.directory}, 200)
	if view.Status != "bound" || view.MasterID == nil || *view.MasterID != master2.directory || view.RouterID == nil || *view.RouterID != root2.directory || view.DirectoryMasterID != "" {
		t.Fatalf("explicit parent selection was lost: %+v", view)
	}
	refresh(foundation, "agent", "200")
	refresh(browser, "agent", "200")
	count(1, `SELECT count(*) FROM ap_agent_t WHERE app_id=$1 AND host_name=$2 AND host_ip=$3
 AND master_id=$4 AND router_id=$5 AND version='installed-v1' AND state=0`, app, f.agent.id, f.agent.addr, strconv.Itoa(master2.directory), strconv.Itoa(root2.directory))
	count(1, `SELECT count(*) FROM liveops_agent_cmdb_report WHERE environment_id='main' AND app_id=$1 AND actor=$2
 AND host_name=$3 AND host_ip=$4 AND state='queued'`, app, f.actor, f.agent.id, f.agent.addr)
	count(0, "SELECT count(*) FROM legacy_cmdb_documents WHERE kind='cmdb_host_t' AND payload->>'host_name'=$1", f.agent.id)
	if worked, err := otherScope.server.deliverAgentCMDBReport(ctx); worked || err != nil {
		t.Fatalf("another environment claimed the source: %t / %v", worked, err)
	}

	// A crash between the local CMDB write and its acknowledgement is atomic.
	f.exec("ALTER TABLE liveops_agent_cmdb_report ADD CONSTRAINT fixture_no_acknowledgement CHECK(state<>'accepted') NOT VALID")
	if worked, err := s.deliverAgentCMDBReport(ctx); !worked || err == nil {
		t.Fatalf("write/receipt failure was ignored: %t / %v", worked, err)
	}
	count(1, "SELECT count(*) FROM liveops_agent_cmdb_report WHERE state='queued' AND attempt IS NULL")
	count(0, "SELECT count(*) FROM legacy_cmdb_documents WHERE kind='cmdb_host_t' AND payload->>'host_name'=$1", f.agent.id)
	f.exec("ALTER TABLE liveops_agent_cmdb_report DROP CONSTRAINT fixture_no_acknowledgement")
	restarted := &Server{DB: s.DB, options: s.options}
	if worked, err := restarted.deliverAgentCMDBReport(ctx); !worked || err != nil {
		t.Fatalf("restart did not finish pending report: %t / %v", worked, err)
	}
	count(1, `SELECT count(*) FROM liveops_agent_cmdb_report q JOIN ap_operate_log_t l ON l.id=q.log_id
 WHERE q.state='accepted' AND q.attempt IS NOT NULL AND q.http_status IS NULL AND l.operate_result='accepted'`)
	count(1, `SELECT count(*) FROM legacy_cmdb_documents WHERE kind='cmdb_host_t' AND payload->>'appid'=$1
 AND payload->>'host_name'=$2 AND payload->>'host_innerip'=$3 AND payload->>'created_by'=$4
 AND payload->>'agent_status'='true' AND payload->>'os_info'='linux' AND payload->>'cpu'='4' AND payload->>'memory_size'='8589934592'`,
		app, f.agent.id, f.agent.addr, f.actor)

	// The Java producer's single object is accepted by the real CMDB route.
	// It cannot claim ownership of a different IP or an application in the body.
	var received portalInput
	cmdb := func(name, ip string, want int) {
		t.Helper()
		identityRequest(t, f.handler, "POST", legacycmdb.Prefix+"/host/report", portalInput{
			"host_name": name, "host_innerip": ip, "appid": other,
		}, f.cookie, 200, &received)
		if received["status"] != float64(want) {
			t.Fatalf("CMDB report got %+v, want %d", received, want)
		}
	}
	cmdb(f.agent.id, f.agent.addr, 200)
	cmdb(f.agent.id, "192.0.2.87", -1)
	cmdb("single-report", "192.0.2.88", 200)
	count(1, `SELECT count(*) FROM legacy_cmdb_documents WHERE kind='cmdb_host_t' AND payload->>'appid'=$1
 AND payload->>'host_name'='single-report' AND payload->>'host_innerip'='192.0.2.88'`, app)
	count(0, `SELECT count(*) FROM legacy_cmdb_documents WHERE kind='cmdb_host_t' AND payload->>'appid'=$1`, other)

	f.exec("UPDATE ap_agent_t SET description='operator note',version='stale-version' WHERE app_id=$1 AND host_name=$2", app, f.agent.id)
	request("PUT", portalInput{"masterId": f.master.directory}, 200)
	refresh(browser, "agent", "200")
	count(1, `SELECT count(*) FROM ap_agent_t WHERE app_id=$1 AND host_name=$2 AND master_id=$3 AND router_id=$4
 AND description='operator note' AND version='installed-v1' AND state=0`, app, f.agent.id, strconv.Itoa(f.master.directory), strconv.Itoa(f.root.directory))
	f.exec("UPDATE nodes SET last_seen=clock_timestamp()-interval '3 minutes' WHERE id=$1", f.agent.id)
	refresh(foundation, "agent", "200")
	count(1, `SELECT count(*) FROM ap_agent_t WHERE app_id=$1 AND host_name=$2 AND state=1 AND version='installed-v1'`, app, f.agent.id)
	view = request("DELETE", nil, 200)
	if view.Status != "unbound" || view.MasterID != nil || view.DirectoryMasterID != "" || view.DirectoryRouterID != "" {
		t.Fatalf("released topology is still applied: %+v", view)
	}
	f.exec("UPDATE nodes SET last_seen=clock_timestamp() WHERE id=$1", f.agent.id)
	refresh(foundation, "agent", "200")
	count(1, `SELECT count(*) FROM ap_agent_t WHERE app_id=$1 AND host_name=$2 AND state=0 AND master_id IS NULL AND router_id IS NULL
 AND description='operator note'`, app, f.agent.id)
	count(1, "SELECT count(*) FROM liveops_agent_cmdb_report")
	t.Logf("Go CMDB persisted %s / %s in main's app with OS linux, CPU 4 and the original actor; transaction failure and restarted worker produced one durable receipt", f.agent.id, f.agent.addr)
}

func TestManagedRefreshCoexistsWithRuntimePostgres(t *testing.T) {
	const app = "mixed-role-app"
	var unavailable atomic.Bool
	var calls atomic.Int32
	runtime := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != "{}" || r.Method != http.MethodPost || r.URL.Path != "/heartbeat" ||
			r.Header.Get("appid") != app || r.Header.Get("X-Auth-Token") != "fixture-runtime-token" {
			t.Error("request escaped the original fixed Runtime read contract")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if unavailable.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		switch r.Header.Get("appKey") {
		case "router-fixture":
			_, _ = io.WriteString(w, `{"data":{
 "site-router":{"hostName":"site-router","ip":"192.0.2.90","version":"site-v1","routerChain":["192.0.2.90:4500"]},
 "stopped-router":{"hostName":"stopped-router","ip":"192.0.2.82","version":"stale","routerChain":["192.0.2.90:4500","192.0.2.82:4500"]}}}`)
		case "agent-fixture":
			_, _ = io.WriteString(w, `{"data":{
 "site-agent":{"hostName":"site-agent","ip":"192.0.2.91","version":"site-v1","routerChain":["192.0.2.83:4500"],"agentFilePort":6200},
 "pending-agent":{"hostName":"pending-agent","ip":"192.0.2.84","version":"stale","routerChain":["192.0.2.83:4500"]}}}`)
		default:
			t.Error("request used an unregistered Runtime operation")
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer runtime.Close()
	certs := x509.NewCertPool()
	certs.AddCert(runtime.Certificate())
	prev := http.DefaultTransport
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: certs}}
	http.DefaultTransport = transport
	t.Cleanup(func() {
		http.DefaultTransport = prev
		transport.CloseIdleConnections()
	})
	provider, err := legacyagent.NewHeartbeatProvider(legacyagent.HeartbeatProviderConfig{
		Project: "main", AppID: app, URL: runtime.URL + "/heartbeat", Token: "fixture-runtime-token", AgentKey: "agent-fixture", RouterKey: "router-fixture",
	})
	if err != nil {
		t.Fatal(err)
	}
	s, h := projectionServer(t, Options{LegacyAppID: app, HeartbeatProviders: map[string]*legacyagent.HeartbeatProvider{"main": provider}})
	f := &lifecycleDBFixture{t: t, server: s, handler: h, cookie: loginProjectionUser(t, h, "admin")}
	actor, err := s.sessionActor(f.browser())
	if err != nil {
		t.Fatal(err)
	}
	f.actor = actor.ID
	f.root = f.seed("router", "root-router", "192.0.2.81", 11, lifecycleFixtureNode{}, lifecycleFixtureNode{})
	f.leaf = f.seed("router", "stopped-router", "192.0.2.82", 12, f.root, lifecycleFixtureNode{})
	f.master = f.seed("master", "master-node", "192.0.2.83", 21, f.root, lifecycleFixtureNode{})
	f.agent = f.seed("agent", "pending-agent", "192.0.2.84", 31, f.root, f.master)
	job := f.queue(f.agent, "stop", "keep-agent-pending")
	f.exec("UPDATE relay_node_role_active SET stopped_at=clock_timestamp() WHERE role='router' AND directory_id=$1", f.leaf.directory)
	f.exec("UPDATE ap_router_t SET state=1 WHERE id=$1", f.leaf.directory)
	f.exec("UPDATE ap_router_t SET version='stale-directory' WHERE id=$1", f.root.directory)
	f.exec("UPDATE ap_agent_t SET version='pending-directory' WHERE id=$1", f.agent.directory)
	refresh := func(role, want string) {
		t.Helper()
		var out portalInput
		identityRequest(t, h, "POST", "/liveops/foundation/api/"+role+"/refresh", portalInput{}, f.cookie, 200, &out)
		if out["code"] != want {
			t.Fatalf("mixed %s refresh got %+v, want %s", role, out, want)
		}
	}
	refresh("router", "200")
	refresh("agent", "200")
	f.directory(f.root, 0)
	f.directory(f.leaf, 1)
	var state int
	var version string
	if err := s.DB.QueryRow("SELECT state,version FROM ap_agent_t WHERE app_id=$1 AND id=$2", app, f.agent.directory).Scan(&state, &version); err != nil || state != 0 || version != "pending-directory" {
		t.Fatalf("refresh changed the pending local Agent: %d %s (%v)", state, version, err)
	}
	ctx := t.Context()
	if worked, err := s.deliverAgentCMDBReport(ctx); !worked || err != nil {
		t.Fatalf("legacy Runtime discovery did not reach local CMDB: %t %v", worked, err)
	}
	var siteCount int
	if err := s.DB.QueryRow(`SELECT count(*) FROM ap_agent_t a JOIN legacy_cmdb_documents d ON d.kind='cmdb_host_t'
 AND d.payload->>'appid'=a.app_id AND d.payload->>'host_name'=a.host_name AND d.payload->>'host_innerip'=a.host_ip
 WHERE a.app_id=$1 AND a.host_name='site-agent' AND a.state=0 AND a.version='site-v1' AND a.tcp_port=6200`, app).Scan(&siteCount); err != nil || siteCount != 1 {
		t.Fatalf("site Agent directory and asset failed to coexist with managed rows: %d (%v)", siteCount, err)
	}
	unavailable.Store(true)
	f.exec("UPDATE relay_node_agent_installs SET status='expired' WHERE id=$1", job)
	f.exec("UPDATE nodes SET last_seen=clock_timestamp()-interval '3 minutes' WHERE id=$1", f.agent.id)
	refresh("agent", "201")
	if err := s.DB.QueryRow("SELECT state FROM ap_agent_t WHERE app_id=$1 AND id=$2", app, f.agent.directory).Scan(&state); err != nil || state != 1 {
		t.Fatalf("failed site read prevented native offline update: %d (%v)", state, err)
	}
	if err := s.DB.QueryRow("SELECT state FROM ap_agent_t WHERE app_id=$1 AND host_name='site-agent'", app).Scan(&state); err != nil || state != 0 {
		t.Fatalf("unconfirmed site snapshot changed its prior directory: %d (%v)", state, err)
	}
	if calls.Load() != 3 {
		t.Fatalf("unexpected number of fixed Runtime requests %d", calls.Load())
	}
	t.Log("fixed HTTPS returned a new site Agent and Router while the stopped Router and pending Agent kept their managed values")
}
