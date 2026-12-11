package kitting_test

import (
	"encoding/base64"
	"fmt"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"hiops/internal/configcenter"

	"hiops/internal/keyring"
	"hiops/internal/objectstore"

	"hiops/internal/delivery/preparation"
	"hiops/internal/delivery/wire"
	"hiops/internal/deploy/attachment"
	"hiops/internal/deploy/contract"
)

func TestAppModelReleaseDictionaryAndPortableGroup(t *testing.T) {
	db := modelDB(t)
	const name = "settings"
	key := strings.Repeat("39", 32)
	sealed, err := keyring.SealCredential(key, "ALL/ops-release", "r-secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(configcenter.DictionarySchema + wire.ProjectSchema + preparation.PreparationSchema + configcenter.UnifiedDictionarySchema + configcenter.SplitSchema + store.EnvTableRenamesDDL); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO delivery_parameter_versions(id,key_name,key_value,encrypt_tag,parameter_type,appid,version_tag,version_time) VALUES
 ('p','ops-release',$1,'1','global','ALL','last',1),('foreign','ops-release','wrong','0','global','other','last',2)`, httpx.LegacySecretPrefix+base64.RawStdEncoding.EncodeToString(sealed)); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`INSERT INTO config_dictionaries(id,namespace,code,name,ext_value1) VALUES
 ('d_relver','platform','releaseVersion','Version','IAC_PARAM(ops-release)'),('d_dis','platform','` + httpx.LegacyDisableUploadSetting + `','Disabled','true');
 INSERT INTO config_labels(id,payload) VALUES
 ('settings','{"appId":"owner","labelName":"部署参数"}');
 INSERT INTO config_items(id,payload) VALUES
 ('secret','{"confId":"settings","key":"TOKEN","type":"pwd","value":"source-secret"}'),
 ('port','{"confId":"settings","key":"PORT","type":"string","value":"8080"}');
 INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,filename,storage_kind,storage_location,source,body,size_bytes) VALUES
 ('` + httpx.LegacyFileScheme + `fixture','owner','owner','template_attachment','config.bin','config.bin','inline','` + httpx.LegacyFileScheme + `fixture','TemplateAttachment',decode('AAECAwQ=','base64'),4);`); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	objects := map[string][]byte{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS fixture:") {
			t.Error("unsigned object request")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		if r.Method == http.MethodPut {
			raw, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
				w.WriteHeader(500)
				return
			}
			objects[r.URL.Path] = raw
			return
		}
		if value, ok := objects[r.URL.Path]; ok && r.Method == http.MethodGet {
			_, _ = w.Write(value)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	store := objectstore.ObjectStore{Endpoint: srv.URL, DefaultBucket: "templates", AccessKey: "fixture", SecretKey: "fixture"}
	mux := http.NewServeMux()
	registerKittingMuxWithSources(mux, db, func(h http.Handler) http.Handler { return h }, nil, nil, contract.StorageSources{Objects: store, CredentialKey: key})
	call := appDeployFixture(t, mux)
	id := call("POST", contract.Prefix+"/save", "owner", `{"amName":"部署模板","amVersion":"1","amType":"app","share":"N","defaultFlageId":"settings","steps":[{"stepType":"sendFile","stepName":"制品","filePath":"`+httpx.LegacyFileScheme+`fixture"}]}`, "200").String("data")
	call("POST", contract.GroupPrefix+"/save", "owner", fmt.Sprintf(`{"groupName":"配置组","groupVersion":"1","serviceName":"service","microService":"api","amMembers":[{"amId":%q,"aliaName":"API"}],"defaultFlageId":"settings"}`, id), "200")
	group := call("POST", contract.GroupPrefix+"/query", "owner", `{}`, "200").Objects("data")[0].String("id")
	export := func(app string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", contract.GroupPrefix+"/export/json", strings.NewReader(fmt.Sprintf(`{"id":%q}`, group)))
		r.Header.Set("appid", app)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	for _, app := range []string{"owner", "foreign"} {
		denied, err := contract.DecodeDocument(export(app).Body.Bytes())
		if err != nil || denied.String("code") != "201" {
			t.Fatal("disabled or cross-environment export was not blocked", app, denied, err)
		}
	}
	if _, err := db.Exec(`UPDATE config_dictionaries SET ext_value1='false', value='false' WHERE namespace='platform' AND code='` + httpx.LegacyDisableUploadSetting + `'`); err != nil {
		t.Fatal(err)
	}
	reply := export("owner")
	manifest, err := contract.DecodeDocument(reply.Body.Bytes())
	if err != nil || reply.Header().Get("Content-Disposition") == "" || strings.Contains(reply.Body.String(), "source-secret") {
		t.Fatal("runtime group export lost metadata or leaked secret", err)
	}
	ref := manifest.Objects("appMemberArray")[0].Objects("steps")[0].String("filePath")
	object, _, _, err := attachment.ParseJSONBundleAttachment(ref)
	if err != nil || !strings.HasPrefix(object, httpx.LegacyTemplateReleaseRoot+"/r-secret/owner/files/") {
		t.Fatal("release dictionary did not select original group export directory", object, err)
	}
	mu.Lock()
	data := string(objects["/templates/"+object])
	objects["/templates/owner/export.json"] = reply.Body.Bytes()
	mu.Unlock()
	if data != string([]byte{0, 1, 2, 3, 4}) {
		t.Fatal("original bytes not uploaded")
	}
	call("POST", contract.SyncPrefix+"/pushModels", "owner", fmt.Sprintf(`{"ids":[%q]}`, id), "200")
	mu.Lock()
	config := string(objects["/templates/"+httpx.LegacyTemplateReleaseRoot+"/r-secret/owner/templates/configs/"+name+".json"])
	mu.Unlock()
	if !strings.Contains(config, `"redacted":true`) || strings.Contains(config, "source-secret") {
		t.Fatal("release config was not sanitized")
	}
	call("POST", contract.GroupPrefix+"/import/json", "owner", `{"jsonPath":"owner/export.json"}`, "201")
	call("POST", contract.GroupPrefix+"/import/json", "foreign", `{"jsonPath":"owner/export.json"}`, "201")
}
