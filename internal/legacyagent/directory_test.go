package legacyagent

import (
	"bytes"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"github.com/xuri/excelize/v2"
)

func TestDirectoryPostgres(t *testing.T) {
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("LIVEOPS_TEST_DATABASE_URL is unset")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := fmt.Sprintf("agent_it_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec("DROP SCHEMA " + schema + " CASCADE")
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(Schema + DirectorySchema); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	Register(mux, db, nil)
	request := func(scope, prefix, operation string, body any, expected string) doc {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", prefix+operation, bytes.NewReader(raw))
		req.Header.Set("ops-appid", scope)
		req.Header.Set("userid", "tester")
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		out := doc{}
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || res.Code != 200 || out["code"] != expected {
			t.Fatalf("%s %d %s (%v)", operation, res.Code, res.Body.String(), err)
		}
		return out
	}
	run := func(operation string, body any) doc {
		t.Helper()
		return request("scope", "/liveops/foundation/api/", operation, body, "200")
	}
	rowID := func(response doc, key string) any {
		t.Helper()
		return response["data"].(map[string]any)[key]
	}
	root := rowID(run("router/save", doc{"name": "root", "state": 0, "parentId": -1, "hostName": "root", "hostIp": "192.0.2.1", "tcpPort": 5555, "httpPort": 8080, "networkPartition": "lab"}), "routerId")
	master := rowID(run("master/save", doc{"name": "master", "routerId": root, "pubPort": 4505, "repPort": 4506}), "masterId")
	run("router/detail", doc{"routerId": root})
	run("router/update", doc{"routerId": root, "description": "edit"})
	run("router/query", doc{})
	run("master/detail", doc{"masterId": master})
	run("master/update", doc{"masterId": master, "name": "edited"})
	run("master/query", doc{})
	run("master/onlineSecArea", doc{})
	request("other", "/liveops/foundation/api/", "master/detail", doc{"masterId": master}, "201")

	workbook := excelize.NewFile()
	defer workbook.Close()
	for i, row := range [][]any{{"主机名称(必填*)", "主机IP(必填*)", "主节点IP(必填*)"}, {"node", "192.0.2.2", "192.0.2.1"}} {
		cell := fmt.Sprintf("A%d", i+1)
		if err := workbook.SetSheetRow("Sheet1", cell, &row); err != nil {
			t.Fatal(err)
		}
	}
	data, err := workbook.WriteToBuffer()
	if err != nil {
		t.Fatal(err)
	}
	var payload bytes.Buffer
	form := multipart.NewWriter(&payload)
	part, err := form.CreateFormFile("file", "test.xlsx")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(data.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/liveops/agent-platform/api/agent/upload", &payload)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("ops-appid", "scope")
	req.Header.Set("userid", "tester")
	res := httptest.NewRecorder()
	mux.ServeHTTP(res, req)
	if !strings.Contains(res.Body.String(), "\"code\":\"200\"") {
		t.Fatalf("upload: %s", res.Body.String())
	}
	var id int
	if err := db.QueryRow("SELECT id FROM ap_agent_t WHERE app_id='scope' AND host_name='node'").Scan(&id); err != nil {
		t.Fatal(err)
	}

	gid := rowID(run("hostgroup/save", doc{"name": "group"}), "hostGroupId")
	run("hostgroup/update", doc{"hostGroupId": gid, "description": "edited"})
	request("scope", "/liveops/foundation/api/", "hostgroup/addAgent", doc{"hostGroupId": gid, "agentIds": []any{id, 2000000}}, "201")
	var count int
	if err := db.QueryRow("SELECT count(*) FROM ap_hostgroup_agent_t").Scan(&count); err != nil || count != 0 {
		t.Fatalf("atomic group write: %d %v", count, err)
	}
	run("hostgroup/addAgent", doc{"hostGroupId": gid, "agentIds": []any{id}})
	alias := request("scope", "/liveops/agent-platform/api/", "hostgroup/query", doc{"name": "group"}, "200")
	if len(alias["data"].([]any)) != 1 {
		t.Fatalf("hostgroup alias: %v", alias)
	}
	for _, op := range []string{"hostgroup/query/routerPath", "agent/query/routerPath"} {
		out := run(op, doc{"hostGroupId": gid, "hostName": "node"})
		if fmt.Sprint(out["data"]) != "[root]" {
			t.Fatalf("%s: %v", op, out)
		}
	}
	run("agent/queryAllByRouter", doc{"routerId": root})
	run("router/queryAllPath", doc{})
	run("hostgroup/deleteAgent", doc{"hostGroupId": gid, "agentIds": []any{id}})
	run("hostgroup/delete", doc{"hostGroupId": gid})

	bid := rowID(run("business/save", doc{"name": "reports"}), "businessId")
	plugin := doc{"name": "stats", "processName": "stats", "execInstall": "fixture", "execUninstall": "fixture", "execReinstall": "fixture", "execRestart": "fixture", "execStop": "fixture"}
	pid := rowID(run("plugin/save", plugin), "pluginId")
	plugin["pluginId"] = pid
	run("plugin/update", plugin)
	run("plugin/query", doc{})
	run("business/addPlugin", doc{"businessId": bid, "pluginIds": []any{pid}})
	run("business/update", doc{"businessId": bid, "description": "edit"})
	run("business/query", doc{})
	run("business/deletePlugin", doc{"businessId": bid, "pluginIds": []any{pid}})
	run("plugin/delete", doc{"pluginId": pid})
	run("business/delete", doc{"businessId": bid})
	lid := rowID(run("operateLog/save", doc{"targetType": "agent", "targetId": id, "operateResult": "done"}), "operateLogId")
	run("operateLog/query", doc{"targetId": id})
	run("operateLog/update", doc{"operateLogId": lid, "operateResult": "changed"})
	run("operateLog/delete", doc{"operateLogId": lid})
	before := request("scope", "/liveops/foundation/api/", "agent/scan", doc{}, "201")
	if before["message"] != scanMessage("agent", false) {
		t.Fatalf("unconfigured provider response: %v", before)
	}
	var providerCalls atomic.Int64
	var claimedID atomic.Int64
	claimedID.Store(int64(id))
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request lifecycleRequest
		if r.Header.Get("Authorization") != "Bearer test-contract-token" || json.NewDecoder(r.Body).Decode(&request) != nil ||
			request.Scope != "scope" || request.RequestID == "" {
			http.Error(w, "bad provider request", http.StatusBadRequest)
			return
		}
		providerCalls.Add(1)
		state := 0
		switch request.Action {
		case "start":
			json.NewEncoder(w).Encode(lifecycleResponse{"completed", []lifecycleObservation{{int(claimedID.Load()), &state, "2.0"}}})
		case "install":
			json.NewEncoder(w).Encode(lifecycleResponse{Status: "pending"})
		case "stop":
			json.NewEncoder(w).Encode(lifecycleResponse{Status: "rejected"})
		default:
			http.Error(w, "unconfirmed provider delivery", http.StatusBadGateway)
		}
	}))
	defer provider.Close()
	t.Setenv("LIVEOPS_AGENT_LIFECYCLE_URL", provider.URL)
	t.Setenv("LIVEOPS_AGENT_LIFECYCLE_TOKEN", "test-contract-token")
	mux = http.NewServeMux()
	Register(mux, db, nil)
	request("scope", "/liveops/foundation/api/", "agent/scan", doc{}, "201")
	cases := []struct{ operation, code, state string }{
		{"start", "200", "completed"}, {"install", "200", "pending"},
		{"stop", "201", "rejected"}, {"uninstall", "201", "unknown"}, {"upgrade", "201", "unknown"},
	}
	for _, sample := range cases {
		out := request("scope", "/liveops/foundation/api/", "agent/"+sample.operation, doc{"agentId": id}, sample.code)
		var status string
		if err := db.QueryRow("SELECT operate_result FROM ap_operate_log_t WHERE app_id='scope' AND operate_log=$1", out["requestId"]).Scan(&status); err != nil || status != sample.state {
			t.Fatalf("%s receipt %q %v response %v", sample.operation, status, err, out)
		}
	}
	var version string
	if err := db.QueryRow("SELECT version FROM ap_agent_t WHERE id=$1", id).Scan(&version); err != nil || version != "2.0" {
		t.Fatalf("provider result %q %v", version, err)
	}
	request("other", "/liveops/foundation/api/", "agent/start", doc{"agentId": id}, "201")
	if providerCalls.Load() != int64(len(cases)) {
		t.Fatalf("unauthorized dispatch: %d calls", providerCalls.Load())
	}
	claimedID.Store(2000000)
	out := request("scope", "/liveops/foundation/api/", "agent/start", doc{"agentId": id}, "201")
	if out["message"] != providerUncertain {
		t.Fatalf("foreign observation was not quarantined: %v", out)
	}
	t.Log("provider dispatch, completed, pending, rejected, unknown and unauthorized target verified")

	t.Run("directory reads after removing or importing a parent", func(t *testing.T) {
		var foreign int
		if err := db.QueryRow("INSERT INTO ap_master_t(app_id,host_name) VALUES ('other','private-master') RETURNING id").Scan(&foreign); err != nil {
			t.Fatal(err)
		}
		updateParent := func(parent any) {
			t.Helper()
			if _, err := db.Exec("UPDATE ap_agent_t SET master_id=$1 WHERE id=$2", parent, id); err != nil {
				t.Fatal(err)
			}
		}
		listed := func(op string) map[string]any {
			t.Helper()
			rows := run(op, doc{"agentId": id, "appId": "scope"})["data"].([]any)
			if len(rows) != 1 {
				t.Fatalf("%s returned %v", op, rows)
			}
			return rows[0].(map[string]any)
		}
		for _, detached := range []any{nil, ""} {
			updateParent(detached)
			for _, op := range []string{"agent/query", "agent/queryByAdmin"} {
				if row := listed(op); row["masterHostName"] != "" || row["masterHostIp"] != "" {
					t.Fatalf("%s returned a parent for a direct Agent: %v", op, row)
				}
			}
			data := run("agent/detail", doc{"agentId": id})["data"].(map[string]any)
			if data["master"] != nil || data["hostName"] != "node" {
				t.Fatalf("detached Agent detail: %v", data)
			}
		}
		updateParent(fmt.Sprintf("%v,%d", master, foreign))
		if row := listed("agent/query"); row["masterHostName"] != "root" || row["masterHostIp"] != "192.0.2.1" {
			t.Fatalf("mixed historical parent IDs: %v", row)
		}
		updateParent(fmt.Sprint(foreign))
		request("scope", "/liveops/foundation/api/", "agent/detail", doc{"agentId": id}, "201")
		updateParent(fmt.Sprint(master))
	})

	run("agent/batchDelete", doc{"agentIds": []any{id}})
	request("scope", "/liveops/foundation/api/", "agent/delete", doc{"agentId": id}, "201")
	run("master/delete", doc{"masterId": master})
	run("router/delete", doc{"routerId": root})
	t.Log("node directory, topology, import, scoped read/write, rollback and gateway alias verified")
}

func TestReleasedDirectoryRoutes(t *testing.T) {
	manifest, err := os.Open(filepath.Join("..", "..", "docs", "原版接口迁移清单.tsv"))
	if err != nil {
		t.Fatal(err)
	}
	defer manifest.Close()
	reader := csv.NewReader(manifest)
	reader.Comma = '\t'
	rows, err := reader.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	Register(mux, nil, nil)
	verified := 0
	for _, row := range rows[1:] {
		if row[1] != "agent-platform" {
			continue
		}
		for _, path := range []string{row[3], strings.Replace(row[3], "/foundation/api/", "/agent-platform/api/", 1)} {
			req := httptest.NewRequest(row[2], path, nil)
			_, matched := mux.Handler(req)
			if matched != row[2]+" "+path {
				t.Fatalf("%s missing (%s)", path, matched)
			}
		}
		verified++
	}
	if verified != 63 || len((Service{}).operations()) != verified {
		t.Fatalf("published routes=%d registered=%d", verified, len((Service{}).operations()))
	}
}
