package deploy

import (
	"bytes"
	"encoding/json"
	"hiops/internal/store"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestAppModelAttachments(t *testing.T) {
	db := modelDB(t)
	m := http.NewServeMux()
	Register(m, db, func(h http.Handler) http.Handler { return h }, nil)
	upload := func(url, app, data, code string) document {
		t.Helper()
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		p, err := mw.CreateFormFile("file", "readme.txt")
		if err != nil {
			t.Fatal(err)
		}
		if _, err = p.Write([]byte(data)); err != nil {
			t.Fatal(err)
		}
		if err = mw.Close(); err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, FilePrefix+url, &body)
		request.Header.Set("Content-Type", mw.FormDataContentType())
		request.Header.Set("appid", app)
		request.Header.Set("userid", "owner-user")
		w := httptest.NewRecorder()
		m.ServeHTTP(w, request)
		var result document
		if err = json.Unmarshal(w.Body.Bytes(), &result); err != nil || result.string("code") != code {
			t.Fatalf("upload: %s %v", w.Body.String(), err)
		}
		return result
	}
	upload("/chunkUpLoadFile/id/1/1", "owner", "lo", "201")
	upload("/chunkUpLoadFile/id/0/0", "owner", "hel", "200")
	upload("/chunkUpLoadFile/id/0/0", "owner", "hel", "200")
	upload("/chunkUpLoadFile/id/1/1", "foreign", "lo", "201")
	ref := upload("/chunkUpLoadFile/id/1/1", "owner", "lo", "200").string("data")
	retry := upload("/chunkUpLoadFile/id/1/1", "owner", "lo", "200").string("data")
	if ref == "" || ref != retry {
		t.Fatal(ref, retry)
	}
	upload("/chunkUpLoadFile/id/1/1", "owner", "la", "201")
	var content string
	if err := db.QueryRow(`SELECT payload->>'content' FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2`, attachmentFamily, ref).Scan(&content); err != nil || content != "aGVsbG8=" {
		t.Fatal(content, err)
	}
	request := `{"amName":"attachment","amVersion":"1.0","amType":"app","share":"N","steps":[{"stepType":"sendFile","stepName":"分发","filePath":"` + ref + `"}]}`
	out, err := modelRequest(m, "save", "owner", request)
	if err != nil || out.string("code") != "200" {
		t.Fatal(out, err)
	}
	id := out.string("data")
	status, err := appDeployRequest(m, http.MethodPost, FilePrefix+"/clearModelFiles", "owner", "{}")
	if err != nil || len(status["localInvalidFiles"].([]any)) != 0 || len(status["localFiles"].([]any)) != 1 || len(status["modelFiles"].([]any)) != 1 {
		t.Fatal(status, err)
	}
	out, err = modelRequest(m, "delete", "owner", `{"amIds":["`+id+`"]}`)
	if err != nil || out.string("code") != "200" {
		t.Fatal(out, err)
	}
	var count int
	if err = db.QueryRow(`SELECT count(*) FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family=$1 AND id=$2`, attachmentFamily, ref).Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}
