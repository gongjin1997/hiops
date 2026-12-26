package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"hiops/internal/deploy/contract"
	"hiops/internal/deploy/model"
	"hiops/internal/httpx"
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
