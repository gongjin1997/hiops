package app

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/software"
	"hiops/internal/store"
)

func TestServiceConfigurationUsesEnvironmentLibrary(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)
	cookie := loginProjectionUser(t, h, "admin")
	call := func(method, path string, body any, want string) map[string]any {
		t.Helper()
		var out map[string]any
		identityRequest(t, h, method, path, body, cookie, http.StatusOK, &out)
		if out["code"] != want {
			t.Fatalf("%s %s: %+v, want %s", method, path, out, want)
		}
		return out
	}
	upload := func(path, base, content string) {
		t.Helper()
		var body bytes.Buffer
		form := multipart.NewWriter(&body)
		for field, value := range map[string]string{"savePath": path, "orgName": base, "fileId": uid(), "fileSize": strconv.Itoa(len(content))} {
			if err := form.WriteField(field, value); err != nil {
				t.Fatal(err)
			}
		}
		part, err := form.CreateFormFile("file", "0")
		if err == nil {
			_, err = part.Write([]byte(content))
		}
		if err != nil {
			t.Fatal(err)
		}
		if err = form.Close(); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("POST", "https:/"+httpx.LegacyPrefix+".invalid"+software.TransferPrefix+"upLoadFile", &body)
		req.Header.Set("Content-Type", form.FormDataContentType())
		req.Header.Set("appid", "forged-other")
		req.AddCookie(cookie)
		response := httptest.NewRecorder()
		h.ServeHTTP(response, req)
		var out map[string]any
		if err = json.Unmarshal(response.Body.Bytes(), &out); err != nil || response.Code != 200 || out["code"] != "200" {
			t.Fatal(response.Code, response.Body.String(), err)
		}
	}
	const script = delivery.CatalogPrefix + "/script/"
	const name = "native-monitor"
	ref := url.Values{"path": {"service-config/monitor.json"}, "bucketName": {"delivery"}}
	const raw = `{"amId":"native-monitor","amName":"环境拨测","amType":"app","amVersion":"1","steps":[{"stepType":"startStep","stepName":"启动"}]}`
	info := call("POST", delivery.ProjectParamsPath, map[string]any{}, "200")["data"].(map[string]any)
	if info["storageType"] != "LOCAL" || info["sourceBucket"] != objectstore.NativeBucket || info["targetBucket"] != objectstore.NativeBucket || info["host"] != nil {
		t.Fatal(info)
	}
	buckets := call("GET", delivery.BucketListPath, nil, "200")["data"].([]any)
	if len(buckets) != 1 || buckets[0] != "delivery" {
		t.Fatal(buckets)
	}
	upload("/delivery/service-config", "monitor.json", raw)
	upload("/other-private", "hidden.json", raw)
	files := call("GET", delivery.TemplateFileListPath+"?bucketName=delivery&dirName=service-config/", nil, "200")["data"].([]any)
	if len(files) != 1 || files[0].(map[string]any)["objectKey"] != "service-config/monitor.json" {
		t.Fatal(files)
	}
	call("POST", script+"import?path=hidden.json&bucketName=other-private", nil, "5000")
	call("POST", script+"import?bucketName=delivery&path=../other-private/hidden.json", nil, "5000")
	// A cursor and the application model transaction must also work in a
	// single-connection pool. The file is closed before import starts.
	db.SetMaxOpenConns(1)
	timed, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	r := httptest.NewRequestWithContext(timed, "POST", "https:/"+httpx.LegacyPrefix+".invalid"+script+"import?"+ref.Encode(), nil)
	r.AddCookie(cookie)
	response := httptest.NewRecorder()
	h.ServeHTTP(response, r)
	var imported map[string]any
	if json.Unmarshal(response.Body.Bytes(), &imported) != nil || imported["code"] != "200" || imported["data"] != name {
		t.Fatalf("import did not complete with a single connection: %s", response.Body.String())
	}
	db.SetMaxOpenConns(4)
	assertFound := func(want int) {
		t.Helper()
		res := call("POST", script+"query", map[string]any{"appId": "forged", "amName": "环境拨测", "pageNum": 1, "pageSize": 4}, "200")
		data, ok := res["data"].([]any)
		if !ok || len(data) != want || res["total"] != float64(want) {
			t.Fatal(res)
		}
	}
	assertFound(1)
	// Type validation precedes any write by the shared application importer.
	upload("/delivery/service-config", "group.json", `{"id":"other-group","groupName":"无关组","appMemberArray":[{"amId":"child"}]}`)
	call("POST", script+"import?path=service-config/group.json&bucketName=delivery", nil, "5000")
	var groups int
	if err := db.QueryRow("SELECT count(*) FROM " + store.LegacyTablePrefix + "deployment_doc WHERE family='dp_appmodelgroup_t' AND id='other-group'").Scan(&groups); err != nil || groups != 0 {
		t.Fatal(groups, err)
	}
	var other systemEnvironmentView
	identityRequest(t, h, "POST", testSystemEnvironments, map[string]any{"name": "独立制品环境"}, cookie, 201, &other)
	selectEnv := func(id string) {
		t.Helper()
		identityRequest(t, h, "POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": id}, cookie, 200, nil)
	}
	selectEnv(other.ID)
	assertFound(0)
	call("POST", script+"import?"+ref.Encode(), nil, "5000")
	upload("/delivery/service-config", "monitor.json", strings.ReplaceAll(raw, "环境拨测", "隔离模板"))
	if id := call("POST", script+"import?"+ref.Encode(), nil, "200")["data"]; id != name {
		t.Fatal(id)
	}
	selectEnv("main")
	assertFound(1)
	viewer := grantProjectionUser(t, h, cookie, "main", "library-viewer", "viewer")
	viewerCookie := loginProjectionUser(t, h, viewer.Username)
	identityRequest(t, h, "POST", script+"query", map[string]any{}, viewerCookie, 200, nil)
	identityRequest(t, h, "POST", script+"import?"+ref.Encode(), nil, viewerCookie, 403, nil)
	bad := Server{DB: db, options: Options{Delivery: delivery.Options{Storage: objectstore.ObjectStore{DefaultBucket: "registered-external"}}}}
	bad.bindDeliveryLibrary()
	if bad.options.Delivery.Storage.IsNative() {
		t.Fatal("partially configured external source was replaced")
	}
}
