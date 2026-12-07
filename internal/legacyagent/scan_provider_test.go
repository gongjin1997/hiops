package legacyagent

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func scanTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("LIVEOPS_TEST_DATABASE_URL is unset")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	schema := fmt.Sprintf("agent_role_scan_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Exec("DROP SCHEMA " + schema + " CASCADE") })
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	scanTestExec(t, db, Schema+DirectorySchema+RoleRuntimeSchema+`
CREATE TABLE nodes(id text PRIMARY KEY,project_id text NOT NULL,name text NOT NULL,address text NOT NULL,disabled_at timestamptz,last_seen timestamptz);
`)
	return db
}

func scanTestExec(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Exec(query, args...); err != nil {
		t.Fatal(err)
	}
}

func scanTestMux(db *sql.DB, p *HeartbeatProvider) *http.ServeMux {
	mux := http.NewServeMux()
	s := Service{db: db, heartbeats: p}
	s.register(mux, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.SetPathValue("project", "local-env")
			r.Header.Set("ops-appid", r.Header.Get("X-Test-Application"))
			r.Header.Set("userid", "authenticated-user")
			next.ServeHTTP(w, r)
		})
	})
	return mux
}

func scanTestRequest(mux *http.ServeMux, gateway, app, role, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/liveops/"+gateway+"/api/"+role+"/scan", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Test-Application", app)
	req.Header.Set("userid", "signature-spoof")
	out := httptest.NewRecorder()
	mux.ServeHTTP(out, req)
	return out
}

func scanTestResult(t *testing.T, res *httptest.ResponseRecorder, code, message string) {
	t.Helper()
	var out doc
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || res.Code != 200 ||
		out["code"] != code || len(out) != 2 || !strings.Contains(txt(out["message"]), message) {
		t.Fatalf("scan response HTTP %d %s (%v), want %s %q", res.Code, res.Body.String(), err, code, message)
	}
}

func scanTestState(t *testing.T, db *sql.DB, table, scope string, id, want int) {
	t.Helper()
	var state int
	if err := db.QueryRow("SELECT state FROM "+table+" WHERE app_id=$1 AND id=$2", scope, id).Scan(&state); err != nil || state != want {
		t.Fatalf("%s.%d scan state %d (%v), want %d", table, id, state, err, want)
	}
}

