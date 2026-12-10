package attachment_test

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"hiops/internal/httpx"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"hiops/internal/objectstore"

	"hiops/internal/deploy/contract"
)

func TestAppModelObjectPush(t *testing.T) {
	db := modelDB(t)
	var mutex sync.Mutex
	byPath := map[string][]byte{}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "PUT" {
			t.Error(r.Method)
		}
		signature := hmac.New(sha1.New, []byte("secret"))
		_, _ = io.WriteString(signature, "PUT\n\n"+r.Header.Get("Content-Type")+"\n"+r.Header.Get("Date")+"\n"+r.URL.EscapedPath())
		if r.Header.Get("Authorization") != "AWS fixture:"+base64.StdEncoding.EncodeToString(signature.Sum(nil)) {
			t.Error("object signature mismatch")
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		mutex.Lock()
		byPath[r.URL.Path] = raw
		mutex.Unlock()
		if strings.Contains(r.URL.Path, "/failRelease/") {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer remote.Close()
	m := http.NewServeMux()
	store := objectstore.ObjectStore{Endpoint: remote.URL, DefaultBucket: "templates", AccessKey: "fixture", SecretKey: "secret"}
	registerAttachmentMuxWithStorage(m, db, func(h http.Handler) http.Handler { return h }, nil, nil, store)
	call := appDeployFixture(t, m)
	if _, err := db.Exec(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,filename,storage_kind,storage_location,source,body,size_bytes)
 VALUES ('` + httpx.LegacyFileScheme + `text','owner','owner','template_attachment','script.txt','script.txt','inline','` + httpx.LegacyFileScheme + `text','TemplateAttachment',convert_to('hello','UTF8'),5)`); err != nil {
		t.Fatal(err)
	}
	id := call("POST", contract.Prefix+"/save", "owner", `{"amName":"上传模板","amVersion":"1","amType":"app","share":"N","steps":[{"stepType":"sendFile","stepName":"分发","filePath":"`+httpx.LegacyFileScheme+`text"}]}`, "200").String("data")
	body := fmt.Sprintf(`{"ids":[%q],"version":"v1"}`, id)
	call("POST", contract.SyncPrefix+"/pushModels", "foreign", body, "201")
	call("POST", contract.SyncPrefix+"/pushModels", "owner", strings.Replace(body, "v1", "failRelease", 1), "201")
	call("POST", contract.SyncPrefix+"/pushModels", "owner", body, "200")
	const prefix = "/templates/" + httpx.LegacyTemplateReleaseRoot + "/v1/owner/templates/"
	mutex.Lock()
	raw := byPath[prefix+"models/"+id+".json"]
	attachment := byPath[prefix+"files/5d41402abc4b2a76b9719d911017c592-script.txt"]
	mutex.Unlock()
	var uploaded contract.Document
	if err := json.Unmarshal(raw, &uploaded); err != nil || string(attachment) != "hello" {
		t.Fatal(err, string(attachment))
	}
	if ref := uploaded.Objects("steps")[0].String("filePath"); !strings.Contains(ref, ":S3File:"+httpx.LegacyTemplateReleaseRoot+"/v1/owner/templates/files/") {
		t.Fatal(ref)
	}
	call("POST", contract.GroupPrefix+"/save", "owner", fmt.Sprintf(`{"groupName":"上传组","groupVersion":"1","serviceName":"service","microService":"api","amMembers":[{"amId":%q,"aliaName":"API"}]}`, id), "200")
	gid := call("POST", contract.GroupPrefix+"/query", "owner", "{}", "200").Objects("data")[0].String("id")
	call("POST", contract.SyncPrefix+"/pushModelGroup", "owner", fmt.Sprintf(`{"id":%q,"version":"v1"}`, gid), "200")
	mutex.Lock()
	raw = byPath[prefix+"groups/"+gid+".json"]
	mutex.Unlock()
	if err := json.Unmarshal(raw, &uploaded); err != nil || uploaded.String("groupName") != "上传组" {
		t.Fatal(err, uploaded)
	}
	model := call("POST", contract.Prefix+"/query", "owner", fmt.Sprintf(`{"amId":%q}`, id), "200").Objects("data")[0]
	if model.String("pushStatus") != "includeFile" || model.Objects("steps")[0].String("filePath") != httpx.LegacyFileScheme+"text" {
		t.Fatal(model)
	}
}
