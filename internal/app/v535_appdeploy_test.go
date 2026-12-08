package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"

	"hiops/internal/delivery"
	"hiops/internal/httpx"
	"hiops/internal/objectstore"
	"hiops/internal/store"
)

func TestV535ComponentTemplateLifecycleAndImportPostgres(t *testing.T) {
	const app = "v535-comp-app"
	_, h := projectionServer(t, Options{LegacyAppID: app})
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

	// Reject malformed JSON content.
	var badOut portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/component/template/save", portalInput{
		"code": "bad-json", "name": "Bad JSON", "type": httpx.LegacyComponentType, "group": "db",
		"contentType": "JSON", "content": "{not-valid-json",
	}, admin, 200, &badOut)
	if badOut["code"] == "200" {
		t.Fatalf("expected invalid JSON template to fail, got: %+v", badOut)
	}

	// Save valid JSON, YAML, and TF templates.
	var saveOut portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/component/template/save", portalInput{
		"code": "pg-sql-init", "name": "PG SQL Init", "type": httpx.LegacyComponentType, "group": "database",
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
	var dupOut portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/component/template/save", portalInput{
		"code": "pg-sql-init", "name": "Other Name", "type": httpx.LegacyComponentType, "group": "database",
		"contentType": "YAML", "content": "kind: ConfigMap\nmetadata:\n  name: demo\n",
	}, admin, 200, &dupOut)
	if dupOut["code"] == "200" {
		t.Fatalf("expected duplicate code failure, got: %+v", dupOut)
	}

	// Update template.
	var updOut portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/component/template/update", portalInput{
		"id": id1, "code": "pg-sql-init", "name": "PG SQL Init v2", "type": "IAC", "group": "database",
		"contentType": "YAML", "content": "version: 2\nengine: postgresql\n", "desc": "updated",
	}, admin, 200, &updOut)
	if updOut["code"] != "200" {
		t.Fatalf("update component template failed: %+v", updOut)
	}

	// Batch import (JSON array): 1 upsert by code, 1 new TF template, 1 invalid type.
	importPayload, _ := json.Marshal([]portalInput{
		{
			"code": "pg-sql-init", "name": "PG SQL Init v3", "type": httpx.LegacyComponentType, "group": "database",
			"contentType": "YAML", "content": "version: 3\n", "desc": "upserted",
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
	var impOut portalInput
	if err := json.Unmarshal(rec.Body.Bytes(), &impOut); err != nil || impOut["code"] != "200" {
		t.Fatalf("import response invalid: %v %+v", err, impOut)
	}
	impData, _ := impOut["data"].(map[string]any)
	if impData["imported"] != float64(1) || impData["updated"] != float64(1) || impData["failed"] != float64(1) {
		t.Fatalf("unexpected import summary: %+v", impData)
	}

	// Query with keyword and pagination.
	var qOut portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/component/template/query", portalInput{
		"keyword": "harbor", "pageNum": 1, "pageSize": 10,
	}, admin, 200, &qOut)
	if qOut["code"] != "200" || qOut["total"] != float64(1) {
		t.Fatalf("expected 1 harbor template, got: %+v", qOut)
	}

	// Delete template.
	var delOut portalInput
	identityRequest(t, h, "DELETE", httpx.LegacyPrefix+"/opsAppDeploy/api/component/template/delete/"+id1, nil, admin, 200, &delOut)
	if delOut["code"] != "200" {
		t.Fatalf("delete component template failed: %+v", delOut)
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
	var saveV1 portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelVersion/save", portalInput{
		"amName":    "db-migration-model",
		"amVersion": "1.0.0",
		"amType":    "app",
		"descInfo":  "initial version",
		"declaredVars": []portalInput{
			{"key": "TARGET_SCHEMA", "defaultVal": "public"},
		},
		"steps": []portalInput{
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
	var saveV2 portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelVersion/save", portalInput{
		"amId":      amID,
		"amName":    "db-migration-model",
		"amVersion": "2.0.0",
		"amType":    "app",
		"steps": []portalInput{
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
	var listM portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModel/version/query", portalInput{
		"amName": "db-migration", "pageNum": 1, "pageSize": 10,
	}, admin, 200, &listM)
	if listM["code"] != "200" || listM["total"] != float64(1) {
		t.Fatalf("unexpected versioned model list: %+v", listM)
	}

	var queryVer portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelVersion/queryVersion", portalInput{
		"amId": amID,
	}, admin, 200, &queryVer)
	if queryVer["code"] != "200" || queryVer["total"] != float64(2) {
		t.Fatalf("expected 2 versions, got: %+v", queryVer)
	}

	// Save versioned AppModelGroup referencing amId + 2.0.0.
	var saveGrp portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelGroupVersion/save", portalInput{
		"groupName":    "release-group",
		"groupVersion": "r1.0",
		"descInfo":     "group release",
		"amMembers": []portalInput{
			{"aliaName": "db-step", "amId": amID, "amVersion": "2.0.0"},
		},
	}, admin, 200, &saveGrp)
	if saveGrp["code"] != "200" {
		t.Fatalf("saveAppModelGroupVersion failed: %+v", saveGrp)
	}
	grpData, _ := saveGrp["data"].(map[string]any)
	groupID, _ := grpData["groupId"].(string)

	// Query group version and verify member modelVersion enrichment.
	var grpVerOut portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelGroupVersion/queryVersion", portalInput{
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
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelGroupVersion/delete", portalInput{
		"groupId": groupID, "groupVersion": "r1.0",
	}, admin, 200, nil)
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelGroup/version/delete", portalInput{
		"groupId": groupID,
	}, admin, 200, nil)
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelVersion/delete", portalInput{
		"amId": amID, "amVersion": "1.0.0",
	}, admin, 200, nil)
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModel/version/delete", portalInput{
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
		Delivery: delivery.Options{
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
	jdbcURL := fmt.Sprintf("jdbc:postgresql://%s%s?currentSchema=%s", parsed.Host, parsed.Path, url.QueryEscape(currentSchema))

	runModel := func(amID, jobName string, steps []portalInput) (string, string) {
		var saveOut portalInput
		identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelVersion/save", portalInput{
			"amName":    amID,
			"amVersion": "1.0.0",
			"amType":    "app",
			"steps":     steps,
		}, admin, 200, &saveOut)
		if saveOut["code"] != "200" {
			t.Fatalf("save versioned model %s failed: %+v", amID, saveOut)
		}
		modelID, _ := saveOut["data"].(map[string]any)["amId"].(string)

		var dep portalInput
		identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/deploy/deployApp", portalInput{
			"jobName": jobName, "amId": modelID, "regions": "global", "timeOut": "120", "inputParams": []portalInput{},
		}, admin, 200, &dep)
		if dep["code"] != "200" {
			t.Fatalf("deployApp %s failed: %+v", jobName, dep)
		}
		jobID, _ := dep["jobId"].(string)
		for i := 0; i < 10; i++ {
			_, _ = s.DB.Exec(`UPDATE ` + store.LegacyTablePrefix + `deployment_doc SET payload=payload - 'controlCheckedAt' WHERE family='dp_appmodel_job_t'`)
			if err := s.ReconcileLegacyAppDeploy(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		var status, detail string
		if err := s.DB.QueryRow(`SELECT payload->>'status', coalesce(payload->>'errMsg','') FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family='dp_appmodel_job_t' AND id=$1`, jobID).Scan(&status, &detail); err != nil {
			t.Fatal(err)
		}
		return status, detail
	}

	// 1. First sqlTool execution from MinIO SigV4 with placeholder replacement.
	st, _ := runModel("sqltool-v1", "sqltool-run-1", []portalInput{{
		"stepName":      "apply-v1",
		"stepType":      "sqlTool",
		"connectionUrl": jdbcURL,
		"username":      pgUser,
		"password":      pgPass,
		"sqlFile":       "s3://" + bucket + "/" + sqlKey,
		"sqlVersion":    "v1.0.0",
		"replace":       []portalInput{{"key": "${TABLE_NAME}", "value": "v535_sqltool_items"}},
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
	st2, _ := runModel("sqltool-v1-idem", "sqltool-run-2", []portalInput{{
		"stepName":      "apply-v1-again",
		"stepType":      "sqlTool",
		"connectionUrl": jdbcURL,
		"username":      pgUser,
		"password":      pgPass,
		"sqlFile":       "s3://" + bucket + "/" + sqlKey,
		"sqlVersion":    "v1.0.0",
		"replace":       []portalInput{{"key": "${TABLE_NAME}", "value": "v535_sqltool_items"}},
	}})
	if st2 != "success" {
		t.Fatalf("expected idempotent re-run success, got status=%q", st2)
	}

	// 3. Mutate S3 SQL content with same sqlVersion and forceExecute=false => fail on SHA-256 mismatch.
	mu.Lock()
	sqlBody = `INSERT INTO ${TABLE_NAME}(id, note) VALUES (2, 'force-updated') ON CONFLICT (id) DO UPDATE SET note=excluded.note;`
	mu.Unlock()
	st3, _ := runModel("sqltool-v1-mismatch", "sqltool-run-3", []portalInput{{
		"stepName":      "apply-v1-changed",
		"stepType":      "sqlTool",
		"connectionUrl": jdbcURL,
		"username":      pgUser,
		"password":      pgPass,
		"sqlFile":       "s3://" + bucket + "/" + sqlKey,
		"sqlVersion":    "v1.0.0",
		"forceExecute":  false,
		"replace":       []portalInput{{"key": "${TABLE_NAME}", "value": "v535_sqltool_items"}},
	}})
	if st3 != "fail" {
		t.Fatalf("expected SHA-256 mismatch without forceExecute to fail, got status=%q", st3)
	}

	// 4. Same mutated SQL with forceExecute=true => succeeds & marks execute_type='force'.
	st4, _ := runModel("sqltool-v1-force", "sqltool-run-4", []portalInput{{
		"stepName":      "apply-v1-force",
		"stepType":      "sqlTool",
		"connectionUrl": jdbcURL,
		"username":      pgUser,
		"password":      pgPass,
		"sqlFile":       "s3://" + bucket + "/" + sqlKey,
		"sqlVersion":    "v1.0.0",
		"forceExecute":  true,
		"replace":       []portalInput{{"key": "${TABLE_NAME}", "value": "v535_sqltool_items"}},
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
	stRisk, _ := runModel("sqltool-risk", "sqltool-run-risk", []portalInput{{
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
	var saveRetired portalInput
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/opsAppDeploy/api/appModelVersion/save", portalInput{
		"amName":    "retired-step-check",
		"amVersion": "1.0.0",
		"amType":    "app",
		"steps": []portalInput{{
			"stepName": "old-step",
			"stepType": "retiredCloudAction",
		}},
	}, admin, 200, &saveRetired)
	if saveRetired["code"] != "201" || !strings.Contains(fmt.Sprint(saveRetired["msg"]), "已停用的步骤类型") {
		t.Fatalf("expected retired step rejection (code=201), got: %+v", saveRetired)
	}

	mu.Lock()
	hits := sigV4Hits
	mu.Unlock()
	if hits < 4 {
		t.Fatalf("expected >=4 SigV4 MinIO requests, got %d", hits)
	}
}
