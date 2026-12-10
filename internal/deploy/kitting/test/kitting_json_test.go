package kitting_test

import (
	"encoding/xml"
	"fmt"
	"hiops/internal/httpx"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/objectstore"

	"hiops/internal/deploy/attachment"
	"hiops/internal/deploy/contract"
)

func TestAppModelOriginalKittingJSONScopesAndBytes(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(configcenter.DictionarySchema + configcenter.UnifiedDictionarySchema + configcenter.Schema + `
INSERT INTO config_dictionaries(id,namespace,code,name,ext_value1) VALUES ('d_kit','platform','kittingBucket','齐套桶','kit');`); err != nil {
		t.Fatal(err)
	}
	const release = "r9"
	const dir = release + "/templates/"
	const model = `{"appId":"owner","amId":"one","amName":"单模板","amVersion":"1","amType":"app","steps":[{"stepType":"sendFile","stepName":"制品","filePath":"previous","kittingFile":"/ready.bin"},{"stepType":"sendFile","stepName":"三方","filePath":"S3File:third_party/lib.bin"}],"configData":{"confId":"label","labelName":"标签","configs":[{"key":"PORT","type":"string","value":"8080"},{"key":"TOKEN","type":"pwd","redacted":true}]}}`
	objects := map[string]string{dir + "one.json": model, release + "/templates/package/ready.bin": "\x00\x01\x02", "third_party/lib.bin": "third party bytes"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS fixture:") || !strings.HasPrefix(r.URL.Path, "/kit/") {
			t.Error("unexpected method, signature or bucket")
			http.Error(w, "invalid", http.StatusBadRequest)
			return
		}
		if r.URL.Query().Get("list-type") != "" {
			if r.URL.Query().Get("prefix") != dir {
				t.Error("incorrect original catalog directory")
			}
			_, _ = fmt.Fprint(w, "<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>")
			_ = xml.EscapeText(w, []byte(dir+"one.json"))
			_, _ = fmt.Fprint(w, "</Key></Contents></ListBucketResult>")
			return
		}
		if value, found := objects[strings.TrimPrefix(r.URL.Path, "/kit/")]; found {
			_, _ = fmt.Fprint(w, value)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	root := t.TempDir()
	for _, name := range []string{"r9/templates", "r9/special/third_party"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	kitPayload := `{"appId":"owner","amId":"second","amName":"本地齐套","amVersion":"1","amType":"app","steps":[{"stepType":"sendFile","stepName":"三方字节","filePath":"third_party:/mounted.bin"}]}`
	if err := os.WriteFile(filepath.Join(root, "r9/templates/second.json"), []byte(kitPayload), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "r9/special/third_party/mounted.bin"), []byte("mounted artifact"), 0600); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	store := objectstore.ObjectStore{Endpoint: server.URL, DefaultBucket: "standard", AccessKey: "fixture", SecretKey: "fixture"}
	registerKittingMuxWithSources(mux, db, func(h http.Handler) http.Handler { return h }, nil, nil, contract.StorageSources{Objects: store, KittingKitRoot: root})
	call := appDeployFixture(t, mux)
	call("GET", contract.SyncPrefix+"/kitting/r9", "owner", "", "200")
	call("GET", contract.SyncPrefix+"/kitting/r9", "foreign", "", "201")
	const request = `{"jsonPath":"r9/templates/one.json","bucket":"kit"}`
	call("POST", contract.SyncPrefix+"/importJson", "foreign", request, "201")
	call("POST", contract.SyncPrefix+"/importJson", "owner", `{"jsonPath":"r9/templates/one.json","bucket":"kit","kittingVersion":"wrong"}`, "201")
	call("POST", contract.SyncPrefix+"/importJson", "owner", `{"jsonPath":"r9/templates/one.json","bucket":"physical-other-bucket"}`, "201")
	call("POST", contract.SyncPrefix+"/importJson", "owner", `{"jsonPath":"r9/templates/iac/one.json","bucket":"kit"}`, "201")
	if got := call("POST", contract.SyncPrefix+"/importJson", "owner", request, "200"); contract.ObjectField(got, "data").String("id") != "one" {
		t.Fatal(got)
	}
	call("POST", contract.SyncPrefix+"/importJson", "owner", request, "200")
	call("POST", contract.FilePrefix+"/upLoadAppModel/json", "owner", request, "201")
	call("PUT", contract.SyncPrefix+"/importKitting", "owner", `{"version":"r9","modelIds":["second"],"storageType":"`+httpx.LegacyStorageTypeMount+`","prefixPath":"../outside"}`, "201")
	for i := 0; i < 2; i++ {
		call("PUT", contract.SyncPrefix+"/importKitting", "owner", `{"version":"r9","modelIds":["second"],"storageType":"`+httpx.LegacyStorageTypeMount+`","prefixPath":"r9/special"}`, "200")
	}
	for id, expected := range map[string][]string{"one": {"\x00\x01\x02", "third party bytes"}, "second": {"mounted artifact"}} {
		r := httptest.NewRequest("POST", contract.FilePrefix+"/downLoadAppModel", strings.NewReader(fmt.Sprintf(`{"amId":%q}`, id)))
		r.Header.Set("appid", "owner")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		archive, err := attachment.ReadTemplateArchive(w.Body.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		for i, step := range archive.Doc.Objects("steps") {
			if got := string(archive.Files[step.String("filePath")]); got != expected[i] {
				t.Fatal("wrong round-trip artifact", id, i, got)
			}
		}
	}
	var values int
	if err := db.QueryRow(`SELECT count(*) FROM legacy_config_center_docs WHERE kind='ops_configparams_t' AND payload->>'confId'='label' AND payload->>'key'='PORT' AND payload->>'value'='8080'`).Scan(&values); err != nil || values != 1 {
		t.Fatal(values, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM legacy_config_center_docs WHERE kind='ops_configparams_t' AND payload->>'confId'='label' AND payload->>'key'='TOKEN'`).Scan(&values); err != nil || values != 0 {
		t.Fatal(values, err)
	}
}
