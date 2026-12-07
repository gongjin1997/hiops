package legacyconfigcenter

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestIsReadPreservesBody(t *testing.T) {
	for _, tc := range []struct {
		path, method, body string
		read               bool
	}{
		{MonitorPath, http.MethodPost, `{"optType":"QuErY","mvId":"a"}`, true},
		{MonitorPath, http.MethodPost, `{"optType":"DELETE","mvId":"a"}`, false},
		{MonitorPath, http.MethodPost, `{"wrapped":{"optType":"query"}}`, false},
		{MonitorPath, http.MethodPost, `{"optType":"query","optType":"add"}`, false},
		{MonitorPath, http.MethodPost, `{"optType":`, false},
		{ManagerPrefix + "/queryConfigs", http.MethodPost, `{}`, true},
		{ManagerPrefix + "/replaceConfigsByHost", http.MethodPost, `{}`, true},
		{ManagerPrefix + "/deleteConfigs", http.MethodPost, `{}`, false},
		{MetadataPrefix + "/projectList", http.MethodGet, "", true},
		{MetadataPrefix + "/projectList", http.MethodPost, "", false},
		{ManagerPrefix + "/unknown", http.MethodOptions, "", false},
	} {
		r := httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body))
		r.Header.Set("Content-Type", "application/json")
		if got := IsRead(r); got != tc.read {
			t.Errorf("%s %s %s classification %v", tc.method, tc.path, tc.body, got)
		}
		data, err := io.ReadAll(r.Body)
		if err != nil || string(data) != tc.body {
			t.Fatalf("replayed %q: %v", data, err)
		}
	}
}

func TestConfigCenterContract(t *testing.T) {
	db := temporaryDB(t)
	if ciphertext := os.Getenv("LIVEOPS_CONFIG_CENTER_AES_FIXTURE"); ciphertext != "" {
		if got := decryptPassword(ciphertext, "0123456789abcdef"); got != "java-密码" {
			t.Fatal("Go could not decrypt the released Java AES-GCM fixture")
		}
	}
	deps := &testIntegration{}
	var audits []string
	mux := http.NewServeMux()
	store := Register(mux, db, nil, Options{DefaultAppID: "shared", DefaultEnterprise: "tenant", WorkKey: "0123456789abcdef",
		External: deps, Audit: func(_ *http.Request, operation, code string) { audits = append(audits, operation+"/"+code) }})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	local := fixedRun(t, server.URL,
		func(index string, row document) {
			t.Helper()
			if err := store.Import(t.Context(), index, row); err != nil {
				t.Fatal(err)
			}
		},
		func(pid string) {
			t.Helper()
			row, err := get(t.Context(), db, configs, pid)
			if err != nil || !strings.HasPrefix(text(row["value"]), encryptedPrefix) || strings.Contains(text(row["value"]), "synthetic-密码") {
				t.Fatalf("legacy pwd not encrypted at rest: %v", err)
			}
		})
	if len(audits) == 0 || len(deps.pushes) != 1 || !reflect.DeepEqual(deps.query, ProjectQuery{Enterprise: "tenant", Condition: "Project+%E5%AD%90", Page: 1, Size: 5}) {
		t.Fatalf("unexpected audit or external calls: %v %v %v", audits, deps.query, deps.pushes)
	}
	payload := deps.pushes[0]
	if object(payload["enterprise"])["data"] != "tenant" ||
		payload["region"].([]document)[0]["belong"] != "tenant" ||
		payload["security"].([]document)[0]["belong"] != "region#secure" {
		t.Fatalf("unexpected delivered payload %v", payload)
	}
	// The monitor delete matches an imported id field. The record generated with
	// only mvId survives, mirroring the published DAO.
	var configsRemaining, groupsRemaining, viewsRemaining int
	if err := db.QueryRow("SELECT count(*) FILTER (WHERE kind='ops_configparams_t'),count(*) FILTER (WHERE kind='ops_configgrouplabel_t'),count(*) FILTER (WHERE kind='ops_monitor_view_t') FROM legacy_config_center_docs").Scan(&configsRemaining, &groupsRemaining, &viewsRemaining); err != nil || configsRemaining != 2 || groupsRemaining != 0 || viewsRemaining != 1 {
		t.Fatalf("unexpected persisted row totals: %d / %d / %d, %v", configsRemaining, groupsRemaining, viewsRemaining, err)
	}
	if oracle := os.Getenv("LIVEOPS_CONFIG_CENTER_ORACLE_URL"); oracle != "" {
		t.Run("published-Java", func(t *testing.T) {
			depURL := os.Getenv("LIVEOPS_CONFIG_CENTER_DEPS_URL")
			java := fixedRun(t, oracle,
				func(index string, row document) {
					t.Helper()
					id := text(row[map[string]string{configs.index: "paramsId", views.index: "mvId", metadata.index: "sourceId"}[index]])
					status, _ := fetch(t, depURL, http.MethodPut, "/"+index+"/_doc/"+id, row, false)
					if status != http.StatusCreated {
						t.Fatalf("fixture index insert status %d", status)
					}
				}, func(pid string) {
					t.Helper()
					_, state := fetch(t, depURL, http.MethodGet, "/fixture", nil, false)
					entries := object(object(object(state)["indexes"])[configs.index])
					row := object(entries[pid])
					if !strings.HasPrefix(text(row["value"]), encryptedPrefix) {
						t.Fatal("published Java didn't persist encrypted pwd")
					}
				})
			if len(local.steps) != len(java.steps) {
				t.Fatalf("different number of contract cases")
			}
			for i, want := range java.steps {
				got := local.steps[i]
				left, right := local.normalize(got.body, ""), java.normalize(want.body, "")
				if got.label != want.label || !reflect.DeepEqual(left, right) {
					t.Errorf("%s\nGo %s\nJava %s", got.label, compact(left), compact(right))
				}
			}
			_, fixture := fetch(t, depURL, http.MethodGet, "/fixture", nil, false)
			sent := array(object(fixture)["pushes"])
			if len(sent) != 1 || text(object(object(sent[0])["enterprise"])["data"]) != "tenant" {
				t.Fatalf("published Java push missing: %v", sent)
			}
			t.Logf("compared %d HTTP responses from the original JAR", len(local.steps))
		})
	}
}

