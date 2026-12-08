package delivery

import (
	"encoding/json"
	"hiops/internal/store"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKittingStructureAndModelResolve(t *testing.T) {
	db := isolatedDB(t)
	if _, err := db.Exec(RulesSchema + RepositorySchema + PackageSchema + PackageWorkSchema + KittingWorkSchema); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO ops_project_category_t(projectcode,name) VALUES('retail','零售');
 INSERT INTO legacy_deploy_project(id,name,version) VALUES ('engineering','工程','1.2.3.4'),
 ('engineering-heam','HEAM 工程','1.2.3.4'),('engineering-invalid','隔离工程','1.2.3.4'),
 ('engineering-product','HEAM 产品','1.2.3.4'),('engineering-leaf','HEAM 服务','1.2.3.4'),
 ('engineering-partition','HEAM 分区镜像','1.2.3.4');`); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	file := func(name, data string) {
		t.Helper()
		absolute := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(absolute), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(absolute, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	classic := object{"id": "original", "name": "retail", "version": "1.2.3.4", "kitting_type": "Product",
		"artifactory": []object{
			{"id": "family", "type": "file", "tag_info": "build,s3", "directory": "/build/", "path": "/api/3.1/api.zip"},
			{"id": "engine", "type": "file", "tag_info": "build", "directory": "/build/", "path": "/service/3.1/service.dat"},
		},
	}
	file("1.2.3.4/retail/package.json", document(classic))
	file("1.2.3.4/heam/package.json", `{"KittingID":"product","Type":"Solution","Name":"HEAM","Product":[{"path":"/bundles/worker.zip"}]}`)
	file("1.2.3.4/heam/worker/package.json", `{"KittingID":"worker","Artifacts":[{"path":"/api/2.0/worker.tar","artifact_labels":"build"}]}`)
	file("1.2.3.4/heam/product.json", `{"KittingID":"product","Type":"Product","Product":[{"path":"/nested/worker.zip"}]}`)
	file("1.2.3.4/heam/service.json", `{"KittingID":"service","Type":"unknown","Artifacts":[{"path":"/api/2.0/leaf.tar"}]}`)
	file("1.2.3.4/invalid/package.json", `{"KittingID":"bad","Type":"Product","Product":[{"path":"/../outside.zip"}]}`)
	file("1.2.3.4/partition/package.json", `{"KittingID":"part","Artifacts":[{"Type":"docker-image","path":"/api/1/api.tar","tag_info":"unknown,K8S ARM Image&NZ","microservice_name":"api","name":"core","image_type":"partition","base_image_name":"base","base_image_version":"1"}]}`)
	file("1.2.3.4/partition/runtimes/package.json", `{"KittingID":"runtime","Artifacts":[{"Type":"baseimage","path":"/base.tar","module_name":"runtimes"}]}`)
	file("1.2.3.4/partition/no-manifest/side.txt", "unrelated")
	mux := http.NewServeMux()
	Register(mux, db, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("X-Test-Role") == "viewer" {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			r.Header.Set("userid", "isolated-reviewer")
			next.ServeHTTP(w, r)
		})
	}, Options{VersionSourceDir: root, KittingRegistryURL: "https://example.test", KittingRegistryNamespace: "project"})
	call := func(endpoint string, in object, code string) object {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(document(in)))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		var out object
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil || out["code"] != code {
			t.Fatalf("%s: wanted %s got HTTP %d %s", endpoint, code, w.Code, w.Body)
		}
		return out
	}
	input := object{"projectcode": "retail", "name": "retail", "version": "1.2.3.4", "importType": "local",
		"jsonName": "package.json", "pathPrefix": "destination", "artifactory": classic["artifactory"]}
	foundation := ruleFoundation + "structure"
	call(foundation, input, "200")
	call(foundation, input, "200")
	var first, second string
	query := `SELECT min(metadata->>'byname'),max(metadata->>'byname') FROM ` + store.LegacyTablePrefix + `package_versions WHERE metadata->>'projectcode'='retail'`
	if err := db.QueryRow(query).Scan(&first, &second); err != nil || first != "1.2.3.4(retail)" || second != "1.2.3.4(retail1)" {
		t.Fatalf("generated names %q %q (%v)", first, second, err)
	}
	model := ruleModel + "manage/resolve"
	request := object{"projectId": "engineering", "version": "1.2.3.4", "jsonPath": "1.2.3.4/retail/package.json", "serviceFilters": []string{"api"}}
	viewer := httptest.NewRequest(http.MethodPost, model, strings.NewReader(document(request)))
	viewer.Header.Set("X-Test-Role", "viewer")
	denied := httptest.NewRecorder()
	mux.ServeHTTP(denied, viewer)
	if denied.Code != http.StatusForbidden {
		t.Fatal("viewer resolved an engineering project")
	}
	call(model, request, "200")
	call(model, request, "200")
	call(model, object{"projectId": "engineering-heam", "version": "1.2.3.4", "jsonPath": "1.2.3.4/heam/package.json"}, "200")
	for _, branch := range []struct{ id, name, kind string }{
		{"engineering-product", "product.json", "Product"}, {"engineering-leaf", "service.json", "Service-Product"},
	} {
		reply := call(model, object{"projectId": branch.id, "version": "1.2.3.4", "jsonPath": "1.2.3.4/heam/" + branch.name}, "200")
		if reply["data"].(map[string]any)["type"] != branch.kind {
			t.Fatal(reply)
		}
	}
	call(model, object{"projectId": "engineering-invalid", "version": "1.2.3.4", "jsonPath": "1.2.3.4/invalid/package.json"}, "201")
	call(model, object{"projectId": "engineering-partition", "version": "1.2.3.4", "jsonPath": "1.2.3.4/partition/package.json", "serviceFilters": []string{"api"}}, "200")
	var baseURI, category, scheme string
	var discovered int
	if err := db.QueryRow(`SELECT max(metadata->>'baseImageRepoUrl') FILTER(WHERE metadata->>'requiresRestore'='1'),
 max(metadata->>'packcate') FILTER(WHERE metadata->>'restoreRole'='heam-base-image'),
 count(*) FILTER(WHERE metadata->>'restoreRole'='heam-base-image'),
 max(metadata->>'schematar') FILTER(WHERE metadata->>'requiresRestore'='1')
 FROM `+store.LegacyTablePrefix+`package_items WHERE version_id='engineering-partition'`).Scan(&baseURI, &category, &discovered, &scheme); err != nil ||
		baseURI != "example.test/project/base:1" || category != "Base Image" || discovered != 1 || scheme != "NZ" {
		t.Fatal(baseURI, category, discovered, scheme, err)
	}
	var count int
	var artifact string
	if err := db.QueryRow(`SELECT count(*),max(metadata->>'origpath') FILTER(WHERE metadata->>'type'<>'json')
 FROM `+store.LegacyTablePrefix+`package_items WHERE version_id='engineering'`).Scan(&count, &artifact); err != nil || count != 2 || artifact != "1.2.3.4/retail/build/api/3.1/api.zip" {
		t.Fatalf("classic projection: %d %q (%v)", count, artifact, err)
	}
	if err := db.QueryRow(`SELECT count(*),max(metadata->>'origpath') FILTER(WHERE metadata->>'type'<>'json')
 FROM `+store.LegacyTablePrefix+`package_items WHERE version_id='engineering-heam'`).Scan(&count, &artifact); err != nil || count != 1 || artifact != "1.2.3.4/heam/worker/api/2.0/worker.tar" {
		t.Fatalf("HEAM projection: %d %q (%v)", count, artifact, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM ` + store.LegacyTablePrefix + `package_versions WHERE id='engineering-invalid'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("invalid tree wrote %d records (%v)", count, err)
	}
}
