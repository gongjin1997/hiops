package gateway_test

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	_ "github.com/lib/pq"
)

func TestRuntimeContract(t *testing.T) {
	db := runtimeTestDB(t)
	now := time.Now()
	var auditExports []int
	mux := http.NewServeMux()
	store := Register(mux, db, nil, Options{Now: func() time.Time { return now }, AuditExport: func(_ *http.Request, n int) { auditExports = append(auditExports, n) }})
	seedRuntime(t, store, now)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	cases := []struct {
		name, method, path, body string
		status                   int
	}{
		{"list-default", "GET", "/list", "", 200},
		{"page-two", "GET", "/list?pageNumber=2&pageSize=1", "", 200},
		{"page-default-coercion", "GET", "/list?pageNumber=-2&pageSize=0", "", 200},
		{"page-window", "GET", "/list?pageNumber=3&pageSize=9999", "", -1},
		{"partial-filter", "GET", "/list?appid=on", "", 200},
		{"case-sensitive", "GET", "/list?appid=ONE", "", 200},
		{"wildcard", "GET", "/list?url=" + url.QueryEscape("/sample/?"), "", 200},
		{"bool-filter-false", "GET", "/list?needAuthorize=false", "", 200},
		{"bool-filter-true", "GET", "/list?needAuthorize=true", "", 200},
		{"bool-filter-invalid", "GET", "/list?isLimit=invalid", "", 0},
		{"download", "GET", "/download", "", 0},
		{"download-bool", "GET", "/download?needAuthorize=false", "", 0},
		{"download-empty", "GET", "/download?appid=no-match", "", 0},
		{"rule-lookup", "POST", "/queryOne", `{"id":"rule-a"}`, 200},
		{"rule-bound", "POST", "/queryOne", `{"id":"rule-b"}`, 200},
		{"rule-absent", "POST", "/queryOne", `{"id":"unknown"}`, -1},
		{"request-list", "POST", "/listData", `{"apiId":"rule-a"}`, 200},
		{"request-list-absent", "POST", "/listData", `{"apiId":"unknown"}`, 200},
		{"request-list-blank", "POST", "/listData", `{"apiId":"  "}`, 400},
		{"request-lookup", "POST", "/queryData", `{"id":"request-1"}`, 200},
		{"request-delete", "POST", "/delData", `{"id":"request-1"}`, 200},
		{"request-removed", "POST", "/queryData", `{"id":"request-1"}`, -1},
		{"delete-missing", "POST", "/delData", `{"id":"not-present"}`, 200},
		{"delete-blank", "POST", "/delData", `{"id":" "}`, 0},
		{"monitor-window", "POST", "/queryMonitor", `{"apiId":"rule-a"}`, 0},
		{"monitor-empty", "POST", "/queryMonitor", `{"apiId":"unknown"}`, 0},
		{"monitor-null-date", "POST", "/queryMonitor", `{"apiId":"broken"}`, 0},
		{"monitor-invalid-date", "POST", "/queryMonitor", `{"apiId":"bad-date"}`, 0},
		{"monitor-blank-id", "POST", "/queryMonitor", `{}`, 400},
		{"malformed-body", "POST", "/queryMonitor", `{`, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, ctype, disposition := fetchRuntime(t, srv.URL, c.method, c.path, c.body)
			if c.status != 0 && got.(map[string]any)["status"] != float64(c.status) {
				t.Fatalf("expected status %d, got %v", c.status, got)
			}
			switch c.name {
			case "bool-filter-false":
				rows := got.(map[string]any)["data"].([]any)
				if len(rows) != 1 || rows[0].(map[string]any)["id"] != "rule-b" {
					t.Fatalf("needAuthorize=false should return only rule-b, got %v", rows)
				}
			case "bool-filter-true":
				rows := got.(map[string]any)["data"].([]any)
				if len(rows) != 0 {
					t.Fatalf("needAuthorize=true should return empty list, got %v", rows)
				}
			case "bool-filter-invalid":
				if got.(map[string]any)["code"] != "201" {
					t.Fatalf("invalid boolean filter should fail validation, got %v", got)
				}
			case "download", "download-bool", "download-empty":
				if ctype != "application/octet-stream" || !exportDisposition.MatchString(disposition) {
					t.Fatalf("invalid download headers %q %q", ctype, disposition)
				}
			case "request-list":
				rows := got.(map[string]any)["data"].([]any)
				if len(rows) != 2 || rows[0].(map[string]any)["dataId"] != "request-2" {
					t.Fatalf("unexpected request list %v", rows)
				}
			case "monitor-window":
				m := got.(map[string]any)
				if m["historyCount"] != float64(7) || m["historySuccessCount"] != float64(3) || m["todayCount"] != float64(2) || m["successCount"] != float64(1) {
					t.Fatalf("unexpected monitoring counters: %v", m)
				}
			case "monitor-invalid-date", "monitor-null-date":
				if got != nil {
					t.Fatalf("expected an empty body, got %v", got)
				}
			}
		})
	}
	if !reflect.DeepEqual(auditExports, []int{2, 1, 0}) {
		t.Errorf("unexpected audit export counts %v", auditExports)
	}
	var requestRows, monitorRows int
	if err := db.QueryRow("SELECT (SELECT count(*) FROM gateway_calls WHERE has_preview),(SELECT count(*) FROM gateway_calls WHERE has_monitor)").Scan(&requestRows, &monitorRows); err != nil || requestRows != 1 || monitorRows != 9 {
		t.Fatalf("unexpected final persisted counts %d %d: %v", requestRows, monitorRows, err)
	}
}