type checkResult struct {
	label string
	body  any
}
type runLog struct {
	steps   []checkResult
	aliases map[string]string
}

func (l runLog) normalize(v any, field string) any {
	switch val := v.(type) {
	case string:
		if alias, ok := l.aliases[val]; ok {
			return alias
		}
		if timeField.MatchString(field) && timestamp.MatchString(val) {
			return "<date>"
		}
		if field == "msg" {
			for id, alias := range l.aliases {
				val = strings.ReplaceAll(val, id, alias)
			}
		}
		return val
	case map[string]any:
		result := document{}
		for k, v := range val {
			key := k
			if alias, ok := l.aliases[k]; ok {
				key = alias
			}
			result[key] = l.normalize(v, k)
		}
		return result
	case []any:
		out := make([]any, 0, len(val))
		for _, entry := range val {
			out = append(out, l.normalize(entry, field))
		}
		return out
	default:
		return v
	}
}

var timestamp = regexp.MustCompile(`^\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}$`)
var idPattern = regexp.MustCompile(`^[0-9a-f]{12}4[0-9a-f]{3}[89ab][0-9a-f]{15}$`)
var timeField = regexp.MustCompile(`(?i)date$`)

func fixedRun(t *testing.T, root string, importFixture func(string, document), inspectCipher func(string)) runLog {
	t.Helper()
	run := runLog{aliases: map[string]string{}}
	call := func(name, method, path string, input any, headers bool, code string) document {
		t.Helper()
		status, body := fetch(t, root, method, Prefix+path, input, headers)
		result := object(body)
		if status != http.StatusOK || result["code"] != code {
			t.Fatalf("%s: HTTP %d expected business code %s, got %s", name, status, code, compact(body))
		}
		run.steps = append(run.steps, checkResult{name, body})
		return result
	}
	post := func(name, path string, body document, code string) document {
		t.Helper()
		return call(name, "POST", path, body, true, code)
	}
	track := func(id, label string) string {
		t.Helper()
		if !idPattern.MatchString(id) {
			t.Fatalf("%s expected compact UUID, got %q", label, id)
		}
		run.aliases[id] = label
		return id
	}
	const manager = "/api/config"
	const monitor = "/api/monitorData/manMonitorView"
	const meta = "/api/metasource"
	call("requires-legacy-headers", "POST", manager+"/queryConfigs", document{"operationType": "labels"}, false, "201")
	post("group-type-required", manager+"/addNewGroup", document{"groupName": "group"}, "201")
	post("group-invalid-attribute", manager+"/addNewGroup", document{"groupName": "group", "type": "config", "attribute": []document{{"key": "unknown"}}}, "201")
	groupBody := document{"groupName": "group", "type": "config", "attribute": []document{{"key": "attribute", "value": "test"}}}
	post("create-group", manager+"/addNewGroup", groupBody, "200")
	post("duplicate-group", manager+"/addNewGroup", groupBody, "201")
	currentGroup := one(t, post("query-group", manager+"/queryGroup", document{"type": "config", "groupName": "rou"}, "200")["group"])
	groupID := track(text(currentGroup["groupId"]), "<group>")
	groupBody["groupId"], groupBody["groupName"] = groupID, "changed"
	post("update-group", manager+"/addNewGroup", groupBody, "200")
	post("query-updated-group", manager+"/queryGroup", document{"type": "config", "groupName": "changed"}, "200")
	post("delete-group", manager+"/deleteGroup", document{"groupId": groupID}, "200")
	post("group-gone", manager+"/queryGroup", document{"type": "config"}, "200")
	post("label-missing-attribute", manager+"/addLabelConfig", document{"labelName": "Alpha"}, "201")
	labelBody := document{"labelName": "Alpha_甲", "attribute": "production", "configs": []document{
		{"key": "path", "name": "Path", "type": "string", "value": "/srv/demo"},
		{"key": "secret", "name": "Password", "type": "pwd", "value": "synthetic-密码"},
		{"key": "structured", "name": "JSON", "type": "json", "value": document{"enabled": true}},
		{"key": "importedCipher", "name": "Go AES-GCM", "type": "pwd", "value": encryptPassword("go-密码", "0123456789abcdef")},
	}}
	post("create-label-and-params", manager+"/addLabelConfig", labelBody, "200")
	currentLabel := one(t, post("query-labels", manager+"/queryConfigs", document{"operationType": "lABeLS", "labelName1": "Alpha", "filterByAppid": true}, "200")["data"])
	labelID := track(text(currentLabel["confId"]), "<label>")
	if currentLabel["appName"] != "Example App" {
		t.Fatalf("appName from header %v", currentLabel)
	}
	post("duplicate-label", manager+"/addLabelConfig", labelBody, "201")
	result := post("query-all-config-values", manager+"/queryConfigs", document{"operationType": "all", "confIds": []string{labelID}}, "200")
	currentLabel = one(t, result["data"])
	var paramsID, secretID string
	for _, raw := range array(currentLabel["configs"]) {
		row := object(raw)
		key := text(row["key"])
		id := track(text(row["paramsId"]), "<"+key+">")
		if key == "path" {
			paramsID = id
		}
		if key == "secret" {
			secretID = id
			if row["value"] != "synthetic-密码" {
				t.Fatalf("password did not round-trip in %s", root)
			}
		}
		if key == "importedCipher" && row["value"] != "go-密码" {
			t.Fatal("the controller could not decrypt the Go AES-GCM fixture")
		}
	}
	inspectCipher(secretID)
	post("paginate-configs", manager+"/queryConfigs", document{"operationType": "configs", "confId": labelID, "pageNum": 1, "pageSize": 2, "key": "path"}, "200")
	post("page-clamps-labels", manager+"/queryConfigs", document{"operationType": "labels", "pageNum": 99, "pageSize": 3}, "200")
	post("update-existing-param", manager+"/addLabelConfig", document{"confId": labelID, "labelName": "AlphaChanged", "attribute": "",
		"configs": []document{{"paramsId": paramsID, "key": "path", "name": "Updated", "type": "string", "value": "by-config"}}}, "200")
	post("update-value-from-deploy", manager+"/updateConfByApp", document{"configs": []document{{"pid": paramsID, "value": "changed-from-app"}}}, "200")
	post("update-missing-value", manager+"/updateConfByApp", document{"configs": []document{{"pid": paramsID}}}, "201")
	post("query-updated-config", manager+"/queryConfigs", document{"operationType": "configs", "confId": labelID, "key": "path"}, "200")
	post("normal-document-host-replace", manager+"/replaceConfigsByHost", document{"configID": labelID, "hosts": document{}}, "201")

	importFixture(configs.index, document{"paramsId": "legacy-path", "lId": "imported", "key": "link", "type": "string", "value": "VM1_hostName:VM1_ip", "createdDate": "2024-01-02 01:00:00"})
	importFixture(configs.index, document{"paramsId": "legacy-host", "lId": "imported", "key": "hostType_pool", "type": "string", "value": "VM1", "createdDate": "2024-01-01 01:00:00"})
	post("replace-imported-hosts", manager+"/replaceConfigsByHost", document{"configID": "imported", "hosts": document{"VM1": document{"hostName": "node", "ip": "192.0.2.10"}}}, "200")
	post("replace-missing-host", manager+"/replaceConfigsByHost", document{"configID": "imported", "hosts": document{}}, "201")
	post("delete-missing-label-array", manager+"/deleteConfigs", document{"configIds": []string{paramsID}}, "201")
	post("delete-one-param", manager+"/deleteConfigs", document{"labelIds": []string{}, "configIds": []string{paramsID}}, "200")
	post("delete-label-cascade", manager+"/deleteConfigs", document{"labelIds": []string{labelID}, "configIds": []string{}}, "200")
	post("all-labels-removed", manager+"/queryConfigs", document{"operationType": "all"}, "200")

	post("monitor-invalid-operation", monitor, document{"optType": "get"}, "201")
	post("monitor-update-requires-id", monitor, document{"optType": "UPDATE", "mvName": "monitor", "mvBody": document{}}, "201")
	post("monitor-add", monitor, document{"optType": "ADD", "mvName": "monitor", "mvBody": document{"panels": []string{"source"}, "stable": true}}, "200")
	view := one(t, post("monitor-query", monitor, document{"optType": "QUERY", "mvName": "nit"}, "200")["data"])
	mvID := track(text(view["mvId"]), "<view>")
	if view["appId"] != "shared" {
		t.Fatalf("monitor app default %v", view)
	}
	post("monitor-update", monitor, document{"optType": "update", "mvId": mvID, "mvName": "changed", "mvBody": document{"panels": []string{"new"}}}, "200")
	post("monitor-delete-original-field", monitor, document{"optType": "delete", "mvIds": []string{mvID}}, "200")
	post("monitor-query-after-delete", monitor, document{"optType": "query", "mvId": mvID}, "200")
	importFixture(views.index, document{"mvId": "imported-view", "id": "imported-view", "mvName": "old", "appId": "shared", "mvBody": document{}, "createdDate": "2024-01-01 00:00:00"})
	post("monitor-delete-imported-id", monitor, document{"optType": "delete", "mvIds": []string{"imported-view"}}, "200")
	post("monitor-imported-deleted", monitor, document{"optType": "query", "mvId": "imported-view"}, "200")

	metaRootInput := document{"sourceName": "root", "sourceType": "enterprise", "sourceObj": document{"data": "manual", "visible": true}, "parentId": "default", "parentCode": "default", "isUsed": "yes"}
	sourceID := track(text(post("save-metadata", meta+"/save", metaRootInput, "200")["data"]), "<meta-root>")
	childInput := document{"sourceName": "child", "sourceType": "account", "sourceObj": document{"data": "acct"}, "parentId": sourceID, "parentCode": "manual"}
	childID := track(text(post("save-child-metadata", meta+"/save", childInput, "200")["data"]), "<meta-child>")
	post("duplicate-meta-name", meta+"/save", metaRootInput, "201")
	post("duplicate-meta-value", meta+"/save", document{"sourceName": "root with same value", "sourceType": "enterprise", "sourceObj": document{"data": "manual"}, "parentId": "default"}, "201")
	post("meta-query-simple", meta+"/query", document{"parentId": "default"}, "200")
	post("meta-query-recursive", meta+"/query", document{"parentId": "default", "queryAllFlage": true}, "200")
	post("metadata-update", meta+"/update", document{"sourceId": childID, "sourceName": "updated", "sourceType": "account", "sourceObj": document{"data": "acct"}, "parentId": sourceID}, "200")
	post("meta-query2", meta+"/query2", document{"parentId": "default"}, "200")
	post("delete-meta-cascade", meta+"/delete", document{"sourceId": sourceID}, "200")
	post("metadata-removed", meta+"/query", document{"parentId": "default"}, "200")
	post("enterprise-list", meta+"/enterpriseList", document{}, "200")
	call("project-list", "GET", meta+"/projectList?enterprise=tenant&condition="+url.QueryEscape("Project 子")+"&page=2&size=5", nil, true, "200")
	syncResult := post("sync-iam-main-tree", meta+"/syscIAMBaseData", document{}, "200")
	for _, value := range array(syncResult["data"]) {
		row := object(value)
		track(text(row["id"]), "<"+text(row["name"])+">")
	}
	for _, record := range []document{
		{"sourceId": "e", "sourceType": "enterprise", "sourceObj": document{"data": "tenant"}},
		{"sourceId": "r", "sourceGrandId": "e", "sourceType": "region", "sourceObj": document{"data": "region"}},
		{"sourceId": "s", "sourceParentId": "r", "sourceType": "security_domain", "sourceObj": document{"data": "secure"}},
	} {
		importFixture(metadata.index, record)
	}
	post("push-into-cmdb", meta+"/pushCmdb", document{"sourceId": "e"}, "200")
	return run
}

