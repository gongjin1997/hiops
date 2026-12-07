package legacyruntime

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRuntimeManagementContract(t *testing.T) {
	db := runtimeTestDB(t)
	if _, err := db.Exec(ManageSchema); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	var audits []string
	var lock sync.Mutex
	mux := http.NewServeMux()
	store := Register(mux, db, nil, Options{Now: func() time.Time { return now }, AuditManage: func(_ *http.Request, operation string, _ int) {
		lock.Lock()
		defer lock.Unlock()
		audits = append(audits, operation)
	}})
	seedRuntime(t, store, now)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	goRun := manageFlow(t, srv.URL)
	blocked := managementRequest(t, srv.URL, "DELETE", Prefix+"?appid=&appKey=", nil, true)
	if blocked["status"] != float64(400) {
		t.Fatalf("unsafe empty-criterion delete returned %v", blocked)
	}
	var existing int
	if err := db.QueryRow(`SELECT count(*) FROM legacy_limit_config WHERE id IN ('rule-a','rule-b')`).Scan(&existing); err != nil || existing != 2 {
		t.Fatalf("empty delete criteria changed existing rules: %d %v", existing, err)
	}
	var rules, routers, defaults int
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM legacy_limit_config WHERE id LIKE 'managed-%'),
 (SELECT count(*) FROM legacy_runtime_router WHERE name LIKE 'managed%'),
 (SELECT count(*) FROM legacy_runtime_router WHERE is_default)`).Scan(&rules, &routers, &defaults); err != nil || rules != 0 || routers != 0 || defaults != 0 {
		t.Fatalf("management persisted cleanup %d/%d/%d: %v", rules, routers, defaults, err)
	}
	lock.Lock()
	observed := append([]string{}, audits...)
	lock.Unlock()
	_ = goRun
	for _, operation := range []string{"add runtime api", "update runtime api", "delete runtime api", "import runtime api", "batchauth runtime api"} {
		if !containsOperation(observed, operation) {
			t.Errorf("missing %q in audit %v", operation, observed)
		}
	}
}

func containsOperation(values []string, key string) bool {
	for _, value := range values {
		if value == key {
			return true
		}
	}
	return false
}

type managementStep struct {
	label string
	body  map[string]any
}
type managementRun struct {
	aliases map[string]string
	steps   []managementStep
}
type uploadFixture struct{ filename, payload string }

func manageFlow(t *testing.T, root string) managementRun {
	t.Helper()
	run := managementRun{aliases: map[string]string{}}
	call := func(name, method, path string, body any, want any) map[string]any {
		t.Helper()
		result := managementRequest(t, root, method, path, body, true)
		if result["status"] != want && result["code"] != want {
			t.Fatalf("%s expected %v, got %v", name, want, result)
		}
		run.steps = append(run.steps, managementStep{name, result})
		return result
	}
	check := func(name, method, path string, body any, status int) map[string]any {
		t.Helper()
		return call(name, method, path, body, float64(status))
	}
	alias := func(body map[string]any, field, name string, pattern *regexp.Regexp) string {
		t.Helper()
		data := manageMap(t, body["data"])
		value, ok := data[field].(string)
		if !ok || !pattern.MatchString(value) {
			t.Fatalf("expected generated %s, got %v", field, data)
		}
		run.aliases[value] = name
		return value
	}

	check("missing-app", "POST", Prefix, map[string]any{"url": "/abc"}, 400)
	check("blank-url", "POST", Prefix, map[string]any{"appid": "managed", "url": "  "}, 400)
	check("appid-property-is-case-sensitive", "POST", Prefix, map[string]any{"Appid": "managed", "url": "/abc"}, 400)
	withoutActor := managementRequest(t, root, "POST", Prefix, map[string]any{"appid": "managed", "url": "/abc"}, false)
	if withoutActor["status"] != float64(-1) {
		t.Fatalf("missing creator should produce a service error: %v", withoutActor)
	}
	run.steps = append(run.steps, managementStep{"missing-creator", withoutActor})
	input := map[string]any{"id": "managed-rule", "appid": "managed", "appKey": "managed-key", "url": "/managed/example",
		"desc": "retained", "authAppids": []map[string]string{{"appid": "legacy-consumer"}},
		"limit": map[string]int{"MINUTES": 4, "EXTRA": 5, "HOURS": 0}}
	check("save-rule", "POST", Prefix, input, 200)
	check("duplicate-key", "POST", Prefix, map[string]any{"id": "any", "appid": "other", "appKey": "managed-key", "url": "/abc"}, -1)
	check("missing-rule", "PUT", Prefix, map[string]any{"id": "nonexistent", "url": "/nowhere"}, -1)
	check("missing-id", "PUT", Prefix, map[string]any{"url": "/nowhere"}, -1)
	update := map[string]any{"id": "managed-rule", "method": "PUT", "authAppids": []map[string]string{{"appid": "consumer-new"}},
		"limit": map[string]int{"DAYS": 99}, "uriVariables": map[string]any{"name": "example"}}
	check("update-rule", "PUT", Prefix, update, 200)
	data := check("read-managed-rule", "POST", Prefix+"/queryOne", map[string]any{"id": "managed-rule"}, 200)
	got := manageMap(t, data["data"])
	if got["url"] != "/managed/example" || got["desc"] != "retained" || manageMap(t, got["limit"])["EXTRA"] != float64(5) {
		t.Fatalf("rule patch should retain old fields: %v", got)
	}
	check("validate-batch-app", "PUT", Prefix+"/batchauth", map[string]any{"ids": []string{"managed-rule"}}, 400)
	check("validate-batch-ids", "PUT", Prefix+"/batchauth", map[string]any{"appid": "managed"}, 400)
	check("batch-id-array", "PUT", Prefix+"/batchauth", map[string]any{"appid": "batch-user", "ids": []string{"managed-rule"}}, 200)
	check("batch-id-array-idempotent", "PUT", Prefix+"/batchauth", map[string]any{"appid": "batch-user", "ids": []string{"managed-rule"}}, 200)
	check("batch-key-array-delete", "PUT", Prefix+"/batchauth", map[string]any{"appid": "consumer-new", "appKeys": []string{"managed-key"}, "isDelete": "true"}, 200)
	after := check("batch-updates-targets", "POST", Prefix+"/queryOne", map[string]any{"id": "managed-rule"}, 200)
	gotAuth := manageMap(t, after["data"])["authAppids"].([]any)
	if len(gotAuth) != 1 || manageMap(t, gotAuth[0])["appid"] != "batch-user" || manageMap(t, gotAuth[0])["createdTime"] == "" {
		t.Fatalf("batch auth should grant batch-user and revoke consumer-new: %v", gotAuth)
	}

	created := check("generate-identifiers", "POST", Prefix, map[string]any{"appid": "managed", "url": "/generated", "isLimit": false}, 200)
	generatedID := alias(created, "id", "<generated-id>", compactUUID)
	generatedKey := alias(created, "appKey", "<generated-key>", hyphenUUID)
	check("generated-rule-detail", "POST", Prefix+"/queryOne", map[string]any{"id": generatedID}, 200)
	check("delete-generated", "DELETE", Prefix+"?appid=managed&appKey="+url.QueryEscape(generatedKey), nil, 200)
	check("delete-missing-appkey", "DELETE", Prefix+"?appid=managed", nil, 400)

	check("upload-filename", "POST", Prefix+"/upload", uploadFixture{"rules.JSON", "[]"}, -1)
	check("upload-empty", "POST", Prefix+"/upload", uploadFixture{"rules.json", "[]"}, 200)
	check("upload-valid-around-invalid", "POST", Prefix+"/upload", uploadFixture{"rules.json", `[
   {"id":"managed-upload-a","appid":"managed","appKey":"manage-upload-a","url":"/upload/a","method":"GET"},
   {"id":"managed-upload-bad","appid":"managed","appKey":"manage-upload-bad","url":"/upload/bad"},
   {"id":"managed-upload-c","appid":"managed","appKey":"manage-upload-c","url":"/upload/c","method":"POST"}
 ]`}, 400)
	check("first-valid-upload-is-present", "POST", Prefix+"/queryOne", map[string]any{"id": "managed-upload-a"}, 200)
	check("last-valid-upload-is-present", "POST", Prefix+"/queryOne", map[string]any{"id": "managed-upload-c"}, 200)
	check("invalid-row-not-saved", "POST", Prefix+"/queryOne", map[string]any{"id": "managed-upload-bad"}, -1)
	check("upload-stops-after-store-error", "POST", Prefix+"/upload", uploadFixture{"rules.json", `[
   {"id":"managed-upload-d","appid":"managed","appKey":"manage-upload-d","url":"/upload/d","method":"GET"},
   {"id":"managed-upload-dup","appid":"managed","appKey":"manage-upload-a","url":"/upload/dup","method":"GET"},
   {"id":"managed-upload-e","appid":"managed","appKey":"manage-upload-e","url":"/upload/e","method":"GET"}
 ]`}, -1)
	check("upload-before-error-retained", "POST", Prefix+"/queryOne", map[string]any{"id": "managed-upload-d"}, 200)
	check("upload-after-error-skipped", "POST", Prefix+"/queryOne", map[string]any{"id": "managed-upload-e"}, -1)
	check("null-in-upload-stops-after-prior-write", "POST", Prefix+"/upload", uploadFixture{"rules.json", `[
   {"id":"managed-upload-f","appid":"managed","appKey":"manage-upload-f","url":"/upload/f","method":"GET"},
   null,
   {"id":"managed-upload-g","appid":"managed","appKey":"manage-upload-g","url":"/upload/g","method":"GET"}
 ]`}, -1)
	check("upload-before-null-retained", "POST", Prefix+"/queryOne", map[string]any{"id": "managed-upload-f"}, 200)
	check("upload-after-null-skipped", "POST", Prefix+"/queryOne", map[string]any{"id": "managed-upload-g"}, -1)
	for _, key := range []string{"manage-upload-a", "manage-upload-c", "manage-upload-d", "manage-upload-f"} {
		check("delete-upload", "DELETE", Prefix+"?appid=managed&appKey="+key, nil, 200)
	}

	call("router-required-default", "POST", RouterPrefix+"/save", map[string]any{"name": "managed-router", "domainName": "internal.invalid", "urlType": "https://"}, "201")
	router := func(name string, def bool) map[string]any {
		return map[string]any{"name": name, "domainName": "internal.invalid/path", "urlType": "https://", "isDefault": def}
	}
	row := router("managed-main", false)
	created = check("router-save", "POST", RouterPrefix+"/save", row, 200)
	routerID := alias(created, "id", "<router-id>", hyphenUUID)
	check("router-duplicate-name", "POST", RouterPrefix+"/save", row, -1)
	check("router-second-default-save", "POST", RouterPrefix+"/save", router("managed-default", true), -1)
	routerB := router("managed-secondary", false)
	routerB["id"] = "managed-route-b"
	check("second-router-save", "POST", RouterPrefix+"/save", routerB, 200)
	check("router-list", "POST", RouterPrefix+"/list", map[string]any{}, 200)
	check("router-list-wildcard", "POST", RouterPrefix+"/list", map[string]any{"name": "managed-?ain"}, 200)
	check("router-list-id", "POST", RouterPrefix+"/list", map[string]any{"id": routerID}, 200)
	call("router-update-needs-id", "POST", RouterPrefix+"/update", router("managed-main", true), "201")
	promotion := router("managed-main", true)
	promotion["id"] = routerID
	check("router-promote", "POST", RouterPrefix+"/update", promotion, 200)
	data = check("default-router-read-through", "POST", Prefix+"/queryOne", map[string]any{"id": "managed-rule"}, 200)
	if manageMap(t, data["data"])["routerUrl"] != "https://internal.invalid/path" {
		t.Fatalf("promoted router did not become default: %v", data)
	}
	collision := router("managed-secondary", true)
	collision["id"] = routerID
	check("router-duplicate-promotion", "POST", RouterPrefix+"/update", collision, -1)
	missing := router("managed-absent", true)
	missing["id"] = "nonexistent-router"
	check("router-missing-promotion", "POST", RouterPrefix+"/update", missing, -1)
	data = check("router-default-preserved-after-failed-update", "POST", Prefix+"/queryOne", map[string]any{"id": "managed-rule"}, 200)
	if manageMap(t, data["data"])["routerUrl"] != "https://internal.invalid/path" {
		t.Fatalf("failed router update must preserve existing default router: %v", data)
	}
	check("rule-references-router", "PUT", Prefix, map[string]any{"id": "managed-rule", "routerId": routerID}, 200)
	check("linked-router-delete-refused", "POST", RouterPrefix+"/delData", map[string]any{"id": routerID}, 400)
	check("delete-referencing-rule", "DELETE", Prefix+"?appid=managed&appKey=managed-key", nil, 200)
	check("router-delete-after-unlink", "POST", RouterPrefix+"/delData", map[string]any{"id": routerID}, 200)
	check("router-delete-second", "POST", RouterPrefix+"/delData", map[string]any{"id": "managed-route-b"}, 200)
	check("deleted-router-lookup", "POST", RouterPrefix+"/list", map[string]any{"id": routerID}, 200)
	return run
}

var compactUUID = regexp.MustCompile(`^[a-f0-9]{12}4[a-f0-9]{3}[89ab][a-f0-9]{15}$`)
var hyphenUUID = regexp.MustCompile(`^[a-f0-9]{8}-[a-f0-9]{4}-4[a-f0-9]{3}-[89ab][a-f0-9]{3}-[a-f0-9]{12}$`)
var runtimeTime = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$`)

