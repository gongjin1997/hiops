package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"

	"hiops/internal/delivery/wire"
	"hiops/internal/deploy"
	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/model"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
)

func TestV535ComponentTemplateLifecycleAndImportPostgres(t *testing.T) {
	const app = "v535-comp-app"
	s, h := projectionServer(t, Options{LegacyAppID: app})
	admin := loginProjectionUser(t, h, "admin")

	// All 5 routes must require authentication.
	for _, tc := range []struct {
		method string
		path   string
	}{
		{"POST", httpx.LegacyPrefix + "/opsAppDeploy/api/component/template/query"},
		{"POST", httpx.LegacyPrefix + "/opsAppDeploy/api/component/template/save"},
		{"POST", httpx.LegacyPrefix + "/opsAppDeploy/api/component/template/update"},
		{"POST", httpx.LegacyPrefix + "/opsAppDeploy/api/component/template/import"},
		{"DELETE", httpx.LegacyPrefix + "/opsAppDeploy/api/component/template/delete/test-id"},
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString("{}"))
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated %s %s expected 401, got %d", tc.method, tc.path, rec.Code)
		}
	}

	// Reject malformed JSON content, retired component types, and TF format.
	for _, invalid := range []httpx.PortalInput{
		{"code": "bad-json", "name": "Bad JSON", "type": contract.ComponentTypeGeneral, "group": "db", "contentType": "JSON", "content": "{not-valid-json"},
		{"code": "retired-iac", "name": "Retired IAC", "type": "IAC", "group": "db", "contentType": "JSON", "content": `{}`},
		{"code": "retired-ext", "name": "Retired External", "type": httpx.LegacyComponentTypeExternal, "group": "db", "contentType": "JSON", "content": `{}`},
		{"code": "retired-tf", "name": "Retired TF", "type": contract.ComponentTypeGeneral, "group": "db", "contentType": "TF", "content": `resource "a" "b" {}`},
	} {
		var badOut httpx.PortalInput
		identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/component/template/save", invalid, admin, 200, &badOut)
		if badOut["code"] == "200" {
			t.Fatalf("expected invalid component template to fail: %+v got %+v", invalid, badOut)
		}
	}

	// Save valid JSON component template with type "通用".
	var saveOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/component/template/save", httpx.PortalInput{
		"code": "pg-sql-init", "name": "PG SQL Init", "type": contract.ComponentTypeGeneral, "group": "database",
		"contentType": "JSON", "content": `{"stepType":"sqlTool","sqlVersion":"v1"}`, "desc": "sql template",
	}, admin, 200, &saveOut)
	if saveOut["code"] != "200" {
		t.Fatalf("save component template failed: %+v", saveOut)
	}
	id1, _ := saveOut["data"].(string)
	if id1 == "" {
		t.Fatalf("expected template id, got: %+v", saveOut)
	}

	// Duplicate code rejected.
	var dupOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/component/template/save", httpx.PortalInput{
		"code": "pg-sql-init", "name": "Other Name", "type": contract.ComponentTypeGeneral, "group": "database",
		"contentType": "YAML", "content": "kind: ConfigMap\nmetadata:\n  name: demo\n",
	}, admin, 200, &dupOut)
	if dupOut["code"] == "200" {
		t.Fatalf("expected duplicate code failure, got: %+v", dupOut)
	}

	// Update template to YAML keeping type "通用".
	var updOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/component/template/update", httpx.PortalInput{
		"id": id1, "code": "pg-sql-init", "name": "PG SQL Init v2", "type": contract.ComponentTypeGeneral, "group": "database",
		"contentType": "YAML", "content": "version: 2\nengine: postgresql\n", "desc": "updated",
	}, admin, 200, &updOut)
	if updOut["code"] != "200" {
		t.Fatalf("update component template failed: %+v", updOut)
	}

	// Batch import (JSON array): 1 upsert by code, 1 new YAML template, 2 rejected (retired type + TF).
	importPayload, _ := json.Marshal([]httpx.PortalInput{
		{
			"code": "pg-sql-init", "name": "PG SQL Init v3", "type": contract.ComponentTypeGeneral, "group": "database",
			"contentType": "YAML", "content": "version: 3\n", "desc": "upserted",
		},
		{
			"code": "harbor-registry-yaml", "name": "Harbor Registry YAML", "type": "general", "group": "registry",
			"contentType": "YAML", "content": "project: hiops\n", "desc": "yaml",
		},
		{
			"code": "harbor-registry-tf", "name": "Harbor Registry TF", "type": httpx.LegacyComponentTypeExternal, "group": "registry",
			"contentType": "TF", "content": `resource "harbor_project" "main" { name = "hiops" }`, "desc": "tf",
		},
		{
			"code": "invalid-type", "name": "Invalid Type", "type": "UNKNOWN", "group": "bad",
			"contentType": "JSON", "content": `{}`,
		},
	})
	req := httptest.NewRequest("POST", httpx.LegacyPrefix+"/opsAppDeploy/api/component/template/import", bytes.NewReader(importPayload))
	req.Header.Set("Content-Type", "application/json")
	req.AddCookie(admin)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("import HTTP status=%d body=%s", rec.Code, rec.Body.String())
	}
	var impOut httpx.PortalInput
	if err := json.Unmarshal(rec.Body.Bytes(), &impOut); err != nil || impOut["code"] != "200" {
		t.Fatalf("import response invalid: %v %+v", err, impOut)
	}
	impData, _ := impOut["data"].(map[string]any)
	if impData["imported"] != float64(1) || impData["updated"] != float64(1) || impData["failed"] != float64(2) {
		t.Fatalf("unexpected import summary: %+v", impData)
	}

	// Query with keyword and pagination.
	var qOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/component/template/query", httpx.PortalInput{
		"keyword": "harbor", "pageNum": 1, "pageSize": 10,
	}, admin, 200, &qOut)
	if qOut["code"] != "200" || qOut["total"] != float64(1) {
		t.Fatalf("expected 1 harbor template, got: %+v", qOut)
	}

	// Migration: legacy native JSON/YAML -> 通用 (active); legacy IAC / external / TF -> 已停用 (viewable & deletable, not editable or usable).
	legacyRows := []httpx.PortalInput{
		{"id": "legacy-native", "code": "legacy-native", "name": "Legacy Native", "type": httpx.LegacyComponentType, "contentType": "JSON", "content": `{"ok":true}`, "lastUpdatedDate": "2026-01-01 00:00:00"},
		{"id": "legacy-iac", "code": "legacy-iac", "name": "Legacy IAC", "type": "IAC", "contentType": "YAML", "content": "a: 1\n", "lastUpdatedDate": "2026-01-01 00:00:00"},
		{"id": "legacy-ext", "code": "legacy-ext", "name": "Legacy Ext TF", "type": httpx.LegacyComponentTypeExternal, "contentType": "TF", "content": "resource {}", "lastUpdatedDate": "2026-01-01 00:00:00"},
	}
	envDB := mainEnvDB(t, s)
	for _, row := range legacyRows {
		raw, _ := json.Marshal(row)
		if _, err := envDB.Exec(`INSERT INTO deploy_templates(family,id,payload) VALUES('ops_component_template_t',$1,$2)`, row["id"], string(raw)); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := envDB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	migrated, err := model.MigrateComponentTemplatesTx(t.Context(), tx)
	if err != nil || migrated != 3 {
		t.Fatalf("expected 3 migrated component templates, got %d err=%v", migrated, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	// Query migrated rows: disabled ones are viewable, excluded by usableOnly=true, cannot be updated, can be deleted.
	var migQuery httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/component/template/query", httpx.PortalInput{"keyword": "legacy"}, admin, 200, &migQuery)
	migItems, _ := migQuery["data"].([]any)
	if len(migItems) != 3 {
		t.Fatalf("expected 3 migrated templates visible, got: %+v", migQuery)
	}
	byID := map[string]map[string]any{}
	for _, raw := range migItems {
		m := raw.(map[string]any)
		byID[m["id"].(string)] = m
	}
	if byID["legacy-native"]["type"] != contract.ComponentTypeGeneral || byID["legacy-native"]["status"] != contract.ComponentStatusActive || byID["legacy-native"]["disabled"] != false {
		t.Fatalf("legacy-native did not migrate to active 通用: %+v", byID["legacy-native"])
	}
	for _, disabledID := range []string{"legacy-iac", "legacy-ext"} {
		if byID[disabledID]["status"] != contract.ComponentStatusDisabled || byID[disabledID]["disabled"] != true {
			t.Fatalf("%s did not migrate to 已停用: %+v", disabledID, byID[disabledID])
		}
	}
	var usableQuery httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/component/template/query", httpx.PortalInput{"keyword": "legacy", "usableOnly": true}, admin, 200, &usableQuery)
	if usableQuery["total"] != float64(1) {
		t.Fatalf("expected only 1 usable legacy template, got: %+v", usableQuery)
	}
	var editDisabled httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/component/template/update", httpx.PortalInput{
		"id": "legacy-iac", "code": "legacy-iac", "name": "Try Edit", "type": contract.ComponentTypeGeneral, "contentType": "YAML", "content": "a: 2\n",
	}, admin, 200, &editDisabled)
	if editDisabled["code"] == "200" {
		t.Fatalf("expected updating disabled component template to fail, got: %+v", editDisabled)
	}

	// Delete both active and disabled templates.
	for _, delID := range []string{id1, "legacy-iac", "legacy-ext"} {
		var delOut httpx.PortalInput
		identityRequest(t, h, "DELETE", httpx.LegacyPrefix+"/opsAppDeploy/api/component/template/delete/"+delID, nil, admin, 200, &delOut)
		if delOut["code"] != "200" {
			t.Fatalf("delete component template %s failed: %+v", delID, delOut)
		}
	}
}

