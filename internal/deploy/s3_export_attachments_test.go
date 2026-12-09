package deploy

import (
	"crypto/md5"
	"fmt"
	"hiops/internal/httpx"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/objectstore"
)

func TestAppModelJSONExportAttachments(t *testing.T) {
	db := modelDB(t)
	const content = "exported fixture"
	writes := make(chan string, 4)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil || r.Method != "PUT" || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS fixture:") || string(raw) != content {
			t.Error("unexpected object upload")
			http.Error(w, "", http.StatusBadRequest)
			return
		}
		writes <- r.URL.Path
	}))
	defer remote.Close()
	mux := http.NewServeMux()
	store := objectstore.ObjectStore{Endpoint: remote.URL, DefaultBucket: "files", AccessKey: "fixture", SecretKey: "fixture-secret"}
	RegisterWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, nil, store)
	if _, err := db.Exec(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,filename,storage_kind,storage_location,source,body,size_bytes)
VALUES ('`+httpx.LegacyFileScheme+`fixture','owner','owner','template_attachment','asset.txt','asset.txt','inline','`+httpx.LegacyFileScheme+`fixture','TemplateAttachment',convert_to($1,'UTF8'),octet_length(convert_to($1,'UTF8')));`, content); err != nil {
		t.Fatal(err)
	}
	call := appDeployFixture(t, mux)
	id := call("POST", Prefix+"/save", "owner", `{"amName":"JSON 附件","amVersion":"1","amType":"app","share":"N",
"steps":[{"stepType":"sendFile","stepName":"附件","filePath":"`+httpx.LegacyFileScheme+`fixture"}]}`, "200").string("data")
	export := func(path, body string) document {
		t.Helper()
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set("appid", "owner")
		resp := httptest.NewRecorder()
		mux.ServeHTTP(resp, req)
		doc, err := decodeDocument(resp.Body.Bytes())
		if err != nil || resp.Code != 200 || doc.string("code") == "201" {
			t.Fatalf("invalid export: %v, %s", err, resp.Body.String())
		}
		return doc
	}
	wantedKey := fmt.Sprintf(httpx.LegacyTemplateReleaseRoot+"/owner/templates/files/%x-asset.txt", md5.Sum([]byte(content)))
	wanted := fmt.Sprintf("%d:%x:S3File:%s", len(content), md5.Sum([]byte(content)), wantedKey)
	single := export(FilePrefix+"/downLoadAppModel/json", fmt.Sprintf(`{"amId":%q}`, id))
	if got := single.objects("steps")[0].string("filePath"); got != wanted {
		t.Fatal(got)
	}
	call("POST", GroupPrefix+"/save", "owner", fmt.Sprintf(`{"groupName":"附件组","groupVersion":"1","serviceName":"service","microService":"api",
"amMembers":[{"amId":%q,"aliaName":"API"}]}`, id), "200")
	gid := call("POST", GroupPrefix+"/query", "owner", `{"groupName":"附件组"}`, "200").objects("data")[0].string("id")
	group := export(GroupPrefix+"/export/json", fmt.Sprintf(`{"id":%q}`, gid))
	if got := group.objects("appMemberArray")[0].objects("steps")[0].string("filePath"); got != wanted {
		t.Fatal(got)
	}
	if len(writes) != 2 || <-writes != "/files/"+wantedKey || <-writes != "/files/"+wantedKey {
		t.Fatal("signed writes did not target the expected object")
	}
	model := call("POST", Prefix+"/query", "owner", fmt.Sprintf(`{"amId":%q}`, id), "200").objects("data")[0]
	if model.objects("steps")[0].string("filePath") != httpx.LegacyFileScheme+"fixture" {
		t.Fatal("export replaced the live model's attachment reference")
	}
}
