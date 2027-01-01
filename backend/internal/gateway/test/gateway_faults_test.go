package gateway_test

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode"

	"hiops/internal/gateway"
	"hiops/internal/httpx"
	"hiops/internal/iam/perm"
	"hiops/internal/testkit"
	"hiops/internal/testkit/assettest"
)

// Use only process-local handlers and a fake RoundTripper. These tests do
// not require the platform's outbound policy to allow a loopback upstream.
type gatewayFixture struct {
	db       *sql.DB
	mux      *http.ServeMux
	attempts int
	timeout  time.Duration
}

const gatewayPrivateFault = "pq: SELECT private_marker FROM /private/fixture.sql"

func (f *gatewayFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	f.attempts++
	if end, ok := r.Context().Deadline(); ok {
		f.timeout = time.Until(end)
	}
	return nil, errors.New(gatewayPrivateFault)
}

func newGatewayFixture(t *testing.T) *gatewayFixture {
	t.Helper()
	f := &gatewayFixture{db: testkit.Environment(t), mux: http.NewServeMux()}
	testkit.AddAdmin(t, f.db, "admin")
	svc := gateway.NativeService{
		DB: f.db, Client: &http.Client{Transport: f},
		ProjectAuth: func(http.ResponseWriter, *http.Request, perm.Level) (httpx.Actor, bool) {
			return httpx.Actor{ID: "admin", IsAdmin: true}, true
		},
	}
	svc.RegisterNativeRoutes(f.mux)
	return f
}

func (f *gatewayFixture) send(method, path, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.mux.ServeHTTP(w, r)
	return w
}

func TestGatewayUpstreamDefaultsPG16(t *testing.T) {
	h := newGatewayFixture(t)
	const root = "/api/v1/environments/main/gateway/"
	exec := func(query string) {
		t.Helper()
		if _, err := h.db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO env_integrations(scope,kind,config) VALUES
('platform','upstream_defaults','{"items":[
 {"alias":"orders","name":"订单总台","baseUrl":"https://orders.invalid","enabled":true,"timeoutMs":5000},
 {"alias":"hidden","name":"目录","baseUrl":"https://catalog.invalid","enabled":true,"timeoutMs":1500}]}'),
('main','upstream_defaults','{"items":[
 {"alias":"orders","name":"分店订单","baseUrl":"https://shop.invalid","enabled":true,"timeoutMs":3000,"healthCheckPath":"/ready","description":"环境集成"},
 {"alias":"hidden","enabled":false}]}')`)
	list := func() gateway.Upstream {
		t.Helper()
		w := h.send("GET", root+"upstreams", "")
		var page gateway.GatewayUpstreamList
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil || page.Total != 1 || len(page.Items) != 1 {
			t.Fatalf("expected one visible upstream, status=%d rows=%d", w.Code, len(page.Items))
		}
		return page.Items[0]
	}

	inherited := list()
	if inherited.Source != "integration" || inherited.Name != "分店订单" || inherited.BaseURL != "https://shop.invalid" || inherited.TimeoutMs != 3000 || inherited.Description != "环境集成" || inherited.HealthCheckPath != "/ready" || !inherited.Enabled || inherited.ID == "" {
		t.Fatalf("wrong inherited configuration: %+v", inherited)
	}
	exec(`INSERT INTO gateway_upstreams(environment_id,id,alias,name,base_url,enabled)
 VALUES('main','local','orders','门店订单','https://local.invalid',false)`)
	if got := list(); got.Source != "environment" || got.Enabled || got.ID != "local" {
		t.Fatalf("environment override: %+v", got)
	}
	exec(`INSERT INTO gateway_rules(id,environment_id,rule_kind,name,upstream_alias,method,fixed_path)
 VALUES('orders','main','api','查询订单','orders','GET','/orders')`)
	if w := h.send("GET", root+"invoke/orders", ""); w.Code != 503 || h.attempts != 0 {
		t.Fatalf("disabled override status=%d calls=%d", w.Code, h.attempts)
	}
}

