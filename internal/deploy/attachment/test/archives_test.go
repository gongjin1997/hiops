package attachment_test

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/deploy/attachment"
	"hiops/internal/deploy/contract"
)

func TestAppModelArchiveRoundTrip(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	registerAttachmentMux(m, db, func(h http.Handler) http.Handler { return h }, nil)
	const id = "archive-template"
	withFile := `{"amId":"archive-template","amName":"存档模板","amVersion":"1.0","amType":"app","appId":"request-claimed","share":"Y","steps":[{"stepType":"sendFile","stepName":"分发","filePath":"files/readme.txt"}]}`
	archive := func(body string) []byte {
		t.Helper()
		var b bytes.Buffer
		zw := zip.NewWriter(&b)
		if err := attachment.ZipWrite(zw, "data.json", []byte(body)); err != nil {
			t.Fatal(err)
		}
		if err := attachment.ZipWrite(zw, "files/readme.txt", []byte("hello")); err != nil {
			t.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	upload := func(endpoint string, content []byte, app, code string) {
		t.Helper()
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		p, err := mw.CreateFormFile("file", "archive.zip")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = p.Write(content); err != nil {
			t.Fatal(err)
		}
		if err = mw.Close(); err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, contract.FilePrefix+endpoint, &body)
		request.Header.Set("Content-Type", mw.FormDataContentType())
		request.Header.Set("appid", app)
		request.Header.Set("userid", "owner-user")
		w := httptest.NewRecorder()
		m.ServeHTTP(w, request)
		var result contract.Document
		if err = json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.String("code") != code {
			t.Fatalf("upload: %s %v", w.Body.String(), err)
		}
	}
	download := func(app, id, extension string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, contract.FilePrefix+"/downLoadAppModel"+extension, strings.NewReader(`{"amId":"`+id+`"}`))
		request.Header.Set("appid", app)
		w := httptest.NewRecorder()
		m.ServeHTTP(w, request)
		return w
	}
	upload("/upLoadAppModel", archive(withFile), "owner", "200")
	upload("/upLoadAppModel", archive(withFile), "owner", "201")
	copy := download("foreign", id, "")
	if !strings.Contains(copy.Body.String(), `"code":"201"`) {
		t.Fatal(copy.Body.String())
	}
	data := download("owner", id, "")
	if data.Header().Get("Content-Type") != "application/zip" {
		t.Fatal(data.Body.String())
	}
	result, err := attachment.ReadTemplateArchive(data.Body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	step := result.Doc.Objects("steps")[0]
	if !bytes.Equal(result.Files[step.String("filePath")], []byte("hello")) || result.Doc.String("share") != "N" || result.Doc.String("appId") != "owner" {
		t.Fatal(result.Doc)
	}
	raw := data.Body.Bytes()
	half := len(raw) / 2
	upload("/importAppModel/transfer/0/0", raw[:half], "foreign", "200")
	upload("/importAppModel/transfer/1/1", raw[half:], "foreign", "200")
	upload("/importAppModel/transfer/1/1", raw[half:], "foreign", "200")
	jsonData := download("owner", id, "/json")
	if !strings.Contains(jsonData.Body.String(), `"code":"201"`) {
		t.Fatal(jsonData.Body.String())
	}
	base, err := modelRequest(m, "save", "owner", `{"amName":"基础模板","amVersion":"1.0","amType":"app","share":"N","steps":[{"stepType":"startStep","stepName":"开始"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	jsonData = download("owner", base.String("data"), "/json")
	if !strings.Contains(jsonData.Header().Get("Content-Disposition"), "attachment;") ||
		!strings.Contains(jsonData.Body.String(), "基础模板") {
		t.Fatal(jsonData.Body.String())
	}
}
