package legacydelivery

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"liveops/internal/legacyobject"
)

func TestKittingParserMatchesOriginalRows(t *testing.T) {
	db := isolatedDB(t)
	if _, err := db.Exec(RulesSchema + RepositorySchema + PackageSchema + PackageWorkSchema + KittingWorkSchema + PreparationSchema); err != nil {
		t.Fatal(err)
	}
	const classic = `{"id":"classic-id","name":"example","version":"9","origVersion":"9","description":"保留","kitting_type":"0","artifactory":[
 {"id":"A","type":"package","path":"/api/7/api.zip","directory":"/release/","pathname":"api.zip","tag_info":"Bundle&NZ","checksum_sha256":"known","path_type":"obs"},
 {"id":"B","type":"package","path":"/other/7/other.zip","directory":"/release/","pathname":"other.zip","tag_info":"Unknown"}]}`
	const leaf = `{"KittingID":"leaf","KittingName":"工程叶","Version":"4.0","Description":"叶说明","Type":"Ignored",
 "Artifacts":[{"id":"api","Type":"package","path":"bundle/modules/api.zip","version":"7","microservice_name":"api","name":"display","tag_info":"Bundle_NZ","checksum":"known","signature_filepath":"sign/api.sig","module_name":"module","isOnline":true}]}`
	const tree = `{"KittingID":"parent","KittingName":"工程树","Version":"5.0","Description":"树说明","Type":"%KIND%",
 "Product":[{"path":"tree/child.zip"}]}`
	const partition = `{"KittingID":"partition","KittingName":"分区","Version":"8","Artifacts":[{"Type":"docker-image","path":"body/images/core.tar","version":"4","microservice_name":"api","name":"core","image_type":"partition","base_image_name":"runtime","base_image_version":"2"}]}`
	const base = `{"KittingID":"bases","Artifacts":[{"id":"base","Type":"baseimage","path":"body/oci/runtime.tar","name":"runtime","version":"2","tag_info":"ignored"},{"Type":"package","path":"body/ignored.txt","name":"ignored"}]}`
	const custom = `{"id":"custom","name":"example","version":"9","artifactory":[{"type":"docker-image","path":"/api/7/api.tar","directory":"/release/","pathname":"fixtures/api:7","tag_info":"Bundle&NZ","module_name":"prefix:middle/end"}]}`
	const customVariables = `[{"varname":"slug","mapfield":"path","scope":"package","splitrule":"/,1"},
 {"varname":"arch","mapfield":"arm_architecture","scope":"customize"},
 {"varname":"release","mapfield":"origVersion","scope":"version"},
 {"varname":"area","mapfield":"imageOrga","scope":"project"},
 {"varname":"segment","mapfield":"module_name","scope":"package","splitrule":": /,1"}]`
	const build = `{"sources":[],"ignoreds":[]}`
	const subkit = `{"id":"subkit","name":"example","version":"9","origVersion":"9","kitting_type":"1","artifactory":[{"id":"sub-bin","type":"package","directory":"/release/","path":"/api/7/weave.zip","pathname":"weave.zip","sub_kitting_name":"/edge/"},{"id":"sub-image","type":"docker-image","directory":"/release/","path":"/api/7/core.tar","pathname":"fixtures/core:7","sub_kitting_name":"/edge/"}]}`
	const subkitBuild = `{"ignoreds":[],"sources":[{"location":{"uri":"/build/target/images/core.tar"},"root":{"uri":"/edge/"}}]}`
	subkitSlim := strings.TrimSuffix(subkit, "}") + `,"download_mode":"slim","build_config":{"id":"unused","sources":[]}}`
	slim := strings.TrimSuffix(classic, "}") + `,"download_mode":"slim","build_config":{"id":"reduce","sources":[]}}`
	source := t.TempDir()
	put := func(key, data string) {
		t.Helper()
		target := filepath.Join(source, filepath.FromSlash(key))
		if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for key, data := range map[string]string{
		"1.0/example/build.json":                    subkitBuild,
		"1.0/example/custom.json":                   custom,
		"1.0/example/package.json":                  classic,
		"1.0/example/slim/package.json":             slim,
		"1.0/example/slim/reduce/target/build.json": build,
		"1.0/example/reduce/target/build.json":      build,
		"1.0/heam/package.json":                     leaf,
		"1.0/heam/child/package.json":               leaf,
		"1.0/heam/product.json":                     strings.ReplaceAll(tree, "%KIND%", "Product"),
		"1.0/heam/solution.json":                    strings.ReplaceAll(tree, "%KIND%", "Solution"),
	} {
		put(key, data)
	}
	// Only actual legacy storage method reads are available in this fixture.
	// A parser attempt to publish or move an artifact fails the test.
	fixtureObjects := map[string]string{"/source/incoming/package.json": classic,
		"/source/1.0/example/package.json": classic, "/source/source-prefix/1.0/example/reduce/target/build.json": build}
	fixtureObjects["/source/source-prefix/1.0/example/build.json"] = subkitBuild
	fixtureObjects["/source/1.0/heam-baseline/package.json"] = partition
	fixtureObjects["/source/1.0/heam-baseline/a-base/package.json"] = base
	var mu sync.Mutex
	var listRequests []string
	obs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS fixture:") {
			t.Errorf("unexpected parse storage operation %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected read", http.StatusForbidden)
			return
		}
		query := r.URL.Query()
		if query.Get("list-type") == "2" && query.Get("delimiter") == "/" {
			prefix, cursor := query.Get("prefix"), query.Get("continuation-token")
			mu.Lock()
			listRequests = append(listRequests, prefix+"|"+cursor)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/xml")
			const root = "1.0/heam-baseline/"
			var fields string
			switch {
			case prefix == root && cursor == "":
				fields = "<IsTruncated>true</IsTruncated><NextContinuationToken>page-2</NextContinuationToken><CommonPrefixes><Prefix>" + root + "a-base/</Prefix></CommonPrefixes>"
			case prefix == root && cursor == "page-2":
				fields = "<CommonPrefixes><Prefix>" + root + "b-missing/</Prefix></CommonPrefixes><CommonPrefixes><Prefix>" + root + "c-unrelated/</Prefix></CommonPrefixes>"
			case prefix == root+"a-base/" || prefix == root+"b-missing/":
				fields = "<Contents><Key>" + prefix + "package.json</Key><LastModified>2025-01-01T00:00:00Z</LastModified><Size>7</Size></Contents>"
			}
			if !strings.Contains(fields, "<IsTruncated>") {
				fields = "<IsTruncated>false</IsTruncated>" + fields
			}
			fmt.Fprint(w, "<ListBucketResult>"+fields+"</ListBucketResult>")
			return
		}
		mu.Lock()
		data, ok := fixtureObjects[r.URL.Path]
		mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(data))
	}))
	defer obs.Close()
	opts := Options{CredentialKey: strings.Repeat("95", 32), VersionSourceDir: source,
		KittingRegistryURL: "https://registry.example.test", KittingRegistryNamespace: "project"}
	access, err := legacyobject.SealCredential(opts.CredentialKey, "obs/accessKeyId", "fixture")
	if err != nil {
		t.Fatal(err)
	}
	secret, err := legacyobject.SealCredential(opts.CredentialKey, "obs/secretAccesskey", "fixture-secret")
	if err != nil {
		t.Fatal(err)
	}
	setup := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(query, args...); err != nil {
			t.Fatal(err)
		}
	}
	setup(`INSERT INTO ops_obsconfig_t(id,name,host,access_keyid,secret_accesskey,cache_path,created_by)
 VALUES('obs','fixture',$1,$2,$3,'','oracle-user')`, obs.URL, access, secret)
	for family, ruleset := range map[string]string{"foundation": "rules", "model": defaultModelKittingRuleset} {
		setup(`INSERT INTO liveops_path_ruleset(family,id,name,creator,updater) VALUES($1,$2,$2,'fixture','fixture') ON CONFLICT(family,id) DO NOTHING`, family, ruleset)
		setup("DELETE FROM liveops_path_rule WHERE family=$1 AND ruleset_id=$2", family, ruleset)
		setup(`INSERT INTO liveops_path_rule(family,id,ruleset_id,name,obs_rule,variables,creator,updater)
 VALUES($1,$2||'-bundle',$2,'Bundle','out/{slug}/','[{"varname":"slug","mapfield":"path","scope":"package","splitrule":"/,1"}]','fixture','fixture')`, family, ruleset)
	}
	setup(`INSERT INTO ops_project_category_t(projectcode,name,source_obs,source_bucket,rulesetid) VALUES('category','原工程','obs','source','rules')`)
	localMux := http.NewServeMux()
	Register(localMux, db, nil, opts)
	obsMux := http.NewServeMux()
	remote := opts
	remote.VersionSourceDir, remote.VersionSourceBucket = "", "source"
	remote.Storage = legacyobject.ObjectStore{Endpoint: obs.URL, DefaultBucket: "source", AccessKey: "fixture", SecretKey: "fixture-secret"}
	Register(obsMux, db, nil, remote)
	call := func(mux *http.ServeMux, endpoint string, in object, code string) object {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(document(in)))
		r.Header.Set("userid", "oracle-user")
		r.Header.Set("ops-appid", "oracle-app")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var result object
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || result["code"] != code {
			t.Fatalf("%s returned HTTP %d %s, expected code %s", endpoint, w.Code, w.Body.String(), code)
		}
		return result
	}
	original := readKittingOracle(t)
	read := func(id string) (object, []object) {
		t.Helper()
		var raw []byte
		if err := db.QueryRow("SELECT metadata FROM liveops_package_versions WHERE id=$1", id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var version object
		if err := json.Unmarshal(raw, &version); err != nil {
			t.Fatal(err)
		}
		rows, err := db.Query("SELECT metadata FROM liveops_package_items WHERE version_id=$1 ORDER BY sequence_no", id)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var items []object
		for rows.Next() {
			var row object
			if err = rows.Scan(&raw); err != nil {
				t.Fatal(err)
			}
			if err = json.Unmarshal(raw, &row); err != nil {
				t.Fatal(err)
			}
			items = append(items, row)
		}
		if err = rows.Err(); err != nil {
			t.Fatal(err)
		}
		return version, items
	}
	compare := func(caseName, id string) {
		t.Helper()
		version, items := read(id)
		expected := original[caseName]
		if len(expected.Items) != len(items) {
			t.Fatalf("%s item count %d want %d", caseName, len(items), len(expected.Items))
		}
		parityFields := []string{"type", "origpath", "currpath", "name", "fullname", "packcate", "schematar", "version", "serviceName",
			"checksumSha256", "origdirectory", "origpackid", "pathType", "signatureFilepath", "ruleVariable", "iszippack", "baseImageRepoUrl", "imageType"}
		for i, row := range expected.Items {
			for _, key := range parityFields {
				// The Go mover needs an explicit default destination for the
				// unruled manifest. The original row omits the value.
				if key == "currpath" && row["type"] == "json" && row[key] == nil {
					continue
				}
				want, got := str(row[key]), str(items[i][key])
				if key == "ruleVariable" && want != "" {
					wantMap, e1 := decodeDoc(want)
					gotMap, e2 := decodeDoc(got)
					if e1 == nil && e2 == nil && document(wantMap) == document(gotMap) {
						continue
					}
				}
				if got != want {
					t.Errorf("%s row %d %s = %q, want %q", caseName, i, key, got, want)
				}
			}
		}
		if (caseName == "foundation-duplicate" || caseName == "foundation-custom") && str(version["byname"]) != str(expected.Version["byname"]) {
			t.Errorf("%s byname = %q, want %q", caseName, str(version["byname"]), str(expected.Version["byname"]))
		}
		for _, key := range []string{"origid", "name", "description", "version", "origVersion", "status", "operateType"} {
			if str(version[key]) != str(expected.Version[key]) {
				t.Errorf("%s version %s = %q, want %q", caseName, key, str(version[key]), str(expected.Version[key]))
			}
		}
	}
	for _, item := range []struct{ name, data, mode string }{
		{"inline-normal", classic, "local"}, {"inline-slim", slim, "local"}, {"foundation-obs", "", "obs"},
	} {
		in := object{}
		if item.data != "" {
			in, err = decodeDoc(item.data)
			if err != nil {
				t.Fatal(err)
			}
		}
		in["version"], in["projectcode"], in["importType"], in["pathPrefix"], in["jsonName"] = "1.0", "category", item.mode, "source-prefix", "package.json"
		if item.mode == "obs" {
			in["jsonPathOnObs"] = "incoming/package.json"
		}
		out := call(localMux, ruleFoundation+"structure", in, "200")
		compare(item.name, str(out["id"]))
	}
	setup("DELETE FROM liveops_package_versions WHERE metadata->>'projectcode'='category'")
	foundationInput := func(data string) object {
		t.Helper()
		in, err := decodeDoc(data)
		if err != nil {
			t.Fatal(err)
		}
		in["version"], in["projectcode"], in["importType"], in["pathPrefix"], in["jsonName"] =
			"1.0", "category", "local", "source-prefix", "package.json"
		return in
	}
	call(localMux, ruleFoundation+"structure", foundationInput(classic), "200")
	dup := call(localMux, ruleFoundation+"structure", foundationInput(classic), "200")
	compare("foundation-duplicate", str(dup["id"]))
	serialInput := foundationInput(classic)
	serialInput["byname"] = "ignored caller preference"
	itemsToCount := make([]object, 12)
	for i := range itemsToCount {
		name := "serial-" + strconv.Itoa(i)
		itemsToCount[i] = object{"id": name, "type": "file", "directory": "/release/", "path": "/api/7/" + name + ".txt"}
	}
	serialInput["artifactory"] = itemsToCount
	started := time.Now().UnixMilli()
	serial := call(localMux, ruleFoundation+"structure", serialInput, "200")
	finished := time.Now().UnixMilli()
	serialID := str(serial["id"])
	compare("foundation-serial", serialID)
	serialVersion, serialRows := read(serialID)
	if str(serialVersion["byname"]) != "1.0(example2)" {
		t.Fatalf("remark suffix after two versions: %v", serialVersion)
	}
	ordinal := func(raw string, index int) int64 {
		t.Helper()
		if len(raw) <= 13 || raw[13:] != strconv.Itoa(index) {
			t.Fatalf("serial %q does not carry ordinal %d", raw, index)
		}
		n, err := strconv.ParseInt(raw[:13], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	for i, item := range serialRows {
		n := ordinal(str(item["serialNumber"]), i)
		if n < started || n > finished {
			t.Fatalf("invalid Foundation serial timestamp %d", n)
		}
		want := str(original["foundation-serial"].Items[i]["serialNumber"])
		if want != "" {
			ordinal(want, i)
		}
	}
	setup("DELETE FROM liveops_package_versions WHERE metadata->>'projectcode'='category'")
	sub := call(localMux, ruleFoundation+"structure", foundationInput(subkit), "200")
	compare("foundation-subkit", str(sub["id"]))
	call(localMux, ruleFoundation+"structure", foundationInput(subkitSlim), str(original["foundation-subkit-slim-unruled"].Response["code"]))
	setup(`INSERT INTO liveops_path_rule(family,id,ruleset_id,name,obs_rule,swr_rule,variables,creator,updater)
 VALUES('foundation','oracle-slim-fallback','rules','K8S ARM Image','images/{slug}/',
 'registry.example.test/team/core:{slug}','[{"varname":"slug","mapfield":"path","scope":"package","splitrule":"/,1"}]','fixture','fixture')`)
	sub = call(localMux, ruleFoundation+"structure", foundationInput(subkitSlim), "200")
	compare("foundation-subkit-slim", str(sub["id"]))
	setup("DELETE FROM liveops_package_versions WHERE metadata->>'projectcode'='category'")
	foundationRule := strings.ReplaceAll(customVariables, `"imageOrga"`, `"projectcode"`)
	setup(`UPDATE liveops_path_rule SET obs_rule='out/{area}/{arch}/{release}/{segment}/',swr_rule='registry.example.test/{area}/{arch}-{segment}:{release}',variables=$1 WHERE family='foundation' AND name='Bundle'`, foundationRule)
	foundationCustom := foundationInput(custom)
	foundationCustom["origVersion"] = "9"
	customOut := call(localMux, ruleFoundation+"structure", foundationCustom, "200")
	compare("foundation-custom", str(customOut["id"]))
	_, customRows := read(str(customOut["id"]))
	if len(customRows) != 2 || str(customRows[1]["mediumpath"]) != str(original["foundation-custom"].Items[1]["mediumpath"]) {
		t.Fatal("Foundation custom OBS intermediate target differs from original")
	}
	setup(`UPDATE liveops_path_rule SET variables=jsonb_set(variables,'{3,splitrule}','"/,abc"') WHERE family='foundation' AND name='Bundle'`)
	call(localMux, ruleFoundation+"structure", foundationCustom, str(original["foundation-custom-bad-rule"].Response["code"]))
	var customVersions int
	if err := db.QueryRow("SELECT count(*) FROM liveops_package_versions WHERE metadata->>'projectcode'='category'").Scan(&customVersions); err != nil || customVersions != 1 {
		t.Fatalf("Foundation invalid custom rule left a version: %d (%v)", customVersions, err)
	}
	setup("DELETE FROM liveops_package_versions WHERE metadata->>'projectcode'='category'")
	missing, err := decodeDoc(slim)
	if err != nil {
		t.Fatal(err)
	}
	missing["version"], missing["projectcode"], missing["importType"], missing["pathPrefix"], missing["jsonName"] =
		"1.0", "category", "local", "source-prefix", "package.json"
	mu.Lock()
	delete(fixtureObjects, "/source/source-prefix/1.0/example/reduce/target/build.json")
	mu.Unlock()
	call(localMux, ruleFoundation+"structure", missing, str(original["inline-slim-missing-build"].Response["code"]))
	var foundationVersions int
	if err = db.QueryRow("SELECT count(*) FROM liveops_package_versions WHERE metadata->>'projectcode'='category'").Scan(&foundationVersions); err != nil || foundationVersions != 0 {
		t.Fatalf("failed Foundation parse changed versions: %d (%v)", foundationVersions, err)
	}
	for _, item := range []struct {
		name, key string
		mux       *http.ServeMux
	}{
		{"classic", "1.0/example/package.json", localMux}, {"model-obs", "1.0/example/package.json", obsMux},
		{"classic-slim", "1.0/example/package.json", localMux}, {"heam-service", "1.0/heam/package.json", localMux},
		{"heam-product", "1.0/heam/product.json", localMux}, {"heam-solution", "1.0/heam/solution.json", localMux},
	} {
		if item.name == "classic-slim" {
			put(item.key, slim)
		}
		setup("INSERT INTO legacy_deploy_project(id,name,version) VALUES($1,'oracle','1.0')", item.name)
		in := object{"projectId": item.name, "jsonPath": item.key, "version": "1.0", "serviceFilters": []string{"api"}}
		call(item.mux, ruleModel+"manage/resolve", in, "200")
		compare(item.name, item.name)
	}
	for _, item := range []struct{ name, input string }{{"model-subkit", subkit}, {"model-subkit-slim", subkitSlim}} {
		const key = "1.0/example/package.json"
		put(key, item.input)
		setup("INSERT INTO legacy_deploy_project(id,name,version) VALUES($1,'oracle','1.0')", item.name)
		call(localMux, ruleModel+"manage/resolve", object{"projectId": item.name, "jsonPath": key, "version": "1.0", "serviceFilters": []string{"api"}}, "200")
		compare(item.name, item.name)
	}
	setup(`INSERT INTO liveops_path_rule(family,id,ruleset_id,name,obs_rule,variables,creator,updater)
 VALUES('model','oracle-base-image',$1,'Base Image','base/{slug}/','[{"varname":"slug","mapfield":"path","scope":"package","splitrule":"/,1"}]','fixture','fixture')`, defaultModelKittingRuleset)
	for _, caseName := range []string{"heam-obs-bases", "heam-obs-filtered"} {
		setup("INSERT INTO legacy_deploy_project(id,name,version) VALUES($1,'oracle','1.0')", caseName)
		filter := "api"
		if caseName == "heam-obs-filtered" {
			filter = "other"
		}
		call(obsMux, ruleModel+"manage/resolve", object{"projectId": caseName, "jsonPath": "1.0/heam-baseline/package.json", "version": "1.0", "serviceFilters": []string{filter}}, "200")
		compare(caseName, caseName)
	}
	mu.Lock()
	gotListing := strings.Join(listRequests, ",")
	mu.Unlock()
	if gotListing != "1.0/heam-baseline/|,1.0/heam-baseline/|page-2,1.0/heam-baseline/a-base/|,1.0/heam-baseline/b-missing/|,1.0/heam-baseline/c-unrelated/|" {
		t.Fatalf("OBS base discovery requests: %s", gotListing)
	}
	for _, name := range []string{"model-custom", "model-csb-missing"} {
		setup("INSERT INTO legacy_deploy_project(id,name,version) VALUES($1,'oracle','1.0')", name)
	}
	setup(`INSERT INTO liveops_path_ruleset(family,id,name,creator,updater) VALUES('model','custom-rules','oracle-custom','fixture','fixture');
 INSERT INTO legacy_deploy_config(id,type,key_name,value) VALUES('kitting-parameter-source','String','obs.config.from','iac');
 INSERT INTO legacy_deploy_parameter_version(id,key_name,key_value,parameter_type,appid,version_tag,version_time) VALUES
 ('oracle-ruleset','envConfig_ruleSetId','custom-rules','global','oracle-app','last',1),
 ('oracle-registry','envConfig_imageRepo','registry.example.test','global','oracle-app','last',1),
 ('oracle-namespace','envConfig_imageOrga','team-csb','global','oracle-app','last',1),
 ('foreign-namespace','envConfig_imageOrga','foreign','global','other-app','last',2)`)
	setup(`INSERT INTO liveops_path_rule(family,id,ruleset_id,name,obs_rule,swr_rule,variables,creator,updater)
 VALUES('model','oracle-custom-rule','custom-rules','Bundle','out/{area}/{arch}/{release}/{segment}/',
 'registry.example.test/{area}/{arch}-{segment}:{release}',$1,'fixture','fixture')`, customVariables)
	customInput := object{"projectId": "model-custom", "jsonPath": "1.0/example/custom.json", "version": "1.0", "serviceFilters": []string{"api"}}
	call(localMux, ruleModel+"manage/resolve", customInput, "200")
	compare("model-custom", "model-custom")
	_, ruleItems := read("model-custom")
	if len(ruleItems) != 2 || str(ruleItems[1]["mediumpath"]) != str(original["model-custom"].Items[1]["mediumpath"]) {
		t.Fatal("custom OBS intermediate target differs from original")
	}
	call(localMux, ruleModel+"manage/resolve", customInput, "200")
	compare("model-custom", "model-custom")
	setup("UPDATE liveops_path_rule SET variables=jsonb_set(variables,'{3,splitrule}','\"/,abc\"') WHERE id='oracle-custom-rule'")
	bad := call(localMux, ruleModel+"manage/resolve", customInput, "201")
	if str(original["model-custom-bad-rule"].Response["error"]) == "" || !strings.Contains(str(bad["message"]), "拆分") {
		t.Fatal(bad)
	}
	compare("model-custom", "model-custom")
	setup("DELETE FROM legacy_deploy_parameter_version WHERE id='oracle-ruleset'")
	customInput["projectId"] = "model-csb-missing"
	bad = call(localMux, ruleModel+"manage/resolve", customInput, "201")
	if str(bad["message"]) != str(original["model-csb-missing"].Response["error"]) {
		t.Fatal(bad)
	}
	setup(`UPDATE legacy_deploy_config SET value='local' WHERE id='kitting-parameter-source';
 INSERT INTO legacy_deploy_config(id,type,key_name,value) VALUES
 ('local-ruleset','String','envConfig_ruleSetId','custom-rules'),
 ('local-repository','String','envConfig_imageRepo','registry.example.test'),
 ('local-namespace','String','envConfig_imageOrga','team-csb');`)
	setup(`UPDATE liveops_path_rule SET variables=$1 WHERE id='oracle-custom-rule'`, customVariables)
	customInput["projectId"] = "model-custom"
	call(localMux, ruleModel+"manage/resolve", customInput, "200")
	compare("model-custom", "model-custom")
	setup("DELETE FROM legacy_deploy_config WHERE id='kitting-parameter-source'")
	put("1.0/example/package.json", classic)
	in := object{"projectId": "classic", "jsonPath": "1.0/example/package.json", "version": "1.0", "serviceFilters": []string{"other"}}
	call(localMux, ruleModel+"manage/resolve", in, "200")
	_, items := read("classic")
	if len(items) != 2 || items[1]["origpackid"] != "B" {
		t.Fatalf("replacement did not apply changed filters: %v", items)
	}
	// Force a DB constraint failure after the old items are deleted. The
	// replacement transaction must restore both existing version and items.
	setup(`ALTER TABLE liveops_package_items ADD CONSTRAINT oracle_reject_first_artifact
 CHECK (version_id<>'classic' OR coalesce(metadata->>'origpackid','')<>'A')`)
	in["serviceFilters"] = []string{"api"}
	call(localMux, ruleModel+"manage/resolve", in, "201")
	_, preserved := read("classic")
	if document(items) != document(preserved) {
		t.Fatalf("failed replacement modified catalog: %v", preserved)
	}
	setup("INSERT INTO liveops_package_work(item,field,kind,source_path) SELECT id,'iscurrpackexist','check','reference' FROM liveops_package_items WHERE version_id='classic' AND sequence_no=2")
	call(localMux, ruleModel+"manage/resolve", in, "201")
}

type kittingOracleCase struct {
	Response object
	Version  object
	Items    []object
}

func readKittingOracle(t *testing.T) map[string]kittingOracleCase {
	t.Helper()
	path := os.Getenv("LIVEOPS_KITTING_ORACLE_ROWS")
	if path == "" {
		path = filepath.Join("testdata", "kitting-parse-reference.tsv")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	result := make(map[string]kittingOracleCase)
	s := bufio.NewScanner(f)
	for s.Scan() {
		text := strings.TrimPrefix(s.Text(), "ORACLE ")
		name, encoded, found := strings.Cut(text, " ")
		var row kittingOracleCase
		if !found || json.Unmarshal([]byte(encoded), &row) != nil {
			t.Fatalf("invalid oracle output for %q", name)
		}
		result[name] = row
	}
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}