func scanTestProvider(t *testing.T, remote *httptest.Server) *HeartbeatProvider {
	t.Helper()
	cfg := HeartbeatProviderConfig{Project: "local-env", AppID: "scoped", URL: remote.URL,
		Token: "site-expired", LoginKey: "login-operation", LoginAuth: "login-auth",
		RoleScan: &RoleScanConfig{AgentKey: "agent-operation", MasterKey: "master-operation", RouterKey: "router-operation"},
	}
	p, err := NewHeartbeatProvider(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p.client = remote.Client()
	// Changing configuration after initialization cannot alter dispatch.
	cfg.RoleScan.AgentKey = "unexpected-operation"
	return p
}

func TestRoleScanRuntimeScopeAndStatusPostgres(t *testing.T) {
	db := scanTestDB(t)
	scanTestExec(t, db, `
INSERT INTO nodes VALUES ('local','local-env','native-agent','192.0.2.1',NULL,now()),
 ('aliased','local-env','other-name','192.0.2.4',NULL,now()),
 ('foreign','foreign-env','site-agent','192.0.2.2',NULL,now());
INSERT INTO ap_agent_t(id,app_id,host_name,host_ip,state,version) VALUES
 (1,'scoped','native-agent','192.0.2.1',7,'1'),
 (2,'scoped','site-agent','192.0.2.2',7,'2'),
 (3,'scoped','missing-agent','192.0.2.3',7,'3'),
 (4,'scoped','ambiguous-agent','192.0.2.4',7,'4'),
 (5,'foreign','alien-agent','192.0.2.5',7,'5');
INSERT INTO ap_master_t(id,app_id,host_name,host_ip,state) VALUES
 (1,'scoped','native-agent','192.0.2.1',7),(2,'scoped','site-master','192.0.2.2',7),
 (3,'scoped','missing-master','192.0.2.3',7),(5,'foreign','alien-master','192.0.2.5',7);
INSERT INTO ap_router_t(id,app_id,host_name,host_ip,state) VALUES
 (1,'scoped','native-agent','192.0.2.1',7),(2,'scoped','site-router','192.0.2.2',7),
 (3,'scoped','failed-router','192.0.2.3',7),(5,'foreign','alien-router','192.0.2.5',7);
`)
	var mu sync.Mutex
	var calls []string
	remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		key := r.Header.Get("appKey")
		if r.Method != http.MethodPost || r.Header.Get("userid") != "authenticated-user" || r.Header.Get("appid") != "scoped" ||
			r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("unexpected scan request headers %v", r.Header)
		}
		var payload doc
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("provider body: %v", err)
		}
		switch key {
		case "login-operation":
			calls = append(calls, "login")
			if len(payload) != 2 || payload["auth"] != "login-auth" || payload["eauth"] != "privetkey" || r.Header.Get("X-Auth-Token") != "" {
				t.Errorf("unexpected login %v", payload)
			}
			fmt.Fprint(w, `{"return":[{"token":"site-renewed"}]}`)
			return
		case "agent-operation":
			calls = append(calls, "agent")
			if len(payload) != 1 || !reflect.DeepEqual(payload["agents"], []any{"missing-agent", "site-agent"}) &&
				!reflect.DeepEqual(payload["agents"], []any{}) {
				t.Errorf("unexpected batch %v", payload)
			}
			if r.Header.Get("X-Auth-Token") == "site-expired" {
				w.WriteHeader(401)
				return
			}
			fmt.Fprint(w, `{"data":{"site-agent":true,"alien-agent":true}}`)
		case "master-operation", "router-operation":
			name := txt(payload["routerName"])
			calls = append(calls, name)
			if len(payload) != 1 {
				t.Errorf("unexpected single-host body %v", payload)
			}
			switch name {
			case "site-master":
				fmt.Fprint(w, `{"data":false}`)
			case "missing-master":
				fmt.Fprint(w, `{"data":null}`)
			case "site-router":
				fmt.Fprint(w, `{"data":true}`)
			case "failed-router":
				w.WriteHeader(503)
			default:
				t.Errorf("unexpected target %q", name)
				w.WriteHeader(400)
			}
		default:
			t.Errorf("unexpected operation %q", key)
		}
		if r.Header.Get("X-Auth-Token") != "site-renewed" {
			t.Errorf("scan did not use renewed credential")
		}
	}))
	defer remote.Close()
	mux := scanTestMux(db, scanTestProvider(t, remote))
	hit := func(gateway, app, role, body, code, message string) {
		t.Helper()
		scanTestResult(t, scanTestRequest(mux, gateway, app, role, body), code, message)
	}
	hit("foundation", "scoped", "agent", `{"agentIds":[1,2,3,4,5,999],"agents":["alien-agent"],"url":"https://invalid.invalid"}`, "201", "已核对 2 个目录项")
	for i, want := range []int{0, 0, 7, 7} {
		scanTestState(t, db, "ap_agent_t", "scoped", i+1, want)
	}
	scanTestState(t, db, "ap_agent_t", "foreign", 5, 7)
	hit("agent-platform", "scoped", "master", `{"masterIds":[2,"5",999],"routerName":"alien-master"}`, "200", "扫描主节点状态完成")
	scanTestState(t, db, "ap_master_t", "scoped", 1, 7)
	scanTestState(t, db, "ap_master_t", "scoped", 2, 1)
	scanTestState(t, db, "ap_master_t", "scoped", 3, 7)
	hit("foundation", "scoped", "master", `{"masterIds":[]}`, "201", "已核对 2 个目录项")
	scanTestState(t, db, "ap_master_t", "scoped", 1, 1)
	scanTestState(t, db, "ap_master_t", "foreign", 5, 7)
	hit("agent-platform", "scoped", "router", `{}`, "200", "扫描路由状态完成")
	scanTestState(t, db, "ap_router_t", "scoped", 1, 1)
	scanTestState(t, db, "ap_router_t", "scoped", 2, 0)
	scanTestState(t, db, "ap_router_t", "scoped", 3, 1)
	hit("foundation", "scoped", "router", `{"routerIds":[5,999]}`, "200", "扫描路由状态完成")
	hit("foundation", "scoped", "agent", `{"agentIds":[5,999]}`, "200", "扫描节点状态完成")
	hit("foundation", "scoped", "agent", `{"agentIds":[{},2]}`, "201", "扫描节点状态失败")
	hit("foundation", "foreign", "router", `{}`, "201", "待核对")
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"agent", "login", "agent", "site-master", "missing-master", "site-master", "failed-router", "site-router", "agent"}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("operation order %v, want %v", calls, want)
	}
}

