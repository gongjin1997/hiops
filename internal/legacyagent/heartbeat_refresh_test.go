package legacyagent

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHeartbeatDiscoveryRefreshPostgres(t *testing.T) {
	db := heartbeatTestDB(t)
	if _, err := db.Exec(`INSERT INTO ap_router_t(id,app_id,host_name,host_ip,parent_id,state,version) VALUES
 (51,'scoped','router-absent','192.0.2.51',-1,0,'preserve'),(52,'scoped','router-manual','192.0.2.52',-1,7,'manual'),
 (53,'other','foreign-parent','192.0.2.53',-1,0,'foreign'),(54,'scoped','router-orphan','192.0.2.54',-1,1,'preserve');
 INSERT INTO ap_agent_t(id,app_id,host_name,host_ip,state,version,master_id,router_id) VALUES
 (51,'scoped','agent-existing','192.0.2.11',1,'old','12','13'),(52,'scoped','agent-absent','192.0.2.13',0,'preserve','4','5'),
 (53,'scoped','agent-orphan','192.0.2.14',1,'preserve','6','7'),(54,'other','agent-foreign','192.0.2.16',0,'foreign','8','9');`); err != nil {
		t.Fatal(err)
	}
	var modes atomic.Int32
	var agentCalls, routerCalls, loginCalls atomic.Int32
	manager := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, err := io.ReadAll(r.Body)
		if err != nil || r.Method != http.MethodPost || r.URL.Path != "/manager" || r.URL.RawQuery != "" ||
			r.Header.Get("userid") != "local-actor" || r.Header.Get("appid") != "scoped" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("management request did not preserve the expected method, path or trusted application and actor")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch r.Header.Get("appKey") {
		case "login-key":
			loginCalls.Add(1)
			var in map[string]string
			if json.Unmarshal(data, &in) != nil || in["auth"] != "isolated-login-auth" || in["eauth"] != "privetkey" || r.Header.Get("X-Auth-Token") != "" {
				t.Error("login did not use the original call shape")
			}
			_, _ = w.Write([]byte(`{"return":[{"token":"isolated-fresh-token","expire":"unused"}]}`))
			return
		case "router-key":
			routerCalls.Add(1)
		case "agent-key":
			agentCalls.Add(1)
		default:
			t.Error("request selected an unconfigured operation")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if string(data) != "{}" {
			t.Error("discovery unexpectedly forwarded a public request body")
		}
		if r.Header.Get("X-Auth-Token") == "isolated-expired-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Header.Get("X-Auth-Token") != "isolated-fresh-token" {
			t.Error("management request did not use the registered token")
		}
		switch modes.Load() {
		case 1:
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`isolation-provider-private-error`))
		case 2:
			_, _ = w.Write([]byte(`{"data":null}`))
		case 3:
			_, _ = w.Write([]byte(`{"data":{}}`))
		case 4:
			_, _ = w.Write([]byte(`{"code":201,"data":{},"msg":"isolation-provider-private-error"}`))
		case 5:
			_, _ = w.Write([]byte(`{"data":{"agent-added":{"hostName":"agent-added"},"agent-added":{"hostName":"agent-added"}}}`))
		default:
			if r.Header.Get("appKey") == "router-key" {
				_, _ = w.Write([]byte(`{"data":{
 "router-child":{"hostName":"router-child","ip":"192.0.2.2","version":"r2","routerChain":["192.0.2.1:4500","192.0.2.2:4501"]},
 "router-root":{"hostName":"router-root","ip":"192.0.2.1","version":"r1","routerChain":["192.0.2.1:4500"]},
 "router-orphan":{"hostName":"router-orphan","ip":"192.0.2.54","version":"should-stay-out","routerChain":["192.0.2.53:4500","192.0.2.54:4505"]}}}`))
				return
			}
			_, _ = w.Write([]byte(`{"code":"200","data":{
 "agent-existing":{"hostName":"agent-existing","ip":"192.0.2.11","version":"a2","routerChain":["192.0.2.1:4500","192.0.2.2:4501"]},
 "agent-added":{"hostName":"agent-added","ip":"192.0.2.15","version":"a3","agentFilePort":"6200","routerChain":["192.0.2.2:4501"]},
 "agent-orphan":{"hostName":"agent-orphan","ip":"192.0.2.14","version":"should-stay-out","routerChain":[]},
 "agent-foreign":{"hostName":"agent-foreign","ip":"192.0.2.16","version":"should-stay-out","routerChain":["192.0.2.2:4501"]}}}`))
		}
	}))
	defer manager.Close()
	providers, err := DecodeHeartbeatProviders(fmt.Sprintf(`{"managed":{"appId":"scoped","url":%q,"agentKey":"agent-key","routerKey":"router-key","token":"isolated-expired-token","loginKey":"login-key","loginAuth":"isolated-login-auth"}}`, manager.URL+"/manager"))
	if err != nil {
		t.Fatal(err)
	}
	provider := providers["managed"]
	provider.client.Transport = manager.Client().Transport
	handler := heartbeatTestRegister(t, db, "managed", "scoped", provider)
	wrongScope := heartbeatTestRegister(t, db, "other-project", "scoped", provider)
	heartbeatTestPost(t, wrongScope, "/liveops/foundation/api/router/refresh", "201")
	if routerCalls.Load() != 0 {
		t.Fatal("provider accepted the wrong environment")
	}
	heartbeatTestPost(t, handler, "/liveops/foundation/api/router/refresh", "201")
	heartbeatTestPost(t, handler, "/liveops/agent-platform/api/router/refresh", "201")
	var root, child int
	if err := db.QueryRow(`SELECT root.id,child.id FROM ap_router_t child JOIN ap_router_t root ON root.id=child.parent_id
 WHERE child.app_id='scoped' AND root.app_id='scoped' AND child.host_name='router-child' AND root.host_name='router-root'
 AND child.tcp_port=4501 AND child.version='r2' AND root.parent_id=-1 AND root.tcp_port=4500`).Scan(&root, &child); err != nil {
		t.Fatal("router discovery did not insert parent first and avoid duplicates", err)
	}
	assertHeartbeatCount(t, db, 6, `SELECT count(*) FROM ap_router_t`)
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_router_t WHERE app_id='scoped' AND host_name='router-absent' AND state=1 AND version='preserve'`)
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_router_t WHERE app_id='scoped' AND host_name='router-orphan' AND state=1 AND parent_id=-1 AND version='preserve'`)
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_router_t WHERE app_id='scoped' AND host_name='router-manual' AND state=7`)
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_router_t WHERE app_id='other' AND host_name='foreign-parent' AND state=0 AND version='foreign'`)
	if _, err := db.Exec(`INSERT INTO ap_master_t(id,app_id,router_id,host_ip) VALUES(88,'scoped',$1,'192.0.2.2'),(89,'other',53,'192.0.2.2')`, child); err != nil {
		t.Fatal(err)
	}
	heartbeatTestPost(t, handler, "/liveops/foundation/api/agent/refresh", "201")
	heartbeatTestPost(t, handler, "/liveops/agent-platform/api/agent/refresh", "201")
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_agent_t WHERE app_id='scoped' AND id=51 AND state=0 AND version='a2' AND master_id='88' AND router_id=$1`, fmt.Sprint(child))
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_agent_t WHERE app_id='scoped' AND host_name='agent-added' AND state=0 AND version='a3' AND tcp_port=6200 AND master_id='88' AND router_id=$1`, fmt.Sprint(child))
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_agent_t WHERE app_id='scoped' AND id=52 AND state=1 AND version='preserve' AND master_id='4' AND router_id='5'`)
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_agent_t WHERE app_id='scoped' AND id=53 AND state=1 AND version='preserve' AND master_id='6' AND router_id='7'`)
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_agent_t WHERE id=54 AND state=0 AND version='foreign'`)
	for _, mode := range []int32{1, 2, 4, 5} {
		modes.Store(mode)
		heartbeatTestPost(t, handler, "/liveops/foundation/api/agent/refresh", "201")
		assertHeartbeatCount(t, db, 2, `SELECT count(*) FROM ap_agent_t WHERE app_id='scoped' AND state=0`)
	}
	modes.Store(3)
	heartbeatTestPost(t, handler, "/liveops/foundation/api/agent/refresh", "200")
	assertHeartbeatCount(t, db, 4, `SELECT count(*) FROM ap_agent_t WHERE app_id='scoped' AND state=1`)
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_agent_t WHERE app_id='other' AND state=0`)
	assertHeartbeatCount(t, db, 4, `SELECT count(*) FROM ap_operate_log_t WHERE operate_result='partial'`)
	assertHeartbeatCount(t, db, 2, `SELECT count(*) FROM ap_operate_log_t WHERE operate_result='rejected'`)
	assertHeartbeatCount(t, db, 2, `SELECT count(*) FROM ap_operate_log_t WHERE operate_result='unknown'`)
	assertHeartbeatCount(t, db, 0, `SELECT count(*) FROM ap_operate_log_t WHERE operate_log<>'heartbeat-discovery'`)
	if routerCalls.Load() != 3 || agentCalls.Load() != 7 || loginCalls.Load() != 1 {
		t.Fatal("incorrect management call sequence", routerCalls.Load(), agentCalls.Load(), loginCalls.Load())
	}
}