func TestV535VersionedAppModelAndGroupPostgres(t *testing.T) {
	const app = "v535-ver-app"
	_, h := projectionServer(t, Options{LegacyAppID: app})
	admin := loginProjectionUser(t, h, "admin")

	// All 10 versioned routes must require authentication.
	for _, p := range []string{
		httpx.LegacyPrefix + "/opsAppDeploy/api/appModel/version/query",
		httpx.LegacyPrefix + "/opsAppDeploy/api/appModel/version/delete",
		httpx.LegacyPrefix + "/opsAppDeploy/api/appModelVersion/save",
		httpx.LegacyPrefix + "/opsAppDeploy/api/appModelVersion/delete",
		httpx.LegacyPrefix + "/opsAppDeploy/api/appModelVersion/queryVersion",
		httpx.LegacyPrefix + "/opsAppDeploy/api/appModelGroup/version/query",
		httpx.LegacyPrefix + "/opsAppDeploy/api/appModelGroup/version/delete",
		httpx.LegacyPrefix + "/opsAppDeploy/api/appModelGroupVersion/save",
		httpx.LegacyPrefix + "/opsAppDeploy/api/appModelGroupVersion/delete",
		httpx.LegacyPrefix + "/opsAppDeploy/api/appModelGroupVersion/queryVersion",
	} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", p, bytes.NewBufferString("{}"))
		req.Header.Set("Content-Type", "application/json")
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated POST %s expected 401, got %d", p, rec.Code)
		}
	}

	// Save v1.0 of a versioned AppModel with declaredVars and sqlTool step.
	var saveV1 httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelVersion/save", httpx.PortalInput{
		"amName":    "db-migration-model",
		"amVersion": "1.0.0",
		"amType":    "app",
		"descInfo":  "initial version",
		"declaredVars": []httpx.PortalInput{
			{"key": "TARGET_SCHEMA", "defaultVal": "public"},
		},
		"steps": []httpx.PortalInput{
			{
				"stepName":      "apply-sql",
				"stepType":      "sqlTool",
				"connectionUrl": "jdbc:postgresql://127.0.0.1:5432/demo",
				"username":      "postgres",
				"password":      "secret",
				"sqlContent":    "SELECT 1;",
			},
		},
	}, admin, 200, &saveV1)
	if saveV1["code"] != "200" {
		t.Fatalf("saveAppModelVersion v1 failed: %+v", saveV1)
	}
	v1Data, _ := saveV1["data"].(map[string]any)
	amID, _ := v1Data["amId"].(string)
	if amID == "" {
		t.Fatalf("expected amId, got: %+v", saveV1)
	}

	// Save v2.0 under the same amId.
	var saveV2 httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelVersion/save", httpx.PortalInput{
		"amId":      amID,
		"amName":    "db-migration-model",
		"amVersion": "2.0.0",
		"amType":    "app",
		"steps": []httpx.PortalInput{
			{
				"stepName":      "apply-sql-v2",
				"stepType":      "sqlTool",
				"connectionUrl": "jdbc:postgresql://127.0.0.1:5432/demo",
				"username":      "postgres",
				"password":      "secret",
				"sqlFile":       "s3://bucket/init.sql",
				"sqlVersion":    "v2.0.0",
			},
		},
	}, admin, 200, &saveV2)
	if saveV2["code"] != "200" {
		t.Fatalf("saveAppModelVersion v2 failed: %+v", saveV2)
	}

	// Query versioned models & versions.
	var listM httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModel/version/query", httpx.PortalInput{
		"amName": "db-migration", "pageNum": 1, "pageSize": 10,
	}, admin, 200, &listM)
	if listM["code"] != "200" || listM["total"] != float64(1) {
		t.Fatalf("unexpected versioned model list: %+v", listM)
	}

	var queryVer httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelVersion/queryVersion", httpx.PortalInput{
		"amId": amID,
	}, admin, 200, &queryVer)
	if queryVer["code"] != "200" || queryVer["total"] != float64(2) {
		t.Fatalf("expected 2 versions, got: %+v", queryVer)
	}

	// Save versioned AppModelGroup referencing amId + 2.0.0.
	var saveGrp httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelGroupVersion/save", httpx.PortalInput{
		"groupName":    "release-group",
		"groupVersion": "r1.0",
		"descInfo":     "group release",
		"amMembers": []httpx.PortalInput{
			{"aliaName": "db-step", "amId": amID, "amVersion": "2.0.0"},
		},
	}, admin, 200, &saveGrp)
	if saveGrp["code"] != "200" {
		t.Fatalf("saveAppModelGroupVersion failed: %+v", saveGrp)
	}
	grpData, _ := saveGrp["data"].(map[string]any)
	groupID, _ := grpData["groupId"].(string)

	// Query group version and verify member modelVersion enrichment.
	var grpVerOut httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelGroupVersion/queryVersion", httpx.PortalInput{
		"groupId": groupID, "groupVersion": "r1.0",
	}, admin, 200, &grpVerOut)
	if grpVerOut["code"] != "200" {
		t.Fatalf("queryAppModelGroupVersion failed: %+v", grpVerOut)
	}
	grpVerData, _ := grpVerOut["data"].(map[string]any)
	members, _ := grpVerData["amMembers"].([]any)
	if len(members) != 1 {
		t.Fatalf("expected 1 enriched member, got: %+v", grpVerData)
	}
	m0, _ := members[0].(map[string]any)
	if m0["modelVersion"] == nil {
		t.Fatalf("expected modelVersion enrichment on member, got: %+v", m0)
	}

	// Delete group version, group, model version, and model.
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelGroupVersion/delete", httpx.PortalInput{
		"groupId": groupID, "groupVersion": "r1.0",
	}, admin, 200, nil)
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelGroup/version/delete", httpx.PortalInput{
		"groupId": groupID,
	}, admin, 200, nil)
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelVersion/delete", httpx.PortalInput{
		"amId": amID, "amVersion": "1.0.0",
	}, admin, 200, nil)
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModel/version/delete", httpx.PortalInput{
		"amId": amID,
	}, admin, 200, nil)
}

