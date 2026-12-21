package app

import (
	"bytes"
	"encoding/json"
	"hiops/internal/software"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/gateway"
)

func TestReleasedRouterCallsAndMonitor(t *testing.T) {
	var delivered atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Error("session credentials reached upstream")
		}
		if r.Header.Get("userid") != "initial-admin" {
			t.Error("untrusted actor")
		}
		delivered.Add(1)
		w.Header().Set("Content-Type", "application/json")
		var obj any
		if r.Method == "POST" {
			_ = json.NewDecoder(r.Body).Decode(&obj)
		}
		json.NewEncoder(w).Encode(map[string]any{"path": r.URL.Path, "region": r.URL.Query().Get("region"), "trace": r.Header.Get("X-Service-App"), "method": r.Method, "body": obj})
	}))
	defer receiver.Close()
	db := environmentTestDB(t)
	srv, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"), Upstreams: `{"edge":"` + receiver.URL + `/known"}`})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(srv) })
	envDB := mainEnvDB(t, srv)
	h := historicalHandler(t, srv, nil)
	cookie := identityRequest(t, h, "POST", testNativeAPI+"/login", map[string]string{"username": "admin", "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	save := func(id, method, target string, limit bool) {
		t.Helper()
		app, key := "main", id+"-key"
		name, value, typ, location := "X-Service-App", "prototype", "config", "header"
		window := int32(1)
		row := gateway.LimitConfig{ID: id, AppID: &app, AppKey: &key, Method: &method, URL: &target, Parameters: &[]gateway.Parameter{{Type: &typ, Target: &location, Name: &name, Value: &value}}, IsLimit: &limit, Limit: &map[string]*int32{"MINUTES": &window}, NeedAuthorize: new(true)}
		if e := gateway.NewStore(envDB).SaveLimitConfig(t.Context(), row); e != nil {
			t.Fatal(e)
		}
	}
	save("read", "GET", "svc://edge/read/{region}", false)
	save("write", "POST", receiver.URL+"/known/write", false)
	save("limit", "GET", "svc://edge/read", true)
	call := func(method, path, key string, in any, status int) map[string]any {
		t.Helper()
		var body []byte
		if in != nil {
			body, _ = json.Marshal(in)
		}
		req := httptest.NewRequest(method, gateway.DispatchPrefix+path, bytes.NewReader(body))
		req.AddCookie(cookie)
		req.Header.Set("Authorization", "client-only")
		req.Header.Set("userid", "spoof")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("region", "east")
		if key != "" {
			req.Header.Set("appkey", key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s HTTP %d want %d: %s", method, path, w.Code, status, w.Body)
		}
		var out map[string]any
		if e := json.Unmarshal(w.Body.Bytes(), &out); e != nil {
			t.Fatalf("JSON %v: %s", e, w.Body)
		}
		return out
	}
	routed := call("GET", "catalog/v1?region=cn", "read-key", nil, 200)
	if routed["path"] != "/known/read/east" || routed["region"] != "cn" || routed["trace"] != "prototype" {
		t.Fatal(routed)
	}
	probe := call("POST", "checkOut", "", map[string]any{"apiId": "read", "url": receiver.URL + "/known/probe", "method": "GET", "newParas": []map[string]string{{"name": "region", "value": "jp"}}}, 200)
	if probe["statusCode"] != float64(200) || probe["region"] != "jp" {
		t.Fatal(probe)
	}
	preview := call("POST", "routerCheckOut", "write-key", map[string]any{"bodyList": map[string]string{"value": "execution"}}, 200)
	if preview["body"].(map[string]any)["value"] != "execution" {
		t.Fatal(preview)
	}
	call("GET", "limited", "limit-key", nil, 200)
	call("GET", "limited", "limit-key", nil, 429)
	call("POST", "checkOut", "", map[string]any{"url": receiver.URL + "/outside", "method": "GET"}, 403)
	if delivered.Load() != 4 {
		t.Fatal("unexpected dispatch count", delivered.Load())
	}
	var monitors, samples int
	var leaked bool
	if e := envDB.QueryRow(`SELECT (SELECT count(*) FROM gateway_calls WHERE has_monitor),(SELECT count(*) FROM gateway_calls WHERE has_preview),EXISTS(SELECT 1 FROM gateway_calls WHERE preview_payload::text LIKE '%client-only%' OR preview_payload::text LIKE '%execution%')`).Scan(&monitors, &samples, &leaked); e != nil || monitors < 5 || samples != 3 || leaked {
		t.Fatalf("monitor %d samples %d leaked %v error %v", monitors, samples, leaked, e)
	}
	setTestPlatformAdmin(t, db, "initial-admin", false)
	setTestEnvRole(t, db, "main", "initial-admin", "viewer")
	call("GET", "custom", "write-key", nil, 403)
	call("GET", "custom", "read-key", nil, 200)
	call("GET", "custom", "never-seen", nil, 400)
	for _, m := range []string{"GET", "POST", "PUT", "DELETE", "HEAD"} {
		req := httptest.NewRequest(m, gateway.DispatchPrefix+"any/path", strings.NewReader("{}"))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 401 {
			t.Fatal(m + " got " + strconv.Itoa(w.Code))
		}
	}
}

func TestOriginalFileTransferReassemblesAndSurvivesRetry(t *testing.T) {
	db := environmentTestDB(t)
	s, e := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")})
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { closeProjectionScopes(s) })
	h := historicalHandler(t, s, nil)
	cookie := identityRequest(t, h, "POST", testNativeAPI+"/login", map[string]string{"username": "admin", "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	up := func(id, part, value string) string {
		t.Helper()
		var buf bytes.Buffer
		form := multipart.NewWriter(&buf)
		form.WriteField("body", `{"fileId":"`+id+`","savePath":"/srv/transfers","orgName":"版本.txt","fileSize":6}`)
		f, err := form.CreateFormFile("file", part)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte(value))
		form.Close()
		req := httptest.NewRequest("POST", software.TransferPrefix+"upLoadFile", &buf)
		req.Header.Set("Content-Type", form.FormDataContentType())
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		var out map[string]string
		if json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatal(w.Body.String())
		}
		return out["code"]
	}
	get := func() *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("POST", software.TransferPrefix+"downLoadFile", strings.NewReader(`{"tagerFilePath":"/srv/transfers/版本.txt"}`))
		req.AddCookie(cookie)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}
	firstPending := up("file", "2", "def")
	retryPending := up("file", "2", "def")
	if firstPending != "202" || retryPending != "202" || up("file", "2", "zzz") != "201" {
		t.Fatal("pending retry and conflicting chunk")
	}
	if !strings.Contains(get().Body.String(), "201") {
		t.Fatal("partial file visible")
	}
	firstAssemble := up("file", "1", "abc")
	retryAssemble := up("file", "1", "abc")
	if firstAssemble != "200" || retryAssemble != "200" {
		t.Fatal("assembly retry")
	}
	response := get()
	if response.Body.String() != "abcdef" || response.Header().Get("Content-Length") != "6" || response.Header().Get("Content-Disposition") == "" {
		t.Fatal("download after ordered assembly")
	}
	if up("file2", "0", "new") != "202" || get().Body.String() != "abcdef" {
		t.Fatal("partial replacement")
	}
	if up("file2", "1", "est") != "200" || get().Body.String() != "newest" {
		t.Fatal("replace existing")
	}
	var count int
	if e = db.QueryRow("SELECT count(*) FROM audit_env_events WHERE action='file.upload'").Scan(&count); e != nil || count != 2 {
		t.Fatal(count, e)
	}
}
