package app

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/cmdb"
	"hiops/internal/configcenter"
	"hiops/internal/software"
	"hiops/internal/store"
)

func TestAuditConsolidationCrossDomainSigningSearchAndMigration(t *testing.T) {
	ctx := context.Background()
	db := environmentTestDB(t)

	signer, err := auditpkg.ParseAuditSigner("p405-audit-hmac-secret-key-0123456789", false, "")
	if err != nil {
		t.Fatal(err)
	}
	auditpkg.SetActiveAuditSigner(signer)
	t.Cleanup(func() { auditpkg.SetActiveAuditSigner(nil) })

	s, err := New(ctx, db, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatal(err)
	}
	rawH := s.Handler(nil)
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Type") == "" {
			r.Header.Set("Content-Type", "application/json")
		}
		if r.RemoteAddr == "" {
			r.RemoteAddr = "198.51.100.42:54321"
		}
		rawH.ServeHTTP(w, r)
	})

	startTime := time.Now().UTC().Add(-2 * time.Second)

	// 1. Platform writes: failed login, successful login, custom role creation, PAT creation, platform operation log.
	identityRequest(t, h, "POST", "/api/v1/login", map[string]any{
		"username": "admin", "password": "Wrong-Password-999!",
	}, nil, 401, nil)
	admin := loginProjectionUser(t, h, "admin")

	var createdRole map[string]any
	identityRequest(t, h, "POST", "/api/v1/system/roles", map[string]any{
		"code": "audit_test_role", "name": "审计测试角色", "scopeType": "environment",
		"permissions": []string{"audit.log:read"},
	}, admin, 201, &createdRole)

	var createdPAT map[string]any
	identityRequest(t, h, "POST", "/api/v1/me/tokens", map[string]any{
		"name": "p405-audit-pat", "expiresInDays": 30,
	}, admin, 201, &createdPAT)

	identityRequest(t, h, "POST", auditpkg.OperationLogPath+"/add", map[string]any{
		"operation": "config_export",
		"method":    "ExportController.run",
		"params":    `{"env":"main","password":"super-secret-value"}`,
		"ip":        "198.51.100.42",
	}, admin, 200, nil)

	// 2. Environment writes across CMDB, software release records, dictionary, region rules, approval policy.
	var hostResp cmdb.HostAssetView
	identityRequest(t, h, "POST", "/api/v1/environments/main/hosts", map[string]any{
		"hostName": "audit-web-01", "address": "10.77.1.10",
	}, admin, 201, &hostResp)

	identityRequest(t, h, "POST", cmdb.Prefix+"/host", map[string]any{
		"host_name": "audit-legacy-02", "host_innerip": "10.77.1.11",
	}, admin, 200, nil)

	identityRequest(t, h, "POST", software.RecordPrefix, map[string]any{
		"appName":       "订单中心",
		"appid":         "main",
		"microService":  "order-api",
		"versionNo":     "v2.1.0",
		"changeContent": "生产灰度发布",
		"fourNumber":    "CHG-2026-001",
		"changeApp":     "hiops-release",
		"implementor":   "a123456",
		"releaseTime":   "2026-06-01 10:00:00",
		"releaseStatus": 1,
	}, admin, 200, nil)

	identityRequest(t, h, "POST", configcenter.DictionaryPath, map[string]any{
		"dicName": "灰度状态", "dicCode": "release_stage_canary", "dicParentCode": "0", "dicOrderNum": 1,
	}, admin, 200, nil)

	identityRequest(t, h, "POST", "/api/v1/environments/main/region-rules", map[string]any{
		"name": "审计区域规则", "priority": 50, "cidrs": []string{"10.77.0.0/16"}, "targetRegion": "cn-audit-1",
	}, admin, 201, nil)

	identityRequest(t, h, "PUT", "/api/v1/environments/main/approval-policies/command.run", map[string]any{
		"enabled": true, "ttlHours": 24,
	}, admin, 200, nil)

	endTime := time.Now().UTC().Add(2 * time.Second)

	type auditSearchResp struct {
		Items   []auditpkg.UnifiedAuditEntry `json:"items"`
		HasMore bool                         `json:"hasMore"`
		Total   int64                        `json:"total"`
	}

	// 3. Verify platform audit search filters (actor, action, outcome, resourceType, time range) & HMAC verification.
	var platAll auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/system/audit-logs?from="+url.QueryEscape(startTime.Format(time.RFC3339))+"&to="+url.QueryEscape(endTime.Format(time.RFC3339)), nil, admin, 200, &platAll)
	if len(platAll.Items) < 4 {
		t.Fatalf("expected >=4 platform audit logs, got %d (%+v)", len(platAll.Items), platAll.Items)
	}
	for _, entry := range platAll.Items {
		if entry.SignAlgorithm != "HmacSHA256" || entry.Signature == "" || !entry.Verified {
			t.Fatalf("expected valid HmacSHA256 verified platform audit entry, got %+v", entry)
		}
		if entry.Action != "environment.create" && entry.RequestID == "" {
			t.Fatalf("expected requestId on HTTP-triggered platform audit entry, got %+v", entry)
		}
	}

	var failedLogins auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/system/audit-logs?action=auth.login&outcome=failure&actor=admin", nil, admin, 200, &failedLogins)
	if len(failedLogins.Items) != 1 || failedLogins.Items[0].Outcome != "failure" {
		t.Fatalf("expected 1 failed login audit record, got %+v", failedLogins.Items)
	}

	var roleLogs auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/system/audit-logs?resourceType=role&action=system.role.create&object=audit_test_role", nil, admin, 200, &roleLogs)
	if len(roleLogs.Items) != 1 || !roleLogs.Items[0].Verified {
		t.Fatalf("expected 1 platform role creation audit record, got %+v", roleLogs.Items)
	}

	var opLogs auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/system/audit-logs?resourceType=oplog&action=config_export", nil, admin, 200, &opLogs)
	if len(opLogs.Items) != 1 {
		t.Fatalf("expected 1 platform oplog audit entry, got %+v", opLogs.Items)
	}
	if paramsStr, _ := opLogs.Items[0].Detail["params"].(string); containsAll(paramsStr, "super-secret-value") {
		t.Fatalf("sensitive password was not redacted in audit_platform_logs detail: %q", paramsStr)
	}

	// 4. Verify environment audit search filters across CMDB, software release, dictionary, region rule, approval policy.
	var envAll auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/environments/main/audit-logs?from="+url.QueryEscape(startTime.Format(time.RFC3339))+"&to="+url.QueryEscape(endTime.Format(time.RFC3339)), nil, admin, 200, &envAll)
	if len(envAll.Items) < 5 {
		t.Fatalf("expected >=5 environment audit logs, got %d (%+v)", len(envAll.Items), envAll.Items)
	}
	for _, entry := range envAll.Items {
		if entry.SignAlgorithm != "HmacSHA256" || entry.Signature == "" || !entry.Verified {
			t.Fatalf("expected valid HmacSHA256 verified env audit entry, got %+v", entry)
		}
	}

	var swLogs auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/environments/main/audit-logs?resourceType=software.release&object=order-api", nil, admin, 200, &swLogs)
	if len(swLogs.Items) != 1 || swLogs.Items[0].Action != "software.release.create" {
		t.Fatalf("expected 1 software release audit record, got %+v", swLogs.Items)
	}

	var cmdbLogs auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/environments/main/audit-logs?resourceType=cmdb&action=cmdb.host.create&object="+url.QueryEscape(hostResp.ID), nil, admin, 200, &cmdbLogs)
	if len(cmdbLogs.Items) != 1 {
		t.Fatalf("expected 1 cmdb.host.create audit record for %s, got %+v", hostResp.ID, cmdbLogs.Items)
	}

	// Future time window returns empty cleanly.
	future := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
	var emptyWin auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/environments/main/audit-logs?from="+url.QueryEscape(future), nil, admin, 200, &emptyWin)
	if len(emptyWin.Items) != 0 || emptyWin.Total != 0 {
		t.Fatalf("expected empty future window, got %+v", emptyWin)
	}

	// 5. Verify tamper detection, SHA256 unsigned classification under HMAC, & DB immutability triggers.
	tampered := envAll.Items[0]
	tampered.ResourceID = "tampered-target"
	if auditpkg.VerifyEntry("environment", tampered) || auditpkg.VerifyEntryStatus("environment", tampered) != auditpkg.VerifyStatusInvalid {
		t.Fatalf("expected VerifyEntryStatus to detect tampered resourceId as invalid, got %q", auditpkg.VerifyEntryStatus("environment", tampered))
	}
	if platAll.Items[0].VerificationStatus != auditpkg.VerifyStatusVerified {
		t.Fatalf("expected valid HMAC entry status=verified, got %+v", platAll.Items[0])
	}
	// Insert a forged SHA256 record whose plain SHA-256 digest matches its canonical fields while HMAC is configured.
	forgedAt := time.Now().UTC().Truncate(time.Microsecond)
	forgedCanon := auditpkg.CanonicalAuditPayload("platform", "", forgedAt, "user", "attacker", "forged.sha256.test", "auth", "fake-1", "success", "127.0.0.1", "req-forged", []byte("{}"))
	auditpkg.SetActiveAuditSigner(nil)
	forgedSig, forgedAlg := auditpkg.SignCanonical(forgedCanon)
	auditpkg.SetActiveAuditSigner(signer)
	if forgedAlg != "SHA256" {
		t.Fatalf("expected fallback SHA256 alg without signer, got %q", forgedAlg)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO audit_platform_logs(
 occurred_at, actor_type, actor_id, actor_name, action, resource_type, resource_id, outcome, source_ip, request_id, detail, signature, sign_algorithm
) VALUES($1,'user','attacker','attacker','forged.sha256.test','auth','fake-1','success','127.0.0.1','req-forged','{}'::jsonb,$2,'SHA256')`,
		forgedAt, forgedSig); err != nil {
		t.Fatal(err)
	}
	var forgedSearch auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/system/audit-logs?action=forged.sha256.test", nil, admin, 200, &forgedSearch)
	if len(forgedSearch.Items) != 1 || forgedSearch.Items[0].Verified || forgedSearch.Items[0].VerificationStatus != auditpkg.VerifyStatusUnsigned {
		t.Fatalf("expected SHA256 record under HMAC to report verified=false status=unsigned, got %+v", forgedSearch.Items)
	}

	if _, err := db.Exec(`DELETE FROM audit_platform_logs WHERE id=$1`, platAll.Items[0].ID); err == nil {
		t.Fatal("expected audit_platform_logs DELETE to be blocked by immutability trigger")
	}
	if _, err := db.Exec(`UPDATE audit_env_events SET action='forged' WHERE id=$1`, envAll.Items[0].ID); err == nil {
		t.Fatal("expected audit_env_events UPDATE to be blocked by immutability trigger")
	}

	// 5b. Verify security settings enforce >= 180-day audit retention (reject 90, accept 180),
	// and monthly partition retention drops expired months (>180 days) while writing signed
	// platform audit records (partition, rangeFrom, rangeTo, rowCount, digest), preserving
	// recent rows and keeping row-level UPDATE/DELETE immutability triggers enforced.
	identityRequest(t, h, "PUT", "/api/v1/system/settings/security", map[string]any{
		"auditRetentionDays": 90,
	}, admin, 422, nil)
	var secView struct {
		AuditRetentionDays int `json:"auditRetentionDays"`
	}
	identityRequest(t, h, "PUT", "/api/v1/system/settings/security", map[string]any{
		"auditRetentionDays": 180,
	}, admin, 200, &secView)
	if secView.AuditRetentionDays != 180 {
		t.Fatalf("expected auditRetentionDays=180, got %+v", secView)
	}
	if _, err := auditpkg.PurgeExpiredAuditPartitions(ctx, db, 90, time.Now().UTC()); err == nil {
		t.Fatal("expected PurgeExpiredAuditPartitions to reject retentionDays=90 (< 180)")
	}

	oldMonth := time.Now().UTC().AddDate(0, -8, 0).Truncate(time.Microsecond)
	if err := auditpkg.RecordPlatform(ctx, db, auditpkg.Event{
		OccurredAt:   oldMonth,
		ActorID:      "initial-admin",
		Action:       "audit.retention.expired_platform",
		ResourceType: "platform",
		ResourceID:   "expired-plat-1",
		Outcome:      "success",
	}); err != nil {
		t.Fatal(err)
	}
	if err := auditpkg.RecordEnv(ctx, db, auditpkg.Event{
		OccurredAt:   oldMonth,
		ProjectID:    "main",
		ActorID:      "initial-admin",
		Action:       "audit.retention.expired_env",
		ResourceType: "cmdb",
		ResourceID:   "expired-env-1",
		Outcome:      "success",
	}); err != nil {
		t.Fatal(err)
	}
	var oldPlatBefore, oldEnvBefore int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE action='audit.retention.expired_platform'`).Scan(&oldPlatBefore); err != nil || oldPlatBefore != 1 {
		t.Fatalf("expected 1 old platform audit row before purge, got %d err=%v", oldPlatBefore, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events WHERE action='audit.retention.expired_env'`).Scan(&oldEnvBefore); err != nil || oldEnvBefore != 1 {
		t.Fatalf("expected 1 old env audit row before purge, got %d err=%v", oldEnvBefore, err)
	}
	purgeRes, err := auditpkg.PurgeExpiredAuditPartitions(ctx, db, 180, time.Now().UTC())
	if err != nil {
		t.Fatalf("PurgeExpiredAuditPartitions failed: %v", err)
	}
	if len(purgeRes.DroppedPartitions) < 2 || len(purgeRes.Records) != len(purgeRes.DroppedPartitions) {
		t.Fatalf("expected >=2 expired monthly partitions dropped with audit records, got %+v", purgeRes)
	}
	// Every dropped partition must have left a signed platform audit record with matching row count & digest.
	for _, rec := range purgeRes.Records {
		if rec.Digest == "" || rec.RangeFrom.IsZero() || !rec.RangeTo.After(rec.RangeFrom) {
			t.Fatalf("incomplete purged partition record: %+v", rec)
		}
		var purgeSearch auditSearchResp
		identityRequest(t, h, "GET", "/api/v1/system/audit-logs?action=audit.partition.purge&object="+url.QueryEscape(rec.Partition), nil, admin, 200, &purgeSearch)
		if len(purgeSearch.Items) != 1 || !purgeSearch.Items[0].Verified {
			t.Fatalf("expected 1 verified audit.partition.purge record for %s, got %+v", rec.Partition, purgeSearch.Items)
		}
		gotCount, _ := purgeSearch.Items[0].Detail["rowCount"].(float64)
		gotDigest, _ := purgeSearch.Items[0].Detail["digest"].(string)
		if int64(gotCount) != rec.RowCount || gotDigest != rec.Digest {
			t.Fatalf("purge audit detail mismatch for %s: got count=%v digest=%q want count=%d digest=%q",
				rec.Partition, gotCount, gotDigest, rec.RowCount, rec.Digest)
		}
	}
	var oldPlatAfter, oldEnvAfter, recentPlatAfter, recentEnvAfter int
	_ = db.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE action='audit.retention.expired_platform'`).Scan(&oldPlatAfter)
	_ = db.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events WHERE action='audit.retention.expired_env'`).Scan(&oldEnvAfter)
	_ = db.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE id=$1`, platAll.Items[0].ID).Scan(&recentPlatAfter)
	_ = db.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events WHERE id=$1`, envAll.Items[0].ID).Scan(&recentEnvAfter)
	if oldPlatAfter != 0 || oldEnvAfter != 0 {
		t.Fatalf("expected expired audit rows removed via partition drop, got plat=%d env=%d", oldPlatAfter, oldEnvAfter)
	}
	if recentPlatAfter != 1 || recentEnvAfter != 1 {
		t.Fatalf("expected non-expired recent audit rows intact, got plat=%d env=%d", recentPlatAfter, recentEnvAfter)
	}
	// Row-level DELETE and UPDATE remain strictly blocked after partition purge.
	if _, err := db.Exec(`DELETE FROM audit_platform_logs WHERE id=$1`, platAll.Items[0].ID); err == nil {
		t.Fatal("expected single-row DELETE on partitioned audit_platform_logs to remain blocked")
	}
	if _, err := db.Exec(`UPDATE audit_env_events SET action='forged2' WHERE id=$1`, envAll.Items[0].ID); err == nil {
		t.Fatal("expected single-row UPDATE on partitioned audit_env_events to remain blocked")
	}

	// 6. Verify RBAC permissions: env_auditor can read env audit logs; env_viewer cannot.
	viewer := grantProjectionUser(t, h, admin, "main", "audit-viewer-p405", "viewer")
	viewerCookie := loginProjectionUser(t, h, viewer.Username)
	identityRequest(t, h, "GET", "/api/v1/environments/main/audit-logs", nil, viewerCookie, 403, nil)
	identityRequest(t, h, "GET", "/api/v1/system/audit-logs", nil, viewerCookie, 403, nil)

	// 7. Verify idempotent historical migration from all 5 legacy sources.
	if _, err := db.Exec(`
