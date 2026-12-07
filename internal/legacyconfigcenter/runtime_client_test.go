package legacyconfigcenter

import (
	"context"
	"database/sql"
	"encoding/json"
	_ "github.com/lib/pq"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestRuntimeHTTPContractAndDurablePush(t *testing.T) {
	ctx := context.Background()
	var mu sync.Mutex
	var received []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("appKey")
		mu.Lock()
		received = append(received, key)
		mu.Unlock()
		if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
			t.Error("invalid request properties")
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if key != "token" && key != "push" && r.Header.Get("Authorization") != "sample-token" {
			t.Error("missing token")
		}
		switch key {
		case "token":
			if r.Header.Get("userid") != "createService" || r.Header.Get("appid") != "common" || !reflect.DeepEqual(body, map[string]any{"data": map[string]any{"type": "JWT-Token", "attributes": map[string]any{"method": "CREATE", "account": "account", "secret": "fixture", "project": "common", "enterprise": "tenant"}}}) {
				t.Error("token envelope")
			}
			io.WriteString(w, `{"access_token":"sample-token"}`)
		case "enterprises":
			if r.Header.Get("path") != "/root" || r.Header.Get("moduleName") != "enterprise" {
				t.Error("enterprise headers")
			}
			io.WriteString(w, `{"data":[]}`)
		case "projects":
			if r.Header.Get("page") != "1" || r.Header.Get("size") != "15" || r.Header.Get("condition") != "a%2Bb" || r.Header.Get("enterprise") != "tenant" {
				t.Error("project headers")
			}
			io.WriteString(w, `{"data":[]}`)
		case "base":
			if r.Header.Get("appid") != "scope" || r.Header.Get("enterpriseid") != "tenant" {
				t.Error("base scope")
			}
			io.WriteString(w, `{"data":{"attributes":{"child_node":[]}}}`)
		case "push":
			if r.Header.Get("appid") != "scope" || r.Header.Get("userid") != "user" || r.Header.Get("Authorization") != "" || body["region"] == nil {
				t.Error("push content")
			}
			io.WriteString(w, `{}`)
		default:
			t.Errorf("unexpected key %s", key)
		}
	}))
	defer srv.Close()
	settings := RuntimeSettings{Endpoint: srv.URL, AppID: "common", Enterprise: "tenant", Account: "account", Password: "fixture", TokenKey: "token", EnterprisesKey: "enterprises", ProjectsKey: "projects", BaseKey: "base", PushKey: "push"}
	c, err := NewRuntimeClient(nil, settings)
	if err != nil {
		t.Fatal(err)
	}
	if v, err := c.EnterpriseList(ctx); err != nil || v["data"] == nil {
		t.Fatal(v, err)
	}
	if v, err := c.ProjectList(ctx, ProjectQuery{Enterprise: "tenant", Condition: "a%2Bb", Page: 1, Size: 15}); err != nil || v["data"] == nil {
		t.Fatal(v, err)
	}
	if v, err := c.BaseData(ctx, "scope", "tenant"); err != nil || v["child_node"] == nil {
		t.Fatal(v, err)
	}
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		return
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	scope := "runtime_gateway_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if _, err = admin.Exec("CREATE SCHEMA " + scope); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec("DROP SCHEMA " + scope + " CASCADE")
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", scope)
	u.RawQuery = q.Encode()
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(PushSchema + DestinationSchema); err != nil {
		t.Fatal(err)
	}
	c.db = db
	if err = c.EnqueueCMDB(ctx, "scope", "user", map[string]any{"region": []any{}}); err != nil {
		t.Fatal(err)
	}
	var before string
	if err = db.QueryRow("SELECT state FROM legacy_cmdb_push").Scan(&before); err != nil || before != "pending" {
		t.Fatal(before, err)
	}
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			_, e := c.deliver(ctx)
			if e != nil {
				t.Error(e)
			}
		})
	}
	wg.Wait()
	var state string
	if err = db.QueryRow("SELECT state FROM legacy_cmdb_push").Scan(&state); err != nil || state != "delivered" {
		t.Fatal(state, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(received, []string{"token", "enterprises", "token", "projects", "token", "base", "push"}) {
		t.Fatal(received)
	}
}
