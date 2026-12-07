package legacyconfig

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "github.com/lib/pq"
)

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("LIVEOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set LIVEOPS_TEST_DATABASE_URL for isolated PostgreSQL integration")
	}
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { admin.Close() })
	schema := "legacy_config_it_" + strings.ToLower(rand.Text())
	if _, err := admin.Exec(`CREATE SCHEMA ` + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec(`DROP SCHEMA ` + schema + ` CASCADE`); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
	})
	u, err := url.Parse(dsn)
	if err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		q := u.Query()
		q.Set("search_path", schema)
		u.RawQuery = q.Encode()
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

func TestConfigContract(t *testing.T) {
	db := testDB(t)
	mux := http.NewServeMux()
	Register(mux, db, nil)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	goRun := exerciseContract(t, server.URL)
	checkPersistentHistory(t, db, goRun.aliases)

	if oracle := os.Getenv("LIVEOPS_LEGACY_JAVA_URL"); oracle != "" {
		t.Run("released-Java", func(t *testing.T) {
			javaRun := exerciseContract(t, oracle)
			for i, step := range goRun.steps {
				if javaRun.steps[i].name != step.name {
					t.Fatalf("scenario order differs at step %d", i)
				}
				want := javaRun.normalize(t, javaRun.steps[i].body, "")
				got := goRun.normalize(t, step.body, "")
				if !reflect.DeepEqual(want, got) {
					goJSON, _ := json.Marshal(got)
					javaJSON, _ := json.Marshal(want)
					t.Errorf("%s\nGo   %s\nJava %s", step.name, goJSON, javaJSON)
				}
			}
			t.Logf("compared %d HTTP responses against the released Java controllers", len(goRun.steps))
		})
	}
}

type contractStep struct {
	name string
	body map[string]any
}

type contractRun struct {
	steps   []contractStep
	aliases map[string]string
}

func (run contractRun) normalize(t *testing.T, v any, field string) any {
	t.Helper()
	switch v := v.(type) {
	case string:
		if alias, ok := run.aliases[v]; ok {
			return alias
		}
		if field == "createdTime" || field == "lastUpdatedTime" {
			if _, err := time.Parse(dateFormat, v); err != nil {
				t.Fatalf("invalid %s %q: %v", field, v, err)
			}
			return "<timestamp>"
		}
		if field == "id" {
			decimalID(t, v)
			return "<history-id>"
		}
		return v
	case []any:
		out := make([]any, 0, len(v))
		for _, element := range v {
			out = append(out, run.normalize(t, element, field))
		}
		return out
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, element := range v {
			out[key] = run.normalize(t, element, key)
		}
		return out
	default:
		return v
	}
}

func decimalID(t *testing.T, id string) {
	t.Helper()
	if n, err := strconv.ParseInt(id, 10, 64); n <= 0 || err != nil {
		t.Fatalf("expected decimal Snowflake id, got %q", id)
	}
}