INSERT INTO sys_operationlog_t(username,operation,method,params,ip,created_by) VALUES('legacy-op','old_export','OldCtrl.export','{"token":"secret123"}','10.0.0.1','legacy-op');
INSERT INTO account_events(actor,subject,action) VALUES('initial-admin','initial-admin','legacy.account.check');
INSERT INTO audit_events(project_id,actor,action,target) VALUES('main','initial-admin','legacy.env.action','legacy-obj-1');
INSERT INTO legacy_cmdb_documents(kind,id,payload) VALUES('cmdb_log','legacy-cmdb-log-1','{"id":"legacy-cmdb-log-1","w3Account":"initial-admin","operationType":"POST","methodName":"saveHost","resourcePath":"` + cmdb.Prefix + `/host","status":"success","createdDate":"2026-01-02 03:04:05"}');
INSERT INTO ops_softversion_release_operarecord_t(id,appid,micro_service,version_no,release_status,implementor,change_content,status_update_time) VALUES('legacy-sw-rec-1','main','billing-svc','v1.0.9',1,'a123456','历史发布记录','2026-01-03 04:05:06+00');
`); err != nil {
		t.Fatal(err)
	}
	runMig := func() *auditpkg.AuditMigrationReport {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		rep, err := auditpkg.MigrateLegacyAuditsTx(ctx, tx, tx, "main")
		if err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
		return rep
	}
	m1 := runMig()
	if m1.PlatformOpLogsMigrated < 1 || m1.AccountEventsMigrated < 1 || m1.EnvAuditEventsMigrated < 1 ||
		m1.CMDBLogsMigrated < 1 || m1.SoftwareRecsMigrated < 1 {
		t.Fatalf("expected all 5 legacy audit sources migrated, got %+v", m1)
	}
	m2 := runMig()
	if m2.PlatformOpLogsMigrated != 0 || m2.AccountEventsMigrated != 0 || m2.EnvAuditEventsMigrated != 0 ||
		m2.CMDBLogsMigrated != 0 || m2.SoftwareRecsMigrated != 0 {
		t.Fatalf("expected second audit migration run to be idempotent, got %+v", m2)
	}

	// Migrated historical software release record & CMDB log are immediately searchable with valid signatures!
	var migSW auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/environments/main/audit-logs?object=billing-svc:v1.0.9", nil, admin, 200, &migSW)
	if len(migSW.Items) != 1 || !migSW.Items[0].Verified {
		t.Fatalf("expected migrated verified billing-svc record, got %+v", migSW.Items)
	}
	var migCMDB auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/environments/main/audit-logs?action=cmdb.saveHost", nil, admin, 200, &migCMDB)
	if len(migCMDB.Items) != 1 || !migCMDB.Items[0].Verified {
		t.Fatalf("expected migrated verified cmdb.saveHost record, got %+v", migCMDB.Items)
	}
}

// TestAuditMigrationV124ToLatestPreservesDataAndTriggers verifies Issue 13:
// upgrading a real v124 database containing multi-month platform & environment audit data
// through v125 (monthly partitioning) to the latest schema preserves all rows and IDs,
// keeps sequence nextval strictly above max(id), preserves row-level immutability triggers,
// and succeeds idempotently on subsequent migration replay.
func TestAuditMigrationV124ToLatestPreservesDataAndTriggers(t *testing.T) {
	ctx := t.Context()
	db := environmentTestDB(t)

	allMigs := schemaMigrations()
	var upTo124 []schemaMigration
	for _, m := range allMigs {
		if m.Version <= 124 {
			upTo124 = append(upTo124, m)
		}
	}
	tx124, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx124, upTo124); err != nil {
		_ = tx124.Rollback()
		t.Fatalf("apply migrations up to v124: %v", err)
	}
	if err := tx124.Commit(); err != nil {
		t.Fatal(err)
	}

	// Confirm tables are still regular (non-partitioned) at v124.
	var platKind, envKind string
	if err := db.QueryRowContext(ctx, `SELECT
 (SELECT relkind::text FROM pg_class WHERE oid = to_regclass('audit_platform_logs')),
 (SELECT relkind::text FROM pg_class WHERE oid = to_regclass('audit_env_events'))`).Scan(&platKind, &envKind); err != nil {
		t.Fatal(err)
	}
	if platKind != "r" || envKind != "r" {
		t.Fatalf("expected regular tables at v124, got platform=%q env=%q", platKind, envKind)
	}
	if err := auditpkg.RefreshPartitionState(ctx, db); err != nil {
		t.Fatal(err)
	}

	// Seed multi-month audit rows at v124 (including historical months > 12 months ago).
	now := time.Now().UTC().Truncate(time.Microsecond)
	months := []time.Time{
		now.AddDate(-1, -4, 0),
		now.AddDate(0, -3, 0),
		now,
	}
	for i, ts := range months {
		if err := auditpkg.RecordPlatform(ctx, db, auditpkg.Event{
			OccurredAt:   ts,
			ActorID:      "v124-admin",
			Action:       "v124.upgrade.platform",
			ResourceType: "platform",
			ResourceID:   fmt.Sprintf("plat-%d", i),
			Outcome:      "success",
		}); err != nil {
			t.Fatalf("insert v124 platform audit %d: %v", i, err)
		}
		if err := auditpkg.RecordEnv(ctx, db, auditpkg.Event{
			OccurredAt:   ts,
			ProjectID:    "main",
			ActorID:      "v124-admin",
			Action:       "v124.upgrade.env",
			ResourceType: "deploy",
			ResourceID:   fmt.Sprintf("env-%d", i),
			Outcome:      "success",
		}); err != nil {
			t.Fatalf("insert v124 env audit %d: %v", i, err)
		}
	}

	var maxPlatBefore, maxEnvBefore int64
	if err := db.QueryRowContext(ctx, `SELECT max(id) FROM audit_platform_logs`).Scan(&maxPlatBefore); err != nil || maxPlatBefore < 3 {
		t.Fatalf("unexpected v124 platform max(id)=%d err=%v", maxPlatBefore, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT max(id) FROM audit_env_events`).Scan(&maxEnvBefore); err != nil || maxEnvBefore < 3 {
		t.Fatalf("unexpected v124 env max(id)=%d err=%v", maxEnvBefore, err)
	}

	// Upgrade v124 -> latest via real app.New startup path.
	s, err := New(ctx, db, Options{AdminPassword: testEnvironmentPassword})
	if err != nil {
		t.Fatalf("upgrade from v124 to latest failed: %v", err)
	}
	defer closeProjectionScopes(s)

	// Verify tables are now partitioned and all v124 rows + original IDs are intact.
	if err := db.QueryRowContext(ctx, `SELECT
 (SELECT relkind::text FROM pg_class WHERE oid = to_regclass('audit_platform_logs')),
 (SELECT relkind::text FROM pg_class WHERE oid = to_regclass('audit_env_events'))`).Scan(&platKind, &envKind); err != nil {
		t.Fatal(err)
	}
	if platKind != "p" || envKind != "p" {
		t.Fatalf("expected partitioned tables after upgrade, got platform=%q env=%q", platKind, envKind)
	}
	var platCount, envCount int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE action='v124.upgrade.platform'`).Scan(&platCount); err != nil || platCount != 3 {
		t.Fatalf("expected 3 preserved v124 platform audit rows, got %d err=%v", platCount, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events WHERE action='v124.upgrade.env'`).Scan(&envCount); err != nil || envCount != 3 {
		t.Fatalf("expected 3 preserved v124 env audit rows, got %d err=%v", envCount, err)
	}

	// Verify sequence values advance strictly beyond max(id) on new inserts.
	if err := auditpkg.RecordPlatform(ctx, db, auditpkg.Event{
		ActorID:      "v125-admin",
		Action:       "v125.post_upgrade.platform",
		ResourceType: "platform",
		ResourceID:   "post-plat",
		Outcome:      "success",
	}); err != nil {
		t.Fatalf("post-upgrade platform insert failed: %v", err)
	}
	if err := auditpkg.RecordEnv(ctx, db, auditpkg.Event{
		ProjectID:    "main",
		ActorID:      "v125-admin",
		Action:       "v125.post_upgrade.env",
		ResourceType: "deploy",
		ResourceID:   "post-env",
		Outcome:      "success",
	}); err != nil {
		t.Fatalf("post-upgrade env insert failed: %v", err)
	}
	var newPlatID, newEnvID int64
	if err := db.QueryRowContext(ctx, `SELECT id FROM audit_platform_logs WHERE action='v125.post_upgrade.platform'`).Scan(&newPlatID); err != nil || newPlatID <= maxPlatBefore {
		t.Fatalf("expected post-upgrade platform id > %d, got %d err=%v", maxPlatBefore, newPlatID, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT id FROM audit_env_events WHERE action='v125.post_upgrade.env'`).Scan(&newEnvID); err != nil || newEnvID <= maxEnvBefore {
		t.Fatalf("expected post-upgrade env id > %d, got %d err=%v", maxEnvBefore, newEnvID, err)
	}

	// Verify immutability triggers remain enforced on migrated and newly inserted rows.
	if _, err := db.ExecContext(ctx, `UPDATE audit_platform_logs SET action='tampered' WHERE id=$1`, maxPlatBefore); err == nil {
		t.Fatal("expected UPDATE on migrated audit_platform_logs row to be blocked by trigger")
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM audit_platform_logs WHERE id=$1`, newPlatID); err == nil {
		t.Fatal("expected DELETE on post-upgrade audit_platform_logs row to be blocked by trigger")
	}
	if _, err := db.ExecContext(ctx, `UPDATE audit_env_events SET action='tampered' WHERE id=$1`, maxEnvBefore); err == nil {
		t.Fatal("expected UPDATE on migrated audit_env_events row to be blocked by trigger")
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM audit_env_events WHERE id=$1`, newEnvID); err == nil {
		t.Fatal("expected DELETE on post-upgrade audit_env_events row to be blocked by trigger")
	}

	// Verify re-running migrations on the upgraded database is an idempotent no-op.
	txReplay, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := applySchema(ctx, txReplay); err != nil {
		_ = txReplay.Rollback()
		t.Fatalf("idempotent schema replay failed: %v", err)
	}
	if err := txReplay.Commit(); err != nil {
		t.Fatal(err)
	}
}