func one(t *testing.T, input any) document {
	t.Helper()
	rows := array(input)
	if len(rows) != 1 {
		t.Fatalf("expected one row, got %v", input)
	}
	return object(rows[0])
}

func fetch(t *testing.T, root, method, path string, input any, headers bool) (int, any) {
	t.Helper()
	var body io.Reader
	if input != nil {
		body = bytes.NewReader(compact(input))
	}
	req, err := http.NewRequest(method, strings.TrimSuffix(root, "/")+path, body)
	if err != nil {
		t.Fatal(err)
	}
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if headers {
		req.Header.Set("userid", "tester")
		req.Header.Set("appid", "sample")
		req.Header.Set("ops-appid", "sample")
		req.Header.Set("X-USER-APPNAME", "Example+App")
	}
	c := &http.Client{Timeout: 6 * time.Second}
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var payload any
	if err := json.NewDecoder(res.Body).Decode(&payload); err != nil {
		t.Fatalf("%s %s HTTP %d %v", method, path, res.StatusCode, err)
	}
	return res.StatusCode, payload
}

func temporaryDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set LIVEOPS_TEST_DATABASE_URL for PostgreSQL integration")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	schema := "legacy_cc_it_" + strings.ToLower(rand.Text())
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP SCHEMA " + schema + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	if u, err := url.Parse(dsn); err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		params := u.Query()
		params.Set("search_path", schema)
		u.RawQuery = params.Encode()
		dsn = u.String()
	} else {
		dsn += " search_path=" + schema
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := db.Exec(Schema); err != nil {
		t.Fatal(err)
	}
	return db
}

type testIntegration struct {
	query  ProjectQuery
	pushes []document
}

func (*testIntegration) EnterpriseList(context.Context) (document, error) {
	return document{"data": []any{document{"attributes": document{"name": "tenant", "display_name_cn": "企业"}}}, "meta": document{"count": 1}}, nil
}
func (s *testIntegration) ProjectList(_ context.Context, q ProjectQuery) (document, error) {
	s.query = q
	return document{"data": []any{document{"id": "project", "attributes": document{"name": "项目", "name_en": "Project"}}}, "meta": document{"count": 1}}, nil
}
func (*testIntegration) BaseData(context.Context, string, string) (document, error) {
	node := func(name, code, kind string, children ...any) document {
		return document{"display_name_cn": name, "module_name": kind, "ext_attributes": []any{document{"attr_name": "code", "value_en": code}}, "child_node": children}
	}
	return node("IAM企业", "tenant", "enterprise", node("IAM账号", "account-1", "account", node("IAM区域", "region-1", "region"))), nil
}
func (s *testIntegration) EnqueueCMDB(_ context.Context, _, _ string, payload document) error {
	s.pushes = append(s.pushes, payload)
	return nil
}
