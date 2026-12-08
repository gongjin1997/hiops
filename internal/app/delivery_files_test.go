package app

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"hiops/internal/httpx"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"hiops/internal/delivery"
	"hiops/internal/objectstore"
)

func TestEnvironmentDeliveryFilesPostgres(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")})
	if err != nil {
		t.Fatal(err)
	}
	handler := s.Handler(nil)
	admin := loginProjectionUser(t, handler, "admin")
	adminAdd := func(name string) string {
		t.Helper()
		var environment systemEnvironmentView
		identityRequest(t, handler, "POST", testSystemEnvironments, map[string]string{"name": name, "class": "custom"}, admin, 201, &environment)
		return environment.ID
	}
	first, second := adminAdd("文件库第一环境"), adminAdd("文件库第二环境")
	writerUser := grantProjectionUser(t, handler, admin, first, "files-writer", "operator")
	viewerUser := grantProjectionUser(t, handler, admin, first, "files-viewer", "viewer")
	writer, viewer := loginProjectionUser(t, handler, writerUser.Username), loginProjectionUser(t, handler, viewerUser.Username)
	var session environmentView
	identityRequest(t, handler, "POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": second}, admin, 200, &session)
	firstPath := testSystemEnvironments + "/" + first + "/delivery-files"
	secondPath := testSystemEnvironments + "/" + second + "/delivery-files"
	if session.ID != second {
		t.Fatal("current session fixture did not change environments")
	}
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	call := func(method, endpoint string, cookie *http.Cookie, body []byte, match, none string) (int, []byte, http.Header) {
		req, err := http.NewRequestWithContext(t.Context(), method, server.URL+endpoint, bytes.NewReader(body))
		if err != nil {
			t.Error(err)
			return 0, nil, nil
		}
		req.AddCookie(cookie)
		if match != "" {
			req.Header.Set("If-Match", match)
		}
		if none != "" {
			req.Header.Set("If-None-Match", none)
		}
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Error(err)
			return 0, nil, nil
		}
		defer resp.Body.Close()
		raw, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Error(err)
		}
		return resp.StatusCode, raw, resp.Header
	}
	expect := func(method, endpoint string, cookie *http.Cookie, body []byte, match, none string, want int) ([]byte, http.Header) {
		t.Helper()
		status, raw, headers := call(method, endpoint, cookie, body, match, none)
		if status != want {
			t.Fatalf("%s = %d, want %d (%s)", method, status, want, raw)
		}
		return raw, headers
	}
	item := func(base, key string) string { return base + "/content?" + url.Values{"key": {key}}.Encode() }
	const key = "阶段 1/应用 %+.tar"
	file, peerFile := item(firstPath, key), item(secondPath, key)
	initial := []byte{0, 5, 255, 3}
	expect("GET", secondPath, viewer, nil, "", "", 404)
	expect("GET", secondPath, writer, nil, "", "", 404)
	expect("PUT", file, viewer, initial, "", "*", 403)
	expect("PUT", file, writer, initial, "", "", 428)
	expect("PUT", item(firstPath, "../escape"), writer, initial, "", "*", 422)
	expect("PUT", peerFile, admin, []byte("second environment"), "", "*", 204)
	expect("PUT", file, writer, initial, "", "*", 204)
	expect("PUT", file, writer, []byte("overwrite refused"), "", "*", 412)
	raw, headers := expect("GET", file, viewer, nil, "", "", 200)
	sum := sha256.Sum256(initial)
	firstVersion := `"` + hex.EncodeToString(sum[:]) + `"`
	if !bytes.Equal(raw, initial) || headers.Get("ETag") != firstVersion || !strings.Contains(headers.Get("Content-Disposition"), "filename*=") {
		t.Fatal("download did not match the selected binary and version")
	}
	raw, _ = expect("GET", firstPath, viewer, nil, "", "", 200)
	var directory struct {
		CanWrite bool
		Entries  []deliveryFileEntry
	}
	if err := json.Unmarshal(raw, &directory); err != nil || directory.CanWrite || len(directory.Entries) != 1 ||
		directory.Entries[0].Key != "阶段 1/" || !directory.Entries[0].Folder {
		t.Fatalf("viewer directory %s (%v)", raw, err)
	}
	raw, _ = expect("GET", firstPath+"?prefix="+url.QueryEscape("阶段 1/"), writer, nil, "", "", 200)
	if err := json.Unmarshal(raw, &directory); err != nil || !directory.CanWrite || len(directory.Entries) != 1 ||
		directory.Entries[0].Key != key || directory.Entries[0].Size != int64(len(initial)) ||
		directory.Entries[0].SHA256 != strings.Trim(firstVersion, `"`) {
		t.Fatalf("operator directory %s (%v)", raw, err)
	}
	r, w := io.Pipe()
	started := make(chan struct{})
	blocked := &pausedDeliveryReader{Reader: r, started: started}
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		req := httptest.NewRequest("PUT", file, blocked)
		req.Header.Set("If-Match", firstVersion)
		req.ContentLength = 9
		req.AddCookie(writer)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		response <- rec
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		_ = w.Close()
		t.Fatal("upload did not reach the byte stream")
	}
	if _, err := db.Exec("UPDATE memberships SET role='viewer' WHERE project_id=$1 AND user_id=$2", first, writerUser.ID); err != nil {
		_ = w.Close()
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("new bytes")); err != nil {
		t.Fatal(err)
	}
	_ = w.Close()
	if reply := <-response; reply.Code != 403 {
		t.Fatalf("revoked upload completed %d: %s", reply.Code, reply.Body)
	}
	if _, err := db.Exec("UPDATE memberships SET role='operator' WHERE project_id=$1 AND user_id=$2", first, writerUser.ID); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("PUT", file, strings.NewReader("truncated"))
	req.Header.Set("If-Match", firstVersion)
	req.ContentLength = 99
	req.AddCookie(writer)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Fatal("interrupted upload accepted", rec.Code, rec.Body)
	}
	raw, _ = expect("GET", file, viewer, nil, "", "", 200)
	if !bytes.Equal(raw, initial) {
		t.Fatal("failed writes damaged original bytes")
	}
	result := make(chan int, 2)
	go func() {
		status, _, _ := call("PUT", file, writer, []byte("version a"), firstVersion, "")
		result <- status
	}()
	go func() {
		status, _, _ := call("PUT", file, writer, []byte("version b"), firstVersion, "")
		result <- status
	}()
	one, two := <-result, <-result
	if one+two != 204+412 || one == two {
		t.Fatal("concurrent replacement statuses", one, two)
	}
	expect("DELETE", file, writer, nil, firstVersion, "", 412)
	got, latest := expect("GET", file, viewer, nil, "", "", 200)
	_, head := expect("HEAD", file, viewer, nil, "", "", 200)
	if string(got) != "version a" && string(got) != "version b" || latest.Get("ETag") == firstVersion ||
		head.Get("ETag") != latest.Get("ETag") || head.Get("Content-Length") != strconv.Itoa(len(got)) {
		t.Fatal("replacement is missing its own exact bytes or version")
	}
	expect("DELETE", file, viewer, nil, latest.Get("ETag"), "", 403)
	expect("DELETE", file, writer, nil, latest.Get("ETag"), "", 204)
	expect("GET", file, viewer, nil, "", "", 404)
	raw, _ = expect("GET", peerFile, admin, nil, "", "", 200)
	if string(raw) != "second environment" {
		t.Fatal("file affected another environment")
	}
	var auditCount int
	if err := db.QueryRow("SELECT count(*) FROM audit_events WHERE project_id=$1 AND action LIKE 'delivery.file.%'", first).Scan(&auditCount); err != nil || auditCount != 3 {
		t.Fatal("unexpected audit count", auditCount, err)
	}
	if _, err := db.Exec("DELETE FROM memberships WHERE project_id=$1 AND user_id=(SELECT id FROM users WHERE username='admin')", second); err != nil {
		t.Fatal(err)
	}
	expect("GET", secondPath, admin, nil, "", "", 404)
}

