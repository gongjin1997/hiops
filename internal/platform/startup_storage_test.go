package platform

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"liveops/internal/legacyconfigcenter"
	"liveops/internal/legacydelivery"
	"liveops/internal/legacyobject"
	"liveops/internal/legacyruntime"
	"liveops/internal/legacysystem"
)

func TestOriginalDAOStorageAtStartup(t *testing.T) {
	key := strings.Repeat("5f", 32)
	// A cold-start failure must also roll back the schema changes.
	fresh := environmentTestDB(t)
	if _, err := New(t.Context(), fresh, Options{}); err == nil {
		t.Fatal("cold startup without credentials unexpectedly succeeded")
	}
	var clean bool
	if err := fresh.QueryRow("SELECT to_regclass('relay_schema_versions') IS NULL").Scan(&clean); err != nil || !clean {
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
	if err := fresh.QueryRow("SELECT count(*) FROM users WHERE id='initial-admin'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("cold startup initialized administrator %d times: %v", n, err)
	}
	s, h := projectionServer(t, Options{Delivery: legacydelivery.Options{CredentialKey: key}})
	admin := loginProjectionUser(t, h, "admin")
	other := createProjectionEnvironment(t, h, admin, "DAO 仓库隔离验收")
	sibling, err := s.legacyEnvironment(t.Context(), other)
	if err != nil {
		t.Fatal(err)
	}
	namespace := projectionSchema(t, s, other)
	for _, db := range []*sql.DB{s.DB, sibling.db} {
		for _, table := range []string{"legacy_config_center_docs", "legacy_limit_config", "legacy_request_data", "legacy_request_monitor", "legacy_runtime_router", "legacy_runtime_request_info", "liveops_config_file"} {
			var count int
			if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&count); err != nil || count != 0 {
				t.Fatalf("startup of %s created %d business rows: %v", table, count, err)
			}
		}
		// Recreate the actual pre-73 layout before replaying the migration
		// ledger. Later indexes and private work rows do not exist at v72.
		if _, err := db.Exec(`DROP TRIGGER liveops_bridge_service_parameter_import_accept ON liveops_service_parameter_import;
DROP TRIGGER liveops_bridge_service_parameter_import_hide ON liveops_service_parameter_import;
DROP FUNCTION liveops_bridge_service_parameter_import();
DROP TABLE liveops_basic_salt_targets, liveops_basic_salt_ops, liveops_salt_op_targets, liveops_salt_op_jobs;
ALTER TABLE liveops_basic_targets DROP CONSTRAINT liveops_basic_target_transport_identity, DROP COLUMN transport,
 ALTER COLUMN node_id SET NOT NULL, ALTER COLUMN credential_hash SET NOT NULL;
DROP TABLE liveops_salt_file_backups, liveops_salt_file_targets, liveops_salt_file_jobs, liveops_salt_file_rules, liveops_salt_minion_bindings, liveops_role_runtime, liveops_appmodel_csb_stack_receipt, liveops_service_parameter_import_work, liveops_agent_cmdb_report, liveops_appmodel_runtime_work, liveops_engineering_snapshot_key, legacy_runtime_request_info;
DROP FUNCTION liveops_refresh_service_parameter_import_heads();
DROP INDEX liveops_heartbeat_refresh_active, liveops_deployment_default_parameter, liveops_engineering_template_active_order, liveops_engineering_template_queued_order;
ALTER TABLE liveops_engineering_template_work
 DROP CONSTRAINT liveops_engineering_work_input_state, DROP COLUMN validation_inputs,
 ADD CHECK (state IN ('queued','running','done','unknown'))`); err != nil {
			t.Fatal(err)
		}
	}
	// The root and environment schemas must both represent the same old release.
	// At v72 the root-only node queue still used its original v61 layout.
	_, err = s.DB.Exec(`DROP TABLE relay_legacy_agent_maintenance, relay_node_agent_topology, liveops_elb_resource_owner, relay_node_enrollments, relay_node_lifecycle;` + nodeLifecycleSchema + `
ALTER TABLE relay_node_role_active DROP COLUMN stopped_at;
DROP INDEX relay_node_role_lifecycle_request,relay_node_provision_installed,relay_node_provision_latest_boot;
ALTER TABLE relay_node_agent_installs
 DROP CONSTRAINT relay_node_role_lifecycle_binding,
 DROP CONSTRAINT relay_node_agent_installs_action_check,
 DROP CONSTRAINT relay_node_agent_installs_status_check,
 DROP COLUMN lifecycle_binding,DROP COLUMN lifecycle_request_key,DROP COLUMN lifecycle_log_id,
 DROP COLUMN lifecycle_stop_nonce,DROP COLUMN lifecycle_receipt_hash,DROP COLUMN lifecycle_message,
 ADD CHECK (action IN ('install','upgrade','uninstall')),
 ADD CHECK (status IN ('queued','leased','succeeded','failed','rolled_back','expired'));
ALTER TABLE relay_releases DROP COLUMN package_format;
ALTER TABLE projects DROP COLUMN local_deployment_parameters;
DELETE FROM relay_schema_versions WHERE version>72`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.DB.Exec("UPDATE liveops_environment_storage SET schema_version=72 WHERE environment_id=$1", other); err != nil {
		t.Fatal(err)
	}
	const docID = "same-id"
	for id, db := range map[string]*sql.DB{"main": s.DB, other: sibling.db} {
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
			if err := legacyconfigcenter.NewStore(db).Import(t.Context(), doc.family, doc.fields); err != nil {
				t.Fatal(err)
			}
		}
		runtime := legacyruntime.NewStore(db)
		if err := runtime.SaveLimitConfig(t.Context(), legacyruntime.LimitConfig{ID: docID, AppID: &id, Description: &id}); err != nil {
			t.Fatal(err)
		}
		if _, err := runtime.Observe(t.Context(), docID, docID, "fail", &id, time.Now()); err != nil {
			t.Fatal(err)
		}
		ciphertext, err := legacyobject.SealCredential(key, "config/"+docID, "environment: "+id)
		if err != nil {
			t.Fatal(err)
		}
		_, err = db.Exec("INSERT INTO liveops_config_file(id,appid,group_name,file_name,current_version) VALUES($1,$2,'revisions','app.yml',0)", docID, id)
		if err == nil {
			_, err = db.Exec("INSERT INTO liveops_config_revision(file_id,revision,contents) VALUES($1,0,$2)", docID, ciphertext)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	opts := s.options
	opts.AdminPassword = ""
	restarted, err := New(t.Context(), s.DB, opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { closeProjectionScopes(restarted) })
	for _, table := range []string{"liveops_elb_resource_owner", "relay_node_enrollments", "relay_node_agent_topology", "relay_legacy_agent_maintenance"} {
		var rootTable, localTable bool
		if err := s.DB.QueryRow(`SELECT to_regclass($2::text) IS NOT NULL,
 to_regclass(format('%I.%I',$1::text,$2::text)) IS NOT NULL`, namespace, table).Scan(&rootTable, &localTable); err != nil || !rootTable || localTable {
			t.Fatalf("upgraded %s scope: root=%t local=%t err=%v", table, rootTable, localTable, err)
		}
	}
	var version int
	if err := s.DB.QueryRow("SELECT max(version) FROM relay_schema_versions").Scan(&version); err != nil || version < roleRuntimeMaintenanceSchemaVersion {
		t.Fatalf("managed file migration version: %d: %v", version, err)
	}
	if err := s.DB.QueryRow("SELECT schema_version FROM liveops_environment_storage WHERE environment_id=$1", other).Scan(&version); err != nil || version != 72 {
		t.Fatalf("startup should leave inactive environment at v72: %d: %v", version, err)
	}
	if _, err := restarted.legacyEnvironment(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.QueryRow("SELECT schema_version FROM liveops_environment_storage WHERE environment_id=$1", other).Scan(&version); err != nil || version < roleRuntimeMaintenanceSchemaVersion {
		t.Fatalf("lazy environment migration version: %d: %v", version, err)
	}
	for _, schema := range []string{"", namespace} {
		var canCreateParents sql.NullBool
		paths, foundation, runtime := "liveops_salt_file_jobs", "liveops_basic_salt_targets", "liveops_role_runtime"
		if schema != "" {
			paths = schema + "." + paths
			foundation = schema + "." + foundation
			runtime = schema + "." + runtime
		}
		if err := s.DB.QueryRow("SELECT make_dirs FROM " + paths + " LIMIT 1").Scan(&canCreateParents); err != sql.ErrNoRows {
			t.Fatalf("upgraded directory intent column in %s: %v", paths, err)
		}
		var started sql.NullBool
		if err := s.DB.QueryRow("SELECT attributes_started FROM " + foundation + " LIMIT 1").Scan(&started); err != sql.ErrNoRows {
			t.Fatalf("upgraded Foundation Salt target table in %s: %v", foundation, err)
		}
		var def string
		if err := s.DB.QueryRow("SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conrelid=$1::regclass AND conname='liveops_role_runtime_action_check'", runtime).Scan(&def); err != nil ||
			!strings.Contains(def, "'install'") || !strings.Contains(def, "'upgrade'") || !strings.Contains(def, "'uninstall'") {
			t.Fatalf("upgraded role runtime action check in %s: %q (%v)", runtime, def, err)
		}
	}
	h = restarted.Handler(nil)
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
		manager := legacyconfigcenter.ManagerPrefix
		conf := call("POST", manager+"/queryConfigs", map[string]string{"operationType": "all", "confId": docID})
		label := first(conf["data"])
		if label["labelName"] != id || label["unknownHistoricalField"] != nil || first(label["configs"])["value"] != id {
			t.Fatalf("label/params or field projection: %+v", label)
		}
		if group := call("POST", manager+"/queryGroup", map[string]string{"type": "config"}); first(group["group"])["groupName"] != id {
			t.Fatal(group)
		}
		if view := call("POST", legacyconfigcenter.MonitorPath, map[string]string{"optType": "query", "mvId": docID}); first(view["data"])["mvName"] != id {
			t.Fatal(view)
		}
		meta := call("POST", legacyconfigcenter.MetadataPrefix+"/query2", map[string]string{"parentId": "default"})
		raw, _ := json.Marshal(meta)
		if !strings.Contains(string(raw), "\"sourceName\":\""+id+"\"") {
			t.Fatalf("metadata not scoped: %s", raw)
		}
		rule := call("POST", legacyruntime.Prefix+"/queryOne", map[string]string{"id": docID})
		if rule["data"].(map[string]any)["desc"] != id {
			t.Fatal(rule)
		}
		monitor := call("POST", legacyruntime.Prefix+"/queryMonitor", map[string]string{"apiId": docID})
		if monitor["historyCount"] != float64(1) || monitor["historySuccessCount"] != float64(0) {
			t.Fatal(monitor)
		}
		files := call("GET", legacysystem.ConfigPrefix+"queryAppConfig?confId="+docID, nil)
		file := first(files["data"].(map[string]any)["list"])
		if file["currFileText"] != "environment: "+id || file["currVersion"] != "V0" {
			t.Fatal(file)
		}
		updated := call("POST", legacysystem.ConfigPrefix+"manAppConfig", map[string]string{
			"confId": docID, "currVersion": "V0", "groupName": "revisions", "fileName": "app.yml", "currFileText": "updated: " + id,
		})
		if updated["data"].(map[string]any)["currVersion"] != "V1" {
			t.Fatal(updated)
		}
	}
	if err := s.DB.QueryRow("SELECT to_regclass($1) IS NOT NULL AND EXISTS (SELECT 1 FROM legacy_config_center_docs WHERE kind='ops_configlabel_t' AND payload ? 'unknownHistoricalField')", namespace+".legacy_runtime_request_info").Scan(&clean); err != nil || !clean {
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
			record := legacyruntime.LimitConfig{ID: rule, AppID: &id, AppKey: new(rule + "-confidential-key"), URL: new("svc://fixture" + path), Method: new("GET"),
				IsLimit: new(rule == "same-rule"), Limit: &map[string]*int32{"MINUTES": new(int32(1)), "HOURS": new(int32(1)), "DAYS": new(int32(1))}}
			if err := legacyruntime.NewStore(db).SaveLimitConfig(t.Context(), record); err != nil {
				t.Fatal(err)
			}
		}
	}
	call := func(handler http.Handler, cookie *http.Cookie, key string, code int) string {
		t.Helper()
		req := httptest.NewRequest("GET", legacyruntime.DispatchPrefix+"fixture/resource?token=private-query", nil)
		req.Header.Set("appkey", key)
		req.Header.Set("Authorization", "Bearer private-fixture")
		req.Header.Set("appid", "spoof")
		req.AddCookie(cookie)
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		if out.Code != code {
			t.Fatalf("runtime returned HTTP %d, expected %d: %s", out.Code, code, out.Body)
		}
		return out.Header().Get("X-LiveOps-Call-ID")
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
		identityRequest(t, handler, "GET", legacyruntime.Prefix+"/request-info/"+receipt, nil, cookie, 200, &out)
		if out["appid"] != app || out["apiId"] != rule || out["limitUnit"] != unit && !(unit == "" && out["limitUnit"] == nil) ||
			out["httpStatus"] != status || out["state"] != "completed" || limit > 0 && (out["configuredLimit"] != limit || out["observedLimit"] != limit) {
			t.Fatalf("request receipt: %+v", out)
		}
	}
	check(h, user, first, other, "same-rule", "", 200, 0)
	check(h, user, second, other, "same-rule", "MINUTES", 429, 1)
	check(h, user, upFailure, other, "upstream-error", "", 502, 0)
	identityRequest(t, h, "GET", legacyruntime.Prefix+"/request-info/"+first, nil, admin, 404, nil)
	identityRequest(t, h, "GET", legacyruntime.Prefix+"/request-info/"+wrongKey, nil, user, 404, nil)
	monitor := startupStorageJSON(t, h, "POST", legacyruntime.Prefix+"/queryMonitor", map[string]string{"apiId": "same-rule"}, user)
	if monitor["historyCount"] != float64(2) || monitor["historySuccessCount"] != float64(1) {
		t.Fatalf("request receipts and original monitor disagree: %v", monitor)
	}
	var leaked bool
	if err := sibling.db.QueryRow("SELECT EXISTS(SELECT 1 FROM legacy_runtime_request_info r WHERE to_jsonb(r)::text ~ 'private-fixture|private-query|confidential-key|spoof')").Scan(&leaked); err != nil || leaked {
		t.Fatalf("sensitive request content retained: %v", err)
	}
	schema := projectionSchema(t, s, other)
	if _, err := s.DB.Exec("ALTER TABLE " + schema + ".legacy_runtime_request_info ADD CONSTRAINT reject_runtime_start CHECK (false) NOT VALID"); err != nil {
		t.Fatal(err)
	}
	call(h, user, "upstream-error-confidential-key", 503)
	if sent.Load() != 2 {
		t.Fatal("request sent even though persistent preflight failed")
	}
	if _, err := s.DB.Exec("ALTER TABLE " + schema + ".legacy_runtime_request_info DROP CONSTRAINT reject_runtime_start"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("ALTER TABLE " + schema + ".legacy_request_monitor ADD CONSTRAINT fail_runtime_monitor CHECK (false) NOT VALID"); err != nil {
		t.Fatal(err)
	}
	unknown := call(h, user, "upstream-error-confidential-key", 500)
	var pending map[string]any
	identityRequest(t, h, "GET", legacyruntime.Prefix+"/request-info/"+unknown, nil, user, 200, &pending)
	if pending["state"] != "unconfirmed" || pending["httpStatus"] != nil || sent.Load() != 3 {
		t.Fatalf("ambiguous result was fabricated or retried upstream: %v", pending)
	}
	if err := sibling.db.QueryRow("SELECT id FROM legacy_request_monitor WHERE id=$1", unknown).Scan(new(string)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("monitor was partially written: %v", err)
	}
	if _, err := s.DB.Exec("ALTER TABLE " + schema + ".legacy_request_monitor DROP CONSTRAINT fail_runtime_monitor"); err != nil {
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
	if _, err := sibling.db.Exec("CREATE TRIGGER force_runtime_receipt_retry BEFORE INSERT ON legacy_request_monitor FOR EACH ROW EXECUTE FUNCTION force_runtime_receipt_retry()"); err != nil {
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
	identityRequest(t, reopen, "GET", legacyruntime.Prefix+"/request-info/"+unknown, nil, user, 200, &pending)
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