func exerciseContract(t *testing.T, base string) contractRun {
	t.Helper()
	run := contractRun{aliases: map[string]string{}}
	client := &http.Client{Timeout: 8 * time.Second}
	primary := map[string]string{"userid": "legacy-writer", "ops-appid": "legacy-app"}
	editor := map[string]string{"userid": "legacy-editor", "X-USER-APPID": "other-app", "appid": "other-app"}
	withoutApp := map[string]string{"userid": "legacy-writer"}
	call := func(name, method, path string, payload any, headers map[string]string, code, message string) any {
		t.Helper()
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		if raw, ok := payload.(json.RawMessage); ok {
			body = raw
		}
		req, err := http.NewRequest(method, strings.TrimSuffix(base, "/")+Prefix+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		} else {
			req.Body = http.NoBody
			req.ContentLength = 0
		}
		for key, v := range headers {
			req.Header.Set(key, v)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		wire, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		var result map[string]any
		if err := json.Unmarshal(wire, &result); err != nil {
			t.Fatalf("%s: %d %s: %v", name, res.StatusCode, wire, err)
		}
		if res.StatusCode != http.StatusOK || res.Header.Get("Content-Type") != "application/json" || result["code"] != code || result["message"] != message {
			t.Fatalf("%s: expected HTTP 200 and (%s, %s), got %d %s", name, code, message, res.StatusCode, wire)
		}
		run.steps = append(run.steps, contractStep{name, result})
		return result["data"]
	}
	get := func(name, path string, headers map[string]string) any {
		return call(name, "GET", path, nil, headers, "200", "SUCCESS")
	}
	write := func(name, method, path string, payload any, headers map[string]string) {
		t.Helper()
		data := call(name, method, path, payload, headers, "200", "SUCCESS")
		if items := listOf(t, data); len(items) != 0 {
			t.Fatalf("%s: expected empty success data, got %v", name, items)
		}
	}
	track := func(item map[string]any, alias string) string {
		t.Helper()
		id, ok := item["id"].(string)
		if !ok {
			t.Fatalf("%s: missing id in %v", alias, item)
		}
		decimalID(t, id)
		run.aliases[id] = alias
		return id
	}

	const cfg = "/cfg"
	const history = "/cfg/history/list"
	const newest = "/cfg/history/getLatestVersion"
	const env = "/env"
	const paged = "/env?pageNum=1&pageSize=10"
	const nextStoredSecond = 1050 * time.Millisecond
	list := listOf(t, get("empty-configs", cfg, nil))
	if len(list) != 0 {
		t.Fatalf("config run needs an empty database, got %v", list)
	}
	assertPage(t, get("empty-envs", paged, primary), 0)
	call("absent-page", "GET", env, nil, primary, "201", "系统错误！")
	call("bad-page", "GET", env+"?pageNum=0&pageSize=10", nil, primary, "5000", "分页参数异常")
	call("missing-app", "GET", paged, nil, withoutApp, "5000", "上下文应用id找不到")
	call("conflicting-app", "GET", paged, nil, map[string]string{"appid": "a", "ops-appid": "b"}, "5000", "上下文应用id找不到")
	call("missing-type", "POST", cfg, cfgPayload("alpha", "alpha", "[]", false, "", map[string]any{"type": nil}), primary, "5000", "type不能为空")
	call("missing-all", "POST", cfg, cfgPayload("alpha", "alpha", "[]", nil, "", nil), primary, "5000", "是否全局配置不能为空")
	call("invalid-type", "POST", cfg, cfgPayload("alpha", "alpha", "[]", false, "", map[string]any{"type": "TEXT"}), primary, "201", invalidConfig)
	call("duplicate-key", "POST", cfg, cfgPayload("alpha", "alpha", `[{"key":1,"value":true},{"key":"1","value":0}]`, false, "", nil), primary, "201", invalidConfig)
	call("nested-syntax", "POST", cfg, cfgPayload("alpha", "alpha", "{}", false, "", nil), primary, "5000", "syntax error, expect [, actual {, pos 0, fieldName null  请检查参数中的JSON类型参数")
	call("invalid-key-object", "POST", cfg, cfgPayload("alpha", "alpha", "[1]", false, "", nil), primary, "201", "系统错误！")
	call("missing-user", "POST", cfg, cfgPayload("alpha", "alpha", "[]", true, "", nil), nil, "5000", "上下文用户id找不到")
	call("missing-environment-name", "POST", env, map[string]any{"code": "env-one"}, primary, "5000", "环境名称不能为空")
	call("invalid-env-version", "POST", env, map[string]any{"name": "env-one", "code": "env-one", "version": "bad"}, primary, "5000", "parseInt error, field : version  请检查参数中的JSON类型参数")

	const initialConfig = `[{"key":"application.url","value":false}]`
	write("create-app-cfg", "POST", cfg, cfgPayload("alpha", "alpha", initialConfig, false, " ", map[string]any{"appid": "body-app"}), primary)
	alpha := firstObject(t, get("lookup-app-cfg", cfg+"/?code=alpha&appid=ignored", editor))
	alphaID := track(alpha, "<config-alpha>")
	if alpha["appid"] != "legacy-app" || alpha["version"] != "0.0.0.0" || alpha["all"] != nil || alpha["description"] != "" || alpha["config"] != initialConfig {
		t.Fatalf("unexpected created config: %v", alpha)
	}
	time.Sleep(nextStoredSecond)
	write("create-global-cfg", "POST", cfg, cfgPayload("beta", "beta", `[{key:'site',value:[]},,]`, true, "v0", nil), withoutApp)
	beta := firstObject(t, get("lookup-global-cfg", cfg+"?name%5B%5D=beta", nil))
	betaID := track(beta, "<config-beta>")
	if beta["appid"] != "All" {
		t.Fatalf("expected global appid, got %v", beta)
	}
	call("duplicate-name-type", "POST", cfg, cfgPayload("alpha", "unique", "[]", true, "", nil), withoutApp, "201", "配置类型与名称已存在")
	call("duplicate-code", "POST", cfg, cfgPayload("unique", "alpha", "[]", false, "", nil), editor, "201", "配置编码已存在")
	if len(listOf(t, get("wrong-version-predicate", cfg+"?version=0.0.0.0", nil))) != 0 {
		t.Fatal("version predicate should use config parameter")
	}
	if len(listOf(t, get("ignored-history-identity", history+"?cId="+alphaID+"&name=unknown", nil))) != 2 {
		t.Fatal("legacy history VO identity fields should remain ignored")
	}
	if len(listOf(t, get("history-audit-filter", history+"?createdBy=absent", nil))) != 0 {
		t.Fatal("history VO should bind inherited audit fields")
	}
	if len(listOf(t, get("no-latest-id", newest, nil))) != 0 {
		t.Fatal("latest history without cId should be empty")
	}
	call("reject-type-change", "PUT", cfg, cfgPayload("alpha", "other-code", "[]", false, "v1", map[string]any{"id": alphaID, "type": "json"}), editor, "201", "应用服务配置类型不允许修改")
	call("rollback-absent-version", "PUT", cfg, cfgPayload("alpha", "ignored", "[]", true, "", map[string]any{"id": alphaID}), editor, "201", "数据操作失败！")
	if item := firstObject(t, get("read-after-rollback", cfg+"?id="+alphaID, nil)); item["config"] != initialConfig || item["appid"] != "legacy-app" {
		t.Fatalf("failed snapshot must roll back the edited head: %v", item)
	}
	time.Sleep(nextStoredSecond)
	write("update-config-v1", "PUT", cfg, cfgPayload("alpha-edited", "ignored", `[{"key":"x","value":"before"}]`, false, "v1", map[string]any{"id": alphaID}), editor)
	time.Sleep(nextStoredSecond)
	write("update-same-version", "PUT", cfg, cfgPayload("alpha-edited", "ignored", `[{"key":"x","value":"after"}]`, false, "v1", map[string]any{"id": alphaID}), editor)
	latest := listOf(t, get("latest-per-config-version", newest+"?cId="+alphaID, nil))
	if len(latest) != 2 || object(t, latest[0])["version"] != "v1" || object(t, latest[0])["lastUpdatedBy"] != "legacy-editor" || object(t, latest[0])["code"] != "alpha" || object(t, latest[0])["cId"] != alphaID || object(t, latest[0])["config"] != `[{"key":"x","value":"after"}]` {
		t.Fatalf("unexpected latest per version: %v", latest)
	}
	if len(listOf(t, get("editor-history", history+"?lastUpdatedBy=legacy-editor", nil))) != 2 {
		t.Fatal("expected two snapshots created by the editor")
	}
	call("missing-config", "DELETE", cfg+"?id=missing", nil, nil, "201", "应用配置不存在")
	write("delete-config", "DELETE", cfg+"?id="+alphaID, nil, nil)
	if len(listOf(t, get("retained-history", newest+"?cId="+alphaID, nil))) != 2 {
		t.Fatal("history must survive deleting config head")
	}

	write("create-environment-one", "POST", env, map[string]any{
		"name": "env-one", "code": "env-one", "configList": []any{betaID, nil, alphaID, ""},
		"appid": "ignored", "isPushed": 1, "version": 20,
	}, primary)
	firstEnv := assertPage(t, get("read-environment-one", paged+"&code=env-one", editor), 1)[0]
	envID := track(firstEnv, "<environment-one>")
	if firstEnv["appid"] != "legacy-app" || firstEnv["version"] != float64(1) || firstEnv["isPushed"] != float64(0) || !reflect.DeepEqual(firstEnv["configList"], []any{betaID, "", alphaID}) {
		t.Fatalf("unexpected created environment: %v", firstEnv)
	}
	time.Sleep(nextStoredSecond)
	write("create-environment-two", "POST", env, map[string]any{"name": "env-two", "code": "env-two", "configList": "edge-a,edge-b"}, editor)
	secondEnv := assertPage(t, get("read-environment-two", paged+"&code=env-two", primary), 1)[0]
	track(secondEnv, "<environment-two>")
	if !reflect.DeepEqual(secondEnv["configList"], []any{"edge-a", "edge-b"}) {
		t.Fatalf("expected comma-separated legacy config list, got %v", secondEnv["configList"])
	}
	assertPage(t, get("first-env-page", env+"?pageNum=1&pageSize=1", primary), 1)
	page := assertPage(t, get("second-env-page", env+"?pageNum=2&pageSize=1", primary), 1)
	if page[0]["id"] != envID {
		t.Fatalf("second page should contain the earlier environment, got %v", page)
	}
	page = assertPage(t, get("beyond-env-page", env+"?pageNum=9&pageSize=1", primary), 1)
	if page[0]["id"] != envID {
		t.Fatalf("reasonable pagination should clamp to final page, got %v", page)
	}
	assertPage(t, get("ignored-env-query-fields", paged+"&isPushed=0&version=88&appid=unused", primary), 2)
	assertPage(t, get("match-env-config-list", paged+"&configList="+betaID+"&configList=&configList="+alphaID+"&configList=", primary), 1)
	call("duplicate-environment-name", "PUT", env, map[string]any{"id": envID, "name": "env-two", "code": "ignored"}, editor, "201", "环境名称已存在")
	write("update-environment", "PUT", env, map[string]any{"id": envID, "name": "env-one-edited", "code": "env-two", "appid": "ignored"}, editor)
	updated := assertPage(t, get("read-updated-env", paged+"&id="+envID, primary), 1)[0]
	if updated["version"] != float64(2) || updated["appid"] != "legacy-app" || updated["code"] != "env-one" || updated["lastUpdatedBy"] != "legacy-editor" || len(listOf(t, updated["configList"])) != 0 {
		t.Fatalf("unexpected environment replacement: %v", updated)
	}
	call("unknown-environment", "DELETE", env+"?id=unknown", nil, primary, "201", "环境不存在")
	write("delete-env", "DELETE", env+"?id="+envID, nil, primary)
	assertPage(t, get("read-deleted-env", paged+"&id="+envID, primary), 0)
	return run
}

func cfgPayload(name, code, config string, all any, version string, extra map[string]any) map[string]any {
	data := map[string]any{"name": name, "code": code, "config": config, "type": "JSON", "all": all}
	if version != "" {
		data["version"] = version
	}
	for key, value := range extra {
		data[key] = value
	}
	return data
}

func object(t *testing.T, value any) map[string]any {
	t.Helper()
	fields, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("expected object, got %v", value)
	}
	return fields
}

