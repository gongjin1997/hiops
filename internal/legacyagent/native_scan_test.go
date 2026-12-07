package legacyagent

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

func TestNativeLifecycleUsesRegisteredNodesPostgres(t *testing.T) {
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("LIVEOPS_TEST_DATABASE_URL is unset")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := fmt.Sprintf("agent_native_scan_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec("DROP SCHEMA " + schema + " CASCADE")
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
	defer db.Close()
	if _, err := db.Exec(Schema + DirectorySchema + `
CREATE TABLE nodes(id text PRIMARY KEY,project_id text NOT NULL,name text NOT NULL,address text,disabled_at timestamptz,last_seen timestamptz);
INSERT INTO nodes VALUES
 ('online','native','node-a','192.0.2.71',NULL,now()),
 ('old','native','node-b','192.0.2.72',NULL,now()-interval '3 minutes'),
 ('other','foreign','node-b','192.0.2.72',NULL,now());
INSERT INTO ap_agent_t(app_id,host_name,host_ip,state) VALUES
 ('managed','node-a','192.0.2.71',7),('managed','node-b','192.0.2.72',7),('foreign','node-b','192.0.2.72',7);
INSERT INTO ap_master_t(app_id,host_name,host_ip,state) VALUES ('managed','node-a','192.0.2.71',7);
INSERT INTO ap_router_t(app_id,host_name,host_ip,state) VALUES ('managed','node-b','192.0.2.72',7);
`); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LIVEOPS_AGENT_LIFECYCLE_URL", "")
	t.Setenv("LIVEOPS_AGENT_LIFECYCLE_TOKEN", "")
	mux := http.NewServeMux()
	Register(mux, db, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.SetPathValue("project", "native")
			r.Header.Set("ops-appid", "managed")
			r.Header.Set("userid", "fixture-admin")
			next.ServeHTTP(w, r)
		})
	})
	request := func(op, want string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/liveops/foundation/api/"+op, strings.NewReader("{}"))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var response map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil || response["code"] != want {
			t.Fatalf("%s response %s (%v)", op, w.Body.String(), err)
		}
	}
	for _, op := range []string{"agent/scan", "master/scan", "router/scan", "agent/refresh", "router/refresh"} {
		request(op, "200")
	}
	for _, item := range []struct {
		table, app, host string
		want             int
	}{
		{"ap_agent_t", "managed", "node-a", 0}, {"ap_agent_t", "managed", "node-b", 1},
		{"ap_agent_t", "foreign", "node-b", 7}, {"ap_master_t", "managed", "node-a", 1},
		{"ap_router_t", "managed", "node-b", 1},
	} {
		var actual int
		query := "SELECT state FROM " + item.table + " WHERE app_id=$1 AND host_name=$2"
		if err := db.QueryRow(query, item.app, item.host).Scan(&actual); err != nil || actual != item.want {
			t.Fatalf("%s/%s state %d (%v), want %d", item.table, item.host, actual, err, item.want)
		}
	}
	if _, err := db.Exec("INSERT INTO ap_agent_t(app_id,host_name,state) VALUES('managed','unbound',7)"); err != nil {
		t.Fatal(err)
	}
	request("agent/scan", "201")
	if _, err := db.Exec("UPDATE ap_agent_t SET state=7 WHERE app_id='managed' AND host_name='node-a'"); err != nil {
		t.Fatal(err)
	}
	request("agent/refresh", "201")
	var bound, unbound int
	err = db.QueryRow(`SELECT max(state) FILTER (WHERE host_name='node-a'),max(state) FILTER (WHERE host_name='unbound')
 FROM ap_agent_t WHERE app_id='managed'`).Scan(&bound, &unbound)
	if err != nil || bound != 0 || unbound != 7 {
		t.Fatal(bound, unbound, err)
	}
	if _, err := db.Exec("DELETE FROM ap_agent_t WHERE host_name='unbound'; INSERT INTO nodes VALUES ('duplicated','native','duplicate','192.0.2.71',NULL,now())"); err != nil {
		t.Fatal(err)
	}
	request("agent/scan", "201")
	var audited int
	if err := db.QueryRow("SELECT count(*) FROM ap_operate_log_t WHERE app_id='managed' AND created_by='fixture-admin' AND operate_result='completed'").Scan(&audited); err != nil || audited != 5 {
		t.Fatalf("scan audit count %d (%v)", audited, err)
	}
}