func (run managementRun) normalize(v any, step string) any {
	switch node := v.(type) {
	case string:
		if alias, ok := run.aliases[node]; ok {
			return alias
		}
		return node
	case map[string]any:
		out := make(map[string]any, len(node))
		for key, value := range node {
			if (key == "createdTime" || key == "createDate" || key == "lastUpdateDate") && value != nil {
				if text, ok := value.(string); ok && runtimeTime.MatchString(text) {
					out[key] = "<time>"
					continue
				}
			}
			out[key] = run.normalize(value, step)
		}
		if step == "router-list" {
			if data, ok := out["data"].([]any); ok {
				sort.Slice(data, func(i, j int) bool {
					return data[i].(map[string]any)["id"].(string) < data[j].(map[string]any)["id"].(string)
				})
			}
		}
		return out
	case []any:
		out := make([]any, 0, len(node))
		for _, v := range node {
			out = append(out, run.normalize(v, step))
		}
		return out
	default:
		return node
	}
}
func manageMap(t *testing.T, v any) map[string]any {
	t.Helper()
	out, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("expected JSON object, got %v", v)
	}
	return out
}

func managementRequest(t *testing.T, root, method, path string, input any, actor bool) map[string]any {
	t.Helper()
	var body bytes.Buffer
	media := ""
	switch v := input.(type) {
	case uploadFixture:
		writer := multipart.NewWriter(&body)
		file, err := writer.CreateFormFile("file", v.filename)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(file, v.payload); err != nil {
			t.Fatal(err)
		}
		media = writer.FormDataContentType()
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
	case nil:
	default:
		media = "application/json"
		if err := json.NewEncoder(&body).Encode(v); err != nil {
			t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, strings.TrimSuffix(root, "/")+path, &body)
	if err != nil {
		t.Fatal(err)
	}
	if media != "" {
		req.Header.Set("Content-Type", media)
	}
	if actor {
		req.Header.Set("userid", "maintainer")
	}
	client := &http.Client{Timeout: 10 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	wire, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	var result map[string]any
	if err := json.Unmarshal(wire, &result); err != nil || res.StatusCode != 200 || res.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("%s %s HTTP %d %s: %s (%v)", method, path, res.StatusCode, res.Header.Get("Content-Type"), wire, err)
	}
	return result
}

func TestBatchAuthGrantsAndRevokesAcrossRules(t *testing.T) {
	db := runtimeTestDB(t)
	if _, err := db.Exec(ManageSchema); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	Register(mux, db, nil, Options{Now: func() time.Time { return time.Date(2025, 3, 2, 10, 0, 0, 0, time.UTC) }})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	for _, rule := range []map[string]any{
		{"id": "batch-r1", "appid": "owner", "appKey": "key-r1", "url": "/r1", "method": "GET"},
		{"id": "batch-r2", "appid": "owner", "appKey": "key-r2", "url": "/r2", "method": "POST"},
		{"id": "batch-r3", "appid": "owner", "appKey": "key-r3", "url": "/r3", "method": "GET"},
	} {
		if res := managementRequest(t, srv.URL, "POST", Prefix, rule, true); res["status"] != float64(200) {
			t.Fatalf("create rule failed: %v", res)
		}
	}

	// Grant across one ID and one appKey in a single call.
	res := managementRequest(t, srv.URL, "PUT", Prefix+"/batchauth", map[string]any{
		"appid":   "client-alpha",
		"ids":     []string{"batch-r1"},
		"appKeys": []string{"key-r2"},
	}, true)
	if res["status"] != float64(200) || res["total"] != float64(2) {
		t.Fatalf("expected 2 rules updated, got %v", res)
	}

	readAuths := func(id string) []string {
		t.Helper()
		out := managementRequest(t, srv.URL, "POST", Prefix+"/queryOne", map[string]any{"id": id}, true)
		row := manageMap(t, out["data"])
		raw, _ := row["authAppids"].([]any)
		var apps []string
		for _, item := range raw {
			apps = append(apps, manageMap(t, item)["appid"].(string))
		}
		return apps
	}
	if got := readAuths("batch-r1"); len(got) != 1 || got[0] != "client-alpha" {
		t.Fatalf("batch-r1 authAppids=%v", got)
	}
	if got := readAuths("batch-r2"); len(got) != 1 || got[0] != "client-alpha" {
		t.Fatalf("batch-r2 authAppids=%v", got)
	}
	if got := readAuths("batch-r3"); len(got) != 0 {
		t.Fatalf("untouched rule batch-r3 should stay empty, got %v", got)
	}

	// Revoke from batch-r1 and batch-r2 using bool isDelete=true.
	res = managementRequest(t, srv.URL, "PUT", Prefix+"/batchauth", map[string]any{
		"appid":    "client-alpha",
		"ids":      []string{"batch-r1", "batch-r2"},
		"isDelete": true,
	}, true)
	if res["status"] != float64(200) || res["total"] != float64(2) {
		t.Fatalf("expected 2 rules revoked, got %v", res)
	}
	if got := readAuths("batch-r1"); len(got) != 0 {
		t.Fatalf("batch-r1 should be empty after revoke, got %v", got)
	}
	if got := readAuths("batch-r2"); len(got) != 0 {
		t.Fatalf("batch-r2 should be empty after revoke, got %v", got)
	}
}
