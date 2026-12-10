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

func TestAppModelKittingCatalogAndImport(t *testing.T) {
	db := modelDB(t)
	if _, err := db.Exec(configcenter.SplitSchema); err != nil {
		t.Fatal(err)
	}
	const root = "release-v1/templates/"
	const child = `{"appId":"owner","amId":"core","amName":"齐套依赖","amVersion":"1","amType":"app","defaultFlageId":"settings",
"steps":[{"stepType":"startStep","stepName":"开始"},{"stepType":"sendFile","stepName":"附件","filePath":"previous","kittingFile":"config/source.txt"}],"configData":{"confId":"settings","appId":"owner","labelName":"齐套配置",
"configs":[{"name":"端口","key":"PORT","type":"string","value":"8080"}]}}`
	group := `{"appId":"owner","id":"paired","groupName":"齐套运行组","groupVersion":"1","serviceName":"service","microService":"api",
"amMembers":[{"amId":"core","aliaName":"API"}],"appMemberArray":[` + child + `]}`
	files := map[string]string{
		root + "cluster/group.json":                      group,
		"release-v1/templates/package/config/source.txt": "object artifact fixture",
		"release-v1/templates/iac/ignored.json":          `{"appId":"owner","amId":"iac-ignored","amName":"不可读取IaC","amVersion":"1","amType":"app"}`,
		root + "foreign.json":                            `{"appId":"other","amId":"private","amName":"不可输出","amVersion":"1","amType":"app"}`,
		root + "unselected.json":                         `{"appId":"owner","amId":"extra","amName":"未选模板","amVersion":"1","amType":"app","steps":[{"stepType":"startStep","stepName":"开始"}]}`,
	}
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS test:") {
			t.Error("expected a signed object request")
			http.Error(w, "", 400)
			return
		}
		if r.URL.Query().Get("list-type") != "" {
			if r.URL.Path != "/kit/" {
				t.Error("catalog used the default bucket instead of the kitting bucket")
			}
			prefix := r.URL.Query().Get("prefix")
			_, _ = fmt.Fprint(w, "<ListBucketResult><IsTruncated>false</IsTruncated>")
			if prefix == root {
				_, _ = fmt.Fprintf(w, "<CommonPrefixes><Prefix>%scluster/</Prefix></CommonPrefixes>", root)
				_, _ = fmt.Fprintf(w, "<CommonPrefixes><Prefix>%spackage/</Prefix></CommonPrefixes>", root)
				_, _ = fmt.Fprintf(w, "<CommonPrefixes><Prefix>%siac/</Prefix></CommonPrefixes>", root)
			}
			for key := range files {
				suffix, ok := strings.CutPrefix(key, prefix)
				if !ok || strings.Contains(suffix, "/") {
					continue
				}
				_, _ = fmt.Fprint(w, "<Contents><Key>")
				_ = xml.EscapeText(w, []byte(key))
				_, _ = fmt.Fprint(w, "</Key></Contents>")
			}
			_, _ = fmt.Fprint(w, "</ListBucketResult>")
			return
		}
		if raw, ok := files[strings.TrimPrefix(r.URL.Path, "/kit/")]; ok {
			_, _ = fmt.Fprint(w, raw)
			return
		}
		http.NotFound(w, r)
	}))
	defer remote.Close()
	m := http.NewServeMux()
	store := objectstore.ObjectStore{Endpoint: remote.URL, DefaultBucket: "ordinary", AccessKey: "test", SecretKey: "test-secret"}
	registerKittingMuxWithSources(m, db, func(h http.Handler) http.Handler { return h }, nil, nil, contract.StorageSources{Objects: store, KittingBucket: "kit"})
	call := appDeployFixture(t, m)
	const readPath = contract.SyncPrefix + "/kitting/release-v1"
	list := call("GET", readPath, "owner", "", "200")
	if rows := contract.ObjectField(list, "data").Objects("owner"); len(rows) != 2 || strings.Contains(fmt.Sprint(list), "不可输出") || strings.Contains(fmt.Sprint(list), "齐套依赖") || strings.Contains(fmt.Sprint(list), "不可读取IaC") {
		t.Fatal(list)
	}
	call("GET", readPath+"?storageType="+httpx.LegacyStorageTypeMount, "owner", "", "201")
	call("PUT", contract.SyncPrefix+"/importKitting", "owner", `{"version":"release-v1","groupIds":["missing"]}`, "201")
	call("PUT", contract.SyncPrefix+"/importKitting", "owner", `{"version":"release-v1","modelIds":["private"]}`, "201")
	call("PUT", contract.SyncPrefix+"/importKitting", "owner", `{"version":"release-v1","modelIds":["core"]}`, "201")
	const request = `{"version":"release-v1","groupIds":["paired"]}`
	for i := 0; i < 2; i++ {
		out := call("PUT", contract.SyncPrefix+"/importKitting", "owner", request, "200")
		if rows := contract.ObjectField(out, "data").Objects("owner"); len(rows) != 1 || rows[0].String("id") != "paired" {
			t.Fatal(out)
		}
	}
	if list := call("POST", contract.Prefix+"/query", "owner", `{}`, "200").Objects("data"); len(list) != 1 || list[0].String("amId") != "core" {
		t.Fatal(list)
	}
	if rows := call("POST", contract.GroupPrefix+"/query", "owner", `{}`, "200").Objects("data"); len(rows) != 1 || rows[0].String("id") != "paired" {
		t.Fatal(rows)
	}
	if value := call("POST", contract.DeployPrefix+"/queryConfigs", "owner", `{"queryType":"configs","confId":"settings"}`, "200").Objects("data")[0].Objects("configs")[0].String("value"); value != "8080" {
		t.Fatal(value)
	}
	req := httptest.NewRequest("POST", contract.FilePrefix+"/downLoadAppModel", strings.NewReader(`{"amId":"core"}`))
	req.Header.Set("appid", "owner")
	w := httptest.NewRecorder()
	m.ServeHTTP(w, req)
	archive, err := attachment.ReadTemplateArchive(w.Body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	entry := archive.Doc.Objects("steps")[1].String("filePath")
	if string(archive.Files[entry]) != "object artifact fixture" {
		t.Fatal("imported object-store package attachment was not exported")
	}
}

