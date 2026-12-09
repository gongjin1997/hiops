package app

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/configcenter"
	"hiops/internal/delivery"
	"hiops/internal/store"
)

func TestConfigConvergenceThreeStoresReleaseAndExplicitSettings(t *testing.T) {
	ctx := context.Background()
	db := environmentTestDB(t)
	credKey := strings.Repeat("5a", 32)

	s, err := New(ctx, db, Options{
		AdminPassword: testEnvironmentPassword,
		Delivery:      delivery.Options{CredentialKey: credKey},
	})
	if err != nil {
		t.Fatal(err)
	}
	rawH := s.Handler(nil)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") == "" {
			r.Header.Set("Content-Type", "application/json")
		}
		rawH.ServeHTTP(w, r)
	})
	admin := loginProjectionUser(t, h, "admin")

	// 1. Verify redundant legacy parameter/config tables & free-form projects.environment_settings JSON are removed.
	for _, retired := range []string{"parameter_sets", "parameter_history", "config_sets", "config_versions", "config_origins"} {
		var exists bool
		if err := db.QueryRow(`SELECT to_regclass($1) IS NOT NULL`, retired).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists {
			t.Fatalf("retired table %s must not exist after P4-07 convergence", retired)
		}
	}
	var hasFreeJSON bool
	if err := db.QueryRow(`SELECT EXISTS(
 SELECT 1 FROM information_schema.columns
 WHERE table_schema=current_schema() AND table_name='projects' AND column_name='environment_settings'
)`).Scan(&hasFreeJSON); err != nil {
		t.Fatal(err)
	}
	if hasFreeJSON {
		t.Fatal("projects.environment_settings free-form JSON column must be dropped after P4-07")
	}

	// 2. Parameter sets converge into Config Center labels + items + immutable config_item_histories.
	sendSettingsCmd := func(key string, payload map[string]any, wantStatus int) map[string]any {
		t.Helper()
		b, _ := json.Marshal(payload)
		req, _ := http.NewRequest("POST", "/api/v1/environments/main/settings/commands", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", key)
		req.AddCookie(admin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != wantStatus {
			t.Fatalf("POST settings/commands %v got HTTP %d want %d: %s", payload["action"], w.Code, wantStatus, w.Body.String())
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}

	sendSettingsCmd("p407-param-v1", map[string]any{
		"action":      "parameters",
		"environment": "staging",
		"tag":         "payments",
		"revision":    0,
		"body":        map[string]any{"db_pool": 16, "feature_flag": true, "endpoint": "https://pay.internal"},
	}, 200)
	sendSettingsCmd("p407-param-v2", map[string]any{
		"action":      "parameters",
		"environment": "staging",
		"tag":         "payments",
		"revision":    1,
		"body":        map[string]any{"db_pool": 32, "feature_flag": true, "endpoint": "https://pay-v2.internal"},
	}, 200)

	// Confirm Config Center label & items exist directly in legacy_config_center_docs.
	confID := configcenter.ParameterSetLabelID("main", "staging", "payments")
	var labelCount, itemCount int
	if err := db.QueryRow(`SELECT
 (SELECT count(*) FROM legacy_config_center_docs WHERE kind='ops_configlabel_t' AND id=$1),
 (SELECT count(*) FROM legacy_config_center_docs WHERE kind='ops_configparams_t' AND payload->>'confId'=$1)`, confID).Scan(&labelCount, &itemCount); err != nil {
		t.Fatal(err)
	}
	if labelCount != 1 || itemCount != 3 {
		t.Fatalf("expected 1 Config Center label + 3 child items, got label=%d items=%d", labelCount, itemCount)
	}

	// Confirm settingsRead & settingsHistory read back from Config Center + config_item_histories.
	var settingsView struct {
		Parameters []configcenter.ParameterSetEntry `json:"parameters"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/settings", nil, admin, 200, &settingsView)
	if len(settingsView.Parameters) != 1 || settingsView.Parameters[0].Tag != "payments" || settingsView.Parameters[0].Revision != 2 {
		t.Fatalf("unexpected converged settings parameters: %+v", settingsView.Parameters)
	}
	var history []configcenter.ParameterHistoryEntry
	identityRequest(t, h, "GET", "/api/v1/environments/main/settings/parameters/staging/payments", nil, admin, 200, &history)
	if len(history) != 2 || history[0].Revision != 2 || history[1].Revision != 1 {
		t.Fatalf("unexpected parameter history: %+v", history)
	}
	// History must be immutable.
	if _, err := db.Exec(`DELETE FROM config_item_histories WHERE conf_id=$1`, confID); err == nil {
		t.Fatal("expected config_item_histories DELETE to be blocked by immutability trigger")
	}

	// Materialize parameter revision -> unified config_file + config_revision with source provenance, then promote.
	matRes := sendSettingsCmd("p407-materialize", map[string]any{
		"action":         "materialize",
		"environment":    "staging",
		"tag":            "payments",
		"sourceRevision": 2,
		"name":           "payments-config",
		"revision":       0,
	}, 200)
	matVersionID, _ := matRes["id"].(string)
	if matVersionID == "" {
		t.Fatalf("expected materialized version id, got %+v", matRes)
	}
	var srcKind, srcRef string
	if err := db.QueryRow(`SELECT source_kind, source_ref FROM `+store.LegacyTablePrefix+`config_revision WHERE version_id=$1`, matVersionID).Scan(&srcKind, &srcRef); err != nil {
		t.Fatal(err)
	}
	if srcKind != "materialize" || srcRef != "staging/payments@2" {
		t.Fatalf("expected materialize provenance, got kind=%q ref=%q", srcKind, srcRef)
	}
	promRes := sendSettingsCmd("p407-promote", map[string]any{
		"action":        "promote",
		"environment":   "production",
		"sourceVersion": matVersionID,
		"name":          "payments-config",
		"revision":      0,
	}, 200)
	promVersionID, _ := promRes["id"].(string)
	if promVersionID == "" {
		t.Fatalf("expected promoted version id, got %+v", promRes)
	}
	// Config revision must be immutable against UPDATE.
	if _, err := db.Exec(`UPDATE `+store.LegacyTablePrefix+`config_revision SET contents='tampered'::bytea WHERE version_id=$1`, matVersionID); err == nil {
		t.Fatal("expected config_revision UPDATE to be blocked by immutability trigger")
	}

	// 3. Releases reference unified config file versions (BOTH release configs AND encrypted appcfg config files!).
	nodeTok := strings.Repeat("77", 16)
	body := []byte("#!/bin/sh\necho converged-release\n")
	if _, err := db.Exec(`INSERT INTO nodes(id,project_id,name,environment,address,token_hash) VALUES('p407-node','main','converge-node','staging','10.47.0.10',$1)`, releaseHash([]byte(nodeTok))); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body) VALUES('p407-art','main','main','release','pay-app','1.0.0','pay.sh',$1,octet_length($2::bytea),'inline','inline://p407-art','Release',$2::bytea)`, releaseHash(body), body); err != nil {
		t.Fatal(err)
	}

	// 3a. Create release referencing materialized config_revision.
	var rel1 map[string]any
	identityRequest(t, h, "POST", "/api/v1/environments/main/releases", map[string]any{
		"name": "release-from-materialized", "application": "pay-app", "environment": "staging",
		"artifactId": "p407-art", "configVersionId": matVersionID, "nodeIds": []string{"p407-node"},
	}, admin, 201, &rel1)
	if rel1["id"] == "" {
		t.Fatalf("expected created release 1, got %+v", rel1)
	}

	// 3b. Create an encrypted application config file via appcfg, then create a release referencing its currVersionId!
	var appCfgRes map[string]any
	identityRequest(t, h, "POST", configcenter.ConfigPrefix+"manAppConfig", map[string]any{
		"groupName":    "pay-group",
		"fileName":     "application.properties",
		"confDesc":     "支付应用配置",
		"currFileText": "server.port=9090\npay.mode=live\n",
	}, admin, 200, &appCfgRes)
	appCfgData, _ := appCfgRes["data"].(map[string]any)
	appCfgVersionID, _ := appCfgData["currVersionId"].(string)
	if appCfgVersionID == "" {
		t.Fatalf("expected currVersionId from appcfg save, got %+v", appCfgRes)
	}

	var rel2 map[string]any
	identityRequest(t, h, "POST", "/api/v1/environments/main/releases", map[string]any{
		"name": "release-from-appcfg", "application": "pay-app", "environment": "staging",
		"artifactId": "p407-art", "configVersionId": appCfgVersionID, "nodeIds": []string{"p407-node"},
	}, admin, 201, &rel2)
	var deliveredCfg string
	if err := db.QueryRow(`SELECT config_content FROM relay_releases WHERE id=$1`, rel2["id"]).Scan(&deliveredCfg); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(deliveredCfg, "server.port=9090") || !strings.Contains(deliveredCfg, "pay.mode=live") {
		t.Fatalf("release referencing encrypted appcfg revision did not decrypt content: %q", deliveredCfg)
	}

	// 4. Explicit environment settings replace free-form JSON.
	identityRequest(t, h, "POST", testSystemEnvironments, map[string]any{
		"name":     "自由JSON应被拒绝",
		"class":    "staging",
		"settings": map[string]any{"arbitrary": "bad"},
	}, admin, 400, nil)

	var envView systemEnvironmentView
	identityRequest(t, h, "POST", testSystemEnvironments, map[string]any{
		"name":                      "显式配置环境",
		"class":                     "staging",
		"description":               "仅显式设置项",
		"protected":                 true,
		"maintenanceReadOnly":       true,
		"changeApprovalRequired":    true,
		"localDeploymentParameters": true,
	}, admin, 201, &envView)
	if !envView.Protected || !envView.MaintenanceReadOnly || !envView.ChangeApprovalRequired || !envView.LocalDeploymentParameters {
		t.Fatalf("explicit environment settings not persisted: %+v", envView)
	}
	identityRequest(t, h, "PATCH", testSystemEnvironments+"/"+envView.ID, map[string]any{
		"settings": map[string]any{"forbidden": true},
	}, admin, 400, nil)

	// Verify overview count reads from unified config_file without crashing on dropped config_sets.
	var ov map[string]any
	identityRequest(t, h, "GET", "/api/v1/environments/main/overview", nil, admin, 200, &ov)
	if int(ov["configs"].(float64)) < 2 {
		t.Fatalf("expected overview configs >= 2 from unified config_file, got %+v", ov)
	}

	// 5. Verify idempotent P4-14 migration helpers for legacy parameter_sets & config_sets/versions/origins.
	if _, err := db.Exec(`
CREATE TABLE parameter_sets(project_id text, environment text, tag text, revision int, body jsonb);
CREATE TABLE parameter_history(project_id text, environment text, tag text, revision int, body jsonb, actor text, at timestamptz DEFAULT now());
CREATE TABLE config_sets(id text PRIMARY KEY, project_id text, name text, environment text, current_version int);
CREATE TABLE config_versions(id text PRIMARY KEY, project_id text, config_id text, name text, version int, content text, environment text);
CREATE TABLE config_origins(version_id text PRIMARY KEY, project_id text, source_kind text, source_ref text);
INSERT INTO parameter_sets VALUES('main','development','legacy-tag',1,'{"alpha":"1"}');
INSERT INTO parameter_history VALUES('main','development','legacy-tag',1,'{"alpha":"1"}','initial-admin',now());
INSERT INTO config_sets VALUES('mig-cfg-1','main','legacy-snap','development',1);
INSERT INTO config_versions VALUES('mig-ver-1','main','mig-cfg-1','legacy-snap',1,'K=V','development');
INSERT INTO config_origins VALUES('mig-ver-1','main','materialize','development/legacy-tag@1');
`); err != nil {
		t.Fatal(err)
	}
	runMig := func() (int64, int64, int64, int64) {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		ps, ph, err := configcenter.MigrateParameterSetsToConfigCenterTx(ctx, tx, tx, "main")
		if err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		cf, cr, err := configcenter.MigrateConfigSnapshotsToConfigFilesTx(ctx, tx, tx, "main")
		if err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return ps, ph, cf, cr
	}
	ps1, ph1, cf1, cr1 := runMig()
	if ps1 != 1 || ph1 != 1 || cf1 != 1 || cr1 != 1 {
		t.Fatalf("expected 1/1/1/1 migrated on first pass, got %d/%d/%d/%d", ps1, ph1, cf1, cr1)
	}
	ps2, ph2, cf2, cr2 := runMig()
	if ps2 != 0 || ph2 != 0 || cf2 != 0 || cr2 != 0 {
		t.Fatalf("expected 0/0/0/0 on idempotent second pass, got %d/%d/%d/%d", ps2, ph2, cf2, cr2)
	}
}