var exportDisposition = regexp.MustCompile(`^form-data; name="attachment"; filename="data-[0-9]+\.json"$`)

func fetchRuntime(t *testing.T, base, method, path, body string) (any, string, string) {
	t.Helper()
	req, err := http.NewRequest(method, base+Prefix+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if method == "POST" {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: 3 * time.Second}
	rsp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer rsp.Body.Close()
	wire, err := io.ReadAll(rsp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if rsp.StatusCode != 200 {
		t.Fatalf("HTTP %d: %s", rsp.StatusCode, wire)
	}
	var out any
	if len(wire) > 0 {
		if err := json.Unmarshal(wire, &out); err != nil {
			t.Fatalf("%s: %v", wire, err)
		}
	}
	return out, rsp.Header.Get("Content-Type"), rsp.Header.Get("Content-Disposition")
}

func seedRuntime(t *testing.T, store *Store, today time.Time) {
	t.Helper()
	ctx := t.Context()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(store.SaveLimitConfig(ctx, LimitConfig{ID: "rule-a", AppID: new("one"), URL: new("/sample/a"), CreateBy: new("owner"), LastUpdateDate: new("2025-01-02")}))
	check(store.SaveLimitConfig(ctx, LimitConfig{ID: "rule-b", AppID: new("two"), URL: new("/sample/b"), RouterID: new("bound"), NeedAuthorize: new(false), LastUpdateDate: new("2025-01-01")}))
	check(store.SaveRouter(ctx, Router{ID: "default-router", IsDefault: new(true), URLType: new("https://"), DomainName: new("fixture.invalid")}))
	_, err := store.SaveRequestData(ctx, RequestData{DataID: "request-1", APIID: new("rule-a"), CreateDate: new("2025-01-01"), Method: new("GET")})
	check(err)
	_, err = store.SaveRequestData(ctx, RequestData{DataID: "request-2", APIID: new("rule-a"), CreateDate: new("2025-01-02"), Method: new("GET"), Info: new("")})
	check(err)
	midnightMonth := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, today.Location())
	for _, item := range []struct {
		id, status string
		day        time.Time
	}{
		{"today-A", "success", today}, {"today-B", "SUCCESS", today},
		{"week-7", "fail", today.AddDate(0, 0, -7)}, {"future", "fail", today.AddDate(0, 0, 1)},
		{"year-cutoff", "success", midnightMonth.AddDate(-1, 0, 0)}, {"year-after", "success", midnightMonth.AddDate(-1, 0, 1)},
	} {
		_, err := store.Observe(ctx, "rule-a", item.id, item.status, nil, item.day)
		check(err)
	}
	_, err = store.SaveRequestMonitor(ctx, RequestMonitor{DataID: "week-6", APIID: new("rule-a"), CreateDate: new(today.AddDate(0, 0, -6).Format("20060102"))})
	check(err)
	_, err = store.SaveRequestMonitor(ctx, RequestMonitor{DataID: "null-day", APIID: new("broken"), Status: new("success")})
	check(err)
	_, err = store.SaveRequestMonitor(ctx, RequestMonitor{DataID: "bad-day", APIID: new("bad-date"), Status: new("success"), CreateDate: new("not-a-day")})
	check(err)
}

func runtimeTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL to run PostgreSQL integration")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	schema := "legacy_runtime_it_" + strings.ToLower(rand.Text())
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	if u, err := url.Parse(dsn); err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
		dsn = u.String()
	} else {
		dsn += " search_path=" + schema
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(Schema + ManageSchema + DispatchSchema + RequestInfoSchema + UnifiedGatewayEnvSchema); err != nil {
		t.Fatal(err)
	}
	return db
}
