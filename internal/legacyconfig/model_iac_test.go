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

	"liveops/internal/iacprovider"
	"liveops/internal/legacydelivery"
)

func TestConfigurationModelIaCPostgres(t *testing.T) {
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("LIVEOPS_TEST_DATABASE_URL is unset")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Close()
	schema := fmt.Sprintf("config_iac_it_%d", time.Now().UnixNano())
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	defer admin.Exec("DROP SCHEMA " + schema + " CASCADE")
	address, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	values := address.Query()
	values.Set("search_path", schema)
	address.RawQuery = values.Encode()
	db, err := sql.Open("postgres", address.String())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(ModelCatalogSchema + ModelDeploySchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO config_model(id,app_id,name,version,source)
 VALUES('primary','first','model','1','iac'),('foreign','second','other','1','iac');
 INSERT INTO config_model_detail(id,detail) VALUES('primary','{"spec":{"data":{"version":{"value":"prior"}}}}'),('foreign','{"spec":{}}')`); err != nil {
		t.Fatal(err)
	}
	var creates, updates, starts, refreshes, priorReads atomic.Int32
	var failStart atomic.Bool
	failRequest := func(w http.ResponseWriter) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"code":400,"message":"fixture rejected request"}`))
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer mock-iac-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		reply := func(data any) {
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "data": data})
		}
		switch r.URL.Path {
		case "/rest/v2/template/list":
			if r.Method != "GET" || r.URL.Query().Get("name") != "model" {
				failRequest(w)
				return
			}
			if creates.Load() == 0 {
				reply([]any{})
				return
			}
			reply([]map[string]any{{"id": "template-1", "name": "model", "version": "v1.0.99"}})
		case "/rest/v2/template/create", "/rest/v2/template/version/create":
			var payload map[string]any
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&payload) != nil || payload["content"] == nil {
				failRequest(w)
				return
			}
			if r.URL.Path == "/rest/v2/template/create" {
				if payload["name"] != "model" || payload["version"] != "v1.0.0" || payload["type"] != "private" {
					failRequest(w)
					return
				}
				creates.Add(1)
				reply(map[string]string{"templateId": "template-1"})
			} else {
				if r.URL.Query().Get("id") != "template-1" || payload["version"] != "v1.1.0" {
					failRequest(w)
					return
				}
				updates.Add(1)
				reply(nil)
			}
		case "/rest/v2/template/detail":
			version := r.URL.Query().Get("version")
			if r.Method != "GET" || r.URL.Query().Get("id") != "template-1" || (version != "v1.0.0" && version != "v1.1.0") {
				failRequest(w)
				return
			}
			reply(map[string]any{"content": map[string]any{"spec": map[string]any{"data": map[string]any{"version": map[string]any{"value": "before", "type": "string"}}}}})
		case "/rest/v1/stack/apply":
			var payload struct {
				Spec struct {
					Data map[string]map[string]any
				}
			}
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&payload) != nil ||
				payload.Spec.Data["version"]["value"] != "new-version" || payload.Spec.Data["created"]["value"] != "北京" {
				failRequest(w)
				return
			}
			starts.Add(1)
			if failStart.Load() {
				w.WriteHeader(http.StatusBadGateway)
				return
			}
			reply(map[string]any{"id": "stack-receipt"})
		case "/rest/v1/stack/eaas/info":
			if r.Method == "GET" && r.URL.Query().Get("name") == "model" {
				priorReads.Add(1)
				reply(map[string]any{"id": "stack-receipt", "status": "SUCCESS", "updateTime": 100})
				return
			}
			if r.Method != "GET" || r.URL.Query().Get("id") != "stack-receipt" {
				failRequest(w)
				return
			}
			update := 100
			if refreshes.Add(1) > 1 {
				update = 102
			}
			reply(map[string]any{"status": "SUCCESS", "updateTime": update})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()
	client, err := iacprovider.New(upstream.URL, "mock-iac-token")
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"LIVEOPS_IAC_MODEL_TEMPLATE_LOOKUP_PATH": "",
		"LIVEOPS_IAC_MODEL_TEMPLATE_CREATE_PATH": "",
		"LIVEOPS_IAC_MODEL_TEMPLATE_UPDATE_PATH": "",
		"LIVEOPS_IAC_MODEL_TEMPLATE_DETAIL_PATH": "",
		"LIVEOPS_IAC_MODEL_START_PATH":           "",
		"LIVEOPS_IAC_MODEL_REFRESH_PATH":         "",
		"LIVEOPS_IAC_MODEL_CHECK_PREVIOUS_STACK": "true",
	} {
		t.Setenv(k, v)
	}
	mux := http.NewServeMux()
	RegisterWithIaC(mux, db, nil, legacydelivery.Options{}, client)
	call := func(method, suffix, app, body, code string) json.RawMessage {
		t.Helper()
		req := httptest.NewRequest(method, Prefix+"/config/model/deploy"+suffix, strings.NewReader(body))
		req.Header.Set("ops-appid", app)
		req.Header.Set("userid", "iac-tester")
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, req)
		var reply struct {
			Code string
			Data json.RawMessage
		}
		if err := json.Unmarshal(out.Body.Bytes(), &reply); err != nil || out.Code != 200 || reply.Code != code {
			t.Fatalf("%s %s: %d %s (%v)", method, suffix, out.Code, out.Body.String(), err)
		}
		return reply.Data
	}
	params := `[{"name":"version","value":"new-version"},{"name":"created","value":"北京"}]`
	call("POST", "/start?modelId=foreign", "first", params, "5000")
	if creates.Load() != 0 {
		t.Fatal("cross-application start reached provider")
	}
	first := call("POST", "/start?modelId=primary", "first", params, "200")
	var id string
	if err := json.Unmarshal(first, &id); err != nil || id == "" {
		t.Fatalf("deployment id %q (%v)", first, err)
	}
	call("GET", "/iac/log?id="+id, "second", "", "5000")
	if refreshes.Load() != 0 {
		t.Fatal("cross-application refresh reached provider")
	}
	running := call("GET", "/iac/log?id="+id, "first", "", "200")
	if !strings.Contains(string(running), `"finish":false`) || !strings.Contains(string(running), "stack-receipt") {
		t.Fatalf("original update time should remain running: %s", running)
	}
	finished := call("GET", "/iac/log?id="+id, "first", "", "200")
	if !strings.Contains(string(finished), `"finish":true`) || !strings.Contains(string(finished), `"success":true`) {
		t.Fatalf("new terminal receipt %s", finished)
	}
	call("POST", "/start?modelId=primary", "first", params, "200")
	failStart.Store(true)
	unknown := call("POST", "/start?modelId=primary", "first", params, "5000")
	var unknownID string
	if err := json.Unmarshal(unknown, &unknownID); err != nil || unknownID == "" {
		t.Fatalf("uncertain start receipt %s (%v)", unknown, err)
	}
	var persisted string
	if err := db.QueryRow("SELECT deploy_result FROM config_model_deploy WHERE id=$1 AND app_id='first'", unknownID).Scan(&persisted); err != nil ||
		!strings.Contains(persisted, `"status":"unknown"`) || strings.Contains(persisted, "mock-iac-token") {
		t.Fatalf("incorrect persisted receipt %q (%v)", persisted, err)
	}
	if creates.Load() != 1 || updates.Load() != 2 || starts.Load() != 3 || refreshes.Load() != 2 || priorReads.Load() != 3 {
		t.Fatalf("provider calls %d/%d/%d/%d/%d", creates.Load(), updates.Load(), starts.Load(), refreshes.Load(), priorReads.Load())
	}
}

func TestIaCModelPathOverrides(t *testing.T) {
	t.Setenv("LIVEOPS_IAC_MODEL_TEMPLATE_UPDATE_PATH", " /registered/update ")
	if actual := configuredModelIaCPaths().update; actual != "/registered/update" {
		t.Fatalf("configured path = %q", actual)
	}
}
