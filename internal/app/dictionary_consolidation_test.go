package app

import (
	"context"
	"database/sql"
	"net/http"
	"testing"

	auditpkg "hiops/internal/audit"
	"hiops/internal/configcenter"
	"hiops/internal/delivery"
	"hiops/internal/exec"
)

func TestDictionaryConsolidationNamespacesAndMigration(t *testing.T) {
	ctx := context.Background()
	db := environmentTestDB(t)

	s, err := New(ctx, db, Options{AdminPassword: testEnvironmentPassword})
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

	// 1. Verify only ONE dictionary table (config_dictionaries) exists in PostgreSQL.
	var hasUnified, hasOldPlat, hasOldDeliv bool
	if err := db.QueryRow(`SELECT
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

	// 3. Namespace-scoped queries via unified API and legacy endpoints stay isolated.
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

	// Legacy delivery endpoint only lists delivery rows (never platform built-in 55 rows).
	var legDeliv map[string]any
	identityRequest(t, h, "GET", delivery.ConfigPrefix+"?pageNum=1&pageSize=100", nil, admin, 200, &legDeliv)
	delivData := legDeliv["data"].(map[string]any)
	if int(delivData["total"].(float64)) != 1 {
		t.Fatalf("legacy delivery dictionary should only see delivery namespace rows, got total=%v", delivData["total"])
	}

	// Legacy platform endpoint only lists platform rows.
	var legPlat map[string]any
	identityRequest(t, h, "GET", configcenter.DictionaryPath+"?pageNum=1&pageSize=20&dicCode=shared_code_key", nil, admin, 200, &legPlat)
	platRows, _ := legPlat["list"].([]any)
	if len(platRows) != 1 || platRows[0].(map[string]any)["dicExtValue1"] != "platform-val" {
		t.Fatalf("legacy platform dictionary returned unexpected rows: %+v", legPlat)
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
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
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

	// 6. Test idempotent MigrateLegacyDictionariesTx when legacy tables are temporarily populated.
	if _, err := db.Exec(`
CREATE TABLE sys_data_dictionary_t (
 dic_id integer GENERATED BY DEFAULT AS IDENTITY PRIMARY KEY,
 dic_code varchar(512) NOT NULL UNIQUE, dic_name varchar(64) NOT NULL,
 dic_parent_code varchar(512) NOT NULL DEFAULT '0', dic_order_num integer,
 dic_desc varchar(2048), dic_ext_value1 varchar(512), dic_ext_value2 varchar(512),
 dic_ext_value3 varchar(512), dic_ext_value4 varchar(512), dic_remark varchar(512),
 last_updated_date timestamptz NOT NULL DEFAULT now(), last_updated_by text,
 created_by text, created_date timestamptz NOT NULL DEFAULT now()
);
INSERT INTO sys_data_dictionary_t(dic_id,dic_code,dic_name,dic_ext_value1) VALUES(9901,'mig_plat_key','迁移平台字典','p-val');
CREATE TABLE legacy_deploy_config (
 id varchar(64) PRIMARY KEY, pid varchar(64), type varchar(64) NOT NULL, key_name varchar(64) NOT NULL,
 value text, ext_value1 text, ext_value2 text, ext_value3 text, description varchar(255),
 created_by varchar(64), created_time timestamp, last_updated_by varchar(64), last_updated_time timestamp
);
INSERT INTO legacy_deploy_config(id,pid,type,key_name,value,description) VALUES('mig_deliv_1','0','text','mig_dial_tag','拨测标签值','旧拨测标签');
`); err != nil {
		t.Fatal(err)
	}
	runMig := func() *configcenter.DictionaryMigrationReport {
		t.Helper()
		mtx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		rep, err := configcenter.MigrateLegacyDictionariesTx(ctx, mtx)
		if err != nil {
			_ = mtx.Rollback()
			t.Fatal(err)
		}
		if err := mtx.Commit(); err != nil {
			t.Fatal(err)
		}
		return rep
	}
	r1 := runMig()
	if r1.PlatformMigrated != 1 || r1.DeliveryMigrated != 1 {
		t.Fatalf("expected 1 platform + 1 delivery migrated, got %+v", r1)
	}
	r2 := runMig()
	if r2.PlatformMigrated != 0 || r2.DeliveryMigrated != 0 || r2.RenamedCheckLabels != 0 {
		t.Fatalf("expected second run idempotent, got %+v", r2)
	}
	var migratedName, migratedVal string
	if err := db.QueryRow(`SELECT name, value FROM config_dictionaries WHERE namespace='delivery' AND code='mig_dial_tag'`).Scan(&migratedName, &migratedVal); err != nil {
		t.Fatal(err)
	}
	if migratedName != "旧检查标签" || migratedVal != "检查标签值" {
		t.Fatalf("expected migrated delivery label normalized to 检查标签, got name=%q val=%q", migratedName, migratedVal)
	}
}
