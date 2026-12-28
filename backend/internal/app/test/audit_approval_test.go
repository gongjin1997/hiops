package app_test

import (
	"context"

	auditpkg "hiops/internal/audit"

	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"hiops/internal/cmdb/host"
	"hiops/internal/delivery/wire"
)

func TestApprovalCenterAllFourTypesSoDPoliciesAndNotifications(t *testing.T) {
	db := openTestDB(t)
	s, err := New(context.Background(), db, Options{
		AdminPassword: "ApprAdmin-Pass!2026",
		Delivery:      wire.Options{CredentialKey: strings.Repeat("3c", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := s.Handler(nil)

	admin1 := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
		"username": "admin", "password": "ApprAdmin-Pass!2026",
	}, nil, 200, nil))

	provision := func(user, level string) (string, *http.Cookie) {
		var created struct {
			Account           struct{ ID string }
			TemporaryPassword string
		}
		identityRequest(t, h, "POST", "/api/v1/accounts", map[string]any{
			"username": user, "name": user,
		}, admin1, 201, &created)
		setFirstPassword(t, h, user, created.TemporaryPassword, "ApprUser!2026")
		// Z7: retired environment bindings route returns 404; membership is granted via 3-level PUT /members/{user}.
		identityRequest(t, h, "POST", "/api/v1/environments/main/bindings", map[string]any{
			"subjectType": "user", "subjectId": created.Account.ID, "role": "env_operator", "scopeType": "environment",
		}, admin1, 404, nil)
		identityRequest(t, h, "PUT", "/api/v1/system/environments/main/members/"+created.Account.ID, map[string]any{
			"level": level,
		}, admin1, 200, nil)
		c := identityCookie(identityRequest(t, h, "POST", "/api/v1/login", map[string]string{
			"username": user, "password": "ApprUser!2026",
		}, nil, 200, nil))
		return created.Account.ID, c
	}

	_, opCookie := provision("appr-op", "operate")
	_, admin2 := provision("appr-admin2", "manage")

	// Z7: all approval center, approval policy, approval channel, and operation-risk HTTP endpoints are retired (404).
	retiredRoutes := []struct {
		method string
		path   string
		body   any
	}{
		{"GET", "/api/v1/environments/main/approvals", nil},
		{"GET", "/api/v1/environments/main/approvals?tab=done", nil},
		{"GET", "/api/v1/environments/main/approvals/summary", nil},
		{"POST", "/api/v1/environments/main/approvals/operation-risk", map[string]any{"operation": "command.run", "resource": "host-prod-01", "reason": "test"}},
		{"GET", "/api/v1/environments/main/approvals/operation_risk/ord-1", nil},
		{"POST", "/api/v1/environments/main/approvals/operation_risk/ord-1/decision", map[string]any{"action": "approve", "reason": "ok"}},
		{"POST", "/api/v1/environments/main/approvals/change/chg-appr-1/decision", map[string]any{"action": "approve", "reason": "ok", "revision": 1}},
		{"POST", "/api/v1/environments/main/approvals/checkpoint/run-1:gate1/decision", map[string]any{"action": "approve", "reason": "ok"}},
		{"POST", "/api/v1/environments/main/approvals/resource_request/req-1/decision", map[string]any{"action": "approve", "reason": "ok"}},
		{"GET", "/api/v1/environments/main/approvals/notifications?unread=true", nil},
		{"POST", "/api/v1/environments/main/approvals/notifications/notif-1/read", nil},
		{"GET", "/api/v1/environments/main/approval-policies", nil},
		{"PUT", "/api/v1/environments/main/approval-policies/command.run", map[string]any{"enabled": true, "ttlHours": 12}},
		{"GET", "/api/v1/environments/main/approval-channels", nil},
		{"PUT", "/api/v1/environments/main/approval-channels", map[string]any{"items": []map[string]any{{"kind": "in_app", "name": "站内待办", "enabled": true}}}},
		{"GET", "/api/v1/environments/main/approval-channels/deliveries?status=delivered", nil},
		{"GET", "/api/v1/environments/main/operation-risk/policies", nil},
		{"PUT", "/api/v1/environments/main/operation-risk/policy/ops.basic.sendfile", map[string]any{"enabled": true}},
		{"GET", "/api/v1/environments/main/operation-risk/orders", nil},
		{"POST", "/api/v1/environments/main/operation-risk/orders", map[string]any{"operation": "ops.basic.sendfile", "resource": "host-1"}},
		{"GET", "/api/v1/projects/main/approvals", nil},
		{"GET", "/api/v1/projects/main/approval-policies", nil},
		{"GET", "/api/v1/projects/main/approval-channels", nil},
		{"PUT", "/api/v1/projects/main/operation-risk/policy/ops.basic.sendfile", map[string]any{"enabled": true}},
	}
	for _, actorCookie := range []*http.Cookie{admin1, admin2, opCookie} {
		for _, tc := range retiredRoutes {
			identityRequest(t, h, tc.method, tc.path, tc.body, actorCookie, 404, nil)
		}
	}
}

func TestAuditSigningAndSearchAcrossDomains(t *testing.T) {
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
	defer s.Close()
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

	// 1. Platform writes: failed login, successful login, platform settings update, PAT creation.
	identityRequest(t, h, "POST", "/api/v1/login", map[string]any{
		"username": "admin", "password": "Wrong-Password-999!",
	}, nil, 401, nil)
	admin := loginProjectionUser(t, h, "admin")

	identityRequest(t, h, "PUT", "/api/v1/system/settings/runtime", map[string]any{"externalUrl": "https://ops.example.com"}, admin, 200, nil)

	var createdPAT map[string]any
	identityRequest(t, h, "POST", "/api/v1/me/tokens", map[string]any{
		"name": "p405-audit-pat", "expiresInDays": 30,
	}, admin, 201, &createdPAT)

	// 2. Environment writes: hosts, dictionary, region rules.
	var hostResp host.HostAssetView
	identityRequest(t, h, "POST", "/api/v1/environments/main/hosts", map[string]any{
		"hostName": "audit-web-01", "address": "10.77.1.10",
	}, admin, 201, &hostResp)

	identityRequest(t, h, "POST", "/api/v1/environments/main/dictionaries", map[string]any{
		"namespace": "delivery", "code": "audit_env_dict_key", "name": "审计字典项", "value": "v1",
	}, admin, 201, nil)

	var enterprise struct{ ID string }
	identityRequest(t, h, "POST", "/api/v1/environments/main/master-data", map[string]string{"name": "审计集团"}, admin, 201, &enterprise)
	identityRequest(t, h, "POST", "/api/v1/environments/main/master-data", map[string]string{"parentId": enterprise.ID, "name": "审计区域", "code": "cn-audit-1"}, admin, 201, nil)
	identityRequest(t, h, "POST", "/api/v1/environments/main/region-rules", map[string]any{
		"name": "审计区域规则", "priority": 50, "cidrs": []string{"10.77.0.0/16"}, "targetRegion": "cn-audit-1",
	}, admin, 201, nil)

	// Z7: approval-policies endpoint is retired (404).
	identityRequest(t, h, "PUT", "/api/v1/environments/main/approval-policies/command.run", map[string]any{
		"enabled": true, "ttlHours": 24,
	}, admin, 404, nil)

	endTime := time.Now().UTC().Add(2 * time.Second)

	type auditSearchResp struct {
		Items   []auditpkg.UnifiedAuditEntry `json:"items"`
		HasMore bool                         `json:"hasMore"`
		Total   int64                        `json:"total"`
	}

	// 3. Verify platform audit search filters (actor, action, outcome, resourceType, time range) & HMAC verification.
	var platAll auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/system/audit-logs?from="+url.QueryEscape(startTime.Format(time.RFC3339))+"&to="+url.QueryEscape(endTime.Format(time.RFC3339)), nil, admin, 200, &platAll)
	if len(platAll.Items) < 3 {
		t.Fatalf("expected >=3 platform audit logs, got %d (%+v)", len(platAll.Items), platAll.Items)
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

	var runtimeSettingsLogs auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/system/audit-logs?resourceType=system_settings&action=system.settings.runtime.update&object=runtime", nil, admin, 200, &runtimeSettingsLogs)
	if len(runtimeSettingsLogs.Items) != 1 || !runtimeSettingsLogs.Items[0].Verified {
		t.Fatalf("expected 1 platform runtime settings update audit record, got %+v", runtimeSettingsLogs.Items)
	}

	// 4. Verify environment audit search filters.
	var envAll auditSearchResp
	identityRequest(t, h, "GET", "/api/v1/environments/main/audit-logs?from="+url.QueryEscape(startTime.Format(time.RFC3339))+"&to="+url.QueryEscape(endTime.Format(time.RFC3339)), nil, admin, 200, &envAll)
	if len(envAll.Items) < 3 {
		t.Fatalf("expected >=3 environment audit logs, got %d (%+v)", len(envAll.Items), envAll.Items)
	}
	for _, entry := range envAll.Items {
		if entry.SignAlgorithm != "HmacSHA256" || entry.Signature == "" || !entry.Verified {
			t.Fatalf("expected valid HmacSHA256 verified env audit entry, got %+v", entry)
		}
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
	if auditpkg.VerifyEntryStatus("environment", tampered) != auditpkg.VerifyStatusInvalid {
		t.Fatalf("expected VerifyEntryStatus to detect tampered resourceId as invalid, got %q", auditpkg.VerifyEntryStatus("environment", tampered))
	}
	if platAll.Items[0].VerificationStatus != auditpkg.VerifyStatusVerified {
		t.Fatalf("expected valid HMAC entry status=verified, got %+v", platAll.Items[0])
	}
	// Insert a forged SHA256 record whose plain SHA-256 digest matches its canonical fields while HMAC is configured.
	forgedAt := time.Now().UTC().Truncate(time.Microsecond)
	forgedCanon := auditpkg.CanonicalAuditPayload("platform", "", forgedAt, "user", "attacker", "forged.sha256.test", "auth", "fake-1", "success", "127.0.0.1", "req-forged", []byte("{}"))
	auditpkg.SetActiveAuditSigner(nil)
	forgedSig, forgedAlg, _ := auditpkg.SignCanonicalWithKeyID(forgedCanon)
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
}
