package kitting_test

import (
	"crypto/hmac"
	"crypto/sha1"
	"encoding/base64"
	"fmt"
	"hiops/internal/httpx"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/objectstore"

	"hiops/internal/deploy/attachment"
	"hiops/internal/deploy/contract"
)

func TestAppModelJSONBundleRoundTrip(t *testing.T) {
	db := modelDB(t)
	const data = "round-trip attachment bytes"
	if _, err := db.Exec(configcenter.SplitSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
INSERT INTO config_labels(id,payload) VALUES
('deploy-settings','{"appId":"owner","labelName":"应用配置"}');
INSERT INTO config_items(id,payload) VALUES
('deploy-port','{"confId":"deploy-settings","key":"PORT","name":"端口","type":"string","value":"8080"}');`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,filename,storage_kind,storage_location,source,body,size_bytes) VALUES
('`+httpx.LegacyFileScheme+`rewrite','owner','owner','template_attachment','report.txt','report.txt','inline','`+httpx.LegacyFileScheme+`rewrite','TemplateAttachment',convert_to($1,'UTF8'),octet_length(convert_to($1,'UTF8')));`, data); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var writes, reads int
	objects := map[string][]byte{}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		signature := hmac.New(sha1.New, []byte("fixture-secret"))
		_, _ = io.WriteString(signature, req.Method+"\n\n"+req.Header.Get("Content-Type")+"\n"+req.Header.Get("Date")+"\n"+req.URL.EscapedPath())
		if req.Header.Get("Authorization") != "AWS fixture:"+base64.StdEncoding.EncodeToString(signature.Sum(nil)) {
			t.Error("incorrect object signature")
			http.Error(w, "", http.StatusUnauthorized)
			return
		}
		key := req.URL.Path
		if strings.HasPrefix(key, "/template-store/"+httpx.LegacyTemplateReleaseRoot+"/owner/templates/files/") {
			mu.Lock()
			switch req.Method {
			case http.MethodPut:
				raw, err := io.ReadAll(req.Body)
				if err != nil {
					t.Error(err)
					http.Error(w, "", http.StatusBadRequest)
					break
				}
				writes++
				objects[key] = raw
			case http.MethodGet:
				reads++
				raw, ok := objects[key]
				if !ok {
					http.NotFound(w, req)
					break
				}
				_, _ = w.Write(raw)
			default:
				http.Error(w, "", http.StatusMethodNotAllowed)
			}
			mu.Unlock()
			return
		}
		mu.Lock()
		if raw, ok := objects[key]; ok && req.Method == http.MethodGet {
			_, _ = w.Write(raw)
		} else {
			http.NotFound(w, req)
		}
		mu.Unlock()
	}))
	defer remote.Close()
	mux := http.NewServeMux()
	store := objectstore.ObjectStore{Endpoint: remote.URL, DefaultBucket: "template-store", AccessKey: "fixture", SecretKey: "fixture-secret"}
	registerKittingMuxWithStorage(mux, db, func(h http.Handler) http.Handler { return h }, nil, nil, store)
	call := appDeployFixture(t, mux)
	id := call("POST", contract.Prefix+"/save", "owner", `{"amName":"往返模板","amVersion":"1","amType":"app","share":"N",
"defaultFlageId":"deploy-settings","steps":[{"stepType":"sendFile","stepName":"报告","filePath":"`+httpx.LegacyFileScheme+`rewrite"}]}`, "200").String("data")
	target := fmt.Sprintf(`{"amId":%q}`, id)
	download := func(endpoint string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(target))
		req.Header.Set("appid", "owner")
		recorder := httptest.NewRecorder()
		mux.ServeHTTP(recorder, req)
		if recorder.Code != http.StatusOK {
			t.Fatal(recorder.Code)
		}
		return recorder
	}
	exported := download(contract.FilePrefix + "/downLoadAppModel/json")
	doc, err := contract.DecodeDocument(exported.Body.Bytes())
	if err != nil || doc.String("amId") != id || contract.ObjectField(doc, "configData").String("confId") != "deploy-settings" {
		t.Fatal("JSON export did not carry the template and label", err)
	}
	if !strings.Contains(doc.Objects("steps")[0].String("filePath"), ":S3File:"+httpx.LegacyTemplateReleaseRoot+"/owner/templates/files/") {
		t.Fatal("expected a stored object reference")
	}
	mu.Lock()
	objects["/template-store/owner/exported.json"] = exported.Body.Bytes()
	mu.Unlock()
	call("POST", contract.Prefix+"/delete", "owner", fmt.Sprintf(`{"amIds":[%q]}`, id), "200")
	if _, err := db.Exec(`DELETE FROM config_labels WHERE id='deploy-settings'; DELETE FROM config_items WHERE id='deploy-port'`); err != nil {
		t.Fatal(err)
	}
	const importRequest = `{"jsonPath":"owner/exported.json"}`
	call("POST", contract.FilePrefix+"/upLoadAppModel/json", "foreign", importRequest, "201")
	call("POST", contract.FilePrefix+"/upLoadAppModel/json", "owner", importRequest, "200")
	archive, err := attachment.ReadTemplateArchive(download(contract.FilePrefix + "/downLoadAppModel").Body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	entry := archive.Doc.Objects("steps")[0].String("filePath")
	if string(archive.Files[entry]) != data {
		t.Fatal("reimported archive lost its original attachment bytes")
	}
	label := call("POST", contract.DeployPrefix+"/queryConfigs", "owner", `{"queryType":"configs","confId":"deploy-settings"}`, "200").Objects("data")
	if len(label) != 1 || label[0].Objects("configs")[0].String("value") != "8080" {
		t.Fatal("reimported configuration is missing")
	}
	mu.Lock()
	actualWrites, actualReads := writes, reads
	mu.Unlock()
	if actualWrites != 1 || actualReads != 1 {
		t.Fatal("unexpected number of attachment operations", actualWrites, actualReads)
	}
}
