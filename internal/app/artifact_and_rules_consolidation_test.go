package app

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/delivery"
	"hiops/internal/deploy"
	"hiops/internal/httpx"
	"hiops/internal/software"
	"hiops/internal/store"
)

func TestArtifactAndRulesConsolidationPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{
		Delivery: delivery.Options{CredentialKey: strings.Repeat("48", 32)},
	})
	db := s.DB
	admin := loginProjectionUser(t, h, "admin")
	viewer := grantProjectionUser(t, h, admin, "main", "p408-viewer", "viewer")
	viewerCookie := loginProjectionUser(t, h, viewer.Username)

	// 1. Verify single unified tables exist and all legacy tables are dropped.
	var hasUnifiedArtifacts, hasUnifiedSets, hasUnifiedRules bool
	var hasOldArt, hasOldFile, hasOldVer, hasOldRel, hasOldSets, hasOldRules bool
	if err := db.QueryRow(`SELECT
 to_regclass('software_artifacts') IS NOT NULL,
 to_regclass('delivery_artifact_rulesets') IS NOT NULL,
 to_regclass('delivery_artifact_rules') IS NOT NULL,
 to_regclass('artifacts') IS NOT NULL,
 to_regclass('ops_file_t') IS NOT NULL,
 to_regclass('ops_soft_version_manager_t') IS NOT NULL,
 to_regclass('ops_softversion_package_relations_t') IS NOT NULL,
 to_regclass('`+store.LegacyTablePrefix+`path_ruleset') IS NOT NULL,
 to_regclass('`+store.LegacyTablePrefix+`path_rule') IS NOT NULL`).Scan(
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

	// 2. Single artifact ruleset shared across delivery (/model), ops (/foundation), and /api/v1.
	var saveModelSet map[string]any
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/model/api/project/ruleset/save", map[string]any{
		"name": "共享制品规则集", "description": "交付侧创建",
	}, admin, 200, &saveModelSet)
	if saveModelSet["code"] != "200" {
		t.Fatalf("model ruleset save failed: %+v", saveModelSet)
	}

	// Visible immediately on ops (/foundation) endpoint AND /api/v1 endpoint.
	var foundSets map[string]any
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/foundation/api/project/ruleset/query", map[string]any{
		"name": "共享制品规则集",
	}, admin, 200, &foundSets)
	foundList, _ := foundSets["data"].([]any)
	if len(foundList) != 1 {
		t.Fatalf("ops/foundation did not see delivery-created ruleset: %+v", foundSets)
	}
	sharedSetID := foundList[0].(map[string]any)["id"].(string)

	var v1Sets struct {
		Items []delivery.ArtifactRulesetRecord `json:"items"`
	}
	identityRequest(t, h, "GET", "/api/v1/environments/main/artifact-rulesets?name=共享制品规则集", nil, admin, 200, &v1Sets)
	if len(v1Sets.Items) != 1 || v1Sets.Items[0].ID != sharedSetID {
		t.Fatalf("v1 rulesets mismatch: %+v", v1Sets)
	}

	// Create rule via ops (/foundation) endpoint -> visible on delivery (/model) and /api/v1!
	var saveOpsRule map[string]any
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/foundation/api/project/rules/save", map[string]any{
		"rulesetid": sharedSetID, "name": "SharedAppPkg", "nameCn": "共享应用包",
		"storageRule": "{deploy_version}/apps/{service}/", "registryRule": "{repo}/{orga}/{name}:{ver}",
		"variable": []map[string]string{{"varname": "deploy_version", "scope": "version", "mapfield": "version"}},
	}, admin, 200, &saveOpsRule)
	if saveOpsRule["code"] != "200" {
		t.Fatalf("foundation rule save failed: %+v", saveOpsRule)
	}

	var modelRules map[string]any
	identityRequest(t, h, "GET", httpx.LegacyPrefix+"/model/api/project/rules/query?pageNum=1&pageSize=10&rulesetid="+sharedSetID, nil, admin, 200, &modelRules)
	modelList := modelRules["data"].(map[string]any)["list"].([]any)
	if len(modelList) != 1 || modelList[0].(map[string]any)["name"] != "SharedAppPkg" {
		t.Fatalf("delivery/model did not see ops-created rule: %+v", modelRules)
	}
	sharedRuleID := modelList[0].(map[string]any)["id"].(string)

	// Update via /api/v1 -> reflected in both legacy endpoints; viewer denied write.
	identityRequest(t, h, "GET", "/api/v1/environments/main/artifact-rules?rulesetId="+sharedSetID, nil, viewerCookie, 200, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/artifact-rules", map[string]any{
		"rulesetId": sharedSetID, "name": "DeniedRule", "nameCn": "越权规则", "storageRule": "x/",
	}, viewerCookie, 403, nil)
	identityRequest(t, h, "PUT", "/api/v1/environments/main/artifact-rules/"+sharedRuleID, map[string]any{
		"rulesetId": sharedSetID, "name": "SharedAppPkg", "nameCn": "统一更新规则",
		"storageRule": "{deploy_version}/unified/{service}/", "registryRule": "{repo}/{orga}/{name}:{ver}",
		"variables": []map[string]string{{"varname": "deploy_version", "scope": "version", "mapfield": "version"}},
	}, admin, 200, nil)

	var foundRuleAfter map[string]any
	identityRequest(t, h, "POST", httpx.LegacyPrefix+"/foundation/api/project/rules/query", map[string]any{
		"rulesetid": sharedSetID,
	}, admin, 200, &foundRuleAfter)
	if foundRuleAfter["data"].([]any)[0].(map[string]any)["storageRule"] != "{deploy_version}/unified/{service}/" {
		t.Fatalf("foundation did not observe v1 rule update: %+v", foundRuleAfter)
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
	if _, err := db.Exec(`UPDATE software_artifacts SET name='tampered' WHERE id=$1`, relArtID); err == nil {
		t.Fatal("expected UPDATE on published release artifact to be rejected by immutability trigger")
	}
	if _, err := db.Exec(`DELETE FROM software_artifacts WHERE id=$1`, relArtID); err == nil {
		t.Fatal("expected DELETE on published release artifact to be rejected by immutability trigger")
	}
	identityRequest(t, h, "DELETE", "/api/v1/environments/main/software-artifacts/"+relArtID, nil, admin, 409, nil)

	// Sibling environment isolation: release artifact in sibling env lives in its own schema.
	otherEnv := createProjectionEnvironment(t, h, admin, "制品隔离测试环境")
	otherArt := uploadReleaseArtifact(otherEnv, "billing-api", "2.1.0", "other.sh", []byte("sibling-bytes"))
	otherArtID := otherArt["id"].(string)
	var mainSeesOther int
	if err := db.QueryRow(`SELECT count(*) FROM software_artifacts WHERE id=$1`, otherArtID).Scan(&mainSeesOther); err != nil || mainSeesOther != 0 {
		t.Fatalf("sibling env artifact leaked into main schema: count=%d err=%v", mainSeesOther, err)
	}
	otherDL := identityRequest(t, h, "GET", "/api/v1/environments/"+otherEnv+"/artifacts/"+otherArtID+"/download", nil, admin, 200, nil)
	if otherDL.Body.String() != "sibling-bytes" {
		t.Fatalf("sibling artifact download mismatch: %q", otherDL.Body.String())
	}

	// 4. Producer 2: Manual upload lands in software_artifacts (artifact_type='manual_upload').
	var manualBuf bytes.Buffer
	manualMW := multipart.NewWriter(&manualBuf)
	manualFW, _ := manualMW.CreateFormFile("file", "1700000000001_patch.tar.gz")
	_, _ = manualFW.Write([]byte("manual-package-bytes"))
	_ = manualMW.Close()
	manualReq := httptest.NewRequest("POST", httpx.LegacyPrefix+"/foundation/api/file/upLoadFileToS3", &manualBuf)
	manualReq.Header.Set("Content-Type", manualMW.FormDataContentType())
	manualReq.Header.Set("originname", "patch.tar.gz")
	manualReq.Header.Set("version", "1.0.1")
	manualReq.AddCookie(admin)
	manualRec := httptest.NewRecorder()
	h.ServeHTTP(manualRec, manualReq)
	if manualRec.Code != 200 {
		t.Fatalf("manual upload HTTP %d: %s", manualRec.Code, manualRec.Body.String())
	}
	var manualOut map[string]any
	if err := json.Unmarshal(manualRec.Body.Bytes(), &manualOut); err != nil || manualOut["code"] != "200" {
		t.Fatalf("manual upload failed: %v %s", err, manualRec.Body.String())
	}
	manualID := manualOut["data"].(map[string]any)["id"].(string)

	// 5. Producer 3: Deploy template attachment lands in software_artifacts (artifact_type='template_attachment') and NOT deployment_doc.
	var attBuf bytes.Buffer
	attMW := multipart.NewWriter(&attBuf)
	attFW, _ := attMW.CreateFormFile("file", "init.sql")
	_, _ = attFW.Write([]byte("SELECT 1;"))
	_ = attMW.Close()
	attReq := httptest.NewRequest("POST", deploy.FilePrefix+"/chunkUpLoadFile/p408att/0/1", &attBuf)
	attReq.Header.Set("Content-Type", attMW.FormDataContentType())
	attReq.AddCookie(admin)
	attRec := httptest.NewRecorder()
	h.ServeHTTP(attRec, attReq)
	if attRec.Code != 200 {
		t.Fatalf("template attachment upload HTTP %d: %s", attRec.Code, attRec.Body.String())
	}
	var attOut map[string]any
	if err := json.Unmarshal(attRec.Body.Bytes(), &attOut); err != nil || attOut["code"] != "200" {
		t.Fatalf("template attachment upload failed: %v %s", err, attRec.Body.String())
	}
	attRef := attOut["data"].(string)
	var docAttCount int
	if err := db.QueryRow(`SELECT count(*) FROM `+store.LegacyTablePrefix+`deployment_doc WHERE family='appdeploy_attachment' AND id=$1`, attRef).Scan(&docAttCount); err != nil || docAttCount != 0 {
		t.Fatalf("template attachment should not be stored in deployment_doc: count=%d err=%v", docAttCount, err)
	}

	// 6. Producer 4: Kitting/repository artifact via /api/v1 + software version link delete protection.
	// Legacy external repo source must be rejected.
	identityRequest(t, h, "POST", "/api/v1/environments/main/software-artifacts", map[string]any{
		"artifactType": "repository", "name": "ext.tgz", "storageLocation": "main/ext.tgz", "source": store.LegacyExternalArtifactSource,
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

	// Link a software version note referencing kitArt -> prevents deleting kitArt.
	svBody, _ := json.Marshal(map[string]any{
		"projectId": "main", "projectName": "默认环境", "microService": "kit-svc",
		"tag": "stable", "changeContent": "齐套入库版本说明", "fileName": "kit-pkg.tgz",
		"fileUrl": "main/kitting/3.0.0/kit-pkg.tgz", "versionType": "release", "versionNo": "3.0.0", "source": "KittingImport",
	})
	svReq := httptest.NewRequest("POST", software.Prefix, bytes.NewReader(svBody))
	svReq.Header.Set("Content-Type", "application/json")
	svReq.AddCookie(admin)
	svRec := httptest.NewRecorder()
	h.ServeHTTP(svRec, svReq)
	var svRes map[string]any
	if err := json.Unmarshal(svRec.Body.Bytes(), &svRes); err != nil || svRec.Code != 200 || svRes["code"] != "200" {
		t.Fatalf("software version save failed: HTTP %d err=%v body=%s", svRec.Code, err, svRec.Body.String())
	}
	identityRequest(t, h, "DELETE", "/api/v1/environments/main/software-artifacts/"+kitArt.ID, nil, admin, 409, nil)

	// Verify ALL 4 artifact categories appear in the single /api/v1/environments/main/software-artifacts endpoint!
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
		manualID:  software.ArtifactTypeManualUpload,
		attRef:    software.ArtifactTypeTemplateAttachment,
		kitArt.ID: software.ArtifactTypeKitting,
	} {
		if gotIDs[id] != wantType {
			t.Fatalf("unified software_artifacts missing %s (want %s, got %q) in %+v", id, wantType, gotIDs[id], gotIDs)
		}
	}

	// Overview reads artifact count from unified software_artifacts cleanly.
	var ov map[string]any
	identityRequest(t, h, "GET", "/api/v1/environments/main/overview", nil, admin, 200, &ov)
	if ov["artifacts"].(float64) < 4 {
		t.Fatalf("expected overview artifacts >= 4, got %+v", ov)
	}

	// 7. Verify idempotent legacy migration helpers (conflict reporting + delivery wins + 4-source artifact merge).
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(t.Context(), `
CREATE TEMP TABLE `+store.LegacyTablePrefix+`path_ruleset (
 family text NOT NULL, id text NOT NULL, name text NOT NULL, description text, creator text NOT NULL, updater text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE TEMP TABLE `+store.LegacyTablePrefix+`path_rule (
 family text NOT NULL, id text NOT NULL, ruleset_id text NOT NULL, name text NOT NULL, name_cn text, `+store.LegacyColStoreRule+` text, `+store.LegacyColRegistryRule+` text, variables jsonb NOT NULL DEFAULT '[]'::jsonb,
 creator text NOT NULL, updater text NOT NULL, created_at timestamptz NOT NULL DEFAULT now(), updated_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO `+store.LegacyTablePrefix+`path_ruleset(family,id,name,description,creator,updater) VALUES
 ('model','mig-set-m','迁移冲突集','交付优先','m','m'),
 ('foundation','mig-set-f','迁移冲突集','运维被覆盖','f','f'),
 ('foundation','mig-set-only-f','运维独有集','保留','f','f');
INSERT INTO `+store.LegacyTablePrefix+`path_rule(family,id,ruleset_id,name,name_cn,`+store.LegacyColStoreRule+`,`+store.LegacyColRegistryRule+`,creator,updater) VALUES
 ('model','mig-r-m','mig-set-m','ConflictRule','交付规则','model/{ver}/','','m','m'),
 ('foundation','mig-r-f','mig-set-f','ConflictRule','运维规则','ops/{ver}/','','f','f'),
 ('foundation','mig-r-only-f','mig-set-only-f','OpsOnlyRule','运维独有','ops-only/{ver}/','','f','f');
`); err != nil {
		t.Fatal(err)
	}
	ruleRep1, err := delivery.MigrateLegacyArtifactRulesTx(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	if ruleRep1.RulesetsMigrated != 2 || ruleRep1.RulesMigrated != 2 || len(ruleRep1.Conflicts) != 2 {
		t.Fatalf("unexpected rule migration report: %+v", ruleRep1)
	}
	var keptRuleStorage string
	if err := tx.QueryRowContext(t.Context(), `SELECT storage_rule FROM delivery_artifact_rules WHERE id='mig-r-m'`).Scan(&keptRuleStorage); err != nil || keptRuleStorage != "model/{ver}/" {
		t.Fatalf("delivery rule did not win conflict: %q err=%v", keptRuleStorage, err)
	}
	ruleRep2, err := delivery.MigrateLegacyArtifactRulesTx(t.Context(), tx)
	if err != nil {
		t.Fatal(err)
	}
	if ruleRep2.RulesetsMigrated != 0 || ruleRep2.RulesMigrated != 0 {
		t.Fatalf("expected second rule migration run to be idempotent, got %+v", ruleRep2)
	}

	if _, err := tx.ExecContext(t.Context(), `
CREATE TEMP TABLE ops_file_t (
 id varchar(32) PRIMARY KEY, file_name varchar(1024), version varchar(32), file_url varchar(1024),
 signature_url varchar(1024), type varchar(32), body text, source varchar(32), file_md5 varchar(1024),
 s3_file_oid varchar(32), file_size varchar(32), appid varchar(100), created_date timestamptz(6),
 created_by varchar(32), last_updated_by varchar(32), last_updated_date timestamptz(6)
);
CREATE TEMP TABLE ops_soft_version_manager_t (
 id varchar(50) PRIMARY KEY, appid varchar(100), project_id text, project_name text, micro_service text,
 four_type text, four_number text, tag text, change_content text, file_name text, file_url text,
 version_type text, version_no text, source varchar(10), plan_implementer text, release_time timestamptz(6),
 created_by varchar(50), created_date timestamptz(6), last_updated_by varchar(50), last_updated_date timestamptz(6)
);
CREATE TEMP TABLE ops_softversion_package_relations_t (
 id varchar(64) PRIMARY KEY, file_id varchar(32), external_id varchar(64), type varchar(32),
 created_date varchar(32), created_by varchar(32)
);
CREATE TEMP TABLE artifacts (
 id text PRIMARY KEY, project_id text NOT NULL, name text NOT NULL, version text NOT NULL,
 filename text NOT NULL, sha256 text NOT NULL, body bytea NOT NULL
);
INSERT INTO ops_file_t(id,file_name,version,file_url,source,file_size,appid) VALUES('mig-file-1','legacy.tgz','1.0','main/legacy.tgz','S3File','1024','main');
INSERT INTO ops_soft_version_manager_t(id,appid,project_id,micro_service,version_no,file_name,file_url,source,change_content) VALUES('mig-ver-1','main','main','legacy-svc','1.0','legacy.tgz','main/legacy.tgz','S3File','old notes');
INSERT INTO ops_softversion_package_relations_t(id,file_id,external_id,type) VALUES('mig-rel-1','mig-file-1','mig-ver-1','foundation');
INSERT INTO artifacts(id,project_id,name,version,filename,sha256,body) VALUES('mig-rel-art','main','legacy-rel','9.9.9','rel.bin','1111111111111111111111111111111111111111111111111111111111111111','relbytes'::bytea);
`); err != nil {
		t.Fatal(err)
	}
	artRep1, err := software.MigrateLegacyArtifactsTx(t.Context(), tx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if artRep1.FilesMigrated != 1 || artRep1.VersionsMigrated != 1 || artRep1.ReleasesMigrated != 1 {
		t.Fatalf("unexpected artifact migration report: %+v", artRep1)
	}
	artRep2, err := software.MigrateLegacyArtifactsTx(t.Context(), tx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if artRep2.FilesMigrated != 0 || artRep2.VersionsMigrated != 0 || artRep2.ReleasesMigrated != 0 {
		t.Fatalf("expected second artifact migration run to be idempotent, got %+v", artRep2)
	}
}