func TestGatewaySafeErrorsPostgres(t *testing.T) {
	h := newGatewayFixture(t)
	const root = "/api/v1/environments/main/gateway/"
	check := func(method, path, body string, want int) {
		t.Helper()
		w := h.send(method, root+path, body)
		var env struct {
			Error struct {
				Message string
				Details struct{ RequestID string }
			}
		}
		if want == 201 && w.Code == want {
			return
		}
		if w.Code != want || json.Unmarshal(w.Body.Bytes(), &env) != nil || !strings.ContainsFunc(env.Error.Message, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
			t.Errorf("%s status %d want %d or missing message", path, w.Code, want)
		}
		for _, x := range []string{"private_marker", "pq:", "SELECT", "/private/", "fixture.sql"} {
			if strings.Contains(w.Body.String(), x) {
				t.Errorf("%d leaked fault detail", want)
			}
		}
		if want == 500 && (env.Error.Details.RequestID == "" || env.Error.Details.RequestID != w.Header().Get(httpx.RequestIDHeader)) {
			t.Error("missing internal error request ID")
		}
		if want == 422 {
			assettest.RequireFields(t, w.Code, w.Body.Bytes(), nil, "body")
		}
	}
	exec := func(query string) {
		t.Helper()
		if _, err := h.db.Exec(query); err != nil {
			t.Fatal(err)
		}
	}
	const router = `{"name":"router","urlType":"https","domainName":"example.invalid","isDefault":false}`
	check("POST", "routers", router, 201)
	check("POST", "routers", router, 409)
	exec(`ALTER TABLE gateway_rules RENAME TO private_marker`)
	check("POST", "routers", `{"name":"second","urlType":"https","domainName":"example.invalid","isDefault":false}`, 500)
	check("GET", "rules/not-present/monitor", "", 500)
	exec(`ALTER TABLE private_marker RENAME TO gateway_rules`)
	exec(`INSERT INTO env_integrations(scope,kind,config) VALUES('platform','upstream_defaults','{"items":[{"alias":"demo68","name":"测试","baseUrl":"https://fixture.invalid","timeoutMs":5000,"enabled":true}]}')`)
	exec(`INSERT INTO gateway_rules(id,environment_id,rule_kind,name,upstream_alias,method,fixed_path,is_limit,per_minute)
 VALUES('fault','main','api','故障样例','demo68','GET','/sample',true,10)`)
	func() {
		defer testkit.SkipWrite(t, h.db, "INSERT", "gateway_calls")()
		check("GET", "invoke/fault", "", 500)
	}()
	var counters int
	if err := h.db.QueryRow("SELECT count(*) FROM gateway_rate_counters WHERE rule_id='fault'").Scan(&counters); err != nil || counters != 0 || h.attempts != 0 {
		t.Fatalf("missing call record: counters=%d attempts=%d err=%v", counters, h.attempts, err)
	}
	check("GET", "invoke/fault", "", 502)
	if h.timeout <= 0 || h.timeout > 5*time.Second {
		t.Fatalf("upstream timeout %v", h.timeout)
	}
	if h.attempts != 1 {
		t.Fatal("expected only synthetic transport")
	}
}

func TestSharedGatewayCallsPostgres(t *testing.T) {
	h := newGatewayFixture(t)
	testkit.AddEnvironment(t, h.db, "other")
	// Use the same rule and caller in both environments. On insert, also leave
	// an unfinished call with the same ID in the sibling environment.
	if _, err := h.db.Exec(`INSERT INTO env_integrations(scope,kind,config)
 VALUES('platform','upstream_defaults','{"items":[{"alias":"test","name":"test","baseUrl":"https://fixture.invalid","timeoutMs":5000,"enabled":true}]}');
 INSERT INTO gateway_rules(id,environment_id,rule_kind,name,upstream_alias,method,fixed_path,is_limit,per_minute,per_day)
 SELECT 'shared',id,'api','shared','test','GET','/sample',true,10,1 FROM env_environments;
 CREATE FUNCTION twin_gateway_call() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN
  INSERT INTO gateway_calls(environment_id,id) VALUES(CASE NEW.environment_id WHEN 'main' THEN 'other' ELSE 'main' END,NEW.id);
  RETURN NEW;
 END $$;
 CREATE TRIGGER twin AFTER INSERT ON gateway_calls FOR EACH ROW WHEN (NEW.rule_id='shared') EXECUTE FUNCTION twin_gateway_call()`); err != nil {
		t.Fatal(err)
	}
	for _, env := range []string{"main", "other"} {
		rec := h.send("GET", "/api/v1/environments/"+env+"/gateway/invoke/shared", "")
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("%s invocation: HTTP %d", env, rec.Code)
		}
		var own, foreign bool
		if err := h.db.QueryRow(`SELECT a.status=502 AND a.ended_at IS NOT NULL,b.status IS NULL AND b.ended_at IS NULL
 FROM gateway_calls a JOIN gateway_calls b ON a.id=b.id AND a.environment_id<>b.environment_id
 WHERE a.environment_id=$1 AND a.id=$2`, env, rec.Header().Get("X-Relay-Call")).Scan(&own, &foreign); err != nil || !own || !foreign {
			t.Fatalf("%s crossed call records: %v", env, err)
		}
	}
	var both bool
	if err := h.db.QueryRow(`SELECT count(*)=2 AND bool_and(day_hits=1 AND minute_hits=1)
 FROM gateway_rate_counters WHERE rule_id='shared' AND caller_key='admin'`).Scan(&both); err != nil || !both || h.attempts != 2 {
		t.Fatalf("quota not independent: %v", err)
	}
}
