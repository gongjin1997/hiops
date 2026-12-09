package delivery

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/objectstore"
)

func TestPackageCatalogVersionItemsAndStatistics(t *testing.T) {
	db := isolatedDB(t)
	if _, e := db.Exec(RulesSchema + RepositorySchema + UnifiedArtifactRulesSchema + PackageSchema + PackageWorkSchema); e != nil {
		t.Fatal(e)
	}
	_, e := db.Exec("INSERT INTO ops_project_category_t(projectcode,name) VALUES('retail','零售')")
	if e != nil {
		t.Fatal(e)
	}
	m := http.NewServeMux()
	Register(m, db, nil)
	call := func(method, url string, in object, success bool) object {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, url, strings.NewReader(document(in)))
		r.Header.Set("userid", "local-reviewer")
		m.ServeHTTP(w, r)
		var v object
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &v) != nil || (v["code"] == "200") != success {
			t.Fatalf("%s %s: %s", method, url, w.Body.String())
		}
		return v
	}
	const base = ruleFoundation
	source := object{"version": object{"id": "supplied", "version": "1.0.0", "name": "release", "projectcode": "retail", "pathPrefix": "old/"}, "data": []object{
		{"id": "foreign", "type": "archive", "currpath": "old/api.tar", "packcate": "-1", "serialNumber": "2", "iscurrpackexist": "3", "isorigpackexist": "1"},
		{"type": "docker-image", "mediumpath": "old/image.tgz", "currpath": "registry/api", "packcate": "image", "serialNumber": "1", "iscurrpackexist": "2", "isorigpackexist": "0"},
	}}
	id := call("POST", base+"importdbjson", source, true)["id"].(string)
	if len(id) != 32 || id == "supplied" {
		t.Fatal(id)
	}
	queried := call("GET", base+"query?id="+id+"&pageSize=1", nil, true)
	if queried["pageInfo"].(map[string]any)["total"] != float64(1) || queried["data"].([]any)[0].(map[string]any)["createdBy"] != "local-reviewer" {
		t.Fatal(queried)
	}
	if res := call("POST", base+"package-version", object{"name": "零售"}, true); len(res["data"].([]any)) != 1 {
		t.Fatal(res)
	}
	call("POST", base+"package-version", object{"name": "missing"}, false)
	files := call("POST", base+"package-json", object{"name": "release", "version": "1.0.0", "tagInfos": []string{"image"}}, true)["data"].([]any)
	if len(files) != 1 || files[0].(map[string]any)["origpath"] != "old/image.tgz" {
		t.Fatal(files)
	}
	call("POST", base+"package-json", object{"version": "absent"}, false)
	list := call("POST", base+"items-query", object{"projectid": id, "fileName": "api[.]tar", "pageSize": 1}, true)
	if list["pageInfo"].(map[string]any)["total"] != float64(1) || list["data"].([]any)[0].(map[string]any)["id"] == "foreign" {
		t.Fatal(list)
	}
	model := ruleModel + "pacakge/"
	before := call("GET", model+"checkstatus?projectId="+id, nil, true)["data"].(map[string]any)
	move := call("GET", model+"statistatus?projectId="+id, nil, true)["data"].(map[string]any)
	if before["unexist"] != float64(1) || before["exist"] != float64(1) || move["moving"] != float64(1) || move["waiting"] != float64(1) || move["noPackcate"] != float64(1) {
		t.Fatal(before, move)
	}
	page := call("GET", model+"query?projectId="+id+"&pageSize=1&pageNum=2", nil, true)["data"].(map[string]any)
	if page["total"] != float64(2) || page["totalPage"] != float64(2) || len(page["list"].([]any)) != 1 {
		t.Fatal(page)
	}
	call("POST", base+"update", object{"id": id, "version": "1.1", "pathPrefix": "../../escape"}, false)
	call("POST", base+"update", object{"id": id, "version": "1.1", "pathPrefix": "/new"}, true)
	files = call("POST", base+"package-json", object{"version": "1.1"}, true)["data"].([]any)
	for _, v := range files {
		item := v.(map[string]any)
		if !strings.HasPrefix(item["origpath"].(string), "new/") || item["isorigpackexist"] != "-1" {
			t.Fatal(item)
		}
		if item["packcate"] == "-1" && (item["currpath"] != "new/api.tar" || item["iscurrpackexist"] != "-1") {
			t.Fatal(item)
		}
	}
	call("POST", base+"importdbjson", object{"version": object{"name": "rolled-back"}, "data": []any{object{}, "bad-record"}}, false)
	if res := call("GET", base+"query?name=rolled-back", nil, true)["pageInfo"].(map[string]any); res["total"] != float64(0) {
		t.Fatal(res)
	}
	call("POST", base+"delete", object{"id": id}, true)
	if stats := call("GET", model+"statistatus?projectId="+id, nil, true)["data"].(map[string]any); stats["total"] != float64(0) {
		t.Fatal(stats)
	}
}
func TestPackageDefinitionSelectionByVersion(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{"2.0/catalog/catalog-spec.json", "2.0/catalog/other.txt", "2.0/worker/package-amd64.json", "2.0/empty/x.json", "2.0/catalog/nested/catalog-hidden.json", "2.0/package-root.json"} {
		p := filepath.Join(root, f)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSuffix(r.URL.Path, "/") != "/versions" || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS test:") {
			w.WriteHeader(401)
			return
		}
		p := r.URL.Query().Get("prefix")
		w.Header().Set("Content-Type", "application/xml")
		switch p {
		case "2.0/":
			w.Write([]byte("<ListBucketResult><IsTruncated>false</IsTruncated><CommonPrefixes><Prefix>2.0/worker/</Prefix></CommonPrefixes><CommonPrefixes><Prefix>2.0/catalog/</Prefix></CommonPrefixes></ListBucketResult>"))
		case "2.0/worker/", "2.0/catalog/":
			name := "catalog-spec.json"
			if strings.HasSuffix(p, "worker/") {
				name = "package-amd64.json"
			}
			w.Write([]byte("<ListBucketResult><IsTruncated>false</IsTruncated><Contents><Key>" + p + name + "</Key></Contents></ListBucketResult>"))
		default:
			w.Write([]byte("<ListBucketResult><IsTruncated>false</IsTruncated></ListBucketResult>"))
		}
	}))
	defer store.Close()
	for _, opts := range []Options{{VersionSourceDir: root}, {VersionSourceBucket: "versions", Storage: objectstore.ObjectStore{Endpoint: store.URL, AccessKey: "test", SecretKey: "fixture"}}} {
		m := http.NewServeMux()
		registerPackageDefinitions(m, nil, opts)
		hit := func(v string) result {
			t.Helper()
			w := httptest.NewRecorder()
			m.ServeHTTP(w, httptest.NewRequest("POST", packageDefinitionPath, strings.NewReader(document(object{"version": v, "projectId": "engineering"}))))
			var out result
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			return out
		}
		out := hit("2.0")
		if out.Code != "200" || len(out.Data.([]any)) != 2 || !strings.Contains(document(out.Data), "2.0/catalog/catalog-spec.json") || !strings.Contains(document(out.Data), "2.0/worker/package-amd64.json") {
			t.Fatal(out)
		}
		for _, invalid := range []string{"empty", "../outside", ""} {
			if reply := hit(invalid); reply.Code == "200" {
				t.Fatal(invalid, reply)
			}
		}
	}
}