func TestV535SQLToolEndToEndMinIOSigV4AndExternalDisabledPostgres(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv("HIOPS_TEST_DATABASE_URL"))
	if baseDSN == "" {
		t.Skip("HIOPS_TEST_DATABASE_URL is not set")
	}

	const app = "v535-sqltool-app"
	const bucket = "sql-bucket"
	const sqlKey = "scripts/init_v1.sql"

	var mu sync.Mutex
	sqlBody := `-- init table and seed row
CREATE TABLE IF NOT EXISTS ${TABLE_NAME} (id int PRIMARY KEY, note text NOT NULL);
DO $$ BEGIN
  INSERT INTO ${TABLE_NAME}(id, note) VALUES (1, 'hello;world') ON CONFLICT (id) DO NOTHING;
END $$;
`
	sigV4Hits := 0

	// Strict MinIO SigV4-only mock server: rejects anything without AWS4-HMAC-SHA256.
	minioSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "AWS4-HMAC-SHA256 ") {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`<Error><Code>AccessDenied</Code><Message>SigV4 required</Message></Error>`))
			return
		}
		mu.Lock()
		sigV4Hits++
		body := sqlBody
		mu.Unlock()
		if r.URL.Path == "/"+bucket+"/"+sqlKey {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte(body))
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer minioSrv.Close()

	s, h := projectionServer(t, Options{
		LegacyAppID: app,
		Delivery: wire.Options{
			CredentialKey: strings.Repeat("7c", 32),
			Storage: objectstore.ObjectStore{
				Endpoint:         minioSrv.URL,
				DefaultBucket:    bucket,
				AccessKey:        "minioadmin",
				SecretKey:        "miniosecret",
				Region:           "us-east-1",
				SignatureVersion: "v4",
			},
			VersionSourceBucket: bucket,
		},
	})
	admin := loginProjectionUser(t, h, "admin")

	// Extract current test schema & build a JDBC PostgreSQL URL targeting the live test PG instance.
	var currentSchema string
	if err := s.DB.QueryRow(`SELECT current_schema()`).Scan(&currentSchema); err != nil {
		t.Fatal(err)
	}
	parsed, err := url.Parse(baseDSN)
	if err != nil {
		t.Fatal(err)
	}
	pgUser := ""
	pgPass := ""
	if parsed.User != nil {
		pgUser = parsed.User.Username()
		pgPass, _ = parsed.User.Password()
	}
	jdbcURL := fmt.Sprintf("jdbc:postgresql://%s%s?currentSchema=%s&sslmode=disable", parsed.Host, parsed.Path, url.QueryEscape(currentSchema))

	envDB := mainEnvDB(t, s)
	runModel := func(amID, jobName string, steps []httpx.PortalInput) (string, string) {
		var saveOut httpx.PortalInput
		identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelVersion/save", httpx.PortalInput{
			"amName":    amID,
			"amVersion": "1.0.0",
			"amType":    "app",
			"steps":     steps,
		}, admin, 200, &saveOut)
		if saveOut["code"] != "200" {
			t.Fatalf("save versioned model %s failed: %+v", amID, saveOut)
		}
		modelID, _ := saveOut["data"].(map[string]any)["amId"].(string)

		var dep httpx.PortalInput
		identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/deploy/deployApp", httpx.PortalInput{
			"jobName": jobName, "amId": modelID, "regions": "global", "timeOut": "120", "inputParams": []httpx.PortalInput{},
		}, admin, 200, &dep)
		if dep["code"] != "200" {
			t.Fatalf("deployApp %s failed: %+v", jobName, dep)
		}
		jobID, _ := dep["jobId"].(string)
		for i := 0; i < 10; i++ {
			_, _ = envDB.Exec(`UPDATE deploy_stacks SET payload=payload - 'controlCheckedAt' WHERE family='dp_appmodel_job_t'`)
			if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		var status, detail string
		if err := envDB.QueryRow(`SELECT payload->>'status', coalesce(payload->>'errMsg','') FROM deploy_stacks WHERE family='dp_appmodel_job_t' AND id=$1`, jobID).Scan(&status, &detail); err != nil {
			t.Fatal(err)
		}
		return status, detail
	}

	// D26: resolve a name in the active environment at dispatch. Reuse
	// the private SigV4 fixture without persisting connection details in steps.
	if parsed.Hostname() != "127.0.0.1" {
		t.Fatal("private loopback PostgreSQL required")
	}
	port, _ := strconv.Atoi(parsed.Port())
	identityRequest(t, h, "POST", "/api/v1/environments/main/database-connections", httpx.PortalInput{
		"name": "本地样例", "host": parsed.Hostname(), "port": port, "dbname": strings.TrimPrefix(parsed.Path, "/"), "username": pgUser, "password": pgPass,
		"settings": []map[string]string{{"key": "sslmode", "value": "disable"}, {"key": "currentSchema", "value": currentSchema}},
	}, admin, 201, nil)
	named, _ := runModel("sqltool-named", "named-run", []httpx.PortalInput{{
		"stepName": "named", "stepType": "sqlTool", "connectionRef": "本地样例",
		"sqlFile": "s3://" + bucket + "/" + sqlKey, "sqlVersion": "d26-local",
		"replace": []httpx.PortalInput{{"key": "${TABLE_NAME}", "value": "d26_local_named"}},
	}})
	var found bool
	if named != "success" || s.DB.QueryRow("SELECT EXISTS(SELECT 1 FROM d26_local_named WHERE id=1)").Scan(&found) != nil || !found {
		t.Fatal("name-only stored model did not execute", named)
	}
	t.Log("legacy name-only model resolved at dispatch and fetched signed fixture")
	// 1. First sqlTool execution from MinIO SigV4 with placeholder replacement.
	st, _ := runModel("sqltool-v1", "sqltool-run-1", []httpx.PortalInput{{
		"stepName":      "apply-v1",
		"stepType":      "sqlTool",
		"connectionUrl": jdbcURL,
		"username":      pgUser,
		"password":      pgPass,
		"sqlFile":       "s3://" + bucket + "/" + sqlKey,
		"sqlVersion":    "v1.0.0",
		"replace":       []httpx.PortalInput{{"key": "${TABLE_NAME}", "value": "v535_sqltool_items"}},
	}})
	if st != "success" {
		t.Fatalf("expected first sqlTool execution success, got status=%q", st)
	}
	var note string
	if err := s.DB.QueryRow(`SELECT note FROM v535_sqltool_items WHERE id=1`).Scan(&note); err != nil || note != "hello;world" {
		t.Fatalf("expected sqlTool inserted row 'hello;world', got note=%q err=%v", note, err)
	}
	var execType string
	if err := s.DB.QueryRow(`SELECT execute_type FROM hiops_sql_versions WHERE sql_version='v1.0.0'`).Scan(&execType); err != nil || execType != "normal" {
		t.Fatalf("expected hiops_sql_versions execute_type=normal, got %q err=%v", execType, err)
	}

	// 2. Same sqlVersion + same SQL content => idempotent skip (success).
	st2, _ := runModel("sqltool-v1-idem", "sqltool-run-2", []httpx.PortalInput{{
		"stepName":      "apply-v1-again",
		"stepType":      "sqlTool",
		"connectionUrl": jdbcURL,
		"username":      pgUser,
		"password":      pgPass,
		"sqlFile":       "s3://" + bucket + "/" + sqlKey,
		"sqlVersion":    "v1.0.0",
		"replace":       []httpx.PortalInput{{"key": "${TABLE_NAME}", "value": "v535_sqltool_items"}},
	}})
	if st2 != "success" {
		t.Fatalf("expected idempotent re-run success, got status=%q", st2)
	}

	// 3. Mutate S3 SQL content with same sqlVersion and forceExecute=false => fail on SHA-256 mismatch.
	mu.Lock()
	sqlBody = `INSERT INTO ${TABLE_NAME}(id, note) VALUES (2, 'force-updated') ON CONFLICT (id) DO UPDATE SET note=excluded.note;`
	mu.Unlock()
	st3, _ := runModel("sqltool-v1-mismatch", "sqltool-run-3", []httpx.PortalInput{{
		"stepName":      "apply-v1-changed",
		"stepType":      "sqlTool",
		"connectionUrl": jdbcURL,
		"username":      pgUser,
		"password":      pgPass,
		"sqlFile":       "s3://" + bucket + "/" + sqlKey,
		"sqlVersion":    "v1.0.0",
		"forceExecute":  false,
		"replace":       []httpx.PortalInput{{"key": "${TABLE_NAME}", "value": "v535_sqltool_items"}},
	}})
	if st3 != "fail" {
		t.Fatalf("expected SHA-256 mismatch without forceExecute to fail, got status=%q", st3)
	}

	// 4. Same mutated SQL with forceExecute=true => succeeds & marks execute_type='force'.
	st4, _ := runModel("sqltool-v1-force", "sqltool-run-4", []httpx.PortalInput{{
		"stepName":      "apply-v1-force",
		"stepType":      "sqlTool",
		"connectionUrl": jdbcURL,
		"username":      pgUser,
		"password":      pgPass,
		"sqlFile":       "s3://" + bucket + "/" + sqlKey,
		"sqlVersion":    "v1.0.0",
		"forceExecute":  true,
		"replace":       []httpx.PortalInput{{"key": "${TABLE_NAME}", "value": "v535_sqltool_items"}},
	}})
	if st4 != "success" {
		t.Fatalf("expected forceExecute=true to succeed, got status=%q", st4)
	}
	if err := s.DB.QueryRow(`SELECT note FROM v535_sqltool_items WHERE id=2`).Scan(&note); err != nil || note != "force-updated" {
		t.Fatalf("expected forceExecute row 'force-updated', got %q err=%v", note, err)
	}
	if err := s.DB.QueryRow(`SELECT execute_type FROM hiops_sql_versions WHERE sql_version='v1.0.0'`).Scan(&execType); err != nil || execType != "force" {
		t.Fatalf("expected execute_type=force, got %q err=%v", execType, err)
	}

	// 5. Risky double-URL-encoded JDBC property must be rejected.
	stRisk, _ := runModel("sqltool-risk", "sqltool-run-risk", []httpx.PortalInput{{
		"stepName":      "apply-risk",
		"stepType":      "sqlTool",
		"connectionUrl": jdbcURL + "&%2561llowLoadLocalInfile=true",
		"username":      pgUser,
		"password":      pgPass,
		"sqlContent":    "SELECT 1;",
	}})
	if stRisk != "fail" {
		t.Fatalf("expected risky JDBC connectionUrl to fail, got status=%q", stRisk)
	}

	// 6. Retired step types are rejected immediately on save while sqlTool remains active.
	var saveRetired httpx.PortalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelVersion/save", httpx.PortalInput{
		"amName":    "retired-step-check",
		"amVersion": "1.0.0",
		"amType":    "app",
		"steps": []httpx.PortalInput{{
			"stepName": "old-step",
			"stepType": "retiredCloudAction",
		}},
	}, admin, 200, &saveRetired)
	if saveRetired["code"] != "201" || !strings.Contains(fmt.Sprint(saveRetired["msg"]), "已停用的步骤类型") {
		t.Fatalf("expected retired step rejection (code=201), got: %+v", saveRetired)
	}

	// 7. Omitting sslmode defaults to verify-full (fails on non-TLS local Postgres),
	// while explicit sslmode=disable surfaces a security warning in template validation.
	noTLSURL := fmt.Sprintf("jdbc:postgresql://%s%s?currentSchema=%s", parsed.Host, parsed.Path, url.QueryEscape(currentSchema))
	stNoTLS, _ := runModel("sqltool-default-verify-full", "sqltool-run-no-tls", []httpx.PortalInput{{
		"stepName":      "apply-default-tls",
		"stepType":      "sqlTool",
		"connectionUrl": noTLSURL,
		"username":      pgUser,
		"password":      pgPass,
		"sqlContent":    "SELECT 1;",
	}})
	if stNoTLS != "fail" {
		t.Fatalf("expected omitted sslmode to default to verify-full and fail against non-TLS PG, got status=%q", stNoTLS)
	}
	var warnModelID string
	if err := envDB.QueryRow(`SELECT id FROM deploy_templates WHERE family='dp_appmodel_t' AND payload->>'amName'='sqltool-v1' LIMIT 1`).Scan(&warnModelID); err != nil {
		t.Fatal(err)
	}
	txVal, err := envDB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	valReport, ok, err := deploy.ValidateEngineeringTemplateTx(t.Context(), txVal, app, warnModelID, false, nil)
	_ = txVal.Rollback()
	if err != nil || !ok {
		t.Fatalf("ValidateEngineeringTemplate failed: ok=%v err=%v", ok, err)
	}
	foundSSLWarn := false
	for _, w := range valReport.StepWarnings {
		if strings.Contains(w, "sslmode=disable") {
			foundSSLWarn = true
			break
		}
	}
	if !foundSSLWarn {
		t.Fatalf("expected template validation warning for explicit sslmode=disable, got %+v", valReport.StepWarnings)
	}

	mu.Lock()
	hits := sigV4Hits
	mu.Unlock()
	if hits < 4 {
		t.Fatalf("expected >=4 SigV4 MinIO requests, got %d", hits)
	}
}
