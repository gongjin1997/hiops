package legacyconfig

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	_ "github.com/lib/pq"
)

func TestMetadataCatalogPostgres(t *testing.T) {
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("LIVEOPS_TEST_DATABASE_URL is unset")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := fmt.Sprintf("metadata_it_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, err := sql.Open("postgres", dsn)
		if err != nil {
			t.Errorf("open for schema cleanup: %v", err)
			return
		}
		defer cleanup.Close()
		if _, err := cleanup.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
	})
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
	if _, err := db.Exec(MetadataSchema + ModelCatalogSchema + ModelDeploySchema); err != nil {
		t.Fatal(err)
	}

	var calls atomic.Int64
	var rejected atomic.Bool
	gaia := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var contract map[string]any
		if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" ||
			json.NewDecoder(r.Body).Decode(&contract) != nil ||
			contract["appid"] != "app" || contract["jobName"] != "配置模型即时验收报告" || contract["jobType"] != "instant" {
			http.Error(w, "invalid fixture request", http.StatusBadRequest)
			return
		}
		for _, field := range []string{"biaDialAtomicTaskReq", "biaDialSceneTaskReq"} {
			task, ok := contract[field].(map[string]any)
			if !ok || task["isAll"] != "1" {
				http.Error(w, "invalid fixture task", http.StatusBadRequest)
				return
			}
		}
		calls.Add(1)
		if rejected.Load() {
			_, _ = w.Write([]byte(`{"code":409,"data":{"id":"rejected-fixture-id"},"message":"signed fixture rejection"}`))
			return
		}
		_, _ = w.Write([]byte(`{"code":"200","data":{"id":"gaia-receipt"}}`))
	}))
	defer gaia.Close()
	t.Setenv("LIVEOPS_CONFIG_DIALING_REPORT_URL", gaia.URL)
	mux := http.NewServeMux()
	Register(mux, db, nil)

	modelCall := func(method, suffix, body string) json.RawMessage {
		t.Helper()
		req := httptest.NewRequest(method, Prefix+"/config/model"+suffix, strings.NewReader(body))
		req.Header.Set("userid", "catalog-editor")
		req.Header.Set("ops-appid", "app")
		req.Header.Set("Content-Type", "application/json")
		res := httptest.NewRecorder()
		mux.ServeHTTP(res, req)
		var payload struct {
			Code string
			Data json.RawMessage
		}
		if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil || res.Code != 200 || payload.Code != "200" {
			t.Fatalf("%s %s returned %d %s (%v)", method, suffix, res.Code, res.Body.String(), err)
		}
		return payload.Data
	}
	createdModel := modelCall("POST", "", `{"name":"配置模型","version":"1","source":"test","detail":"first"}`)
	var modelID string
	if err := json.Unmarshal(createdModel, &modelID); err != nil || modelID == "" {
		t.Fatalf("created model %s, %v", createdModel, err)
	}
	if data := modelCall("GET", "/detail?modelId="+modelID, ""); !strings.Contains(string(data), "first") || !strings.Contains(string(data), "modelDetail") {
		t.Fatalf("configuration detail %s", data)
	}
	modelCall("PUT", "", fmt.Sprintf(`{"id":%q,"name":"配置模型","version":"2","source":"test","detail":"second","saveHistory":true}`, modelID))
	if data := modelCall("GET", "/history?pageNum=1&pageSize=10&modelId="+modelID, ""); !strings.Contains(string(data), modelID) || !strings.Contains(string(data), `"version":"2"`) {
		t.Fatalf("configuration history %s", data)
	}
	if data := modelCall("GET", "?pageNum=1&pageSize=10&version=2", ""); !strings.Contains(string(data), modelID) {
		t.Fatalf("configuration list %s", data)
	}
	otherDetail := httptest.NewRequest("GET", Prefix+"/config/model/detail?modelId="+modelID, nil)
	otherDetail.Header.Set("ops-appid", "other")
	otherResult := httptest.NewRecorder()
	mux.ServeHTTP(otherResult, otherDetail)
	if strings.Contains(otherResult.Body.String(), "second") || !strings.Contains(otherResult.Body.String(), `"code":"201"`) {
		t.Fatalf("foreign model disclosure: %s", otherResult.Body.String())
	}
	if _, err := db.Exec(`INSERT INTO config_model_deploy(id,model_id,name,version,source,app_id,last_updated_time) VALUES
('deploy-present',$1,'模型部署','2','iac','app',now()),
('deploy-newer',$1,'模型部署','3','iac','app',now()+interval '1 minute'),
('deploy-foreign',$1,'模型部署','4','iac','other',now()+interval '2 minute')`, modelID); err != nil {
		t.Fatal(err)
	}
	data := modelCall("GET", "/deploy?pageNum=1&pageSize=1&source=iac&modelId="+modelID, "")
	var deployments struct {
		List      []modelObject
		Total     int
		TotalPage int
	}
	if err := json.Unmarshal(data, &deployments); err != nil || len(deployments.List) != 1 || deployments.List[0]["id"] != "deploy-newer" ||
		deployments.Total != 2 || deployments.TotalPage != 2 || strings.Contains(string(data), "deploy-foreign") {
		t.Fatalf("deployment list %s (%v)", data, err)
	}

	if _, err := db.Exec(`CREATE TABLE relay_releases (id text PRIMARY KEY, project_id text NOT NULL, status text NOT NULL);
 INSERT INTO relay_releases VALUES ('native-release','project-a','succeeded');
 UPDATE config_model_deploy SET deploy_result='{"status":"success","callbackParameter":{"provider":"liveops","releaseId":"native-release"}}' WHERE id='deploy-present';`); err != nil {
		t.Fatal(err)
	}
	receipt := func(app, project, deployment string) string {
		t.Helper()
		req := httptest.NewRequest("GET", Prefix+"/config/model/deploy/iac/log?id="+deployment, nil)
		req.Header.Set("ops-appid", app)
		req.SetPathValue("project", project)
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, req)
		return out.Body.String()
	}
	if outcome := receipt("app", "project-a", "deploy-present"); !strings.Contains(outcome, `"templateDeployResult":{"id":"native-release","status":"succeeded"}`) {
		t.Fatalf("linked native release receipt: %s", outcome)
	}
	for _, scope := range []string{receipt("other", "project-a", "deploy-present"), receipt("app", "project-b", "deploy-present"), receipt("app", "project-a", "deploy-newer")} {
		if !strings.Contains(scope, `"code":"5000"`) || strings.Contains(scope, `"succeeded"`) {
			t.Fatalf("unavailable or unauthorized deployment receipt: %s", scope)
		}
	}

	modelCall("POST", "/deploy/dialingTest?id=deploy-present", "")
	var dialingResult string
	if err := db.QueryRow("SELECT dialing_result FROM config_model_deploy WHERE id='deploy-present'").Scan(&dialingResult); err != nil ||
		!strings.Contains(dialingResult, "gaia-receipt") || !strings.Contains(dialingResult, `"status":"success"`) {
		t.Fatalf("Gaia receipt %q (%v)", dialingResult, err)
	}
	foreignDial := httptest.NewRequest("POST", Prefix+"/config/model/deploy/dialingTest?id=deploy-present", nil)
	foreignDial.Header.Set("ops-appid", "other")
	foreignDial.Header.Set("userid", "catalog-editor")
	foreignResult := httptest.NewRecorder()
	mux.ServeHTTP(foreignResult, foreignDial)
	if calls.Load() != 1 || !strings.Contains(foreignResult.Body.String(), `"code":"5000"`) {
		t.Fatalf("cross-application dialing %s, calls=%d", foreignResult.Body.String(), calls.Load())
	}
	rejected.Store(true)
	failedDial := httptest.NewRequest("POST", Prefix+"/config/model/deploy/dialingTest?id=deploy-present", nil)
	failedDial.Header.Set("ops-appid", "app")
	failedDial.Header.Set("userid", "catalog-editor")
	failedResult := httptest.NewRecorder()
	mux.ServeHTTP(failedResult, failedDial)
	if failedResult.Code != 200 || !strings.Contains(failedResult.Body.String(), `"code":"5000"`) {
		t.Fatalf("Gaia business rejection: %s", failedResult.Body.String())
	}
	if err := db.QueryRow("SELECT dialing_result FROM config_model_deploy WHERE id='deploy-present'").Scan(&dialingResult); err != nil ||
		!strings.Contains(dialingResult, `"status":"fail"`) || strings.Contains(dialingResult, "signed fixture rejection") ||
		strings.Contains(dialingResult, "rejected-fixture-id") || calls.Load() != 2 {
		t.Fatalf("Gaia failure receipt %q (%v), calls=%d", dialingResult, err, calls.Load())
	}
	modelCall("DELETE", "?id="+modelID, "")
	var deleted int
	if err := db.QueryRow("SELECT count(*) FROM config_model").Scan(&deleted); err != nil || deleted != 0 {
		t.Fatalf("configuration model delete %d (%v)", deleted, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM config_model_deploy WHERE model_id=$1 AND app_id='app'", modelID).Scan(&deleted); err != nil || deleted != 0 {
		t.Fatalf("configuration model deployment cascade %d (%v)", deleted, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM config_model_deploy WHERE id='deploy-foreign'").Scan(&deleted); err != nil || deleted != 1 {
		t.Fatalf("unrelated model deployment %d (%v)", deleted, err)
	}

	call := func(method, path, body, want string) json.RawMessage {
		t.Helper()
		req := httptest.NewRequest(method, Prefix+"/config/metadata"+path, strings.NewReader(body))
		req.Header.Set("userid", "metadata-editor")
		req.Header.Set("Content-Type", "application/json")
		result := httptest.NewRecorder()
		mux.ServeHTTP(result, req)
		var payload struct {
			Code string          `json:"code"`
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(result.Body.Bytes(), &payload); err != nil || result.Code != 200 || payload.Code != want {
			t.Fatalf("%s %s got %d %s (%v), want code %s", method, path, result.Code, result.Body.String(), err, want)
		}
		return payload.Data
	}
	body := func(name, source, group, value string, sort int) string {
		return fmt.Sprintf(`{"name":%q,"source":%q,"groupName":%q,"classification":"environment","contentType":"text","content":%q,"sortNo":%d}`,
			name, source, group, value, sort)
	}
	first := call("POST", "", body("主数据库", "source-z", "group-a", "private host configuration", 1), "200")
	second := call("POST", "", body("二级", "source-a", "group-b", "other", 2), "200")
	var id, other string
	if err := json.Unmarshal(first, &id); err != nil || id == "" {
		t.Fatalf("create response: %s, %v", first, err)
	}
	if err := json.Unmarshal(second, &other); err != nil || other == id {
		t.Fatalf("second create response: %s, %v", second, err)
	}
	call("POST", "", body("主数据库", "source-z", "different-group", "different", 5), "5000")
	all := call("GET", "/all", "", "200")
	var records []configMetadataRow
	if err := json.Unmarshal(all, &records); err != nil || len(records) != 2 || value(records[0].ID) != other {
		t.Fatalf("catalog list: %s, %v", all, err)
	}
	edited := strings.Replace(body("主数据库", "source-z", "group-a", "revised content", 6), "{", fmt.Sprintf(`{"id":%q,`, id), 1)
	call("PUT", "", edited, "200")
	page := call("GET", "?pageNum=1&pageSize=1&keyword=revised", "", "200")
	var filtered metadataPage
	if err := json.Unmarshal(page, &filtered); err != nil || filtered.Total != 1 || len(filtered.List) != 1 ||
		value(filtered.List[0].ID) != id || value(filtered.List[0].LastUpdatedBy) != "metadata-editor" || value(filtered.List[0].SortNo) != 6 {
		t.Fatalf("updated metadata list: %s, %v", page, err)
	}
	call("DELETE", "?id="+id, "", "200")
	if err := db.QueryRow("SELECT count(*) FROM config_metadata").Scan(&filtered.Total); err != nil || filtered.Total != 1 {
		t.Fatalf("deleted rows: %d, %v", filtered.Total, err)
	}
}
