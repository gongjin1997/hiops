package artifact_test

import (
	"encoding/json"
	"hiops/internal/recordformat"
	"hiops/internal/store"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
)

// Both original services have a path-rule controller; their identifiers, rows,
// wire envelopes and object-source settings are independent.
func TestArtifactRuleAndRepositoryLifecycle(t *testing.T) {
	db := isolatedDB(t)
	if _, err := db.Exec(artifact.RulesSchema + artifact.RepositorySchema + artifact.UnifiedArtifactRulesSchema + store.EnvTableRenamesDDL); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	entry := wire.Object{"name": "remote", "nameCn": "制品", "storageRule": "images/{version}", "registryRule": "repo/{version}", "variable": []any{}}
	raw, _ := json.Marshal(wire.Object{"data": wire.Object{"list": []wire.Object{entry}}})
	if err := os.WriteFile(filepath.Join(root, "rules.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	var accessed bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/artifacts/rules.json" || r.Method != "GET" || !strings.HasPrefix(r.Header.Get("Authorization"), "AWS integration:") {
			http.Error(w, "invalid object request", 400)
			return
		}
		accessed = true
		_ = json.NewEncoder(w).Encode(wire.Object{"data": []wire.Object{entry}})
	}))
	defer upstream.Close()
	mux := http.NewServeMux()
	registerArtifactMux(mux, db, wire.Options{VersionSourceDir: root, CredentialKey: strings.Repeat("13", 32)})
	hit := func(method, path string, in any) wire.Object {
		t.Helper()
		var body string
		if in != nil {
			raw, _ := json.Marshal(in)
			body = string(raw)
		}
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("userid", "tester")
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatal(path, w.Code, w.Body.String())
		}
		var out wire.Object
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(path, err)
		}
		return out
	}
	ok := func(out wire.Object) wire.Object {
		t.Helper()
		if out["code"] != "200" {
			t.Fatal(out)
		}
		return out
	}
	rejected := func(out wire.Object) {
		t.Helper()
		if out["code"] == "200" {
			t.Fatalf("unexpected business success: %#v", out)
		}
	}
	storeInput := wire.Object{"name": "仓库", "host": upstream.URL, "accessKeyId": "integration", "secretAccesskey": "integration-test-secret"}
	store := ok(hit("POST", wire.FoundationAPI+"obsconfig/save", storeInput))["data"].(map[string]any)
	if store["accessKeyId"] != wire.MaskedStorageKey || store["secretAccesskey"] != wire.MaskedStorageKey {
		t.Fatal("secret in repository response")
	}
	storeID := store["id"].(string)
	stored, err := artifact.LoadRepository(t.Context(), db, strings.Repeat("13", 32), storeID)
	if err != nil || stored.Store.SecretKey != "integration-test-secret" {
		t.Fatal("encrypted repository not readable", err)
	}
	if _, err = artifact.LoadRepository(t.Context(), db, strings.Repeat("14", 32), storeID); err == nil {
		t.Fatal("wrong encryption key worked")
	}
	store["name"] = "仓库2"
	ok(hit("POST", wire.FoundationAPI+"obsconfig/update", store))
	if list := ok(hit("POST", wire.FoundationAPI+"obsconfig/query", wire.Object{"id": storeID})); len(list["data"].([]any)) != 1 {
		t.Fatal(list)
	}
	for _, prefix := range []string{wire.RuleModelPrefix, wire.RuleFoundationPrefix} {
		read := "GET"
		del := "DELETE"
		query := "?pageNum=1&pageSize=15"
		if prefix == wire.RuleFoundationPrefix {
			read = "POST"
			del = "POST"
			query = ""
		}
		list := func(kind, filter string, body wire.Object) []any {
			t.Helper()
			sep := "&"
			if query == "" {
				sep = "?"
			}
			res := ok(hit(read, prefix+kind+"/query"+query+sep+filter, body))
			if prefix == wire.RuleModelPrefix {
				return res["data"].(map[string]any)["list"].([]any)
			}
			return res["data"].([]any)
		}
		remove := func(kind, id string) wire.Object {
			if prefix == wire.RuleModelPrefix {
				return hit(del, prefix+kind+"/delete/"+id, nil)
			}
			return hit(del, prefix+kind+"/delete", wire.Object{"id": id})
		}
		set := wire.Object{"name": "测试规则", "description": "备注"}
		ok(hit("POST", prefix+"ruleset/save", set))
		rejected(hit("POST", prefix+"ruleset/save", set))
		sets := list("ruleset", "name=测试规则", nil)
		if len(sets) != 1 {
			t.Fatal(sets)
		}
		id := sets[0].(map[string]any)["id"].(string)
		set["id"] = id
		set["description"] = "新说明"
		ok(hit("POST", prefix+"ruleset/update", set))
		rule := wire.Object{"rulesetid": id, "name": "base", "nameCn": "基础", "storageRule": "images/{version}", "registryRule": "repo/{version}", "variable": []wire.Object{{"varname": "version", "mapfield": "tag"}}}
		ok(hit("POST", prefix+"rules/save", rule))
		rejected(hit("POST", prefix+"rules/save", rule))
		rule["nameCn"] = "更新"
		rows := list("rules", "rulesetid="+id, nil)
		if len(rows) != 1 {
			t.Fatal(rows)
		}
		row := rows[0].(map[string]any)
		if len(row["variableObjects"].([]any)) != 1 {
			t.Fatal(row)
		}
		rule["id"] = row["id"]
		ok(hit("POST", prefix+"rules/update", rule))
		badRule := wire.Object{"name": "", "nameCn": "名称", "storageRule": "x", "registryRule": "y"}
		goodRule := wire.Object{"name": "extra", "nameCn": "额外", "storageRule": "x", "registryRule": "y"}
		rejected(hit("POST", prefix+"rules/import", wire.Object{"rulesetid": id, "importType": "json", "data": []wire.Object{goodRule, badRule}}))
		if len(list("rules", "rulesetid="+id, nil)) != 1 {
			t.Fatal("partly saved failed import")
		}
		res := ok(hit("POST", prefix+"rules/import", wire.Object{"rulesetid": id, "importType": "json", "data": []wire.Object{rule, goodRule}}))
		if prefix == wire.RuleFoundationPrefix && len(res["repeatRules"].([]any)) != 1 {
			t.Fatal(res)
		}
		local := wire.Object{"rulesetid": id, "importType": httpx.LegacyStoreType, recordformat.V1().Template.Manifest: "rules.json", httpx.LegacyFieldStoreConfigID: storeID, "bucketName": "artifacts"}
		ok(hit("POST", prefix+"rules/import", local))
		if len(list("rules", "rulesetid="+id, nil)) != 3 {
			t.Fatal("expected three persisted rules")
		}
		if prefix == wire.RuleFoundationPrefix {
			cs := wire.Object{"name": "交付分类", "imageRepo": "images", "imageOrga": "apps", "sourceBucket": "src", "targetBucket": "dst", httpx.LegacyFieldSourceStore: storeID, httpx.LegacyFieldTargetStore: storeID, "rulesetid": id}
			c := ok(hit("POST", wire.FoundationAPI+"project/category-save", cs))["data"].(map[string]any)
			cs["projectcode"] = c["projectcode"]
			if c[httpx.LegacyFieldSourceStoreName] != "仓库2" || c["rulesetName"] != "测试规则" {
				t.Fatal(c)
			}
			cs["description"] = "更新说明"
			ok(hit("POST", wire.FoundationAPI+"project/category-update", cs))
			if got := ok(hit("GET", wire.FoundationAPI+"project/category-query?projectcode="+c["projectcode"].(string), nil)); got["data"].([]any)[0].(map[string]any)["description"] != "更新说明" {
				t.Fatal(got)
			}
			rejected(hit("POST", wire.FoundationAPI+"obsconfig/delete", wire.Object{"id": storeID}))
			ok(hit("POST", wire.FoundationAPI+"project/category-delete", cs))
		}
		ok(remove("rules", row["id"].(string)))
		ok(remove("ruleset", id))
		if len(list("rules", "rulesetid="+id, nil)) != 0 {
			t.Fatal("orphan rule")
		}
	}
	if !accessed {
		t.Fatal("missing signed request to stored repository")
	}
	ok(hit("POST", wire.FoundationAPI+"obsconfig/delete", wire.Object{"id": storeID}))
}
