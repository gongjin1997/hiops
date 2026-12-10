package app

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"hiops/internal/configcenter"
	"hiops/internal/delivery"
	"hiops/internal/keyring"
)

func TestLocalConfigRevisionsAndOneTimeFetch(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"), Delivery: delivery.Options{CredentialKey: strings.Repeat("39", 32)}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(s) })
	envDB := mainEnvDB(t, s)
	h := s.Handler(nil)
	cookie := identityRequest(t, h, "POST", testNativeAPI+"/login", map[string]string{"username": "admin", "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	call := func(method, path string, in any, status int) map[string]any {
		t.Helper()
		var v map[string]any
		identityRequest(t, h, method, path, in, cookie, status, &v)
		return v
	}
	get := func(v map[string]any) any {
		t.Helper()
		if v["code"] != "200" {
			t.Fatal(v)
		}
		return v["data"]
	}
	const cfg = configcenter.ConfigPrefix
	input := map[string]any{"groupName": "stock", "fileName": "application.yml", "currFileText": "spring:\n  profiles:\n    active: prod\nsite:\n  name: demo\n  layers: [one, two]\n"}
	item := get(call("POST", cfg+"manAppConfig", input, 200)).(map[string]any)
	id := item["confId"].(string)
	if item["currVersion"] != "V0" || len(item["files"].([]any)) != 1 {
		t.Fatal(item)
	}
	input["confId"] = id
	input["currVersion"] = "V0"
	input["currFileText"] = "site: {name: new}"
	update := get(call("POST", cfg+"manAppConfig", input, 200)).(map[string]any)
	if update["currVersion"] != "V1" {
		t.Fatal(update)
	}
	if call("POST", cfg+"manAppConfig", input, 200)["code"] == "200" {
		t.Fatal("stale edit switched a version")
	}
	delete(input, "currFileText")
	rolled := get(call("POST", cfg+"manAppConfig", input, 200)).(map[string]any)
	if rolled["currVersion"] != "V0" || len(rolled["files"].([]any)) != 2 {
		t.Fatal(rolled)
	}
	overlay := map[string]string{"groupName": "stock", "fileName": "application-prod.properties", "currFileText": "site.name=production\nregion=\\u4e1c\\u4eac\nmulti=line\\\n next\n"}
	prop := get(call("POST", cfg+"manAppConfig", overlay, 200)).(map[string]any)
	files := get(call("GET", cfg+"queryAppConfig?groupName=stock", nil, 200)).(map[string]any)
	if files["total"] != float64(2) {
		t.Fatal(files)
	}
	var exposed bool
	if err = envDB.QueryRow("SELECT EXISTS(SELECT 1 FROM config_file_revisions WHERE position(convert_to('production','UTF8') in contents)>0)").Scan(&exposed); err != nil || exposed {
		t.Fatal("stored plain text", err)
	}
	if call("POST", configcenter.SecretPath, map[string]string{"userid": "other", "option": "reset"}, 200)["code"] == "200" {
		t.Fatal("foreign secret rotation")
	}
	secret := get(call("POST", configcenter.SecretPath, map[string]string{"userid": "admin", "option": "reset"}, 200)).(string)
	challenge := func(offset time.Duration) string {
		sealed, e := keyring.SealCredential(secret, "credit/main/stock", strconv.FormatInt(time.Now().Add(offset).UnixMilli(), 10))
		if e != nil {
			t.Fatal(e)
		}
		return base64.RawURLEncoding.EncodeToString(sealed)
	}
	if call("POST", configcenter.CreditPath, map[string]string{"authkey": challenge(-2 * time.Minute), "groupName": "stock"}, 200)["code"] == "200" {
		t.Fatal("stale challenge")
	}
	token := get(call("POST", configcenter.CreditPath, map[string]string{"authkey": challenge(0), "groupName": "stock"}, 200)).(string)
	fetch := func(group string) string {
		t.Helper()
		raw, _ := json.Marshal(map[string]string{"groupName": group})
		req := httptest.NewRequest("POST", cfg+"fetchConfig", bytes.NewReader(raw))
		req.AddCookie(cookie)
		req.Header.Set("token", token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Body.String()
	}
	if !strings.Contains(fetch("other"), "1001") {
		t.Fatal("cross-group grant")
	}
	raw, e := base64.RawURLEncoding.DecodeString(fetch("stock"))
	if e != nil {
		t.Fatal(e)
	}
	clear, e := keyring.OpenCredential(secret, "config/main/stock", raw)
	if e != nil {
		t.Fatal(e)
	}
	var values map[string]string
	if json.Unmarshal([]byte(clear), &values) != nil || values["site.name"] != "production" || values["region"] != "东京" || values["multi"] != "linenext" || values["site.layers[1]"] != "two" {
		t.Fatal(values)
	}
	if !strings.Contains(fetch("stock"), "1001") {
		t.Fatal("reused credit")
	}
	token = get(call("POST", configcenter.CreditPath, map[string]string{"authkey": challenge(0), "groupName": "stock"}, 200)).(string)
	get(call("POST", configcenter.SecretPath, map[string]string{"userid": "admin", "option": "clear"}, 200))
	if !strings.Contains(fetch("stock"), "1001") {
		t.Fatal("revoked grant")
	}
	if del := get(call("POST", cfg+"delAppConfig", map[string]any{"confIds": []any{id, prop["confId"]}}, 200)).([]any); len(del) != 2 {
		t.Fatal(del)
	}
	var count int
	if err = envDB.QueryRow("SELECT count(*) FROM config_file_revisions").Scan(&count); err != nil || count != 0 {
		t.Fatal("orphan revision", count, err)
	}
	if _, err = db.Exec("UPDATE iam_memberships SET role='viewer' WHERE user_id='initial-admin'"); err != nil {
		t.Fatal(err)
	}
	call("GET", cfg+"queryAppConfig", nil, 403)
	call("POST", configcenter.CreditPath, input, 403)
}

func TestPublishedAccountDirectoryUsesLocalLifecycle(t *testing.T) {
	db := environmentTestDB(t)
	s, err := New(t.Context(), db, Options{AdminPassword: testEnvironmentPassword, EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(s) })
	h := s.Handler(nil)
	admin := identityRequest(t, h, "POST", testNativeAPI+"/login", map[string]string{"username": "admin", "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	call := func(method, path string, body any, status int) map[string]any {
		t.Helper()
		var out map[string]any
		identityRequest(t, h, method, path, body, admin, status, &out)
		return out
	}
	const path = accountDirectoryPath
	created := call("POST", path, map[string]any{"name": "运维组", "w3Account": "new-operator", "department": "生产", "isAdmin": true}, 200)
	if created["status"] != "0000" {
		t.Fatal(created["message"])
	}
	code := created["activationCode"].(string)
	record := created["data"].(map[string]any)
	number := record["userInfoId"]
	id := record["userId"].(string)
	var global bool
	var grants int
	if err = db.QueryRow("SELECT is_admin,(SELECT count(*) FROM iam_memberships WHERE user_id=u.id) FROM iam_users u WHERE u.id=$1", id).Scan(&global, &grants); err != nil || global || grants != 0 {
		t.Fatal("unexpected access", err)
	}
	if call("POST", path, map[string]string{"name": "重复", "w3Account": "new-operator"}, 200)["status"] == "0000" {
		t.Fatal("duplicate")
	}
	if call("PUT", path, map[string]any{"userInfoId": number, "name": "新名字", "w3Account": "another"}, 200)["status"] == "0000" {
		t.Fatal("changed login")
	}
	if call("PUT", path, map[string]any{"userInfoId": number, "name": "新名字", "w3Account": "new-operator", "description": "轮值"}, 200)["status"] != "0000" {
		t.Fatal("edit")
	}
	hit := call("GET", path+"?name=新名&pageNum=1&pageSize=3", nil, 200)
	if hit["total"] != float64(1) || hit["list"].([]any)[0].(map[string]any)["description"] != "轮值" {
		t.Fatal(hit)
	}
	call("POST", testNativeAPI+"/account/activate", map[string]string{"code": code, "password": testEnvironmentPassword}, 200)
	member := identityRequest(t, h, "POST", testNativeAPI+"/login", map[string]string{"username": "new-operator", "password": testEnvironmentPassword}, nil, 200, nil).Result().Cookies()[0]
	identityRequest(t, h, "GET", path, nil, member, 403, nil)
	if call("DELETE", path, map[string]any{"userRoleId": number}, 200)["status"] != "0000" {
		t.Fatal("disable")
	}
	identityRequest(t, h, "GET", testNativeAPI+"/session", nil, member, 401, nil)
	if call("DELETE", path, map[string]string{"w3Account": "admin"}, 200)["status"] == "0000" {
		t.Fatal("disabled last platform admin")
	}
	var events int
	if err = db.QueryRow("SELECT count(*) FROM audit_platform_logs WHERE resource_id=$1 AND (action LIKE 'account.%' OR action LIKE 'credential.%')", id).Scan(&events); err != nil || events < 4 {
		t.Fatal(events, err)
	}
}
