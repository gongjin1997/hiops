package gateway_test

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/environment"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestGatewayRuleMonitorPostgres(t *testing.T) {
	dsn := os.Getenv(testkit.DatabaseEnv)
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	db := testkit.FreshDB(t, dsn)
	srv, err := app.New(t.Context(), db, app.Options{EnvironmentDSN: dsn, AdminPassword: rand.Text() + "-Aa2"})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	h := srv.Handler(nil)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO env_environments(id,name) VALUES('other','其他环境');
 INSERT INTO iam_users(id,username,name,password_hash,is_admin,account_status,must_change_password)
 VALUES ('monitor-reader','monitor-reader','查询人员','unused',false,'active',false)`)
	session := rand.Text()
	exec(`INSERT INTO iam_sessions(token_hash,user_id,expires_at) VALUES($1,'monitor-reader',now()+interval '1 hour')`, store.TokenDigest(session))
	grant := func(env, role string) {
		t.Helper()
		tx, err := db.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err = iam.SyncLegacyMembershipBindingTx(t.Context(), tx, env, "monitor-reader", role, "test"); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	for _, env := range []string{"main", "other"} {
		grant(env, "viewer")
		data, err := srv.OpenEnvironmentDB(t.Context(), env)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = data.Exec(`INSERT INTO gateway_rules(id,rule_kind,name) VALUES('orders','api','订单'),('router','router','路由'),('empty','api','空记录')`); err != nil {
			t.Fatal(err)
		}
	}
	main, err := srv.OpenEnvironmentDB(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	// Intentionally inconsistent monitor_day, a month boundary in Shanghai,
	// and a response delivered by the proxy whose HTTP status is still an error.
	if _, err = main.Exec(`INSERT INTO gateway_calls(id,rule_id,created_at,has_monitor,monitor_day,status,outcome,elapsed_ms)
 SELECT 'old-'||i,'orders','2024-12-01 00:00Z',true,'20990101',200,'success',50 FROM generate_series(1,10001)i;
 INSERT INTO gateway_calls(id,rule_id,created_at,has_monitor,monitor_day,status,outcome,elapsed_ms) VALUES
 ('a','orders','2025-01-31 15:59:59.999999Z',true,'20010101',200,'success',0),
 ('b','orders','2025-01-31 16:00:00Z',true,'20010101',503,'success',20),
 ('c','orders','2025-01-31 16:00:01Z',true,'20010101',429,'fail',NULL),
 ('d','orders','2025-01-31 16:00:02Z',false,NULL,NULL,'',NULL),
 ('e','orders','2025-01-31 16:00:03Z',true,'20010101',NULL,'denied',10),
 ('f','orders','2025-01-31 16:00:03.000001Z',true,'20010101',302,'success',200),
 ('other-rule','router','2025-01-31 16:00:02Z',true,'20010101',200,'success',1000)`); err != nil {
		t.Fatal(err)
	}
	zone := func(z string) {
		exec(`INSERT INTO system_settings(key,category,value,updated_by,updated_at)
 VALUES($1,'site',to_jsonb($2::text),'initial-admin',now()) ON CONFLICT(key) DO UPDATE SET value=EXCLUDED.value`, environment.SettingSiteTimezone, z)
	}
	zone("Asia/Shanghai")
	get := func(path string, status int, v any) {
		t.Helper()
		r := httptest.NewRequest("GET", "/api/v1/environments/"+path, nil)
		r.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: session})
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status || !json.Valid(w.Body.Bytes()) {
			t.Fatalf("GET %s status %d want %d", path, w.Code, status)
		}
		if v != nil {
			if err := json.Unmarshal(w.Body.Bytes(), v); err != nil {
				t.Fatal(err)
			}
		}
	}
	type bucket struct {
		Day                                                 string
		CallCount, SuccessCount, FailureCount, ElapsedCount int
		AvgElapsedMs                                        *float64
	}
	type summary struct {
		RuleID, Timezone string
		bucket
		Trend []bucket
	}
	const detail = "main/gateway/rules/orders"
	const path = detail + "/monitor"
	const period = "?from=2025-01-31T15:59:59.999999Z&to=2025-01-31T16:00:03Z"
	var result summary
	get(path+period, 200, &result)
	if result.RuleID != "orders" || result.Timezone != "Asia/Shanghai" || result.CallCount != 5 || result.SuccessCount != 1 || result.FailureCount != 3 || result.ElapsedCount != 3 || result.AvgElapsedMs == nil || *result.AvgElapsedMs != 10 {
		t.Fatalf("aggregate %+v", result)
	}
	if len(result.Trend) != 2 || result.Trend[0].Day != "2025-01-31" || result.Trend[0].CallCount != 1 || result.Trend[0].AvgElapsedMs == nil || *result.Trend[0].AvgElapsedMs != 0 || result.Trend[1].Day != "2025-02-01" || result.Trend[1].CallCount != 4 || result.Trend[1].FailureCount != 3 || result.Trend[1].AvgElapsedMs == nil || *result.Trend[1].AvgElapsedMs != 15 {
		t.Fatalf("daily %+v", result.Trend)
	}
	var all summary
	get(path, 200, &all)
	if all.CallCount != 10007 || all.SuccessCount != 10003 || all.FailureCount != 3 || len(all.Trend) != 3 || all.Trend[0].CallCount != 10001 {
		t.Fatalf("full %+v", all)
	}
	zone("America/New_York")
	var west summary
	get(path+period, 200, &west)
	if west.Timezone != "America/New_York" || len(west.Trend) != 1 || west.Trend[0].Day != "2025-01-31" || west.Trend[0].CallCount != 5 || west.FailureCount != 3 {
		t.Fatalf("western zone %+v", west)
	}
	zone("invalid/test-zone")
	var missing summary
	target := url.QueryEscape("2025-02-01T00:00:01+08:00")
	get(path+"?from="+target+"&to="+target, 200, &missing)
	if missing.Timezone != environment.DefaultSiteTimezone || missing.CallCount != 1 || missing.FailureCount != 1 || missing.ElapsedCount != 0 || missing.AvgElapsedMs != nil {
		t.Fatalf("missing timing %+v", missing)
	}
	for _, u := range []string{"other/gateway/rules/orders/monitor", "main/gateway/rules/empty/monitor", path + "?to=2000-01-01T00:00:00Z"} {
		var none summary
		get(u, 200, &none)
		if none.Trend == nil || len(none.Trend) != 0 || none.CallCount != 0 || none.AvgElapsedMs != nil {
			t.Fatalf("empty %+v", none)
		}
	}
	get("main/gateway/rules/router/monitor", 404, nil)
	get("main/gateway/rules/missing/monitor", 404, nil)
	for _, q := range []string{"?from=invalid", "?to=invalid", "?to=2025-01-31T00:00:00Z&from=2025-02-01T00:00:00Z", period + "&to=2025-02-01T00:00:00Z"} {
		get(path+q, 400, nil)
	}
	zone("Asia/Shanghai")
	// Compare the exact pre-insert order with the cursor walk, including the
	// 10,001 tied timestamps. The added head must only appear on refresh.
	var original []string
	rows, err := main.Query("SELECT id FROM gateway_calls WHERE rule_id='orders' ORDER BY created_at DESC,id DESC")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		original = append(original, id)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	type page struct {
		Items []struct{ ID string }
		Total int
		Next  string
	}
	const list = "main/gateway/calls?ruleId=orders&limit=500"
	var first page
	get(list, 200, &first)
	if len(first.Items) != 500 || first.Next == "" || first.Total != all.CallCount {
		t.Fatal("first page differs from statistics")
	}
	if _, err = main.Exec(`INSERT INTO gateway_calls(id,rule_id,created_at,has_monitor,monitor_day,status,outcome)
 VALUES ('today','orders',now(),true,'20000101',200,'success')`); err != nil {
		t.Fatal(err)
	}
	var seen []string
	for pg := first; ; {
		if len(pg.Items) == 0 || pg.Total != all.CallCount || len(seen)+len(pg.Items) > len(original) {
			t.Fatal("invalid continuation")
		}
		for _, item := range pg.Items {
			seen = append(seen, item.ID)
		}
		if pg.Next == "" {
			break
		}
		var next page
		get(list+"&before="+url.QueryEscape(pg.Next), 200, &next)
		pg = next
	}
	if !slices.Equal(original, seen) {
		t.Fatal("missing, repeated or reordered call")
	}
	var refreshed page
	get(list, 200, &refreshed)
	if refreshed.Total != len(original)+1 || len(refreshed.Items) == 0 || refreshed.Items[0].ID != "today" {
		t.Fatal("head not visible on refresh")
	}
	var d struct {
		Monitor struct {
			HistoryCount, HistorySuccessCount, TodayCount, SuccessCount int
			SevenDayChartPara, OneYearChartPara                         map[string]int
		}
	}
	get(detail, 200, &d)
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	today := time.Now().In(loc)
	m := d.Monitor
	if m.HistoryCount != 10008 || m.HistorySuccessCount != 10004 || m.TodayCount != 1 || m.SuccessCount != 1 || len(m.SevenDayChartPara) != 7 || len(m.OneYearChartPara) != 12 || m.SevenDayChartPara[today.Format("20060102")] != 1 || m.OneYearChartPara[today.Format("200601")+"01"] != 1 {
		t.Fatalf("history %+v", m)
	}
	grant("main", "")
	get(path+period, 404, nil)
	grant("main", "viewer")
	get(path+period, 200, &result)
}

func TestGatewayLegacyMonitorFullHistoryPostgres(t *testing.T) {
	db := runtimeTestDB(t)
	if _, err := db.Exec(`INSERT INTO gateway_calls(id,rule_id,has_monitor,monitor_day,outcome)
 SELECT 'sample-'||i,'orders',true,'20250101',CASE WHEN i%2=0 THEN 'success' ELSE 'fail' END FROM generate_series(1,10002)i`); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	Register(mux, db, nil, Options{Now: func() time.Time { return time.Date(2025, 1, 1, 12, 0, 0, 0, time.UTC) }})
	r := httptest.NewRequest("POST", Prefix+"/queryMonitor", strings.NewReader(`{"apiId":"orders"}`))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	var m struct{ HistoryCount, HistorySuccessCount, TodayCount, SuccessCount int }
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &m) != nil || m.HistoryCount != 10002 || m.HistorySuccessCount != 5001 || m.TodayCount != 10002 || m.SuccessCount != 5001 {
		t.Fatalf("legacy totals %+v", m)
	}
}