func TestHeartbeatDiscoveryRejectsRedirect(t *testing.T) {
	var redirected atomic.Bool
	second := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirected.Store(true)
		w.WriteHeader(http.StatusOK)
	}))
	defer second.Close()
	first := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, second.URL, http.StatusTemporaryRedirect)
	}))
	defer first.Close()
	p, err := NewHeartbeatProvider(HeartbeatProviderConfig{Project: "test", AppID: "bound", URL: first.URL, AgentKey: "agent-key", Token: "isolated-token"})
	if err != nil {
		t.Fatal(err)
	}
	p.client.Transport = first.Client().Transport
	if _, err := p.readSnapshot(t.Context(), "agent", "local-actor"); err != errHeartbeatRejected || redirected.Load() {
		t.Fatal("heartbeat provider followed a redirect")
	}
}

func TestHeartbeatDiscoverySerializesConcurrentRefreshPostgres(t *testing.T) {
	db := heartbeatTestDB(t)
	db.SetMaxOpenConns(1)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	manager := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := calls.Add(1)
		if call == 1 {
			close(entered)
			select {
			case <-release:
			case <-r.Context().Done():
				return
			}
		}
		_, _ = fmt.Fprintf(w, `{"data":{"one":{"hostName":"one","ip":"192.0.2.1","version":"%d","routerChain":["192.0.2.1:6000"]}}}`, call)
	}))
	defer manager.Close()
	defer close(release)
	p, err := NewHeartbeatProvider(HeartbeatProviderConfig{Project: "test", AppID: "bound", URL: manager.URL, RouterKey: "router-key", Token: "isolated-token"})
	if err != nil {
		t.Fatal(err)
	}
	p.client.Transport = manager.Client().Transport
	handler := heartbeatTestRegister(t, db, "test", "bound", p)
	secondProvider, err := NewHeartbeatProvider(p.config)
	if err != nil {
		t.Fatal(err)
	}
	secondProvider.client.Transport = manager.Client().Transport
	secondHandler := heartbeatTestRegister(t, db, "test", "bound", secondProvider)
	const path = "/liveops/foundation/api/router/refresh"
	first := httptest.NewRecorder()
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		handler.ServeHTTP(first, httptest.NewRequest(http.MethodPost, path, nil))
	}()
	select {
	case <-entered:
	case <-firstDone:
		t.Fatal("no discovery request reached the registered provider")
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for discovery")
	}
	readCtx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	var id int
	if err := db.QueryRowContext(readCtx, `SELECT id FROM ap_operate_log_t WHERE operate_result='dispatched'`).Scan(&id); err != nil {
		t.Fatal("TLS request monopolized the only database connection", err)
	}
	heartbeatTestPost(t, secondHandler, path, "201")
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_operate_log_t WHERE operate_result='dispatched'`)
	assertHeartbeatCount(t, db, 0, `SELECT count(*) FROM ap_router_t`)
	if calls.Load() != 1 {
		t.Fatal("second process sent a request while the first receipt was active")
	}
	for route, body := range map[string]string{
		"/operateLog/save":   `{"targetType":"router","operateType":"refresh","operateResult":"dispatched","operateLog":"heartbeat-discovery"}`,
		"/operateLog/update": fmt.Sprintf(`{"operateLogId":%d,"operateResult":"completed"}`, id),
		"/operateLog/delete": fmt.Sprintf(`{"operateLogId":%d}`, id),
	} {
		assertHeartbeatPost(t, handler, "/liveops/foundation/api"+route, body, "201")
	}
	if _, err := db.Exec("UPDATE ap_operate_log_t SET created_date=clock_timestamp()-interval '100 seconds' WHERE id=$1", id); err != nil {
		t.Fatal(err)
	}
	heartbeatTestPost(t, secondHandler, path, "200")
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_operate_log_t WHERE id=$1 AND operate_result='unknown'`, id)
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_router_t WHERE host_name='one' AND version='2'`)
	release <- struct{}{}
	<-firstDone
	if !strings.Contains(first.Body.String(), `"code":"201"`) || calls.Load() != 2 {
		t.Fatal("expired refresh did not get a late-result rejection")
	}
	assertHeartbeatCount(t, db, 1, `SELECT count(*) FROM ap_router_t WHERE host_name='one' AND version='2'`)
}

func heartbeatTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("LIVEOPS_TEST_DATABASE_URL is unset")
	}
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("invalid database fixture configuration")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	schema := fmt.Sprintf("agent_heartbeat_discovery_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec("DROP SCHEMA " + schema + " CASCADE") })
	query := u.Query()
	query.Set("search_path", schema)
	u.RawQuery = query.Encode()
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(Schema + DirectorySchema); err != nil {
		t.Fatal(err)
	}
	return db
}

func heartbeatTestRegister(t *testing.T, db *sql.DB, project, scope string, provider *HeartbeatProvider) http.Handler {
	t.Helper()
	t.Setenv("LIVEOPS_AGENT_LIFECYCLE_URL", "")
	t.Setenv("LIVEOPS_AGENT_LIFECYCLE_TOKEN", "")
	mux := http.NewServeMux()
	RegisterWithHeartbeatProvider(mux, db, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.SetPathValue("project", project)
			r.Header.Set("ops-appid", scope)
			r.Header.Set("userid", "local-actor")
			next.ServeHTTP(w, r)
		})
	}, nil, nil, provider)
	return mux
}

func heartbeatTestPost(t *testing.T, handler http.Handler, path, code string) {
	t.Helper()
	assertHeartbeatPost(t, handler, path, `{"pageNum":9,"pageSize":1,"appId":"other","url":"https://example.invalid","operationKey":"wrong"}`, code)
}

func assertHeartbeatPost(t *testing.T, handler http.Handler, path, body, code string) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("ops-appid", "other")
	r.Header.Set("userid", "forged-actor")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	var result struct{ Code, Message string }
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.Code != code || strings.Contains(result.Message, "isolation-provider-private-error") {
		t.Fatalf("unexpected refresh response for %s: code=%s, message=%q", path, result.Code, result.Message)
	}
}

func assertHeartbeatCount(t *testing.T, db *sql.DB, want int, query string, args ...any) {
	t.Helper()
	var got int
	if err := db.QueryRow(query, args...).Scan(&got); err != nil || got != want {
		t.Fatalf("unexpected row count %d, want %d (%v)", got, want, err)
	}
}