func TestRoleScanRejectsLateRuntimeObservationPostgres(t *testing.T) {
	db := scanTestDB(t)
	scanTestExec(t, db, `INSERT INTO ap_router_t(id,app_id,host_name,host_ip,state) VALUES
 (1,'scoped','racing-router','192.0.2.12',7),
 (2,'scoped','local-during-scan','192.0.2.13',7),
 (3,'scoped','edited-during-scan','192.0.2.14',7),
 (4,'scoped','maintained-during-scan','192.0.2.15',7)`)
	entered := make(chan string, 4)
	release := make(chan struct{})
	var calls atomic.Int32
	remote := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload doc
		_ = json.NewDecoder(r.Body).Decode(&payload)
		name := txt(payload["routerName"])
		if name != "racing-router" || calls.Add(1) == 1 {
			entered <- name
			<-release
			fmt.Fprint(w, `{"data":true}`)
			return
		}
		fmt.Fprint(w, `{"data":false}`)
	}))
	defer remote.Close()
	defer close(release)
	mux := scanTestMux(db, scanTestProvider(t, remote))
	older := make(chan *httptest.ResponseRecorder, 4)
	for id := range 4 {
		go func() {
			older <- scanTestRequest(mux, "agent-platform", "scoped", "router", fmt.Sprintf(`{"routerIds":[%d]}`, id+1))
		}()
	}
	wantHosts := map[string]bool{"racing-router": true, "local-during-scan": true, "edited-during-scan": true, "maintained-during-scan": true}
	for range 4 {
		select {
		case name := <-entered:
			if !wantHosts[name] {
				t.Fatalf("unexpected host %q", name)
			}
			delete(wantHosts, name)
		case <-time.After(5 * time.Second):
			t.Fatal("scan serialized or never reached Runtime")
		}
	}
	scanTestResult(t, scanTestRequest(mux, "foundation", "scoped", "router", `{"routerIds":[1]}`), "200", "完成")
	scanTestExec(t, db, `INSERT INTO nodes VALUES ('newly-local','local-env','local-during-scan','192.0.2.13',NULL,now());
 UPDATE ap_router_t SET host_name='now-edited' WHERE id=3;
 INSERT INTO ap_operate_log_t(id,app_id,target_type) VALUES (9000,'scoped','router');
 INSERT INTO liveops_role_runtime(log_id,environment_id,app_id,actor,role,directory_id,action,request_id,request_key,binding_sha256,directory_sha256,outcome,due)
 VALUES (9000,'local-env','scoped','operator','router',4,'stop',repeat('a',32),repeat('b',64),repeat('c',64),repeat('d',64),'dispatched',now());`)
	for range 4 {
		release <- struct{}{}
	}
	for range 4 {
		select {
		case res := <-older:
			scanTestResult(t, res, "201", "待核对")
		case <-time.After(5 * time.Second):
			t.Fatal("stale scan did not complete")
		}
	}
	scanTestState(t, db, "ap_router_t", "scoped", 1, 1)
	for _, id := range []int{2, 3, 4} {
		scanTestState(t, db, "ap_router_t", "scoped", id, 7)
	}
}
