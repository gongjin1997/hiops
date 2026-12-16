package app

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"hiops/internal/delivery/artifact"

	"hiops/internal/delivery/engineering"
	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
	"hiops/internal/software"
	"hiops/internal/store"
)

func TestDeliveryLibraryBusinessPolicy(t *testing.T) {
	_, handler := projectionServer(t, Options{})
	admin := loginProjectionUser(t, handler, "admin")
	operator := grantProjectionUser(t, handler, admin, "main", "library-operator", "operator")
	user := loginProjectionUser(t, handler, operator.Username)
	manager := grantProjectionUser(t, handler, admin, "main", "library-manager", "admin")
	writerSession := loginProjectionUser(t, handler, manager.Username)
	viewer := grantProjectionUser(t, handler, admin, "main", "library-reader", "viewer")
	reader := loginProjectionUser(t, handler, viewer.Username)
	peer := createProjectionEnvironment(t, handler, admin, "权限对照环境")
	identityRequest(t, handler, "PUT", testSystemEnvironments+"/"+peer+"/members/"+manager.ID, httpx.PortalInput{"role": "admin"}, admin, 200, nil)

	const library = httpx.LegacyPrefix + "/api/v1/system/environments/main/delivery-files"
	const name = "main/check.json"
	const document = `{"amId":"check","amName":"受保护拨测脚本","amType":"app","amVersion":"1","steps":[{"stepType":"startStep","stepName":"开始"}]}`
	content := library + "/content?key=" + url.QueryEscape(name)
	base := testSystemEnvironments + "/main/policies/"
	request := func(method, path string, cookie *http.Cookie, body io.Reader, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, body).WithContext(t.Context())
		req.AddCookie(cookie)
		for key, value := range headers {
			req.Header.Set(key, value)
		}
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		return out
	}
	put := func(endpoint, data string, cookie *http.Cookie, match, none string, want int) {
		t.Helper()
		out := request("PUT", endpoint, cookie, strings.NewReader(data), map[string]string{"If-Match": match, "If-None-Match": none})
		if out.Code != want {
			t.Fatalf("PUT %s = %d, want %d (%s)", endpoint, out.Code, want, out.Body)
		}
	}
	read := func(method, endpoint string, cookie *http.Cookie, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		out := request(method, endpoint, cookie, strings.NewReader(body), map[string]string{"Content-Type": "application/json"})
		if out.Code != want {
			t.Fatalf("%s %s = %d, want %d (%s)", method, endpoint, out.Code, want, out.Body)
		}
		return out
	}
	legacyCode := func(out *httptest.ResponseRecorder) string {
		t.Helper()
		var result httpx.PortalInput
		if err := json.Unmarshal(out.Body.Bytes(), &result); err != nil {
			t.Fatal(out.Body.String(), err)
		}
		return httpx.PortalText(result, "code")
	}
	transfer := func(cookie *http.Cookie, folder, filename, raw string, want int) {
		t.Helper()
		var data bytes.Buffer
		form := multipart.NewWriter(&data)
		for k, v := range map[string]string{"savePath": folder, "orgName": filename, "fileId": store.UID(), "fileSize": strconv.Itoa(len(raw))} {
			if err := form.WriteField(k, v); err != nil {
				t.Fatal(err)
			}
		}
		part, err := form.CreateFormFile("file", "0")
		if err == nil {
			_, err = io.WriteString(part, raw)
		}
		if err != nil {
			t.Fatal(err)
		}
		if err = form.Close(); err != nil {
			t.Fatal(err)
		}
		out := request("POST", software.TransferPrefix+"upLoadFile", cookie, &data, map[string]string{"Content-Type": form.FormDataContentType()})
		if out.Code != want || want == 200 && legacyCode(out) != "200" {
			t.Fatalf("legacy upload %d %s want %d", out.Code, out.Body, want)
		}
	}
	const oldList = artifact.TemplateFileListPath + "?bucketName=delivery&dirName=main/"
	const oldRead = software.TransferPrefix + "downLoadFile"
	const oldPreview = artifact.FilePreviewPath
	const oldDownload = httpx.LegacyPrefix + "/model/api/deploy/file/download/" + httpx.LegacyStoreType + "?bucketName=delivery&path=" + name
	const oldModelQuery = contract.Prefix + "/query"
	const oldImport = contract.FilePrefix + "/upLoadAppModel/json"
	const oldImportPayload = `{"bucket":"delivery","jsonPath":"main/old-check.json"}`
	const oldFilePayload = `{"tagerFilePath":"/delivery/main/check.json"}`
	const oldPreviewPayload = `{"bucketName":"delivery","path":"main/check.json"}`

	put(content, document, writerSession, "", "*", 204)
	put(library+"/content?key=main/old-check.json", strings.NewReplacer("\"check\"", "\"old-check\"", "受保护拨测脚本", "旧入口拨测脚本").Replace(document), writerSession, "", "*", 204)
	if legacyCode(read("GET", oldList, user, "", 200)) != "200" {
		t.Fatal("default directory grant")
	}
	// Z7: legacy policy endpoints are retired (404).
	identityRequest(t, handler, "POST", base+"rolesmanager", httpx.PortalInput{"roleCode": "library.role"}, admin, 404, nil)
	checkFiles := func(want int) {
		t.Helper()
		read("GET", library, user, "", want)
		read("HEAD", library, user, "", want)
		read("GET", oldList, user, "", want)
		read("GET", content, user, "", want)
		read("HEAD", content, user, "", want)
		read("POST", oldRead, user, oldFilePayload, want)
		read("POST", oldPreview, user, oldPreviewPayload, want)
		read("GET", oldDownload, user, "", want)
	}
	checkModels := func(want string) {
		t.Helper()
		res := request("POST", oldModelQuery, user, strings.NewReader("{}"), map[string]string{"Content-Type": "application/json"})
		got := res.Code == 200 && legacyCode(res) == "200"
		if got != (want == "allow") {
			t.Fatalf("model query %s = %d %s", oldModelQuery, res.Code, res.Body)
		}
	}
	// Z3: legacy iam_policy_rules no longer blocks environment operator on delivery library or models.
	checkFiles(200)
	checkModels("allow")
	if response := read("POST", oldImport, user, oldImportPayload, 200); legacyCode(response) != "200" {
		t.Fatal(response.Body.String())
	}
	transfer(user, "/ordinary", "copy.json", document, 200)
	transfer(writerSession, "/delivery/main", "copy.json", document, 200)
	for _, session := range []*http.Cookie{user, reader} {
		transfer(session, "/delivery/main", "copy.json", "denied", 403)
	}
	if got := read("GET", library+"/content?key=main/copy.json", user, "", 200).Body.String(); got != document {
		t.Fatal("denied transfer changed native file")
	}
	etag := read("GET", content, user, "", 200).Header().Get("ETag")
	put(content, document+" ", writerSession, etag, "", 204)
	etag = read("GET", content, user, "", 200).Header().Get("ETag")

	// Revoking environment membership mid-stream prevents commit on the revoked environment.
	pipe, writer := io.Pipe()
	body := &libraryPausedBody{Reader: pipe, entered: make(chan struct{})}
	finished := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		finished <- request("PUT", content, writerSession, body, map[string]string{"If-Match": etag, "X-File-Size": "11"})
	}()
	select {
	case <-body.entered:
	case out := <-finished:
		_ = writer.Close()
		t.Fatalf("upload did not reach staging: %d %s", out.Code, out.Body)
	case <-time.After(5 * time.Second):
		_ = writer.Close()
		t.Fatal("upload did not start staging")
	}
	identityRequest(t, handler, "DELETE", testSystemEnvironments+"/main/members/"+manager.ID, nil, admin, 200, nil)
	_, _ = io.WriteString(writer, "new content")
	_ = writer.Close()
	select {
	case out := <-finished:
		if out.Code != 404 {
			t.Fatalf("upload committed after membership revocation: %d %s", out.Code, out.Body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("upload failed to finish")
	}
	if got := read("GET", content, admin, "", 200).Body.String(); got != document+" " {
		t.Fatal("protected bytes changed")
	}
	peerFile := testSystemEnvironments + "/" + peer + "/delivery-files/content?key=" + url.QueryEscape(name)
	put(peerFile, "other environment", writerSession, "", "*", 204)
	read("GET", library, writerSession, "", 404)
	read("GET", peerFile, writerSession, "", 200)
	if got := read("POST", oldRead, writerSession, oldFilePayload, 200).Body.String(); got != "other environment" {
		t.Fatal("legacy read after membership removal did not use the remaining environment", got)
	}
	// Re-grant manager on main and verify authorized delete succeeds.
	identityRequest(t, handler, "PUT", testSystemEnvironments+"/main/members/"+manager.ID, httpx.PortalInput{"role": "admin"}, admin, 200, nil)
	if out := request("DELETE", content, writerSession, nil, map[string]string{"If-Match": etag}); out.Code != 204 {
		t.Fatal("authorized delete", out.Code, out.Body)
	}
	_ = contract.SyncPrefix
	_ = engineering.Marshal
}

type libraryPausedBody struct {
	io.Reader
	entered chan struct{}
	once    sync.Once
}

func (b *libraryPausedBody) Read(dst []byte) (int, error) {
	b.once.Do(func() { close(b.entered) })
	return b.Reader.Read(dst)
}
