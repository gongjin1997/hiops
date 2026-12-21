package app

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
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
	t.Cleanup(func() { closeProjectionScopes(s) })
	h := historicalHandler(t, s, nil)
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
		for field, value := range map[string]string{"savePath": path, "orgName": base, "fileId": store.UID(), "fileSize": strconv.Itoa(len(content))} {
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
	const script = preparation.CatalogPrefix + "/script/"
	const raw = `{"amId":"native-monitor","amName":"环境拨测","amType":"app","amVersion":"1","steps":[{"stepType":"startStep","stepName":"启动"}]}`
	info := call("POST", artifact.ProjectParamsPath, map[string]any{}, "200")["data"].(map[string]any)
	if info["storageType"] != "LOCAL" || info["sourceBucket"] != objectstore.NativeBucket || info["targetBucket"] != objectstore.NativeBucket || info["host"] != nil {
		t.Fatal(info)
	}
	buckets := call("GET", artifact.BucketListPath, nil, "200")["data"].([]any)
	if len(buckets) != 1 || buckets[0] != "delivery" {
		t.Fatal(buckets)
	}
	upload("/delivery/service-config", "monitor.json", raw)
	upload("/other-private", "hidden.json", raw)
	files := call("GET", artifact.TemplateFileListPath+"?bucketName=delivery&dirName=service-config/", nil, "200")["data"].([]any)
	if len(files) != 1 || files[0].(map[string]any)["objectKey"] != "service-config/monitor.json" {
		t.Fatal(files)
	}
	// External model gateway routes (/script/query, /script/import) are removed in P3-08.
	identityRequest(t, h, "POST", script+"query", map[string]any{}, cookie, http.StatusNotFound, nil)
	identityRequest(t, h, "POST", script+"import?bucketName=delivery&path=service-config/monitor.json", nil, cookie, http.StatusNotFound, nil)
	bad := Server{DB: db, options: Options{Delivery: wire.Options{Storage: objectstore.ObjectStore{DefaultBucket: "registered-external"}}}}
	bad.bindDeliveryLibrary()
	if bad.options.Delivery.Storage.IsNative() {
		t.Fatal("partially configured external source was replaced")
	}
}
