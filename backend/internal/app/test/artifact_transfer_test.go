package app_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"testing"

	"hiops/internal/artifact"
	"hiops/internal/environment/filestore"
	"hiops/internal/objectstore"
	"hiops/internal/outbound"
	"hiops/internal/store"
)

func TestArtifactStorageHTTPPostgres(t *testing.T) {
	t.Cleanup(func() { outbound.SetDefaultCache(nil); outbound.SetPlatformRegisteredProvider(nil) })
	s, h := projectionServer(t, Options{})
	db := s.DB
	admin := loginProjectionUser(t, h, "admin")
	const stores = testNativeAPI + "/system/integrations/object-stores"
	const selection = testNativeAPI + "/system/integrations/artifact-storage"
	const base = testNativeAPI + "/system/environments/main/delivery-files"
	var collection, platform filestore.FileStoreEntry
	identityRequest(t, h, "POST", stores, fileStoreForm("https://logs.invalid", "logs", "test", "test"), admin, 201, &collection)
	selectStore := func(id string, rev, current int, want int) {
		t.Helper()
		identityRequest(t, h, "PUT", selection, map[string]any{"storeId": id, "storeRevision": rev, "revision": current}, admin, want, nil)
	}
	selectStore(collection.ID, 1, 1, 409)
	endpoint := os.Getenv("HIOPS_TEST_MINIO_ENDPOINT")
	if endpoint != "" {
		form := fileStoreForm(endpoint, os.Getenv("HIOPS_TEST_MINIO_BUCKET"), os.Getenv("HIOPS_TEST_MINIO_ACCESS_KEY"), os.Getenv("HIOPS_TEST_MINIO_SECRET_KEY"))
		form["envId"], form["forArtifacts"] = " ", true
		identityRequest(t, h, "POST", stores, form, admin, 422, nil)
		form["envId"] = ""
		form["config"].(map[string]any)["region"] = "us-east-1"
		identityRequest(t, h, "POST", stores, form, admin, 201, &platform)
		selectStore(platform.ID, 1, 1, 200)
		selectStore("", 0, 1, 409)
	}
	data := []byte("MinIO\x00\xfftransfer")
	hash := store.SHA256Hex(data)
	var u artifact.UploadProgress
	start := func() {
		t.Helper()
		identityRequest(t, h, "POST", base+"/uploads", artifact.StartUpload{Size: strconv.Itoa(len(data)), SHA256: hash}, admin, 200, &u)
	}
	start()
	if u.Ready || u.ID == "" {
		t.Fatal("unexpected start")
	}
	request := func(method, path string, body []byte, want int, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, bytes.NewReader(body))
		req.AddCookie(admin)
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s status %d, want %d (%s)", method, path, w.Code, want, w.Body.String())
		}
		return w
	}
	const file = base + "/content?key=packages/sample"
	ref := fmt.Appendf(nil, `{"uploadId":"%s"}`, u.ID)
	create := map[string]string{"If-None-Match": "*", "Content-Type": "application/json"}
	request("POST", file, ref, 409, create)
	part := base + "/uploads/" + u.ID + "/parts/0/" + hash
	request("PUT", part, data, 200, map[string]string{"Content-Type": "application/octet-stream"})
	start()
	if !u.Ready || u.Received != strconv.Itoa(len(data)) {
		t.Fatal("lost complete session")
	}
	request("POST", file, ref, 204, create)
	request("POST", file+"-other", ref, 409, create)
	if endpoint != "" {
		selectStore("", 0, 2, 200)
		identityRequest(t, h, "DELETE", stores+"/"+platform.ID, map[string]int{"revision": 1}, admin, 409, nil)
		var stored bool
		if err := db.QueryRow(`SELECT target=$1 AND body IS NULL AND version_id IS NOT NULL FROM artifact_blocks WHERE sha256=$2`, platform.ID, hash).Scan(&stored); err != nil || !stored {
			t.Fatalf("missing remote version: %v", err)
		}
	}
	w := request(http.MethodGet, file, nil, 206, map[string]string{"Range": "bytes=3-8"})
	if w.Header().Get("ETag") != `"`+hash+`"` || !bytes.Equal(data[3:9], w.Body.Bytes()) {
		t.Fatal("range mismatch")
	}
}

func TestArtifactStorageFullPostgres(t *testing.T) {
	t.Cleanup(func() { outbound.SetDefaultCache(nil); outbound.SetPlatformRegisteredProvider(nil) })
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" && r.URL.Query().Has("versioning") {
			fmt.Fprint(w, "<VersioningConfiguration><Status>Enabled</Status></VersioningConfiguration>")
			return
		}
		w.WriteHeader(http.StatusInsufficientStorage)
		fmt.Fprint(w, "<Error><Code>XMinioStorageFull</Code><Message>private-storage-details</Message></Error>")
	}))
	defer endpoint.Close()
	_, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	const stores = testNativeAPI + "/system/integrations/object-stores"
	form := fileStoreForm(endpoint.URL, "full-bucket", "sample", "sample")
	form["envId"], form["forArtifacts"] = "", true
	var bucket filestore.FileStoreEntry
	identityRequest(t, h, "POST", stores, form, admin, 201, &bucket)
	var result filestore.FileStoreTestResult
	identityRequest(t, h, "POST", stores+"/"+bucket.ID+"/test", map[string]int64{"revision": bucket.Revision}, admin, 200, &result)
	if result.Passed || result.Message != objectstore.ErrCapacity.Error() {
		t.Fatal(result)
	}
	body := map[string]any{"storeId": bucket.ID, "storeRevision": bucket.Revision, "revision": 1}
	w := identityRequest(t, h, "PUT", testNativeAPI+"/system/integrations/artifact-storage", body, admin, 507, nil)
	if !bytes.Contains(w.Body.Bytes(), []byte("STORAGE_FULL")) || bytes.Contains(w.Body.Bytes(), []byte("private-storage-details")) {
		t.Fatal(w.Body.String())
	}
	var list filestore.FileStoreList
	identityRequest(t, h, "GET", stores, nil, admin, 200, &list)
	if list.Artifacts.StoreID != "" || list.Artifacts.Revision != 1 {
		t.Fatal("failed test changed storage binding")
	}
}
