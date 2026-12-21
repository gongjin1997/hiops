package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/delivery/parameter"
	"hiops/internal/delivery/wire"
	"hiops/internal/httpx"
)

func TestKittingMigratesProtectedParametersThroughLocalSession(t *testing.T) {
	db := environmentTestDB(t)
	root := t.TempDir()
	manifestDir := filepath.Join(root, "1.0", "fixture")
	if err := os.MkdirAll(manifestDir, 0700); err != nil {
		t.Fatal(err)
	}
	content := `{"name":"fixture","version":"3","artifactory":[{"type":"file","path":"/api/2/readme.txt","tag_info":"Metadata&NZ","directory":"/release/"}]}`
	if err := os.WriteFile(filepath.Join(manifestDir, "package.json"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword,
		EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"),
		Delivery:       wire.Options{VersionSourceDir: root, CredentialKey: strings.Repeat("94", 32)}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(s) })
	envDB := mainEnvDB(t, s)
	h := historicalHandler(t, s, nil)
	admin := loginProjectionUser(t, h, "admin")
	viewer := grantProjectionUser(t, h, admin, "main", "protected-parameter-viewer", "viewer")
	readOnly := loginProjectionUser(t, h, viewer.Username)
	_, err = envDB.Exec(`INSERT INTO delivery_projects(id,name,version) VALUES('protected-parameter-project','fixture','1.0');
 INSERT INTO config_dictionaries(id,namespace,item_type,code,name,value) VALUES('kitting-source-fixture','delivery','String','` + httpx.LegacyStoreConfigFromKey + `','` + httpx.LegacyStoreConfigFromKey + `','iac');
 INSERT INTO delivery_artifact_rulesets(id,name,creator,updater) VALUES('scoped-rules','测试路径','fixture','fixture');
 INSERT INTO delivery_artifact_rules(id,ruleset_id,name,storage_rule,variables,creator,updater)
 VALUES('scoped-rule','scoped-rules','Metadata','selected/{name}/','[{"scope":"project","mapfield":"imageOrga","varname":"name"}]','fixture','fixture');
 INSERT INTO delivery_parameter_versions(id,key_name,key_value,encrypt_tag,parameter_type,appid,version_tag,version_time) VALUES
 ('legacy-cipher','envConfig_ruleSetId','opaque-synthetic-legacy-cipher','1','global','main','last',1),
 ('foreign-cipher','envConfig_ruleSetId','foreign-unused','1','global','foreign','last',2)`)
	if err != nil {
		t.Fatal(err)
	}
	put := func(key, value string, encrypted bool) {
		t.Helper()
		var out httpx.PortalInput
		identityRequest(t, h, "PUT", parameter.GlobalParameterPath, httpx.PortalInput{"appid": "main", "key": key, "value": value, "encrypt": encrypted}, admin, 200, &out)
		if httpx.PortalText(out, "code") != "200" {
			t.Fatal(out)
		}
	}
	put("envConfig_imageRepo", "registry.example.test", true)
	put("envConfig_imageOrga", "fixture-namespace", true)
	const route = httpx.LegacyPrefix + "/model/api/project/manage/resolve"
	request := httpx.PortalInput{"projectId": "protected-parameter-project", "version": "1.0", "jsonPath": "1.0/fixture/package.json"}
	resolve := func(cookie *http.Cookie, status int) httpx.PortalInput {
		t.Helper()
		raw, _ := json.Marshal(request)
		req := httptest.NewRequest(http.MethodPost, route, bytes.NewReader(raw))
		req.AddCookie(cookie)
		req.Header.Set("ops-appid", "foreign")
		req.Header.Set("appid", "foreign")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("resolve HTTP %d: %s", w.Code, w.Body)
		}
		var out httpx.PortalInput
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(w.Body.String(), "opaque-synthetic-legacy-cipher") || strings.Contains(w.Body.String(), httpx.LegacySecretPrefix) {
			t.Fatal("parser leaked ciphertext")
		}
		return out
	}
	resolve(readOnly, 403)
	if out := resolve(admin, 200); httpx.PortalText(out, "code") != "201" {
		t.Fatal(out)
	}
	put("envConfig_ruleSetId", "scoped-rules", true)
	var ciphertext, tag string
	if err = envDB.QueryRow("SELECT key_value,encrypt_tag FROM delivery_parameter_versions WHERE id='legacy-cipher'").Scan(&ciphertext, &tag); err != nil ||
		!strings.HasPrefix(ciphertext, httpx.LegacySecretPrefix) || strings.Contains(ciphertext, "scoped-rules") || tag != "1" {
		t.Fatalf("local replacement was not stored as protected data (%v)", err)
	}
	if out := resolve(admin, 200); httpx.PortalText(out, "code") != "200" {
		t.Fatal(out)
	}
	var destination string
	if err = envDB.QueryRow(`SELECT metadata->>'currpath' FROM delivery_package_items
 WHERE version_id='protected-parameter-project' AND sequence_no=2`).Scan(&destination); err != nil || destination != "selected/fixture-namespace/readme.txt" {
		t.Fatalf("protected parameter resolve returned %s (%v)", destination, err)
	}
	var masked httpx.PortalInput
	identityRequest(t, h, "GET", parameter.GlobalParameterPath+"?extAppids=main&key=envConfig_ruleSetId", nil, readOnly, 200, &masked)
	raw, _ := json.Marshal(masked)
	if !bytes.Contains(raw, []byte("********")) || bytes.Contains(raw, []byte("scoped-rules")) {
		t.Fatal(masked)
	}
	identityRequest(t, h, "GET", parameter.GlobalParameterPath+"?extAppids=main&key=envConfig_ruleSetId&decrypt=true", nil, readOnly, 403, nil)
}
