package app

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/configcenter"
	"hiops/internal/delivery"
	"hiops/internal/gateway"
	"hiops/internal/keyring"
	"hiops/internal/store"
)

func TestOriginalDAOStorageAtStartup(t *testing.T) {
	key := strings.Repeat("5f", 32)
	// A cold-start failure must also roll back the schema changes.
	fresh := environmentTestDB(t)
	if _, err := New(t.Context(), fresh, Options{}); err == nil {
		t.Fatal("cold startup without credentials unexpectedly succeeded")
	}
	var clean bool
	if err := fresh.QueryRow("SELECT to_regclass('store_schema_versions') IS NULL AND to_regclass('relay_schema_versions') IS NULL").Scan(&clean); err != nil || !clean {
		t.Fatalf("failed startup leaked database changes: %v", err)
	}
	var workers sync.WaitGroup
	var servers [2]*Server
	var outcomes [2]error
	for i := range servers {
		workers.Go(func() {
			servers[i], outcomes[i] = New(t.Context(), fresh, Options{AdminPassword: testEnvironmentPassword})
		})
	}
	workers.Wait()
	for _, err := range outcomes {
		if err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := fresh.QueryRow("SELECT count(*) FROM iam_users WHERE id='initial-admin'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("cold startup initialized administrator %d times: %v", n, err)
	}
	// Verify clean fresh schema has zero business rows.
	for _, table := range []string{"config_labels", "config_items", "config_label_groups", "config_master_data", "config_monitor_views", "gateway_upstreams", "gateway_rules", "gateway_calls", "gateway_rate_counters", "config_files"} {
		var count int
		if err := fresh.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
			t.Fatalf("startup of %s created %d business rows: %v", table, count, err)
		}
	}

	// Build a genuine v72 root + sibling environment database (without fragile reverse-DDL)
	// and upgrade cleanly through v73..v140 via real New() startup and lazy env migration.
	v72DB := environmentTestDB(t)
	var upTo72 []schemaMigration
	for _, m := range schemaMigrations() {
		if m.Version <= 72 {
			upTo72 = append(upTo72, m)
		}
	}
	tx72, err := v72DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(t.Context(), tx72, upTo72); err != nil {
		_ = tx72.Rollback()
		t.Fatalf("apply v72 root schema: %v", err)
	}
	var baseSchemaName string
	if err := tx72.QueryRowContext(t.Context(), "SELECT current_schema()").Scan(&baseSchemaName); err != nil {
		_ = tx72.Rollback()
		t.Fatal(err)
	}
	const other = "v72-other-env"
	namespace := environmentNamespace(baseSchemaName, other)
	var adminHash string
	if err := fresh.QueryRow("SELECT password_hash FROM iam_users WHERE id='initial-admin'").Scan(&adminHash); err != nil {
		_ = tx72.Rollback()
		t.Fatal(err)
	}
	for _, stmt := range []struct {
		q    string
		args []any
	}{
		{`INSERT INTO projects(id,name) VALUES('main','默认环境'),($1,'DAO 仓库隔离验收')`, []any{other}},
		{`INSERT INTO users(id,username,name,password_hash,is_admin,account_status) VALUES('initial-admin','admin','初始管理员',$1,true,'active')`, []any{adminHash}},
		{`INSERT INTO memberships(project_id,user_id,role) VALUES('main','initial-admin','admin'),($1,'initial-admin','admin')`, []any{other}},
		{`INSERT INTO ` + store.LegacyTablePrefix + `environment_storage(environment_id,namespace,schema_version) VALUES($1,$2,72)`, []any{other, namespace}},
		{`CREATE SCHEMA IF NOT EXISTS ` + namespace, nil},
	} {
		if _, err := tx72.ExecContext(t.Context(), stmt.q, stmt.args...); err != nil {
			_ = tx72.Rollback()
			t.Fatalf("seed v72 root + sibling: %v", err)
		}
	}
	if err := withEnvironmentTables(t.Context(), tx72, namespace, func() error {
		for _, m := range upTo72 {
			if !m.PerEnvironment {
				continue
			}
			if _, err := tx72.ExecContext(t.Context(), m.DDL); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		_ = tx72.Rollback()
		t.Fatalf("apply v72 sibling schema: %v", err)
	}
	if err := tx72.Commit(); err != nil {
		t.Fatal(err)
	}
	const docID = "same-id"
	seedV72 := func(targetSchema, id string) {
		t.Helper()
		txSeed, err := v72DB.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer txSeed.Rollback()
		run := func() error {
			for _, doc := range []struct {
				family string
				fields map[string]any
			}{
				{"ops_configlabel_t", map[string]any{"confId": docID, "appId": id, "labelName": id, "unknownHistoricalField": "retain"}},
				{"ops_configparams_t", map[string]any{"paramsId": docID, "confId": docID, "type": "string", "key": "zone", "name": "zone", "value": id}},
				{"ops_configgrouplabel_t", map[string]any{"groupId": docID, "appId": id, "type": "config", "groupName": id}},
				{"ops_monitor_view_t", map[string]any{"mvId": docID, "appId": id, "mvName": id, "mvBody": map[string]any{"owner": id}}},
				{"dp_metaresource_t", map[string]any{"sourceId": docID, "appId": id, "sourceName": id, "sourceParentId": "default", "sourceType": "enterprise", "sourceObj": map[string]any{"data": id}}},
			} {
				raw, _ := json.Marshal(doc.fields)
				if _, err := txSeed.Exec(`INSERT INTO legacy_config_center_docs(kind,id,payload) VALUES($1,$2,$3::jsonb)`, doc.family, docID, string(raw)); err != nil {
					return err
				}
			}
			ruleRaw, _ := json.Marshal(gateway.LimitConfig{ID: docID, AppID: &id, Description: &id})
			if _, err := txSeed.Exec(`INSERT INTO legacy_limit_config(id, payload) VALUES($1, $2::jsonb)`, docID, ruleRaw); err != nil {
				return err
			}
			if _, err := txSeed.Exec(`INSERT INTO legacy_request_monitor(id, api_id, create_date, status, response_info) VALUES($1, $2, $3, 'fail', $4)`,
				docID, docID, time.Now().Format("20060102"), id); err != nil {
				return err
			}
			ciphertext, err := keyring.SealCredential(key, "config/"+docID, "environment: "+id)
			if err != nil {
				return err
			}
			if _, err := txSeed.Exec("INSERT INTO "+store.LegacyTablePrefix+"config_file(id,appid,group_name,file_name,current_version) VALUES($1,$2,'revisions','app.yml',0)", docID, id); err != nil {
				return err
			}
			_, err = txSeed.Exec("INSERT INTO "+store.LegacyTablePrefix+"config_revision(file_id,revision,contents) VALUES($1,0,$2)", docID, ciphertext)
			return err
		}
		if targetSchema != "" {
			err = withEnvironmentTables(t.Context(), txSeed, targetSchema, run)
		} else {
			err = run()
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := txSeed.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	seedV72("", "main")
	seedV72(namespace, other)

	restarted, err := New(t.Context(), v72DB, Options{
		EnvironmentDSN: os.Getenv("HIOPS_TEST_DATABASE_URL"),
		Delivery:       delivery.Options{CredentialKey: key},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(restarted) })
	for _, table := range []string{"node_enrollments"} {
		var rootTable, localTable bool
		if err := v72DB.QueryRow(`SELECT to_regclass($2::text) IS NOT NULL,
 to_regclass(format('%I.%I',$1::text,$2::text)) IS NOT NULL`, namespace, table).Scan(&rootTable, &localTable); err != nil || !rootTable || localTable {
			t.Fatalf("upgraded %s scope: root=%t local=%t err=%v", table, rootTable, localTable, err)
		}
	}
	var version int
	if err := v72DB.QueryRow("SELECT max(version) FROM store_schema_versions").Scan(&version); err != nil || version < foundationSaltOpsSchemaVersion {
		t.Fatalf("managed file migration version: %d: %v", version, err)
	}
	if err := v72DB.QueryRow("SELECT schema_version FROM env_storages WHERE environment_id=$1", other).Scan(&version); err != nil || version != 72 {
		t.Fatalf("startup should leave inactive environment at v72: %d: %v", version, err)
	}
	if _, err := restarted.legacyEnvironment(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	if err := v72DB.QueryRow("SELECT schema_version FROM env_storages WHERE environment_id=$1", other).Scan(&version); err != nil || version < foundationSaltOpsSchemaVersion {
		t.Fatalf("lazy environment migration version: %d: %v", version, err)
	}
	for _, schema := range []string{"", namespace} {
		var canCreateParents sql.NullBool
		paths, foundation := "node_salt_file_jobs", "node_basic_salt_targets"
		if schema != "" {
			paths = schema + "." + paths
			foundation = schema + "." + foundation
		}
		if err := v72DB.QueryRow("SELECT make_dirs FROM " + paths + " LIMIT 1").Scan(&canCreateParents); err != sql.ErrNoRows {
			t.Fatalf("upgraded directory intent column in %s: %v", paths, err)
		}
		var started sql.NullBool
		if err := v72DB.QueryRow("SELECT attributes_started FROM " + foundation + " LIMIT 1").Scan(&started); err != sql.ErrNoRows {
			t.Fatalf("upgraded Foundation Salt target table in %s: %v", foundation, err)
		}
	}
	h := restarted.Handler(nil)
	admin := loginProjectionUser(t, h, "admin")
	call := func(method, path string, input any) map[string]any {
		t.Helper()
		r := startupStorageJSON(t, h, method, path, input, admin)
		if r["code"] == "201" || r["status"] == float64(-1) {
			t.Fatalf("%s rejected authorized request: %v", path, r)
		}
		return r
	}
	first := func(rows any) map[string]any {
		t.Helper()
		list, ok := rows.([]any)
		if !ok || len(list) != 1 {
			t.Fatalf("expected a single document: %v", rows)
		}
		return list[0].(map[string]any)
	}
	for _, id := range []string{"main", other} {
		identityRequest(t, h, "POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": id}, admin, 200, nil)
		manager := configcenter.ManagerPrefix
		conf := call("POST", manager+"/queryConfigs", map[string]string{"operationType": "all", "confId": docID})
		label := first(conf["data"])
		if label["labelName"] != id || label["unknownHistoricalField"] != nil || first(label["configs"])["value"] != id {
			t.Fatalf("label/params or field projection: %+v", label)
		}
		if group := call("POST", manager+"/queryGroup", map[string]string{"type": "config"}); first(group["group"])["groupName"] != id {
			t.Fatal(group)
		}
		if view := call("POST", configcenter.MonitorPath, map[string]string{"optType": "query", "mvId": docID}); first(view["data"])["mvName"] != id {
			t.Fatal(view)
		}
		meta := call("POST", configcenter.MetadataPrefix+"/query2", map[string]string{"parentId": "default"})
		raw, _ := json.Marshal(meta)
		if !strings.Contains(string(raw), "\"sourceName\":\""+id+"\"") {
			t.Fatalf("metadata not scoped: %s", raw)
		}
		rule := call("POST", gateway.Prefix+"/queryOne", map[string]string{"id": docID})
		if rule["data"].(map[string]any)["desc"] != id {
			t.Fatal(rule)
		}
		monitor := call("POST", gateway.Prefix+"/queryMonitor", map[string]string{"apiId": docID})
		if monitor["historyCount"] != float64(1) || monitor["historySuccessCount"] != float64(0) {
			t.Fatal(monitor)
		}
		files := call("GET", configcenter.ConfigPrefix+"queryAppConfig?confId="+docID, nil)
		file := first(files["data"].(map[string]any)["list"])
		if file["currFileText"] != "environment: "+id || file["currVersion"] != "V0" {
			t.Fatal(file)
		}
		updated := call("POST", configcenter.ConfigPrefix+"manAppConfig", map[string]string{
			"confId": docID, "currVersion": "V0", "groupName": "revisions", "fileName": "app.yml", "currFileText": "updated: " + id,
		})
		if updated["data"].(map[string]any)["currVersion"] != "V1" {
			t.Fatal(updated)
		}
	}
	if err := v72DB.QueryRow("SELECT to_regclass($1) IS NOT NULL AND to_regclass('legacy_config_center_docs') IS NULL AND EXISTS (SELECT 1 FROM config_labels WHERE payload ? 'unknownHistoricalField')", namespace+".gateway_calls").Scan(&clean); err != nil || !clean {
		t.Fatalf("migration was not replayed or prior fields lost: %v", err)
	}
}

func TestOriginalRuntimePersistsRequestInfoPerEnvironment(t *testing.T) {
	var sent atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		if r.URL.Path == "/rejected" {
			http.Error(w, "fixture upstream error", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, "{\"ok\":true}")
	}))
	defer upstream.Close()
	origins, _ := json.Marshal(map[string]string{"fixture": upstream.URL})
	s, h := projectionServer(t, Options{Upstreams: string(origins)})
	admin := loginProjectionUser(t, h, "admin")
	other := createProjectionEnvironment(t, h, admin, "运行时仓库隔离验收")
	member := grantProjectionUser(t, h, admin, other, "runtime-observer", "operator")
	user := loginProjectionUser(t, h, member.Username)
	sibling, err := s.legacyEnvironment(t.Context(), other)
	if err != nil {
		t.Fatal(err)
	}
	for id, db := range map[string]*sql.DB{"main": s.DB, other: sibling.db} {
		for rule, path := range map[string]string{"same-rule": "/ok", "upstream-error": "/rejected"} {
			record := gateway.LimitConfig{ID: rule, AppID: &id, AppKey: new(rule + "-confidential-key"), URL: new("svc://fixture" + path), Method: new("GET"),
				IsLimit: new(rule == "same-rule"), Limit: &map[string]*int32{"MINUTES": new(int32(1)), "HOURS": new(int32(1)), "DAYS": new(int32(1))}}
			if err := gateway.NewStore(db).SaveLimitConfig(t.Context(), record); err != nil {
				t.Fatal(err)
			}
		}
	}
	call := func(handler http.Handler, cookie *http.Cookie, key string, code int) string {
		t.Helper()
		req := httptest.NewRequest("GET", gateway.DispatchPrefix+"fixture/resource?token=private-query", nil)
		req.Header.Set("appkey", key)
		req.Header.Set("Authorization", "Bearer private-fixture")
		req.Header.Set("appid", "spoof")
		req.AddCookie(cookie)
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		if out.Code != code {
			t.Fatalf("runtime returned HTTP %d, expected %d: %s", out.Code, code, out.Body)
		}
		return out.Header().Get("X-HiOPS-Call-ID")
	}
	first := call(h, user, "same-rule-confidential-key", 200)
	second := call(h, user, "same-rule-confidential-key", 429)
	upFailure := call(h, user, "upstream-error-confidential-key", 502)
	wrongKey := call(h, user, "unregistered", 400)
	if sent.Load() != 2 {
		t.Fatalf("incorrect number of delivered attempts: %d", sent.Load())
	}
	check := func(handler http.Handler, cookie *http.Cookie, receipt, app, rule, unit string, status, limit float64) {
		t.Helper()
		var out map[string]any
		identityRequest(t, handler, "GET", gateway.Prefix+"/request-info/"+receipt, nil, cookie, 200, &out)
		if out["appid"] != app || out["apiId"] != rule || out["limitUnit"] != unit && !(unit == "" && out["limitUnit"] == nil) ||
			out["httpStatus"] != status || out["state"] != "completed" || limit > 0 && (out["configuredLimit"] != limit || out["observedLimit"] != limit) {
			t.Fatalf("request receipt: %+v", out)
		}
	}
	check(h, user, first, other, "same-rule", "", 200, 0)
	check(h, user, second, other, "same-rule", "MINUTES", 429, 1)
	check(h, user, upFailure, other, "upstream-error", "", 502, 0)
	identityRequest(t, h, "GET", gateway.Prefix+"/request-info/"+first, nil, admin, 404, nil)
	identityRequest(t, h, "GET", gateway.Prefix+"/request-info/"+wrongKey, nil, user, 404, nil)
	monitor := startupStorageJSON(t, h, "POST", gateway.Prefix+"/queryMonitor", map[string]string{"apiId": "same-rule"}, user)
	if monitor["historyCount"] != float64(2) || monitor["historySuccessCount"] != float64(1) {
		t.Fatalf("request receipts and original monitor disagree: %v", monitor)
	}
	var leaked bool
	if err := sibling.db.QueryRow("SELECT EXISTS(SELECT 1 FROM gateway_calls r WHERE to_jsonb(r)::text ~ 'private-fixture|private-query|confidential-key|spoof')").Scan(&leaked); err != nil || leaked {
		t.Fatalf("sensitive request content retained: %v", err)
	}
	schema := projectionSchema(t, s, other)
	if _, err := s.DB.Exec("ALTER TABLE " + schema + ".gateway_calls ADD CONSTRAINT reject_runtime_start CHECK (false) NOT VALID"); err != nil {
		t.Fatal(err)
	}
	call(h, user, "upstream-error-confidential-key", 503)
	if sent.Load() != 2 {
		t.Fatal("request sent even though persistent preflight failed")
	}
	if _, err := s.DB.Exec("ALTER TABLE " + schema + ".gateway_calls DROP CONSTRAINT reject_runtime_start"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("ALTER TABLE " + schema + ".gateway_calls ADD CONSTRAINT fail_runtime_monitor CHECK (NOT has_monitor) NOT VALID"); err != nil {
		t.Fatal(err)
	}
	unknown := call(h, user, "upstream-error-confidential-key", 500)
	var pending map[string]any
	identityRequest(t, h, "GET", gateway.Prefix+"/request-info/"+unknown, nil, user, 200, &pending)
	if pending["state"] != "unconfirmed" || pending["httpStatus"] != nil || sent.Load() != 3 {
		t.Fatalf("ambiguous result was fabricated or retried upstream: %v", pending)
	}
	if err := sibling.db.QueryRow("SELECT id FROM gateway_calls WHERE id=$1 AND has_monitor", unknown).Scan(new(string)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("monitor was partially written: %v", err)
	}
	if _, err := s.DB.Exec("ALTER TABLE " + schema + ".gateway_calls DROP CONSTRAINT fail_runtime_monitor"); err != nil {
		t.Fatal(err)
	}
	// Recreate a single serialization rejection after the outbound request.
	// Sequence advancement survives transaction rollback, making the retry deterministic.
	if _, err := sibling.db.Exec("CREATE SEQUENCE runtime_receipt_retry_fixture"); err != nil {
		t.Fatal(err)
	}
	if _, err := sibling.db.Exec("CREATE FUNCTION force_runtime_receipt_retry() RETURNS trigger LANGUAGE plpgsql AS $$ " +
		"BEGIN IF nextval('runtime_receipt_retry_fixture')=1 THEN RAISE SQLSTATE '40001'; END IF; RETURN NEW; END $$"); err != nil {
		t.Fatal(err)
	}
	if _, err := sibling.db.Exec("CREATE TRIGGER force_runtime_receipt_retry BEFORE UPDATE ON gateway_calls FOR EACH ROW WHEN (NEW.has_monitor AND NOT OLD.has_monitor) EXECUTE FUNCTION force_runtime_receipt_retry()"); err != nil {
		t.Fatal(err)
	}
	retried := call(h, user, "upstream-error-confidential-key", 502)
	check(h, user, retried, other, "upstream-error", "", 502, 0)
	var attempts int
	if err := sibling.db.QueryRow("SELECT last_value FROM runtime_receipt_retry_fixture").Scan(&attempts); err != nil || attempts != 2 || sent.Load() != 4 {
		t.Fatalf("expected two database attempts and a single additional outbound call, got %d and %d: %v", attempts, sent.Load(), err)
	}
	main := call(h, admin, "same-rule-confidential-key", 200)
	check(h, admin, main, "main", "same-rule", "", 200, 0)
	restarted, err := New(t.Context(), s.DB, s.options)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(restarted) })
	reopen := restarted.Handler(nil)
	check(reopen, user, first, other, "same-rule", "", 200, 0)
	identityRequest(t, reopen, "GET", gateway.Prefix+"/request-info/"+unknown, nil, user, 200, &pending)
	if pending["state"] != "unconfirmed" || sent.Load() != 5 {
		t.Fatalf("restarting caused external replay or lost the receipt: %v", pending)
	}
}

func startupStorageJSON(t *testing.T, h http.Handler, method, path string, body any, cookie *http.Cookie) map[string]any {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(method, path, bytes.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	r.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var result map[string]any
	if w.Code != 200 {
		t.Fatalf("%s: HTTP %d %s", path, w.Code, w.Body)
	}
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatalf("%s: decode %q: %v", path, w.Body, err)
	}
	return result
}