func TestAppModelKitMountKittingAttachment(t *testing.T) {
	db := modelDB(t)
	source := t.TempDir()
	version := filepath.Join(source, "r1", "templates")
	for _, dir := range []string{"nested", "iac", "package/assets", "../third_party"} {
		if err := os.MkdirAll(filepath.Join(version, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	const plan = `{"appId":"owner","amId":"with-file","amName":"齐套文件","amVersion":"1","amType":"app",
"steps":[{"stepType":"sendFile","stepName":"分发","kittingFile":"/assets/config.txt","filePath":"old"},{"stepType":"sendFile","stepName":"分发三方附件","filePath":"third_party:/shared.txt"}]}`
	if err := os.WriteFile(filepath.Join(version, "nested/plan.json"), []byte(plan), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(version, "iac/external.json"), []byte(`{"appId":"owner","amId":"iac-ext","amName":"外部IaC","amVersion":"1","amType":"app"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(version, "package/assets/config.txt"), []byte("original package content"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(version, "../third_party/shared.txt"), []byte("third-party artifact"), 0600); err != nil {
		t.Fatal(err)
	}
	other := strings.Replace(plan, "/assets/config.txt", "/assets/missing.txt", 1)
	other = strings.ReplaceAll(other, "with-file", "missing")
	if err := os.WriteFile(filepath.Join(version, "missing.json"), []byte(other), 0600); err != nil {
		t.Fatal(err)
	}
	m := http.NewServeMux()
	registerKittingMuxWithSources(m, db, func(h http.Handler) http.Handler { return h }, nil, nil, contract.StorageSources{KittingKitRoot: source})
	call := appDeployFixture(t, m)
	query := call("GET", contract.SyncPrefix+"/kitting/r1?storageType="+httpx.LegacyStorageTypeMount, "owner", "", "200")
	if got := contract.ObjectField(query, "data").Objects("owner"); len(got) != 2 {
		t.Fatal(query)
	}
	call("GET", contract.SyncPrefix+"/kitting/r1?storageType="+httpx.LegacyStorageTypeMount, "foreign", "", "201")
	call("PUT", contract.SyncPrefix+"/importKitting", "owner", `{"version":"r1","storageType":"`+httpx.LegacyStorageTypeMount+`","modelIds":["missing","with-file"]}`, "201")
	if rows := call("POST", contract.Prefix+"/query", "owner", `{}`, "200").Objects("data"); len(rows) != 0 {
		t.Fatal(rows)
	}
	call("PUT", contract.SyncPrefix+"/importKitting", "owner", `{"version":"r1","storageType":"`+httpx.LegacyStorageTypeMount+`","modelIds":["with-file"]}`, "200")

	req := httptest.NewRequest("POST", contract.FilePrefix+"/downLoadAppModel", strings.NewReader(`{"amId":"with-file"}`))
	req.Header.Set("appid", "owner")
	w := httptest.NewRecorder()
	m.ServeHTTP(w, req)
	archive, err := attachment.ReadTemplateArchive(w.Body.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	key := archive.Doc.Objects("steps")[0].String("filePath")
	if got := string(archive.Files[key]); got != "original package content" {
		t.Fatal(got)
	}
	third := archive.Doc.Objects("steps")[1].String("filePath")
	if got := string(archive.Files[third]); got != "third-party artifact" {
		t.Fatal(got)
	}
}