type pausedDeliveryReader struct {
	io.Reader
	started chan struct{}
}

func (r *pausedDeliveryReader) Read(p []byte) (int, error) {
	select {
	case <-r.started:
	default:
		close(r.started)
	}
	return r.Reader.Read(p)
}

func TestEnvironmentDeliveryFilesDoNotUseNativeForExternalStore(t *testing.T) {
	db := environmentTestDB(t)
	config := Options{AdminPassword: testEnvironmentPassword, Delivery: delivery.Options{
		Storage: objectstore.ObjectStore{Endpoint: "https://example.invalid/fixture", DefaultBucket: "external"},
	}}
	s, err := New(t.Context(), db, config)
	if err != nil {
		t.Fatal(err)
	}
	if err := objectstore.Native(db, s.legacyAppID()).Put(t.Context(), "", "local.txt", "", []byte("local data")); err != nil {
		t.Fatal(err)
	}
	router := s.Handler(nil)
	admin := loginProjectionUser(t, router, "admin")
	target := testSystemEnvironments + "/main/delivery-files"
	var view portalInput
	identityRequest(t, router, "GET", target, nil, admin, 200, &view)
	if view["mode"] != "external" || view["source"] != httpx.LegacyStoreTypeUpper || view["canWrite"] != false || view["entries"] != nil {
		t.Fatal(view)
	}
	identityRequest(t, router, "GET", target+"/content?key=local.txt", nil, admin, 409, nil)
}