func listOf(t *testing.T, value any) []any {
	t.Helper()
	items, ok := value.([]any)
	if !ok {
		t.Fatalf("expected array, got %v", value)
	}
	return items
}

func firstObject(t *testing.T, value any) map[string]any {
	t.Helper()
	items := listOf(t, value)
	if len(items) != 1 {
		t.Fatalf("expected one row, got %v", items)
	}
	return object(t, items[0])
}

func assertPage(t *testing.T, value any, size int) []map[string]any {
	t.Helper()
	data := object(t, value)
	list := listOf(t, data["list"])
	if len(list) != size || data["pageNum"] != float64(1) || data["pageSize"] != float64(size) || data["total"] != float64(size) || data["totalPage"] != float64(1) {
		t.Fatalf("unexpected page: %v", value)
	}
	items := make([]map[string]any, 0, len(list))
	for _, item := range list {
		items = append(items, object(t, item))
	}
	return items
}

func checkPersistentHistory(t *testing.T, db *sql.DB, aliases map[string]string) {
	t.Helper()
	var alpha, beta, envOne string
	for id, name := range aliases {
		switch name {
		case "<config-alpha>":
			alpha = id
		case "<config-beta>":
			beta = id
		case "<environment-one>":
			envOne = id
		}
	}
	var count int
	if err := db.QueryRow(`SELECT count(*) FROM config_cfg_history WHERE c_id=$1`, alpha).Scan(&count); err != nil || count != 3 {
		t.Fatalf("expected three app configuration snapshots, got %d: %v", count, err)
	}
	var configIDs, actor, name string
	if err := db.QueryRow(`SELECT config_list,last_updated_by,name FROM config_env_history WHERE e_id=$1 AND version=1`, envOne).Scan(&configIDs, &actor, &name); err != nil || configIDs != beta+",,"+alpha || actor != "legacy-editor" || name != "env-one" {
		t.Fatalf("unexpected pre-update env snapshot %q %q %q: %v", configIDs, actor, name, err)
	}
	var nullableIDs sql.NullString
	if err := db.QueryRow(`SELECT config_list,last_updated_by,name FROM config_env_history WHERE e_id=$1 AND version=2`, envOne).Scan(&nullableIDs, &actor, &name); err != nil || nullableIDs.Valid || actor != "legacy-writer" || name != "env-one-edited" {
		t.Fatalf("unexpected pre-delete env snapshot %v %q %q: %v", nullableIDs, actor, name, err)
	}
	if err := db.QueryRow(`SELECT count(*) FROM config_env_history`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("expected exactly two env snapshots, got %d: %v", count, err)
	}
}
