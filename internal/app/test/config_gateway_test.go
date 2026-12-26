package app_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"

	auditpkg "hiops/internal/audit"
	"hiops/internal/configcenter"
	"hiops/internal/configcenter/dictionarybook"
	"hiops/internal/keyring"
	"hiops/internal/testkit"

	"hiops/internal/delivery/artifact"
	"hiops/internal/delivery/wire"

	"io"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"hiops/internal/exec"
	"hiops/internal/gateway"
	"hiops/internal/httpx"
	"hiops/internal/software"
	"hiops/internal/store"
)

func TestArtifactAndRulesConsolidationPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{
		Delivery: wire.Options{CredentialKey: strings.Repeat("48", 32)},
	})
	envDB := mainEnvDB(t, s)
	admin := loginProjectionUser(t, h, "admin")
	viewer := grantProjectionUser(t, h, admin, "main", "p408-viewer", "viewer")
	viewerCookie := loginProjectionUser(t, h, viewer.Username)

	// 1. Verify single unified tables exist and all legacy tables are dropped.
	var hasUnifiedArtifacts, hasUnifiedSets, hasUnifiedRules bool
	var hasOldArt, hasOldFile, hasOldVer, hasOldRel, hasOldSets, hasOldRules bool
	if err := envDB.QueryRow(`SELECT
 to_regclass('software_artifacts') IS NOT NULL,
 to_regclass('delivery_artifact_rulesets') IS NOT NULL,
 to_regclass('delivery_artifact_rules') IS NOT NULL,
 to_regclass('artifacts') IS NOT NULL,
 to_regclass('ops_file_t') IS NOT NULL,
 to_regclass('ops_soft_version_manager_t') IS NOT NULL,
 to_regclass('ops_softversion_package_relations_t') IS NOT NULL,
 to_regclass('`+store.BootstrapTablePrefix+`path_ruleset') IS NOT NULL,
 to_regclass('`+store.BootstrapTablePrefix+`path_rule') IS NOT NULL`).Scan(
		&hasUnifiedArtifacts, &hasUnifiedSets, &hasUnifiedRules,
		&hasOldArt, &hasOldFile, &hasOldVer, &hasOldRel, &hasOldSets, &hasOldRules,
	); err != nil {
		t.Fatal(err)
	}
	if !hasUnifiedArtifacts || !hasUnifiedSets || !hasUnifiedRules {
		t.Fatalf("missing unified tables: artifacts=%t sets=%t rules=%t", hasUnifiedArtifacts, hasUnifiedSets, hasUnifiedRules)
	}
	if hasOldArt || hasOldFile || hasOldVer || hasOldRel || hasOldSets || hasOldRules {
		t.Fatalf("legacy tables not dropped: artifacts=%t file=%t ver=%t rel=%t sets=%t rules=%t",
			hasOldArt, hasOldFile, hasOldVer, hasOldRel, hasOldSets, hasOldRules)
	}

	// 2. Rulesets and rules through /api/v1; a viewer reads them but cannot write.
	var ruleset, rule struct{ ID string }
	identityRequest(t, h, "POST", "/api/v1/environments/main/artifact-rulesets", map[string]any{
		"name": "共享制品规则集", "description": "交付侧创建",
	}, admin, 201, &ruleset)
	ruleBody := map[string]any{
		"rulesetId": ruleset.ID, "name": "SharedAppPkg", "nameCn": "共享应用包",
		"storageRule": "{deploy_version}/apps/{service}/", "registryRule": "{repo}/{orga}/{name}:{ver}",
		"variables": []map[string]string{{"varname": "deploy_version", "scope": "version", "mapfield": "version"}},
	}
	identityRequest(t, h, "POST", "/api/v1/environments/main/artifact-rules", ruleBody, viewerCookie, 403, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/artifact-rules", ruleBody, admin, 201, &rule)
	ruleBody["nameCn"], ruleBody["storageRule"] = "统一更新规则", "{deploy_version}/unified/{service}/"
	identityRequest(t, h, "PUT", "/api/v1/environments/main/artifact-rules/"+rule.ID, ruleBody, admin, 200, nil)
	var rules struct{ Items []artifact.ArtifactRuleRecord }
	identityRequest(t, h, "GET", "/api/v1/environments/main/artifact-rules?rulesetId="+ruleset.ID, nil, viewerCookie, 200, &rules)
	if len(rules.Items) != 1 || rules.Items[0].ID != rule.ID || rules.Items[0].StorageRule != "{deploy_version}/unified/{service}/" {
		t.Fatalf("rules after the update: %+v", rules)
	}

	// 3. Producer 1: Release artifact uploaded via /api/v1/environments/main/artifacts -> lands in software_artifacts.
	uploadReleaseArtifact := func(envID, name, version, fileName string, content []byte) map[string]any {
		t.Helper()
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("name", name)
		_ = mw.WriteField("version", version)
		fw, err := mw.CreateFormFile("file", fileName)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = fw.Write(content)
		_ = mw.Close()
		req := httptest.NewRequest("POST", "/api/v1/environments/"+envID+"/artifacts", &buf)
		req.Header.Set("Content-Type", mw.FormDataContentType())
		req.AddCookie(admin)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 201 {
			t.Fatalf("upload release artifact HTTP %d: %s", rec.Code, rec.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	relPayload := []byte("#!/bin/sh\necho hiops-unified-release\n")
	relArt := uploadReleaseArtifact("main", "billing-api", "2.1.0", "billing.sh", relPayload)
	relArtID := relArt["id"].(string)

	// Download matches exact bytes.
	dlRec := identityRequest(t, h, "GET", "/api/v1/environments/main/artifacts/"+relArtID+"/download", nil, admin, 200, nil)
	if !bytes.Equal(dlRec.Body.Bytes(), relPayload) {
		t.Fatalf("downloaded release artifact mismatch: %q", dlRec.Body.String())
	}

	// Published release artifact is immutable in DB trigger and via API.
	if _, err := envDB.Exec(`UPDATE software_artifacts SET name='tampered' WHERE id=$1`, relArtID); err == nil {
		t.Fatal("expected UPDATE on published release artifact to be rejected by immutability trigger")
	}
	if _, err := envDB.Exec(`DELETE FROM software_artifacts WHERE id=$1`, relArtID); err == nil {
		t.Fatal("expected DELETE on published release artifact to be rejected by immutability trigger")
	}
	identityRequest(t, h, "DELETE", "/api/v1/environments/main/software-artifacts/"+relArtID, nil, admin, 409, nil)

	// Sibling environment isolation: release artifact in sibling env lives in its own schema.
	otherEnv := createProjectionEnvironment(t, h, admin, "制品隔离测试环境")
	otherArt := uploadReleaseArtifact(otherEnv, "billing-api", "2.1.0", "other.sh", []byte("sibling-bytes"))
	otherArtID := otherArt["id"].(string)
	var mainSeesOther int
	if err := envDB.QueryRow(`SELECT count(*) FROM software_artifacts WHERE id=$1`, otherArtID).Scan(&mainSeesOther); err != nil || mainSeesOther != 0 {
		t.Fatalf("sibling env artifact leaked into main schema: count=%d err=%v", mainSeesOther, err)
	}
	otherDL := identityRequest(t, h, "GET", "/api/v1/environments/"+otherEnv+"/artifacts/"+otherArtID+"/download", nil, admin, 200, nil)
	if otherDL.Body.String() != "sibling-bytes" {
		t.Fatalf("sibling artifact download mismatch: %q", otherDL.Body.String())
	}

	// 4. Attachments of a deployment template are rows of the same catalog.
	attTx, err := envDB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer attTx.Rollback()
	if err := testkit.SeedTemplateAttachment(t.Context(), attTx, "main", "p408att", "init.sql", []byte("SELECT 1;"), "initial-admin"); err != nil {
		t.Fatal(err)
	}
	if err := attTx.Commit(); err != nil {
		t.Fatal(err)
	}

	// 5. A repository artifact registered through /api/v1; a version record that refers to it protects it from deletion.
	// Legacy external repo source must be rejected.
	identityRequest(t, h, "POST", "/api/v1/environments/main/software-artifacts", map[string]any{
		"artifactType": "repository", "name": "ext.tgz", "storageLocation": "main/ext.tgz", "source": httpx.LegacyExternalArtifactSource,
	}, admin, 400, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/software-artifacts", map[string]any{
		"artifactType": "kitting", "name": "kit-pkg.tgz", "version": "3.0.0", "storageLocation": "main/kitting/3.0.0/kit-pkg.tgz", "source": "KittingImport",
	}, viewerCookie, 403, nil)

	var kitArt software.UnifiedArtifactRecord
	identityRequest(t, h, "POST", "/api/v1/environments/main/software-artifacts", map[string]any{
		"artifactType": "kitting", "name": "kit-pkg.tgz", "version": "3.0.0",
		"storageKind": "object_store", "storageLocation": "main/kitting/3.0.0/kit-pkg.tgz",
		"source": "KittingImport", "sizeBytes": 4096, "digest": "abc123",
	}, admin, 201, &kitArt)

	if _, err := envDB.Exec(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,filename,storage_location,version,source,metadata)
 VALUES('kit-note','main','main','software_version','kit-svc','kit-pkg.tgz','main/kitting/3.0.0/kit-pkg.tgz','3.0.0','KittingImport',jsonb_build_object('linkedArtifactId',$1::text))`, kitArt.ID); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "DELETE", "/api/v1/environments/main/software-artifacts/"+kitArt.ID, nil, admin, 409, nil)

	// Every artifact category appears in the single /api/v1/environments/main/software-artifacts endpoint!
	var allArts struct {
		Items []software.UnifiedArtifactRecord `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/software-artifacts", nil, viewerCookie, 200, &allArts)
	gotIDs := map[string]string{}
	for _, it := range allArts.Items {
		gotIDs[it.ID] = it.ArtifactType
	}
	for id, wantType := range map[string]string{
		relArtID:  software.ArtifactTypeRelease,
		"p408att": software.ArtifactTypeTemplateAttachment,
		kitArt.ID: software.ArtifactTypeKitting,
	} {
		if gotIDs[id] != wantType {
			t.Fatalf("unified software_artifacts missing %s (want %s, got %q) in %+v", id, wantType, gotIDs[id], gotIDs)
		}
	}

	// Overview reads artifact count from unified software_artifacts cleanly.
	var ov map[string]any
	identityRequest(t, h, "GET", "/api/v1/environments/main/overview", nil, admin, 200, &ov)
	if ov["artifacts"].(float64) < 3 {
		t.Fatalf("expected overview artifacts >= 3, got %+v", ov)
	}

}

func TestConfigConvergenceThreeStoresReleaseAndExplicitSettings(t *testing.T) {
	ctx := context.Background()
	db := environmentTestDB(t)
	credKey := strings.Repeat("5a", 32)

	s, err := New(ctx, db, Options{
		AdminPassword: testEnvironmentPassword,
		Delivery:      wire.Options{CredentialKey: credKey},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	envDB := mainEnvDB(t, s)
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

	// Confirm Config Center label & items exist directly in split tables config_labels & config_items.
	confID := configcenter.ParameterSetLabelID("main", "staging", "payments")
	var labelCount, itemCount int
	if err := envDB.QueryRow(`SELECT
 (SELECT count(*) FROM config_labels WHERE id=$1),
 (SELECT count(*) FROM config_items WHERE payload->>'confId'=$1)`, confID).Scan(&labelCount, &itemCount); err != nil {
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
	if _, err := envDB.Exec(`DELETE FROM config_item_histories WHERE conf_id=$1`, confID); err == nil {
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
	if err := envDB.QueryRow(`SELECT source_kind, source_ref FROM config_file_revisions WHERE version_id=$1`, matVersionID).Scan(&srcKind, &srcRef); err != nil {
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
	if _, err := envDB.Exec(`UPDATE config_file_revisions SET contents='tampered'::bytea WHERE version_id=$1`, matVersionID); err == nil {
		t.Fatal("expected config_file_revisions UPDATE to be blocked by immutability trigger")
	}

	// 3. Releases reference unified config file versions (BOTH release configs AND encrypted appcfg config files!).
	nodeTok := strings.Repeat("77", 16)
	body := []byte("#!/bin/sh\necho converged-release\n")
	if _, err := db.Exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES('p407-node','main','converge-node','staging','10.47.0.10',$1)`, releaseHash([]byte(nodeTok))); err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.Exec(`INSERT INTO software_artifacts(id,project_id,app_id,artifact_type,name,version,filename,digest,size_bytes,storage_kind,storage_location,source,body) VALUES('p407-art','main','main','release','pay-app','1.0.0','pay.sh',$1,octet_length($2::bytea),'inline','inline://p407-art','Release',$2::bytea)`, releaseHash(body), body); err != nil {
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

	// 3b. A release may also refer to an encrypted application config file kept from an older installation.
	const appCfgVersionID = "p407-appcfg-v0"
	sealedCfg, err := keyring.SealCredential(credKey, "config/p407-appcfg", "server.port=9090\npay.mode=live\n")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.Exec(`INSERT INTO config_files(id,appid,project_id,group_name,file_name,current_version) VALUES('p407-appcfg','main','main','pay-group','application.properties',0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.Exec(`INSERT INTO config_file_revisions(file_id,revision,version_id,contents) VALUES('p407-appcfg',0,$1,$2)`, appCfgVersionID, sealedCfg); err != nil {
		t.Fatal(err)
	}

	var rel2 map[string]any
	identityRequest(t, h, "POST", "/api/v1/environments/main/releases", map[string]any{
		"name": "release-from-appcfg", "application": "pay-app", "environment": "staging",
		"artifactId": "p407-art", "configVersionId": appCfgVersionID, "nodeIds": []string{"p407-node"},
	}, admin, 201, &rel2)
	var deliveredCfg string
	if err := db.QueryRow(`SELECT config_content FROM release_records WHERE id=$1`, rel2["id"]).Scan(&deliveredCfg); err != nil {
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
	// Z7: changeApprovalRequired switch is retired and always stays false.
	if !envView.Protected || !envView.MaintenanceReadOnly || envView.ChangeApprovalRequired || !envView.LocalDeploymentParameters {
		t.Fatalf("explicit environment settings mismatch (changeApprovalRequired must stay false under Z7): %+v", envView)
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

}

func TestDictionaryConsolidationNamespacesAndMigration(t *testing.T) {
	ctx := context.Background()
	db := environmentTestDB(t)

	s, err := New(ctx, db, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	envDB := mainEnvDB(t, s)
	rawH := s.Handler(nil)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") == "" {
			r.Header.Set("Content-Type", "application/json")
		}
		rawH.ServeHTTP(w, r)
	})
	admin := loginProjectionUser(t, h, "admin")

	// 1. Verify only ONE dictionary table (config_dictionaries) exists in PostgreSQL.
	var hasUnified, hasOldPlat, hasOldDeliv bool
	if err := envDB.QueryRow(`SELECT
 to_regclass('config_dictionaries') IS NOT NULL,
 to_regclass('sys_data_dictionary_t') IS NOT NULL,
 to_regclass('legacy_deploy_config') IS NOT NULL`).Scan(&hasUnified, &hasOldPlat, &hasOldDeliv); err != nil {
		t.Fatal(err)
	}
	if !hasUnified || hasOldPlat || hasOldDeliv {
		t.Fatalf("expected only config_dictionaries table: unified=%t oldPlat=%t oldDeliv=%t", hasUnified, hasOldPlat, hasOldDeliv)
	}

	// 2. Same code allowed across platform vs delivery namespaces, rejected within same namespace.
	var platItem, delivItem configcenter.UnifiedDictionaryItem
	identityRequest(t, h, "POST", "/api/v1/environments/main/dictionaries", map[string]any{
		"namespace": "platform",
		"code":      "shared_code_key",
		"name":      "平台共享编码",
		"value":     "platform-val",
	}, admin, 201, &platItem)
	identityRequest(t, h, "POST", "/api/v1/environments/main/dictionaries", map[string]any{
		"namespace":   "delivery",
		"type":        "text",
		"code":        "shared_code_key",
		"name":        "服务拨测标签",
		"description": "发布前拨测标签集合",
		"value":       "拨测标签:CORE",
	}, admin, 201, &delivItem)
	if delivItem.Name != "服务检查标签" || delivItem.Description != "发布前检查标签集合" || delivItem.Value != "检查标签:CORE" {
		t.Fatalf("expected 拨测标签 renamed to 检查标签, got %+v", delivItem)
	}
	// Duplicate code inside same namespace must fail with 409.
	identityRequest(t, h, "POST", "/api/v1/environments/main/dictionaries", map[string]any{
		"namespace": "delivery",
		"code":      "shared_code_key",
		"name":      "重复编码",
	}, admin, 409, nil)

	// 3. Namespace-scoped queries stay isolated.
	type dictListResp struct {
		Items []configcenter.UnifiedDictionaryItem `json:"items"`
		Total int64                                `json:"total"`
	}
	var platList, delivList dictListResp
	identityRequest(t, h, "GET", "/api/v1/environments/main/dictionaries?namespace=platform&code=shared_code_key", nil, admin, 200, &platList)
	if len(platList.Items) != 1 || platList.Items[0].Value != "platform-val" || platList.Items[0].Namespace != "platform" {
		t.Fatalf("unexpected platform dictionary lookup: %+v", platList)
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/dictionaries?namespace=delivery&code=shared_code_key", nil, admin, 200, &delivList)
	if len(delivList.Items) != 1 || delivList.Items[0].Value != "检查标签:CORE" || delivList.Items[0].Namespace != "delivery" {
		t.Fatalf("unexpected delivery dictionary lookup: %+v", delivList)
	}

	// 4. Platform reader (exec.ReadScriptRules) reads from config_dictionaries platform namespace only.
	identityRequest(t, h, "POST", "/api/v1/environments/main/dictionaries", map[string]any{
		"namespace": "platform", "code": "script_risk_patterns", "name": "脚本高危规则", "value": "true",
	}, admin, 201, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/dictionaries", map[string]any{
		"namespace": "platform", "parentCode": "script_risk_patterns", "code": "deny_rm_rf", "name": "禁止强制删根", "value": `rm\s+-rf\s+/`,
	}, admin, 201, nil)
	// Same parentCode inside delivery space must NOT affect platform script risk rules.
	identityRequest(t, h, "POST", "/api/v1/environments/main/dictionaries", map[string]any{
		"namespace": "delivery", "parentCode": "script_risk_patterns", "code": "delivery_unrelated", "name": "交付无关项", "value": `echo\s+safe`,
	}, admin, 201, nil)
	tx, err := envDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	rules, err := exec.ReadScriptRules(ctx, tx)
	_ = tx.Rollback()
	if err != nil {
		t.Fatal(err)
	}
	badScript := "rm -rf /"
	if _, err := rules.Check(&badScript); err == nil {
		t.Fatal("expected platform script risk rule to reject rm -rf /")
	}
	safeScript := "echo safe"
	if _, err := rules.Check(&safeScript); err != nil {
		t.Fatalf("delivery namespace entry leaked into platform script rules: %v", err)
	}

	// 5. Update, delete, RBAC, and audit log integration.
	identityRequest(t, h, "PUT", "/api/v1/environments/main/dictionaries/"+delivItem.ID, map[string]any{
		"name": "更新后拨测标签",
	}, admin, 200, &delivItem)
	if delivItem.Name != "更新后检查标签" {
		t.Fatalf("expected PUT update to normalize 拨测标签 -> 检查标签, got %q", delivItem.Name)
	}

	viewer := grantProjectionUser(t, h, admin, "main", "dict-viewer-p406", "viewer")
	viewerCookie := loginProjectionUser(t, h, viewer.Username)
	identityRequest(t, h, "GET", "/api/v1/environments/main/dictionaries?namespace=platform", nil, viewerCookie, 200, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/dictionaries", map[string]any{
		"namespace": "platform", "code": "viewer_denied", "name": "无权创建",
	}, viewerCookie, 403, nil)
	identityRequest(t, h, "DELETE", "/api/v1/environments/main/dictionaries/"+platItem.ID, nil, viewerCookie, 403, nil)

	identityRequest(t, h, "DELETE", "/api/v1/environments/main/dictionaries/"+platItem.ID, nil, admin, 200, nil)

	var auditResp struct {
		Items []auditpkg.UnifiedAuditEntry `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/audit-logs?resourceType=dictionary&action=config.dictionary.delete", nil, admin, 200, &auditResp)
	if len(auditResp.Items) < 1 {
		t.Fatalf("expected signed audit entry for dictionary delete, got %+v", auditResp.Items)
	}

}

func TestGatewayConsolidationUpstreamsMigrationAndExternalAuth(t *testing.T) {
	var hitsA, hitsB atomic.Int32
	upstreamA := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsA.Add(1)
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" {
			t.Errorf("platform credentials leaked to upstream A")
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"backend": "A",
			"path":    r.URL.Path,
			"query":   r.URL.RawQuery,
			"static":  r.Header.Get("X-Static"),
			"mapped":  r.Header.Get("X-Mapped"),
		})
	}))
	defer upstreamA.Close()

	upstreamB := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitsB.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"backend": "B",
			"path":    r.URL.Path,
			"query":   r.URL.RawQuery,
			"static":  r.Header.Get("X-Static"),
		})
	}))
	defer upstreamB.Close()

	caPool := x509.NewCertPool()
	caPool.AddCert(upstreamA.Certificate())
	caPool.AddCert(upstreamB.Certificate())

	// All upstreams are registered in the database through the API.
	s, h := projectionServer(t, Options{GatewayUpstreamTLS: &tls.Config{RootCAs: caPool, MinVersion: tls.VersionTLS12}})
	envDB := mainEnvDB(t, s)
	admin := loginProjectionUser(t, h, "admin")

	// 1. Verify unified schema: only the 4 target gateway tables exist, zero legacy tables remain.
	for _, tbl := range []string{"gateway_upstreams", "gateway_rules", "gateway_calls", "gateway_rate_counters"} {
		var exists bool
		if err := envDB.QueryRow(`SELECT to_regclass($1) IS NOT NULL`, tbl).Scan(&exists); err != nil || !exists {
			t.Fatalf("expected unified table %s to exist: %v", tbl, err)
		}
	}
	for _, dropped := range []string{
		"legacy_limit_config", "legacy_runtime_router", "legacy_request_data",
		"legacy_request_monitor", "legacy_runtime_request_info", "legacy_runtime_rate",
		"gateway_defaults", "gateway_counts",
		"_p410_old_gateway_rules", "_p410_old_gateway_defaults", "_p410_old_gateway_counts", "_p410_old_gateway_calls",
	} {
		var exists bool
		if err := envDB.QueryRow(`SELECT to_regclass($1) IS NOT NULL`, dropped).Scan(&exists); err != nil || exists {
			t.Fatalf("expected old table %s to be dropped (exists=%v err=%v)", dropped, exists, err)
		}
	}

	gwBase := testNativeAPI + "/environments/main/gateway"

	// 2. Upstream CRUD validation & live forwarding update.
	identityRequest(t, h, "POST", gwBase+"/upstreams", map[string]any{
		"alias": "bad url!", "name": "Bad", "baseUrl": upstreamA.URL,
	}, admin, 422, nil)
	identityRequest(t, h, "POST", gwBase+"/upstreams", map[string]any{
		"alias": "insecure", "name": "Non-loopback HTTP", "baseUrl": "http://198.51.100.10:8080",
	}, admin, 422, nil)
	identityRequest(t, h, "POST", gwBase+"/upstreams", map[string]any{
		"alias": "orders", "name": "订单上游", "baseUrl": upstreamA.URL, "timeoutMs": 50,
	}, admin, 422, nil)

	var createdUp gateway.Upstream
	identityRequest(t, h, "POST", gwBase+"/upstreams", map[string]any{
		"alias": "orders", "name": "订单上游", "baseUrl": upstreamA.URL,
		"timeoutMs": 5000, "healthCheckPath": "/healthz", "description": "主订单服务",
	}, admin, 201, &createdUp)
	if createdUp.ID == "" || createdUp.Alias != "orders" || createdUp.Source != "database" || !createdUp.Enabled {
		t.Fatalf("unexpected created upstream: %+v", createdUp)
	}

	var overview map[string]any
	identityRequest(t, h, "GET", gwBase, nil, admin, 200, &overview)
	if services, _ := overview["services"].([]any); len(services) != 1 || services[0] != "orders" {
		t.Fatalf("expected services=[orders], got %v", overview["services"])
	}

	// Create a native rule bound to the DB-registered upstream.
	var nativeRule map[string]any
	identityRequest(t, h, "POST", gwBase+"/rules", map[string]any{
		"name": "order-status", "service": "orders", "method": "GET",
		"path": "/v1/status", "queryKeys": []string{"env"}, "perMinute": 10,
		"enabled": true, "default": true,
	}, admin, 200, &nativeRule)
	nativeRuleID := nativeRule["id"].(string)

	// Upstream referenced by a rule cannot be deleted (409).
	identityRequest(t, h, "DELETE", gwBase+"/upstreams/"+createdUp.ID, nil, admin, 409, nil)

	// Invoke native rule -> hits upstream A.
	var invokeResp map[string]any
	identityRequest(t, h, "GET", gwBase+"/invoke/"+nativeRuleID+"?env=prod", nil, admin, 200, &invokeResp)
	if invokeResp["backend"] != "A" || invokeResp["path"] != "/v1/status" || invokeResp["query"] != "env=prod" {
		t.Fatalf("unexpected native invoke response: %v", invokeResp)
	}

	// Update DB upstream to point to upstream B -> takes effect immediately without restart.
	identityRequest(t, h, "PUT", gwBase+"/upstreams/"+createdUp.ID, map[string]any{
		"baseUrl": upstreamB.URL, "name": "订单上游B",
	}, admin, 200, nil)
	invokeResp = nil
	identityRequest(t, h, "GET", gwBase+"/invoke/default?env=stage", nil, admin, 200, &invokeResp)
	if invokeResp["backend"] != "B" || invokeResp["path"] != "/v1/status" {
		t.Fatalf("expected immediate reroute to backend B, got %v", invokeResp)
	}

	// Disable DB upstream -> invocation rejected cleanly.
	identityRequest(t, h, "PUT", gwBase+"/upstreams/"+createdUp.ID, map[string]any{
		"enabled": false,
	}, admin, 200, nil)
	identityRequest(t, h, "GET", gwBase+"/invoke/default?env=stage", nil, admin, 503, nil)
	identityRequest(t, h, "PUT", gwBase+"/upstreams/"+createdUp.ID, map[string]any{
		"baseUrl": upstreamA.URL, "enabled": true,
	}, admin, 200, nil)

	// 3. A caller cannot claim to be another application.
	for _, spoof := range []string{"partner-app", "unauthorized-partner"} {
		req := httptest.NewRequest("GET", gwBase+"/invoke/"+nativeRuleID, nil)
		req.AddCookie(admin)
		req.Header.Set("X-Caller-App", spoof)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 403 {
			t.Fatalf("expected 403 for spoofed X-Caller-App=%q, got %d: %s", spoof, rec.Code, rec.Body.String())
		}
	}

	// 4. Verify retired service-account & binding routes return 404 (Z7), while user PATs
	//    via POST /me/tokens govern external API caller auth without elevating platform permissions.
	identityRequest(t, h, "GET", testNativeAPI+"/system/service-accounts", nil, admin, 404, nil)
	identityRequest(t, h, "POST", testNativeAPI+"/system/service-accounts", map[string]any{
		"name": "sa-ext-retired", "description": "gateway auth test",
	}, admin, 404, nil)
	identityRequest(t, h, "POST", testNativeAPI+"/system/service-accounts/sa-ext-retired/tokens", map[string]any{
		"name": "gw-tok", "expiresInDays": 7,
	}, admin, 404, nil)
	identityRequest(t, h, "POST", testNativeAPI+"/environments/main/bindings", map[string]any{
		"subjectType": "service_account", "subjectId": "sa-ext-retired",
		"role": "env_operator", "scopeType": "environment",
	}, admin, 404, nil)

	// Configure external API authorization metadata on nativeRuleID (which has perMinute=10).
	identityRequest(t, h, "PUT", gwBase+"/rules/"+nativeRuleID+"/auth", map[string]any{
		"needAuthorize": true,
		"authAppIds":    []string{"partner-app"},
	}, admin, 200, nil)

	bearerCall := func(method, path, token, body string) *httptest.ResponseRecorder {
		t.Helper()
		var rdr io.Reader
		if body != "" {
			rdr = bytes.NewBufferString(body)
		}
		req := httptest.NewRequest(method, path, rdr)
		req.Header.Set("Authorization", "Bearer "+token)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	// Under Z3/Z7, service-account Bearer tokens are rejected (401), while user PATs inherit
	// the user's simplified environment membership level without narrowing.
	if rec := bearerCall("GET", gwBase+"/invoke/"+nativeRuleID+"?env=sa", "hiops_sa_retired_0123456789abcdef0123456789abcdef", ""); rec.Code != 401 {
		t.Fatalf("Z7: retired service account token must be rejected with 401 (got %d: %s)", rec.Code, rec.Body.String())
	}
	// Issue a real user PAT for an operator and a viewer to verify external API caller auth & isolation.
	opUser := grantProjectionUser(t, h, admin, "main", "gw-pat-op", "operator")
	opCookie := loginProjectionUser(t, h, opUser.Username)
	var opPAT struct {
		Token string `json:"token"`
	}
	identityRequest(t, h, "POST", testNativeAPI+"/me/tokens", map[string]any{"name": "gw-op-pat", "expiresInDays": 7}, opCookie, 201, &opPAT)
	vwUser := grantProjectionUser(t, h, admin, "main", "gw-pat-vw", "viewer")
	vwCookie := loginProjectionUser(t, h, vwUser.Username)
	var vwPAT struct {
		Token string `json:"token"`
	}
	identityRequest(t, h, "POST", testNativeAPI+"/me/tokens", map[string]any{"name": "gw-vw-pat", "expiresInDays": 7}, vwCookie, 201, &vwPAT)

	// Operator PAT succeeds on external API owned by env=main.
	if rec := bearerCall("GET", gwBase+"/invoke/"+nativeRuleID+"?env=pat", opPAT.Token, ""); rec.Code != 200 {
		t.Fatalf("operator PAT should invoke external API (got %d: %s)", rec.Code, rec.Body.String())
	}
	// Viewer PAT retains read access (external API GET + platform reads), but NEVER platform writes!
	if rec := bearerCall("GET", gwBase+"/invoke/"+nativeRuleID+"?env=viewer", vwPAT.Token, ""); rec.Code != 200 {
		t.Fatalf("viewer PAT should invoke GET external API (got %d: %s)", rec.Code, rec.Body.String())
	}
	if rec := bearerCall("POST", gwBase+"/upstreams", vwPAT.Token, `{"alias":"sneaky","name":"Sneaky","baseUrl":"https://example.invalid"}`); rec.Code != 403 {
		t.Fatalf("viewer PAT must NOT grant platform upstream write (got %d: %s)", rec.Code, rec.Body.String())
	}
	if rec := bearerCall("DELETE", gwBase+"/rules/"+nativeRuleID, vwPAT.Token, ""); rec.Code != 403 {
		t.Fatalf("viewer PAT must NOT grant platform rule delete (got %d: %s)", rec.Code, rec.Body.String())
	}

	// 5. The call log has every call.
	var callsPage struct {
		Items []gateway.UnifiedCallView `json:"items"`
		Total int                       `json:"total"`
	}
	identityRequest(t, h, "GET", gwBase+"/calls?limit=50", nil, admin, 200, &callsPage)
	if callsPage.Total < 4 || len(callsPage.Items) < 4 {
		t.Fatalf("expected at least 4 calls in the call log, got total=%d len=%d", callsPage.Total, len(callsPage.Items))
	}
	foundUserCall := false
	for _, c := range callsPage.Items {
		if c.CallerType == "user" && c.CallerID != "" {
			foundUserCall = true
		}
		if strings.Contains(c.RequestPath, "hiops_sa_") || strings.Contains(c.RequestPath, "hiops_pat_") {
			t.Fatalf("bearer token leaked into gateway_calls: %+v", c)
		}
	}
	if !foundUserCall {
		t.Fatalf("expected user call in unified gateway_calls, items=%+v", callsPage.Items)
	}

	// 6. Verify per-environment isolation: sibling environment can register same upstream alias "orders" pointing to backend B.
	blue := createProjectionEnvironment(t, h, admin, "接口隔离蓝环境")
	blueBase := testNativeAPI + "/environments/" + blue + "/gateway"
	identityRequest(t, h, "POST", blueBase+"/upstreams", map[string]any{
		"alias": "orders", "name": "蓝环境订单", "baseUrl": upstreamB.URL,
	}, admin, 201, nil)
	var blueRule map[string]any
	identityRequest(t, h, "POST", blueBase+"/rules", map[string]any{
		"name": "blue-order", "service": "orders", "method": "GET",
		"path": "/v1/blue", "perMinute": 10, "enabled": true,
	}, admin, 200, &blueRule)
	var blueResp map[string]any
	identityRequest(t, h, "GET", blueBase+"/invoke/"+blueRule["id"].(string), nil, admin, 200, &blueResp)
	if blueResp["backend"] != "B" || blueResp["path"] != "/v1/blue" {
		t.Fatalf("blue environment should route to backend B, got %v", blueResp)
	}

	// Clean delete rule & upstream in main to verify full CRUD lifecycle.
	identityRequest(t, h, "DELETE", gwBase+"/rules/"+nativeRuleID, nil, admin, 200, nil)
	identityRequest(t, h, "DELETE", gwBase+"/rules/migrated-legacy-rule", nil, admin, 200, nil)
	identityRequest(t, h, "DELETE", gwBase+"/upstreams/"+createdUp.ID, nil, admin, 200, nil)
}

// platformUpstream is the body that registers one upstream service for the whole platform.
func platformUpstream(t *testing.T, alias, address string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"enabled": true, "config": map[string]any{
		"items": []map[string]any{{"alias": alias, "name": alias, "baseUrl": address, "timeoutMs": 5000, "enabled": true}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestGatewayRulesAndQuota(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL")
	}
	var hits atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("X-Relay-Call") == "" {
			t.Error("incorrect forwarded headers")
		}
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/never", 302)
			return
		}
		if r.URL.Path != "/health" || r.URL.Query().Get("region") != "east" {
			t.Error("unexpected destination")
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"status":"ok"}`)
	}))
	defer upstream.Close()
	db := freshIntegrationDB(t, dsn)
	s, e := New(context.Background(), db, Options{AdminPassword: "gateway-admin-password"})
	if e != nil {
		t.Fatal(e)
	}
	defer s.Close()
	envDB := mainEnvDB(t, s)
	api := httptest.NewServer(s.Handler(nil))
	defer api.Close()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	issue := func(method, p, b string, want int) map[string]any {
		t.Helper()
		r, _ := http.NewRequest(method, api.URL+httpx.APIV1Prefix+p, strings.NewReader(b))
		attachTestCSRF(c, r)
		res, e := c.Do(r)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		var v map[string]any
		json.NewDecoder(res.Body).Decode(&v)
		if res.StatusCode != want {
			t.Fatalf("%s %s status=%d want=%d body=%v", method, p, res.StatusCode, want, v)
		}
		return v
	}
	issue("POST", "/login", `{"username":"admin","password":"gateway-admin-password"}`, 200)
	issue("PUT", "/system/integrations/upstream_defaults", platformUpstream(t, "fixture", upstream.URL), 200)
	base := "/environments/main/gateway"
	body := `{"name":"check","service":"fixture","method":"GET","path":"/health","queryKeys":["region"],"perMinute":1,"enabled":true,"default":true}`
	id := issue("POST", base+"/rules", body, 200)["id"].(string)
	issue("POST", base+"/rules", strings.Replace(body, "/health", "/../secrets", 1), 422)
	issue("GET", base+"/invoke/default?unknown=3", "", 422)
	issue("GET", base+"/invoke/default?region=east", "", 200)
	issue("GET", base+"/invoke/"+id+"?region=east", "", 429)
	if hits.Load() != 1 {
		t.Fatal("rate limited request reached upstream")
	}
	issue("POST", base+"/rules", strings.Replace(strings.Replace(body, "check", "redirect", 1), "/health", "/redirect", 1), 200)
	issue("GET", base+"/invoke/default", "", 502)
	if hits.Load() != 2 {
		t.Fatal("redirect was followed")
	}
	var count int
	e = envDB.QueryRow("SELECT count(*) FROM gateway_calls WHERE ended_at IS NOT NULL AND caller_id='initial-admin'").Scan(&count)
	if e != nil || count != 2 {
		t.Fatalf("calls=%d %v", count, e)
	}
	var details, samples, rules int
	e = envDB.QueryRow("SELECT (SELECT count(*) FROM gateway_calls WHERE has_preview),(SELECT count(*) FROM gateway_calls WHERE has_monitor),(SELECT count(*) FROM gateway_rules WHERE rule_kind='api')").Scan(&details, &samples, &rules)
	if e != nil || details != 2 || samples != 2 || rules != 2 {
		t.Fatalf("unified gateway records details=%d samples=%d rules=%d err=%v", details, samples, rules, e)
	}
	var successDay string
	e = envDB.QueryRow("SELECT monitor_day FROM gateway_calls WHERE has_monitor AND rule_id=$1 AND outcome='success'", id).Scan(&successDay)
	if e != nil || len(successDay) != 8 {
		t.Fatalf("missing day for real upstream dispatch: %q %v", successDay, e)
	}
}

func TestGatewayProjectionInAuthorizedEnvironment(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"status":"ready"}`)
	}))
	defer upstream.Close()
	s, h := projectionServer(t, Options{LegacyAppID: "installed-app"})
	db := s.DB
	// First use must not need a second connection while the rule transaction holds the first.
	db.SetMaxOpenConns(1)
	admin := loginProjectionUser(t, h, "admin")
	identityRequest(t, h, "PUT", testNativeAPI+"/system/integrations/upstream_defaults", json.RawMessage(platformUpstream(t, "fixture", upstream.URL)), admin, 200, nil)
	blue := createProjectionEnvironment(t, h, admin, "网关蓝环境")
	green := createProjectionEnvironment(t, h, admin, "网关绿环境")
	identityRequest(t, h, "POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": green}, admin, 200, nil)

	rule := gatewayInput{Name: "健康检查", Service: "fixture", Method: "GET", Path: "/ready", PerMinute: 10, Enabled: true}
	type receipt struct {
		ID       string
		Revision int
	}
	gatewayPath := func(environment string) string { return testNativeAPI + "/environments/" + environment + "/gateway" }
	saveRule := func(environment string) receipt {
		t.Helper()
		var created receipt
		identityRequest(t, h, "POST", gatewayPath(environment)+"/rules", rule, admin, 200, &created)
		if created.ID == "" || created.Revision != 1 {
			t.Fatalf("unexpected rule creation: %+v", created)
		}
		return created
	}
	mainRule, blueRule, greenRule := saveRule("main"), saveRule(blue), saveRule(green)
	mainSchema, blueSchema, greenSchema := projectionSchema(t, s, "main"), projectionSchema(t, s, blue), projectionSchema(t, s, green)
	for _, test := range []struct{ app, id, table string }{
		{"installed-app", mainRule.ID, mainSchema + ".gateway_rules"},
		{blue, blueRule.ID, blueSchema + ".gateway_rules"},
		{green, greenRule.ID, greenSchema + ".gateway_rules"},
	} {
		var app string
		if err := db.QueryRow("SELECT app_id FROM "+test.table+" WHERE rule_kind='api' AND id=$1", test.id).Scan(&app); err != nil || app != test.app {
			t.Fatalf("%s app=%q, want %q: %v", test.table, app, test.app, err)
		}
	}
	operator := grantProjectionUser(t, h, admin, blue, "gateway-operator", "operator")
	worker := loginProjectionUser(t, h, operator.Username)
	identityRequest(t, h, "POST", gatewayPath(blue)+"/rules", rule, worker, 403, nil)
	identityRequest(t, h, "GET", gatewayPath(green)+"/invoke/"+greenRule.ID, nil, worker, 404, nil)

	call := identityRequest(t, h, "GET", gatewayPath(blue)+"/invoke/"+blueRule.ID, nil, admin, 200, nil).Header().Get("X-Relay-Call")
	var isolated bool
	err := db.QueryRow(`SELECT EXISTS(SELECT 1 FROM `+blueSchema+`.gateway_calls WHERE id=$1 AND project_id=$2 AND rule_id=$3 AND status=200 AND ended_at IS NOT NULL AND has_preview AND has_monitor AND outcome='success')
 AND NOT EXISTS(SELECT 1 FROM `+mainSchema+`.gateway_calls WHERE id=$1)
 AND NOT EXISTS(SELECT 1 FROM `+greenSchema+`.gateway_calls WHERE id=$1)
 AND EXISTS(SELECT 1 FROM audit_env_events WHERE project_id=$2 AND action='gateway.rule' AND resource_id=$3)`,
		call, blue, blueRule.ID).Scan(&isolated)
	if err != nil || !isolated {
		t.Fatalf("gateway call, preview, monitoring or central audit escaped its scope: %v", err)
	}

	// A failed monitor write also rolls back the preview and the completion of the native call.
	if _, err = db.Exec("ALTER TABLE " + blueSchema + ".gateway_calls ADD CONSTRAINT refuse_projection CHECK (NOT has_monitor) NOT VALID"); err != nil {
		t.Fatal(err)
	}
	failed := identityRequest(t, h, "GET", gatewayPath(blue)+"/invoke/"+blueRule.ID, nil, admin, 500, nil).Header().Get("X-Relay-Call")
	err = db.QueryRow(`SELECT EXISTS(SELECT 1 FROM `+blueSchema+`.gateway_calls WHERE id=$1 AND project_id=$2 AND ended_at IS NULL AND NOT has_preview AND NOT has_monitor)`, failed, blue).Scan(&isolated)
	if err != nil || !isolated {
		t.Fatalf("gateway completion or preview was partly committed: %v", err)
	}
	// An absent scoped table cannot leak the write to the installation namespace.
	if _, err = db.Exec("ALTER TABLE " + blueSchema + ".gateway_rules RENAME TO missing_projection_fixture"); err != nil {
		t.Fatal(err)
	}
	update := rule
	update.ID, update.Revision, update.Name = blueRule.ID, blueRule.Revision, "未提交的修改"
	identityRequest(t, h, "POST", gatewayPath(blue)+"/rules", update, admin, 500, nil)
	err = db.QueryRow(`SELECT EXISTS(SELECT 1 FROM `+blueSchema+`.missing_projection_fixture WHERE id=$1 AND revision=1 AND name=$2)
 AND NOT EXISTS(SELECT 1 FROM `+mainSchema+`.gateway_rules WHERE id=$1)`, blueRule.ID, rule.Name).Scan(&isolated)
	if err != nil || !isolated {
		t.Fatalf("missing scoped table altered a rule or wrote to the installation: %v", err)
	}
}

func TestMasterDataStaysInItsEnvironment(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	blue := createProjectionEnvironment(t, h, admin, "CMDB 蓝环境")
	green := createProjectionEnvironment(t, h, admin, "CMDB 绿环境")
	operator := grantProjectionUser(t, h, admin, blue, "cmdb-push-operator", "operator")
	viewer := grantProjectionUser(t, h, admin, blue, "cmdb-push-viewer", "viewer")
	workerCookie := loginProjectionUser(t, h, operator.Username)
	viewerCookie := loginProjectionUser(t, h, viewer.Username)
	identityRequest(t, h, "POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": green}, workerCookie, 404, nil)
	identityRequest(t, h, "POST", testNativeAPI+"/session/environment", map[string]string{"environmentId": green}, admin, 200, nil)

	// The legacy API must take its app and actor from the authorized context.
	masterData := testNativeAPI + "/environments/" + blue + "/config-center/master-data"
	identityRequest(t, h, "POST", masterData, map[string]any{"sourceName": "独立环境验收企业", "sourceType": "enterprise", "code": "scoped-tenant"}, workerCookie, 201, nil)
	identityRequest(t, h, "POST", masterData, map[string]any{"sourceName": "只读成员不可写入", "sourceType": "enterprise", "code": "viewer-denied"}, viewerCookie, 403, nil)
	_ = mainEnvDB(t, s)
	mainSchema, blueSchema, greenSchema := projectionSchema(t, s, "main"), projectionSchema(t, s, blue), projectionSchema(t, s, green)
	var owned bool
	err := s.DB.QueryRow(`SELECT
		EXISTS(SELECT 1 FROM `+blueSchema+`.config_master_data WHERE payload->'sourceObj'->>'data'='scoped-tenant' AND payload->>'appId'=$1)
		AND NOT EXISTS(SELECT 1 FROM `+mainSchema+`.config_master_data WHERE payload->'sourceObj'->>'data'='scoped-tenant')
		AND NOT EXISTS(SELECT 1 FROM `+greenSchema+`.config_master_data WHERE payload->'sourceObj'->>'data'='scoped-tenant')
		AND NOT EXISTS(SELECT 1 FROM `+blueSchema+`.cmdb_instances WHERE kind='cmdb_m_tenant_t')`, blue).Scan(&owned)
	if err != nil || !owned {
		t.Fatalf("master data was not isolated or still created CMDB copy: %v", err)
	}
}

func TestGatewayExternalCallerAuthPostgres(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "path": r.URL.Path})
	}))
	defer upstream.Close()
	caPool := x509.NewCertPool()
	caPool.AddCert(upstream.Certificate())

	s, h := projectionServer(t, Options{GatewayUpstreamTLS: &tls.Config{RootCAs: caPool, MinVersion: tls.VersionTLS12}})
	admin := loginProjectionUser(t, h, "admin")
	envDB := mainEnvDB(t, s)
	gwBase := testNativeAPI + "/environments/main/gateway"

	identityRequest(t, h, "POST", gwBase+"/upstreams", map[string]any{
		"alias": "billing-svc", "name": "计费上游", "baseUrl": upstream.URL,
	}, admin, 201, nil)

	// Z7: service-account & binding routes are retired (404); external caller auth uses user PATs via POST /me/tokens.
	identityRequest(t, h, "GET", testNativeAPI+"/system/service-accounts", nil, admin, 404, nil)
	identityRequest(t, h, "POST", testNativeAPI+"/system/service-accounts", map[string]any{
		"name": "gw-parity-retired", "description": "issue 18 parity",
	}, admin, 404, nil)
	identityRequest(t, h, "POST", testNativeAPI+"/system/service-accounts/sa-retired/tokens", map[string]any{
		"name": "tok", "expiresInDays": 7,
	}, admin, 404, nil)
	identityRequest(t, h, "POST", testNativeAPI+"/environments/main/bindings", map[string]any{
		"subjectType": "service_account", "subjectId": "sa-retired",
		"role": "env_operator", "scopeType": "environment",
	}, admin, 404, nil)

	opUser := grantProjectionUser(t, h, admin, "main", "gw-parity-op", "operator")
	opCookie := loginProjectionUser(t, h, opUser.Username)
	var opPAT struct {
		Token string `json:"token"`
		Item  struct {
			ID string `json:"id"`
		} `json:"item"`
	}
	identityRequest(t, h, "POST", testNativeAPI+"/me/tokens", map[string]any{
		"name": "gw-parity-pat", "expiresInDays": 7,
	}, opCookie, 201, &opPAT)
	var revokedPAT struct {
		Token string `json:"token"`
		Item  struct {
			ID string `json:"id"`
		} `json:"item"`
	}
	identityRequest(t, h, "POST", testNativeAPI+"/me/tokens", map[string]any{
		"name": "gw-parity-revoked", "expiresInDays": 7,
	}, opCookie, 201, &revokedPAT)
	identityRequest(t, h, "DELETE", testNativeAPI+"/me/tokens/"+revokedPAT.Item.ID, nil, opCookie, 200, nil)
	const saRetiredTok = "hiops_sa_retired_0123456789abcdef0123456789abcdef"

	saveRule := func(id, appKey, ownerApp string, needAuth bool, authApps, authSAs []string) {
		t.Helper()
		authAppObjs := make([]map[string]*string, 0, len(authApps))
		for _, a := range authApps {
			v := a
			authAppObjs = append(authAppObjs, map[string]*string{"appid": &v})
		}
		authAppsJSON, _ := json.Marshal(authAppObjs)
		authSAsJSON, _ := json.Marshal(authSAs)
		if _, err := envDB.Exec(`
INSERT INTO gateway_rules(
 id, rule_kind, app_id, app_key, name, upstream_alias, method, target_url, fixed_path,
 need_authorize, auth_app_ids, auth_service_accounts, enabled
) VALUES($1,'api',$2,$3,$1,'billing-svc','GET','svc://billing-svc/v1/echo','/v1/echo',$4,$5::jsonb,$6::jsonb,true)`,
			id, ownerApp, appKey, needAuth, string(authAppsJSON), string(authSAsJSON)); err != nil {
			t.Fatal(err)
		}
	}

	// 5 rules covering open, owner-app match, foreign owner-app without/with authApp/legacy authSA.
	saveRule("r-open", "k-open", "billing", false, nil, nil)
	saveRule("r-main-owner", "k-main-owner", "main", true, nil, nil)
	saveRule("r-billing-only", "k-billing-only", "billing", true, []string{"partner"}, nil)
	saveRule("r-billing-auth-main", "k-billing-auth-main", "billing", true, []string{"main"}, nil)
	saveRule("r-billing-auth-sa", "k-billing-auth-sa", "billing", true, []string{"partner"}, []string{"sa-retired"})

	invoke := func(ruleID string, cookie *http.Cookie, token, callerHeader string) int {
		req := httptest.NewRequest("GET", gwBase+"/invoke/"+ruleID, nil)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if callerHeader != "" {
			req.Header.Set("X-Caller-App", callerHeader)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec.Code
	}
	type testCase struct {
		name         string
		ruleID       string
		cookie       *http.Cookie
		token        string
		callerHeader string
		wantStatus   int
	}
	cases := []testCase{
		// 1. Open rule (needAuthorize=false): cookie & user PAT allowed without spoofed header, rejected if header mismatches platform app.
		{"open/user/no-header", "r-open", admin, "", "", 200},
		{"open/user/matching-header", "r-open", admin, "", "main", 200},
		{"open/user/spoofed-header", "r-open", admin, "", "billing", 403},
		{"open/pat/no-header", "r-open", nil, opPAT.Token, "", 200},
		{"open/pat/matching-header", "r-open", nil, opPAT.Token, "main", 200},
		{"open/pat/spoofed-header", "r-open", nil, opPAT.Token, "billing", 403},
		// Revoked PAT and retired SA Bearer tokens are rejected (401).
		{"open/pat-revoked/no-header", "r-open", nil, revokedPAT.Token, "", 401},
		{"open/sa-retired/no-header", "r-open", nil, saRetiredTok, "", 401},
		{"open/sa-retired/spoofed-header", "r-open", nil, saRetiredTok, "billing", 401},

		// 2. needAuthorize=true, owner=main: user cookie & PAT allowed, spoofed header denied (403), retired SA rejected (401).
		{"main-owner/user/no-header", "r-main-owner", admin, "", "", 200},
		{"main-owner/pat/no-header", "r-main-owner", nil, opPAT.Token, "", 200},
		{"main-owner/pat/spoof-billing", "r-main-owner", nil, opPAT.Token, "billing", 403},
		{"main-owner/sa-retired/no-header", "r-main-owner", nil, saRetiredTok, "", 401},
		{"main-owner/sa-retired/spoof-main", "r-main-owner", nil, saRetiredTok, "main", 401},

		// 3. needAuthorize=true, owner=billing, authApps=[partner]: user & PAT in env=main MUST be rejected even with spoofed headers!
		{"billing-only/user/no-header", "r-billing-only", admin, "", "", 403},
		{"billing-only/user/spoof-billing", "r-billing-only", admin, "", "billing", 403},
		{"billing-only/user/spoof-partner", "r-billing-only", admin, "", "partner", 403},
		{"billing-only/pat/no-header", "r-billing-only", nil, opPAT.Token, "", 403},
		{"billing-only/pat/spoof-partner", "r-billing-only", nil, opPAT.Token, "partner", 403},
		{"billing-only/sa-retired/spoof-partner", "r-billing-only", nil, saRetiredTok, "partner", 401},

		// 4. needAuthorize=true, owner=billing, authApps=[main]: user cookie & PAT in env=main allowed with no header, spoofed header denied!
		{"billing-auth-main/user/no-header", "r-billing-auth-main", admin, "", "", 200},
		{"billing-auth-main/user/spoof-billing", "r-billing-auth-main", admin, "", "billing", 403},
		{"billing-auth-main/pat/no-header", "r-billing-auth-main", nil, opPAT.Token, "", 200},
		{"billing-auth-main/pat/spoof-billing", "r-billing-auth-main", nil, opPAT.Token, "billing", 403},
		{"billing-auth-main/sa-retired/no-header", "r-billing-auth-main", nil, saRetiredTok, "", 401},

		// 5. needAuthorize=true, owner=billing, authSAs=[sa-retired]: user & PAT denied (403), retired SA token rejected (401).
		{"billing-auth-sa/user/no-header", "r-billing-auth-sa", admin, "", "", 403},
		{"billing-auth-sa/pat/no-header", "r-billing-auth-sa", nil, opPAT.Token, "", 403},
		{"billing-auth-sa/sa-retired/no-header", "r-billing-auth-sa", nil, saRetiredTok, "", 401},
		{"billing-auth-sa/sa-retired/spoof-billing", "r-billing-auth-sa", nil, saRetiredTok, "billing", 401},
	}

	for _, tc := range cases {
		got := invoke(tc.ruleID, tc.cookie, tc.token, tc.callerHeader)
		if got != tc.wantStatus {
			t.Errorf("%s: invoke got %d, want %d", tc.name, got, tc.wantStatus)
		}
	}

	// Verify gateway_calls records platform-determined app_id & caller_type (never spoofed header values).
	var userApp string
	var userCalls, patCalls, saCalls, badAppCalls int
	if err := envDB.QueryRow(`SELECT count(*), coalesce(min(app_id),'') FROM gateway_calls WHERE rule_id='r-billing-auth-main' AND caller_type='user'`).Scan(&userCalls, &userApp); err != nil || userCalls != 2 || userApp != "main" {
		t.Fatalf("expected 2 user calls (cookie+PAT) with app_id='main', got count=%d app=%q err=%v", userCalls, userApp, err)
	}
	if err := envDB.QueryRow(`SELECT count(*) FROM gateway_calls WHERE rule_id='r-billing-auth-main' AND caller_type='user' AND caller_id=$1`, opUser.ID).Scan(&patCalls); err != nil || patCalls != 1 {
		t.Fatalf("expected 1 PAT user call recorded for %s, got count=%d err=%v", opUser.ID, patCalls, err)
	}
	if err := envDB.QueryRow(`SELECT count(*) FROM gateway_calls WHERE caller_type='service_account'`).Scan(&saCalls); err != nil || saCalls != 0 {
		t.Fatalf("expected 0 service_account calls under Z7, got count=%d err=%v", saCalls, err)
	}
	if err := envDB.QueryRow(`SELECT count(*) FROM gateway_calls WHERE app_id IN ('billing','partner')`).Scan(&badAppCalls); err != nil || badAppCalls != 0 {
		t.Fatalf("spoofed X-Caller-App leaked into gateway_calls: count=%d err=%v", badAppCalls, err)
	}
}

func TestNativeDictionaryWorkbookPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	const path = "/api/v1/environments/main/dictionaries"
	db := mainEnvDB(t, s)
	for _, ns := range []string{"platform", "delivery"} {
		if _, err := db.Exec(`INSERT INTO config_dictionaries(id,namespace,parent_id,parent_code,code,name,value,ext_value1,order_num)
 SELECT $1||i,$1,'0','0','wb-'||i,'data',CASE WHEN i=501 THEN 'AESGCM:masked' ELSE 'plain' END,'copy',1000-i FROM generate_series(1,501)i`, ns); err != nil {
			t.Fatal(err)
		}
		var tail struct {
			Items []configcenter.UnifiedDictionaryItem
			Total int
		}
		identityRequest(t, h, "GET", path+"?namespace="+ns+"&q=wb-&page=2&limit=500", nil, admin, 200, &tail)
		if tail.Total != 501 || len(tail.Items) != 1 || !tail.Items[0].Encrypted || tail.Items[0].Value != "" || tail.Items[0].ExtValue1 != "" {
			t.Fatal(ns, "protected row")
		}
		identityRequest(t, h, "PUT", path+"/"+ns+"501", map[string]any{"name": "edited", "value": "", "extValue1": ""}, admin, 200, nil)
		var preserved bool
		if err := db.QueryRow("SELECT value='AESGCM:masked' AND ext_value1='copy' FROM config_dictionaries WHERE id=$1", ns+"501").Scan(&preserved); err != nil || !preserved {
			t.Fatal("protected value changed")
		}
		send := func(parent string, want int) {
			t.Helper()
			book, err := dictionarybook.Build([]dictionarybook.Row{{Namespace: ns, Code: "child", Name: "child", Parent: parent}, {Namespace: ns, Code: "top", Name: "top", Parent: "0"}})
			if err != nil {
				t.Fatal(err)
			}
			var b bytes.Buffer
			form := multipart.NewWriter(&b)
			part, err := form.CreateFormFile("file", "test.xlsx")
			if err != nil {
				t.Fatal(err)
			}
			if _, err = part.Write(book); err != nil {
				t.Fatal(err)
			}
			if err = form.Close(); err != nil {
				t.Fatal(err)
			}
			r := httptest.NewRequest("POST", path+"/import?namespace="+ns, &b)
			r.AddCookie(admin)
			r.Header.Set("Content-Type", form.FormDataContentType())
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != want {
				t.Fatalf("%s import status %d", ns, w.Code)
			}
		}
		send("missing", 422)
		send("top", 201)
		send("top", 422)
		var valid bool
		if err := db.QueryRow(`SELECT CASE WHEN c.namespace='delivery' THEN c.parent_id=p.id ELSE c.parent_code=p.code END FROM config_dictionaries c JOIN config_dictionaries p ON p.namespace=c.namespace AND p.code='top' WHERE c.namespace=$1 AND c.code='child'`, ns).Scan(&valid); err != nil || !valid {
			t.Fatal("parent resolution")
		}
	}
}

// 配置所属应用、登记的部署应用和平台认定的调用应用可以是三个不同的值。
// 授权页必须能从平台读到实际调用应用，不能根据规则、名单或请求头猜测。
func TestGatewayBoundCallerPostgres(t *testing.T) {
	const bound, slug = "installed-app", "orders"
	const base = testNativeAPI + "/environments/main/gateway"
	var hits atomic.Int32
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("Cookie") != "" || r.Header.Get("Authorization") != "" || r.Header.Get("X-CSRF-Token") != "" {
			t.Error("session material at upstream")
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]string{"call": r.Header.Get("X-Relay-Call"), "echo": "private-response"})
	}))
	defer upstream.Close()
	pool := x509.NewCertPool()
	pool.AddCert(upstream.Certificate())
	_, h := projectionServer(t, Options{LegacyAppID: bound, GatewayUpstreamTLS: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}})
	admin := loginProjectionUser(t, h, "admin")
	other := createProjectionEnvironment(t, h, admin, "隔离区")
	user := grantProjectionUser(t, h, admin, "main", "tester-706", "operator")
	member := loginProjectionUser(t, h, user.Username)
	var pat struct {
		Token string
		Item  struct{ ID string }
	}
	identityRequest(t, h, "POST", testNativeAPI+"/me/tokens", map[string]any{"name": "test-706", "expiresInDays": 3}, member, 201, &pat)
	if pat.Token == "" || pat.Item.ID == "" {
		t.Fatal("missing test token")
	}
	req := httptest.NewRequest(http.MethodPost, testNativeAPI+"/environments/main/settings/commands",
		strings.NewReader(`{"action":"app","slug":"orders","name":"订单","archived":false,"revision":0}`))
	req.AddCookie(admin)
	req.Header.Set(httpx.IdempotencyKeyHeader, "register-orders-706")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("register app: HTTP %d", w.Code)
	}
	identityRequest(t, h, "POST", base+"/upstreams", map[string]any{"alias": "loop", "baseUrl": upstream.URL, "name": "测试上游"}, admin, 201, nil)
	var rule struct{ ID string }
	identityRequest(t, h, "POST", base+"/rules", map[string]any{"appId": slug, "name": "测试授权", "service": "loop", "method": "GET", "path": "/echo", "enabled": true, "isLimit": false, "needAuthorize": true, "queryKeys": []string{"q"}}, admin, 200, &rule)
	permit := func(apps ...string) {
		t.Helper()
		identityRequest(t, h, "PUT", base+"/rules/"+rule.ID+"/auth", map[string]any{"needAuthorize": true, "authAppIds": apps, "authServiceAccounts": []string{}}, admin, 200, nil)
	}
	permit(slug)
	var detail struct {
		EnvID, CallerAppID string
		Rule               gateway.UnifiedRuleView
	}
	identityRequest(t, h, "GET", base+"/rules/"+rule.ID, nil, member, 200, &detail)
	if detail.Rule.AppID != slug || detail.CallerAppID != bound || detail.EnvID != "main" {
		t.Error("detail must distinguish deployment owner from the bound caller")
	}
	var list struct{ EnvID, CallerAppID string }
	identityRequest(t, h, "GET", base+"/rules", nil, member, 200, &list)
	if list.CallerAppID != bound || list.EnvID != "main" {
		t.Error("list must return the same trusted binding")
	}
	invoke := func(token bool, want int, claims ...string) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, base+"/invoke/"+rule.ID+"?q=private-query", nil)
		if token {
			r.Header.Set("Authorization", "Bearer "+pat.Token)
		} else {
			r.AddCookie(member)
		}
		r.Header.Set("appid", slug)
		for _, claim := range claims {
			r.Header.Add("X-Caller-App", claim)
		}
		before := hits.Load()
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != want {
			t.Errorf("token=%v HTTP %d want %d", token, rec.Code, want)
			return
		}
		id := rec.Header().Get(httpx.CanonicalCallIDHeader)
		if want != 200 {
			if id != "" || hits.Load() != before {
				t.Errorf("rejected token=%v: unexpected call ID or upstream hit", token)
			}
			return
		}
		var res struct{ Call string }
		if err := json.Unmarshal(rec.Body.Bytes(), &res); err != nil || id == "" || res.Call != id || hits.Load() != before+1 {
			t.Error("correlation mismatch")
		}
		var record gateway.UnifiedCallView
		raw := identityRequest(t, h, "GET", base+"/calls/"+id, nil, member, 200, &record)
		if record.ID != id || record.RuleID != rule.ID || record.CallerID != user.ID || record.CallerType != "user" || record.AppID != bound ||
			record.RequestPath != "/echo" || bytes.Contains(raw.Body.Bytes(), []byte("private-")) {
			t.Error("unexpected identity or unsanitized detail")
		}
	}
	invoke(false, 403)
	invoke(true, 403, slug)
	permit(slug, bound)
	invoke(false, 200)
	invoke(true, 200, bound)
	invoke(false, 403, slug)
	invoke(true, 403, bound, slug)
	identityRequest(t, h, "GET", testNativeAPI+"/environments/"+other+"/gateway/invoke/"+rule.ID, nil, member, 404, nil)
	permit(slug)
	invoke(true, 403)
	invoke(false, 403)
	permit(bound)
	identityRequest(t, h, "DELETE", testNativeAPI+"/me/tokens/"+pat.Item.ID, nil, member, 200, nil)
	invoke(true, 401)
	invoke(false, 200)
	identityRequest(t, h, "DELETE", testSystemEnvironments+"/main/members/"+user.ID, nil, admin, 200, nil)
	invoke(false, 404)
	if hits.Load() != 3 {
		t.Errorf("got %d upstream requests, want 3", hits.Load())
	}
}
