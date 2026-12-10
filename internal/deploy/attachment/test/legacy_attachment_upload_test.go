package attachment_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"hiops/internal/httpx"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/deploy/attachment"
	"hiops/internal/deploy/contract"
)

func TestAppModelLegacyAttachmentUpload(t *testing.T) {
	db := modelDB(t)
	mux := http.NewServeMux()
	registerAttachmentMux(mux, db, func(h http.Handler) http.Handler { return h }, nil)
	call := appDeployFixture(t, mux)
	const name = "1796140800000report.txt"
	upload := func(app, actor, original, content, code string) contract.Document {
		t.Helper()
		var raw bytes.Buffer
		writer := multipart.NewWriter(&raw)
		if original != "" {
			if err := writer.WriteField("originname", original); err != nil {
				t.Fatal(err)
			}
		}
		part, err := writer.CreateFormFile("file", name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := part.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", contract.FilePrefix+"/upLoadFileTo", &raw)
		r.Header.Set("Content-Type", writer.FormDataContentType())
		r.Header.Set("appid", app)
		r.Header.Set("userid", actor)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var out contract.Document
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 || out.String("code") != code {
			t.Fatal(w.Code, w.Body.String(), err)
		}
		return out
	}
	if out := upload("owner", "alice", "", "first-", "200"); out["data"] != nil {
		t.Fatal(out)
	}
	upload("owner", "alice", name, "invalid", "201")
	foreign := upload("owner", "bob", "report.txt", "independent", "200").String("data")
	ref := upload("owner", "alice", "report.txt", "second", "200").String("data")
	if !strings.HasPrefix(ref, httpx.LegacyFileScheme) || ref == foreign || ref != upload("owner", "alice", "report.txt", "second", "200").String("data") {
		t.Fatal("attachment isolation or idempotency failed")
	}
	upload("owner", "alice", "report.txt", "different", "201")
	id := call("POST", contract.Prefix+"/save", "owner", fmt.Sprintf(`{"amName":"旧附件","amVersion":"1","amType":"app","share":"N",
"steps":[{"stepType":"sendFile","stepName":"传输","filePath":%q}]}`, ref), "200").String("data")
	body := fmt.Sprintf(`{"amId":%q}`, id)
	r := httptest.NewRequest("POST", contract.FilePrefix+"/downLoadAppModel", strings.NewReader(body))
	r.Header.Set("appid", "owner")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	archive, err := attachment.ReadTemplateArchive(w.Body.Bytes())
	if err != nil {
		t.Fatal(w.Body.String(), err)
	}
	entry := archive.Doc.Objects("steps")[0].String("filePath")
	if string(archive.Files[entry]) != "first-second" || !strings.HasSuffix(entry, "report.txt") {
		t.Fatal("template archive did not contain reassembled bytes")
	}
}
