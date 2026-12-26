package app_test

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/app"
	"hiops/internal/audit"
	"hiops/internal/notification"
	"hiops/internal/ops"

	"hiops/internal/cmdb/collect"

	"hiops/internal/delivery/wire"

	"hiops/internal/observe"
	"hiops/internal/retention"
	"hiops/internal/scheduler"
	"hiops/internal/store"
)

func TestPeriodicServiceCheckExecutionMetricsAndIncidentAlertPostgres(t *testing.T) {
	ctx := t.Context()
	db := openTestDB(t)
	s, err := New(ctx, db, app.Options{
		AdminPassword: "Sched-Periodic!2026",
		Delivery:      wire.Options{CredentialKey: strings.Repeat("51", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var healthy atomic.Bool
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if healthy.Load() {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("periodic-ok"))
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte("degraded"))
	}))
	defer srv.Close()

	h := s.Handler(nil)
	admin := identityCookie(identityRequest(t, h, http.MethodPost, "/api/v1/login", map[string]string{
		"username": "admin", "password": "Sched-Periodic!2026",
	}, nil, http.StatusOK, nil))
	// Allow local test server in outbound policy for this test.
	identityRequest(t, h, http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{"127.0.0.1"},
	}, admin, http.StatusOK, nil)

	var created observe.CheckDefinition
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/checks", map[string]any{
		"scopeType":            observe.ScopePeriodic,
		"name":                 "订单接口周期健康检查",
		"checkType":            observe.CheckTypeHTTP,
		"executor":             observe.ExecutorPlatform,
		"periodSeconds":        1,
		"attempts":             2,
		"intervalSeconds":      0,
		"timeoutSeconds":       5,
		"passThresholdPercent": 100,
		"alertAfterFailures":   2,
		"config": map[string]any{
			"method":             "GET",
			"url":                srv.URL + "/healthz",
			"expectStatusMin":    200,
			"expectStatusMax":    299,
			"expectBodyContains": "periodic-ok",
		},
	}, admin, http.StatusCreated, &created)
	if created.ID == "" {
		t.Fatalf("expected created periodic check ID, got %+v", created)
	}

	// Run #1 (failing): consecutive_failures becomes 1, below alert threshold (2).
	n, err := s.SchedulerRunner().DrainKindForTest(ctx, observe.KindPeriodicCheck, 100)
	if err != nil || n != 1 {
		t.Fatalf("periodic run #1: n=%d err=%v", n, err)
	}
	var consec int
	var lastVerdict string
	if err := db.QueryRowContext(ctx, `SELECT consecutive_failures, last_verdict FROM observe_checks WHERE id=$1`, created.ID).Scan(&consec, &lastVerdict); err != nil {
		t.Fatal(err)
	}
	if consec != 1 || lastVerdict != observe.VerdictFailed || hits.Load() != 2 {
		t.Fatalf("after run #1: consec=%d verdict=%q hits=%d; want 1, failed, 2 attempts", consec, lastVerdict, hits.Load())
	}

	// Simulate next period elapsed and run #2 (failing): consecutive_failures reaches 2 -> opens incident.
	if _, err := db.ExecContext(ctx, `UPDATE observe_checks SET last_run_at = clock_timestamp() - interval '5 seconds' WHERE id=$1`, created.ID); err != nil {
		t.Fatal(err)
	}
	n, err = s.SchedulerRunner().DrainKindForTest(ctx, observe.KindPeriodicCheck, 100)
	if err != nil || n != 1 {
		t.Fatalf("periodic run #2: n=%d err=%v", n, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT consecutive_failures FROM observe_checks WHERE id=$1`, created.ID).Scan(&consec); err != nil || consec != 2 {
		t.Fatalf("after run #2: consec=%d err=%v, want 2", consec, err)
	}

	// Incident must be open and MUST stay open across SyncIncidents sweep.
	if err := s.ObserveService().SyncIncidents(ctx, "main"); err != nil {
		t.Fatal(err)
	}
	var incState string
	if err := db.QueryRowContext(ctx, `SELECT state FROM observe_incidents WHERE project_id='main' AND kind='service_check' AND source_id=$1`, created.ID).Scan(&incState); err != nil || incState != "open" {
		t.Fatalf("expected open service_check incident after 2 consecutive failures, got state=%q err=%v", incState, err)
	}

	// Metrics endpoint must report 2 failed runs.
	var metrics observe.CheckMetricsReport
	identityRequest(t, h, http.MethodGet, "/api/v1/environments/main/check-metrics?hours=24&checkId="+created.ID, nil, admin, http.StatusOK, &metrics)
	if len(metrics.Checks) != 1 || metrics.Checks[0].Runs != 2 || metrics.Checks[0].Failed != 2 || metrics.Checks[0].Passed != 0 {
		t.Fatalf("unexpected check metrics after 2 failures: %+v", metrics)
	}

	// Recover target -> run #3 passes -> resets consecutive_failures to 0 and resolves incident.
	healthy.Store(true)
	if _, err := db.ExecContext(ctx, `UPDATE observe_checks SET last_run_at = clock_timestamp() - interval '5 seconds' WHERE id=$1`, created.ID); err != nil {
		t.Fatal(err)
	}
	n, err = s.SchedulerRunner().DrainKindForTest(ctx, observe.KindPeriodicCheck, 100)
	if err != nil || n != 1 {
		t.Fatalf("periodic run #3: n=%d err=%v", n, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT consecutive_failures, last_verdict FROM observe_checks WHERE id=$1`, created.ID).Scan(&consec, &lastVerdict); err != nil || consec != 0 || lastVerdict != observe.VerdictPassed {
		t.Fatalf("after recovery: consec=%d verdict=%q err=%v", consec, lastVerdict, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT state FROM observe_incidents WHERE project_id='main' AND kind='service_check' AND source_id=$1`, created.ID).Scan(&incState); err != nil || incState != "resolved" {
		t.Fatalf("expected service_check incident resolved after recovery, got state=%q err=%v", incState, err)
	}
	identityRequest(t, h, http.MethodGet, "/api/v1/environments/main/check-metrics?hours=24&checkId="+created.ID, nil, admin, http.StatusOK, &metrics)
	if len(metrics.Checks) != 1 || metrics.Checks[0].Runs != 3 || metrics.Checks[0].Passed != 1 || metrics.Checks[0].Failed != 2 {
		t.Fatalf("unexpected check metrics after recovery: %+v", metrics)
	}
}

func TestCrashReconcileMaintenancePartitionsAndStatusAPIPostgres(t *testing.T) {
	ctx := t.Context()
	db := openTestDB(t)
	credKey := strings.Repeat("53", 32)
	s, err := New(ctx, db, app.Options{
		AdminPassword: "Sched-Ops!2026",
		Delivery:      wire.Options{CredentialKey: credKey},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	h := s.Handler(nil)
	admin := identityCookie(identityRequest(t, h, http.MethodPost, "/api/v1/login", map[string]string{
		"username": "admin", "password": "Sched-Ops!2026",
	}, nil, http.StatusOK, nil))

	// A worker died after its external call: the takeover gets the external reference, does not
	// repeat the call, and parks the task for a person. The status page shows it.
	kind := scheduler.Kind{Name: notification.KindWebhook, PollInterval: time.Second, Lease: 250 * time.Millisecond, PerEnv: 2}
	if _, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{Kind: kind.Name, Env: "main", DedupeKey: "crash"}); err != nil {
		t.Fatal(err)
	}
	crashed, err := scheduler.Claim(ctx, db, kind, "crashed-worker")
	if err != nil || crashed == nil {
		t.Fatalf("claim: %+v %v", crashed, err)
	}
	const extRef = "external:call-1"
	if err := crashed.StartExternal(ctx, db, extRef); err != nil {
		t.Fatal(err)
	}
	time.Sleep(350 * time.Millisecond)
	next, err := scheduler.Claim(ctx, db, kind, "next-worker")
	if err != nil || next == nil || next.ExternalRef != extRef {
		t.Fatalf("takeover lost the external reference: %+v %v", next, err)
	}
	if err := next.Reconcile(ctx, db, "上一次调用的结果未知"); err != nil {
		t.Fatal(err)
	}
	var statusResp scheduler.StatusReport
	identityRequest(t, h, http.MethodGet, "/api/v1/system/scheduler/status", nil, admin, http.StatusOK, &statusResp)
	kinds := map[string]scheduler.KindStatus{}
	for _, k := range statusResp.Kinds {
		kinds[k.Name] = k
	}
	if k := kinds[notification.KindWebhook]; k.ReconcileCount != 1 || len(k.RecentFailures) != 1 || k.RecentFailures[0].ExternalRef != extRef {
		t.Fatalf("parked task is not on the status page: %+v", k)
	}
	for _, name := range []string{observe.KindPeriodicCheck, ops.KindExpireJobs, "system.maintenance"} {
		if _, ok := kinds[name]; !ok {
			t.Errorf("the status page does not list %s", name)
		}
	}

	// Verify maintenance worker pre-creates upcoming monthly audit partitions (current + next 2+ months).
	if worked, err := s.SchedulerRunner().ProcessKindOnceForTest(ctx, "system.maintenance"); err != nil || !worked {
		t.Fatalf("ProcessMaintenanceOnce: worked=%v err=%v", worked, err)
	}
	nowUTC := time.Now().UTC()
	for offset := 0; offset <= 2; offset++ {
		month := time.Date(nowUTC.Year(), nowUTC.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, offset, 0)
		suffix := fmt.Sprintf("_y%04dm%02d", month.Year(), int(month.Month()))
		for _, parent := range []string{"audit_platform_logs", "audit_env_events"} {
			part := parent + suffix
			var exists bool
			if err := db.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, part).Scan(&exists); err != nil || !exists {
				t.Fatalf("expected pre-created audit partition %s, exists=%v err=%v", part, exists, err)
			}
		}
	}
}

func TestMigrationV129FreshReplayAndUpgradePostgres(t *testing.T) {
	ctx := t.Context()
	all := app.SchemaMigrations()

	// 1. Fresh install & idempotent replay on v129.
	freshDB := openTestDB(t)
	tx, err := freshDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx, all); err != nil {
		tx.Rollback()
		t.Fatalf("fresh apply v129 failed: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	tx2, err := freshDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx2, all); err != nil {
		tx2.Rollback()
		t.Fatalf("replay v129 failed: %v", err)
	}
	if err := tx2.Commit(); err != nil {
		t.Fatal(err)
	}

	// 2. Step upgrade from v128 with existing webhook delivery & check rows -> v129.
	upDB := openTestDB(t)
	var upTo128 []store.Migration
	for _, m := range all {
		if m.Version <= 128 {
			upTo128 = append(upTo128, m)
		}
	}
	uTx, err := upDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, uTx, upTo128); err != nil {
		uTx.Rollback()
		t.Fatalf("apply up to v128 failed: %v", err)
	}
	if _, err := uTx.ExecContext(ctx, `INSERT INTO projects(id, name) VALUES('up-env', '升级环境')`); err != nil {
		uTx.Rollback()
		t.Fatal(err)
	}
	if _, err := uTx.ExecContext(ctx, `INSERT INTO approval_webhook_deliveries
 (id, project_id, channel_id, approval_type, approval_id, event, target_url, payload, status)
VALUES ('awhd-pre-129', 'up-env', 'ch-1', 'operation_risk', 'ord-1', 'approval.submitted', 'https://example.com/hook', '{}'::jsonb, 'pending')`); err != nil {
		uTx.Rollback()
		t.Fatal(err)
	}
	if err := uTx.Commit(); err != nil {
		t.Fatal(err)
	}

	uTx2, err := upDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, uTx2, all); err != nil {
		uTx2.Rollback()
		t.Fatalf("upgrade v128->v129 failed: %v", err)
	}
	if err := uTx2.Commit(); err != nil {
		t.Fatal(err)
	}

	// Verify existing row preserved and can transition to 'reconcile', and new tables exist.
	if _, err := upDB.ExecContext(ctx, `UPDATE approval_webhook_deliveries SET status='reconcile' WHERE id='awhd-pre-129'`); err != nil {
		t.Fatalf("v129 reconcile status update failed: %v", err)
	}
	for _, tbl := range []string{"scheduler_tasks", "observe_check_minute_stats"} {
		var exists bool
		if err := upDB.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, tbl).Scan(&exists); err != nil || !exists {
			t.Fatalf("table %s missing after upgrade to v129: exists=%v err=%v", tbl, exists, err)
		}
	}
}

func TestRetentionSettingsAndPurgeAllCategoriesPostgres(t *testing.T) {
	ctx := t.Context()
	signer, err := audit.ParseAuditSigner("p417-retention-audit-hmac-key-0123456789", false, "")
	if err != nil {
		t.Fatal(err)
	}
	audit.SetActiveAuditSigner(signer)
	t.Cleanup(func() { audit.SetActiveAuditSigner(nil) })

	db := openTestDB(t)
	s, err := New(ctx, db, app.Options{
		AdminPassword: "Retain-Admin!2026",
		Delivery:      wire.Options{CredentialKey: strings.Repeat("62", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Authenticate as admin.
	h := s.Handler(nil)
	cookies := identityCookie(identityRequest(t, h, http.MethodPost, "/api/v1/login", map[string]string{
		"username": "admin", "password": "Retain-Admin!2026",
	}, nil, http.StatusOK, nil))

	// 1. Verify default retention settings on both dedicated endpoint and /system/settings.
	var defPolicy retention.Policy
	identityRequest(t, h, http.MethodGet, "/api/v1/system/settings/retention", nil, cookies, http.StatusOK, &defPolicy)
	if defPolicy.AuditRetentionDays != 180 || defPolicy.ExecutionLogDays != 90 || defPolicy.GatewayCallDays != 30 ||
		defPolicy.CheckRunDays != 30 || defPolicy.WebhookDeliveryDays != 30 || defPolicy.InventorySnapshotDays != 30 ||
		defPolicy.ManualUploadTimeoutHours != 24 || defPolicy.NotificationDays != 90 {
		t.Fatalf("unexpected default retention policy: %+v", defPolicy)
	}
	var allSettings map[string]any
	identityRequest(t, h, http.MethodGet, "/api/v1/system/settings", nil, cookies, http.StatusOK, &allSettings)
	if _, ok := allSettings["retention"]; !ok {
		t.Fatalf("GET /system/settings missing retention block: %+v", allSettings)
	}

	// 2. Saving auditRetentionDays < 180 must be rejected with HTTP 422.
	identityRequest(t, h, http.MethodPut, "/api/v1/system/settings/retention", map[string]any{
		"auditRetentionDays": 179,
	}, cookies, http.StatusUnprocessableEntity, nil)

	// 3. Persist custom valid retention policy and confirm platform audit recorded.
	var saved retention.Policy
	identityRequest(t, h, http.MethodPut, "/api/v1/system/settings/retention", map[string]any{
		"auditRetentionDays":       180,
		"executionLogDays":         14,
		"gatewayCallDays":          10,
		"checkRunDays":             7,
		"webhookDeliveryDays":      5,
		"inventorySnapshotDays":    15,
		"manualUploadTimeoutHours": 12,
		"notificationDays":         20,
	}, cookies, http.StatusOK, &saved)
	if saved.ExecutionLogDays != 14 || saved.GatewayCallDays != 10 || saved.CheckRunDays != 7 ||
		saved.WebhookDeliveryDays != 5 || saved.InventorySnapshotDays != 15 || saved.ManualUploadTimeoutHours != 12 || saved.NotificationDays != 20 {
		t.Fatalf("saved policy mismatch: %+v", saved)
	}

	now := time.Now().UTC()
	// 4. Seed all 8 growing data categories with expired + fresh rows.
	// 4a. Unified audit monthly partitions > 180 days ago.
	oldMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC).AddDate(0, -8, 0)
	if err := audit.EnsureAuditMonthPartition(ctx, db, "audit_platform_logs", oldMonth); err != nil {
		t.Fatalf("ensure old platform audit partition: %v", err)
	}
	if err := audit.EnsureAuditMonthPartition(ctx, db, "audit_env_events", oldMonth); err != nil {
		t.Fatalf("ensure old env audit partition: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO audit_platform_logs (occurred_at, actor_type, actor_id, actor_name, action, resource_type, resource_id, outcome)
VALUES ($1, 'system', 'sys', 'sys', 'retention.test.old', 'test', 'old-1', 'success')`, oldMonth.Add(24*time.Hour)); err != nil {
		t.Fatalf("seed old platform audit row: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO audit_env_events (project_id, occurred_at, actor_type, actor_id, actor_name, action, resource_type, resource_id, outcome)
VALUES ('main', $1, 'system', 'sys', 'sys', 'retention.test.env.old', 'test', 'old-1', 'success')`, oldMonth.Add(24*time.Hour)); err != nil {
		t.Fatalf("seed old env audit row: %v", err)
	}

	// 4b. Execution logs (ops_job_logs + ops_task_logs): 5 expired (multi-batch w/ batchSize=2) + 1 fresh.
	envDB := mainEnvDB(t, s)
	if _, err := envDB.ExecContext(ctx, `INSERT INTO ops_jobs (job_oid, job_name, appid, status, timeout, apply_type) VALUES ('job-ret-1', 'ret-job', 'main', 'SUCCESS', 60, 0)`); err != nil {
		t.Fatalf("seed ops_jobs: %v", err)
	}
	if _, err := envDB.ExecContext(ctx, `INSERT INTO ops_tasks (id, job_oid, status, task_type, created_date) VALUES ('task-ret-1', 'job-ret-1', 'SUCCESS', 'SCRIPT', now())`); err != nil {
		t.Fatalf("seed ops_tasks: %v", err)
	}
	for i := 1; i <= 5; i++ {
		if _, err := envDB.ExecContext(ctx, `INSERT INTO ops_job_logs (id, job_oid, running_log, created_date, created_by)
VALUES ($1, 'job-ret-1', 'old log', now() - interval '30 days', 'tester')`, fmt.Sprintf("jlog-old-%d", i)); err != nil {
			t.Fatalf("seed old ops_job_logs: %v", err)
		}
		if _, err := envDB.ExecContext(ctx, `INSERT INTO ops_task_logs (task_oid, executed_result, status, server_name, created_date)
VALUES ('task-ret-1', 'old task log', 'SUCCESS', 'node-1', now() - interval '30 days')`); err != nil {
			t.Fatalf("seed old ops_task_logs: %v", err)
		}
	}
	if _, err := envDB.ExecContext(ctx, `INSERT INTO ops_job_logs (id, job_oid, running_log, created_date, created_by)
VALUES ('jlog-fresh', 'job-ret-1', 'fresh log', now() - interval '2 days', 'tester')`); err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.ExecContext(ctx, `INSERT INTO ops_task_logs (task_oid, executed_result, status, server_name, created_date)
VALUES ('task-ret-1', 'fresh task log', 'SUCCESS', 'node-1', now() - interval '2 days')`); err != nil {
		t.Fatal(err)
	}

	// 4c. Gateway calls: 3 expired + 1 fresh.
	for i := 1; i <= 3; i++ {
		if _, err := envDB.ExecContext(ctx, `INSERT INTO gateway_calls (id, project_id, rule_id, rule_name, caller_id, method, request_path, created_at)
VALUES ($1, 'main', 'r1', 'rule-1', 'u1', 'GET', '/v1/test', now() - interval '20 days')`, fmt.Sprintf("gw-old-%d", i)); err != nil {
			t.Fatalf("seed old gateway_calls: %v", err)
		}
	}
	if _, err := envDB.ExecContext(ctx, `INSERT INTO gateway_calls (id, project_id, rule_id, rule_name, caller_id, method, request_path, created_at)
VALUES ('gw-fresh', 'main', 'r1', 'rule-1', 'u1', 'GET', '/v1/test', now() - interval '2 days')`); err != nil {
		t.Fatal(err)
	}

	// 4d. Service check runs (cascades to observe_check_results) + observe_check_minute_stats.
	if _, err := db.ExecContext(ctx, `INSERT INTO observe_check_runs (id, project_id, trigger_type, status, total_items, passed_items, pass_rate, started_at, finished_at)
VALUES ('chk-old-1', 'main', 'periodic', 'passed', 2, 2, 100, now() - interval '20 days', now() - interval '20 days'),
       ('chk-fresh-1', 'main', 'periodic', 'passed', 1, 1, 100, now() - interval '1 day', now() - interval '1 day')`); err != nil {
		t.Fatalf("seed observe_check_runs: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO observe_check_results (run_id, check_name, check_type, verdict, checked_at)
VALUES ('chk-old-1', 'http-1', 'http', 'passed', now() - interval '20 days'),
       ('chk-old-1', 'http-2', 'http', 'passed', now() - interval '20 days'),
       ('chk-fresh-1', 'http-1', 'http', 'passed', now() - interval '1 day')`); err != nil {
		t.Fatalf("seed observe_check_results: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO observe_check_minute_stats (project_id, check_id, minute, runs, passed, failed, total_duration_ms)
VALUES ('main', 'c-ret', date_trunc('minute', now() - interval '20 days'), 1, 1, 0, 10),
       ('main', 'c-ret', date_trunc('minute', now() - interval '1 day'), 1, 1, 0, 12)`); err != nil {
		t.Fatalf("seed observe_check_minute_stats: %v", err)
	}

	// 4e. Retired approval rows must survive, only current notification history is eligible.
	if _, err := db.ExecContext(ctx, `INSERT INTO approval_webhook_deliveries (id, project_id, approval_type, approval_id, event, target_url, status, created_at, updated_at)
VALUES ('wh-old-del', 'main', 'change', 'ch-1', 'created', 'https://example.invalid/hook', 'delivered', now() - interval '10 days', now() - interval '10 days'),
       ('wh-old-fail', 'main', 'change', 'ch-2', 'created', 'https://example.invalid/hook', 'failed', now() - interval '10 days', now() - interval '10 days'),
       ('wh-old-pend', 'main', 'change', 'ch-3', 'created', 'https://example.invalid/hook', 'pending', now() - interval '10 days', now() - interval '10 days'),
       ('wh-fresh-del', 'main', 'change', 'ch-4', 'created', 'https://example.invalid/hook', 'delivered', now() - interval '1 day', now() - interval '1 day')`); err != nil {
		t.Fatalf("seed approval_webhook_deliveries: %v", err)
	}

	if _, err := db.ExecContext(ctx, `INSERT INTO notification_channels(id,name,name_key,kind,enabled,purposes)
 VALUES('retention','保留策略','保留策略','webhook',false,'{}');
 INSERT INTO notification_deliveries(id,project_id,purpose,source_id,event,event_version,channel_id,channel_revision,status,finished_at)
 VALUES ('past-ok','main','alert','rule','triggered','1','retention',1,'succeeded',now()-interval '10 days'),
 ('past-error','main','alert','rule','triggered','2','retention',1,'failed',now()-interval '10 days'),
 ('queued','main','alert','rule','triggered','3','retention',1,'pending',NULL),
 ('fresh','main','alert','rule','triggered','4','retention',1,'succeeded',now()-interval '1 day'),
 ('latest','','test','retention','test','5','retention',1,'succeeded',now()-interval '10 days')`); err != nil {
		t.Fatal(err)
	}

	// 4f. Asset collection snapshots: verify content-digest dedup + latest-per-node retention + host lookup index.
	snap1 := agentproto.InventorySnapshot{Hostname: "host-a", OS: "linux", Arch: "amd64", CPUCount: 4, MemoryBytes: 8 << 30}
	snap2 := agentproto.InventorySnapshot{Hostname: "host-a", OS: "linux", Arch: "amd64", CPUCount: 8, MemoryBytes: 16 << 30}
	snapB := agentproto.InventorySnapshot{Hostname: "host-b", OS: "linux", Arch: "amd64", CPUCount: 2, MemoryBytes: 4 << 30}
	recordSnap := func(nodeID, host, addr string, snap agentproto.InventorySnapshot) {
		tx, err := envDB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := collect.RecordNodeInventory(ctx, tx, "main", nodeID, host, addr, snap); err != nil {
			tx.Rollback()
			t.Fatalf("RecordNodeInventory(%s): %v", nodeID, err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	recordSnap("node-a", "host-a", "10.0.0.1", snap1)
	var obs1 string
	if err := envDB.QueryRowContext(ctx, `SELECT payload->>'observedAt' FROM cmdb_instances WHERE kind=$1 AND id='node-a'`, "node_asset_inventory").Scan(&obs1); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * time.Millisecond)
	// Identical snapshot must NOT create a second history row, but MUST refresh observedAt.
	recordSnap("node-a", "host-a", "10.0.0.1", snap1)
	var snapCountA int
	if err := envDB.QueryRowContext(ctx, `SELECT count(*) FROM cmdb_inventory_snapshots WHERE node_id='node-a'`).Scan(&snapCountA); err != nil || snapCountA != 1 {
		t.Fatalf("unchanged snapshot should not write duplicate row: count=%d err=%v", snapCountA, err)
	}
	var obs2 string
	if err := envDB.QueryRowContext(ctx, `SELECT payload->>'observedAt' FROM cmdb_instances WHERE kind=$1 AND id='node-a'`, "node_asset_inventory").Scan(&obs2); err != nil || obs2 == obs1 {
		t.Fatalf("unchanged snapshot should refresh observedAt: obs1=%q obs2=%q err=%v", obs1, obs2, err)
	}
	// Changed snapshot MUST append a new history row.
	recordSnap("node-a", "host-a", "10.0.0.1", snap2)
	if err := envDB.QueryRowContext(ctx, `SELECT count(*) FROM cmdb_inventory_snapshots WHERE node_id='node-a'`).Scan(&snapCountA); err != nil || snapCountA != 2 {
		t.Fatalf("changed snapshot should append row: count=%d err=%v", snapCountA, err)
	}
	recordSnap("node-b", "host-b", "10.0.0.2", snapB)
	// Backdate all snapshots past 15-day retention; purge must keep latest for node-a AND sole snapshot for node-b.
	if _, err := envDB.ExecContext(ctx, `UPDATE cmdb_inventory_snapshots SET observed_at = now() - interval '30 days' WHERE node_id='node-b'`); err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.ExecContext(ctx, `UPDATE cmdb_inventory_snapshots SET observed_at = now() - interval '40 days'
WHERE id = (SELECT min(id) FROM cmdb_inventory_snapshots WHERE node_id='node-a')`); err != nil {
		t.Fatal(err)
	}
	if _, err := envDB.ExecContext(ctx, `UPDATE cmdb_inventory_snapshots SET observed_at = now() - interval '25 days'
WHERE id = (SELECT max(id) FROM cmdb_inventory_snapshots WHERE node_id='node-a')`); err != nil {
		t.Fatal(err)
	}
	// Verify cmdb_instances_host_lookup_idx exists (replaces legacy_cmdb_host_lookup_idx after v137).
	var hostIdxExists bool
	if err := envDB.QueryRowContext(ctx, `SELECT to_regclass('cmdb_instances_host_lookup_idx') IS NOT NULL`).Scan(&hostIdxExists); err != nil || !hostIdxExists {
		t.Fatalf("cmdb_instances_host_lookup_idx missing: exists=%v err=%v", hostIdxExists, err)
	}

	// 4g. Abandoned incomplete manual upload sessions (+ parts cascade).
	manualTbl := retention.ManualUploadTable()
	manualPartTbl := "delivery_manual_parts"
	if _, err := envDB.ExecContext(ctx, `INSERT INTO `+manualTbl+` (app, actor, token, version, indexed, origin, record_id, created_at, updated_at)
VALUES ('main', 'u1', 'tok-abandoned', '1.0', false, '', NULL, now() - interval '24 hours', now() - interval '24 hours'),
       ('main', 'u1', 'tok-completed', '1.0', false, 'ok.tar', 'rec-1', now() - interval '24 hours', now() - interval '24 hours'),
       ('main', 'u1', 'tok-active', '1.0', false, '', NULL, now() - interval '1 hour', now() - interval '1 hour')`); err != nil {
		t.Fatalf("seed manual_upload: %v", err)
	}
	if _, err := envDB.ExecContext(ctx, `INSERT INTO `+manualPartTbl+` (app, actor, token, part_key, sha, contents)
VALUES ('main', 'u1', 'tok-abandoned', 'p1', decode('00','hex'), decode('01','hex')),
       ('main', 'u1', 'tok-active', 'p1', decode('00','hex'), decode('02','hex'))`); err != nil {
		t.Fatalf("seed manual_part: %v", err)
	}

	// 4h. Notifications: control-plane (approval_notifications); foundation_notify_message was retired & dropped in P4-12.
	if _, err := db.ExecContext(ctx, `INSERT INTO approval_notifications (id, project_id, approval_type, approval_id, recipient_id, event, title, created_at)
VALUES ('an-old-1', 'main', 'change', 'ch-1', 'u1', 'created', 'old', now() - interval '40 days'),
       ('an-fresh-1', 'main', 'change', 'ch-2', 'u1', 'created', 'fresh', now() - interval '2 days')`); err != nil {
		t.Fatalf("seed approval_notifications: %v", err)
	}

	// 5. Execute retention purge with small batchSize=2 to exercise non-blocking batched loops.
	report, err := s.RunRetentionPurgeOnceForTest(ctx, now, 2)
	if err != nil {
		t.Fatalf("RunRetentionPurgeOnce failed: %v", err)
	}
	if len(report.Records) < 9 {
		t.Fatalf("expected purge records across all categories, got %d: %+v", len(report.Records), report.Records)
	}

	// Verify exact surviving counts across every single category.
	assertCountDB := func(q *sql.DB, query string, want int) {
		t.Helper()
		var got int
		if err := q.QueryRowContext(ctx, query).Scan(&got); err != nil {
			t.Fatalf("count query %q failed: %v", query, err)
		}
		if got != want {
			t.Fatalf("query %q: got %d, want %d", query, got, want)
		}
	}
	// Old audit partitions dropped.
	oldPlatPart := fmt.Sprintf("audit_platform_logs_y%04dm%02d", oldMonth.Year(), int(oldMonth.Month()))
	oldEnvPart := fmt.Sprintf("audit_env_events_y%04dm%02d", oldMonth.Year(), int(oldMonth.Month()))
	for _, p := range []string{oldPlatPart, oldEnvPart} {
		var exists bool
		if err := db.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, p).Scan(&exists); err != nil || exists {
			t.Fatalf("expired audit partition %s should have been dropped: exists=%v err=%v", p, exists, err)
		}
	}
	assertCountDB(envDB, `SELECT count(*) FROM ops_job_logs`, 1)
	assertCountDB(envDB, `SELECT count(*) FROM ops_task_logs`, 1)
	assertCountDB(envDB, `SELECT count(*) FROM gateway_calls`, 1)
	assertCountDB(db, `SELECT count(*) FROM observe_check_runs`, 1)
	assertCountDB(db, `SELECT count(*) FROM observe_check_results`, 1)
	assertCountDB(db, `SELECT count(*) FROM observe_check_minute_stats`, 1)
	assertCountDB(db, `SELECT count(*) FROM approval_webhook_deliveries`, 4)
	assertCountDB(db, `SELECT count(*) FROM notification_deliveries`, 3)
	assertCountDB(db, `SELECT count(*) FROM notification_deliveries WHERE id IN ('queued','fresh','latest')`, 3)
	assertCountDB(envDB, `SELECT count(*) FROM cmdb_inventory_snapshots WHERE node_id='node-a'`, 1)
	assertCountDB(envDB, `SELECT count(*) FROM cmdb_inventory_snapshots WHERE node_id='node-b'`, 1)
	assertCountDB(envDB, `SELECT count(*) FROM `+manualTbl, 2) // completed + active
	assertCountDB(envDB, `SELECT count(*) FROM `+manualPartTbl, 1)
	assertCountDB(db, `SELECT count(*) FROM approval_notifications`, 1)

	// 6. Verify signed platform audit entries for retention settings update, audit partition purges, and batched purges.
	var settingsAudits, partPurgeAudits, batchPurgeAudits int
	if err := db.QueryRowContext(ctx, `SELECT
  count(*) FILTER (WHERE action='system.settings.retention.update'),
  count(*) FILTER (WHERE action='audit.partition.purge'),
  count(*) FILTER (WHERE action='retention.purge' AND (detail->>'rows')::bigint > 0 AND length(coalesce(detail->>'digest','')) = 64)
FROM audit_platform_logs`).Scan(&settingsAudits, &partPurgeAudits, &batchPurgeAudits); err != nil {
		t.Fatal(err)
	}
	if settingsAudits < 1 || partPurgeAudits < 2 || batchPurgeAudits < 7 {
		t.Fatalf("missing retention audit entries: settings=%d partPurge=%d batchPurge=%d", settingsAudits, partPurgeAudits, batchPurgeAudits)
	}
	// Verify every purge audit row passes signature verification.
	var auditResp struct {
		Items []struct {
			Action             string `json:"action"`
			Verified           bool   `json:"verified"`
			VerificationStatus string `json:"verificationStatus"`
		} `json:"items"`
	}
	identityRequest(t, h, http.MethodGet, "/api/v1/system/audit-logs?action=retention.purge&limit=50", nil, cookies, http.StatusOK, &auditResp)
	if len(auditResp.Items) < 8 {
		t.Fatalf("expected >=8 retention.purge audit items via API, got %d", len(auditResp.Items))
	}
	for _, it := range auditResp.Items {
		if !it.Verified || it.VerificationStatus != audit.VerifyStatusVerified {
			t.Fatalf("retention.purge audit entry failed HMAC signature verification: %+v", it)
		}
	}

	// 7. Confirm system.maintenance scheduler worker runs retention purge cleanly end-to-end.
	if _, _, err := scheduler.Enqueue(ctx, db, scheduler.EnqueueInput{
		Kind:      "system.maintenance",
		Env:       scheduler.PlatformEnv,
		DedupeKey: "ret-maint-e2e",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SchedulerRunner().DrainKindForTest(ctx, "system.maintenance", 1); err != nil {
		t.Fatalf("system.maintenance drain failed: %v", err)
	}
}

func TestMigrationsV130AndV131FreshReplayAndUpgrade(t *testing.T) {
	ctx := t.Context()
	all := app.SchemaMigrations()
	var pre130, upTo131, v130And131 []store.Migration
	for _, m := range all {
		if m.Version < 130 {
			pre130 = append(pre130, m)
		}
		if m.Version <= 131 {
			upTo131 = append(upTo131, m)
		}
		if m.Version == 130 || m.Version == 131 {
			v130And131 = append(v130And131, m)
		}
	}
	if len(v130And131) < 2 {
		t.Fatalf("expected migrations v130 and v131, found %d", len(v130And131))
	}

	// 1. Fresh install up to v131 + idempotent DDL replay + upgrade to latest.
	freshDB := openTestDB(t)
	tx, err := freshDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, tx, upTo131); err != nil {
		tx.Rollback()
		t.Fatalf("fresh install failed: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, m := range v130And131 {
		rTx, err := freshDB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := rTx.ExecContext(ctx, m.DDL); err != nil {
			rTx.Rollback()
			t.Fatalf("idempotent replay of v%d failed: %v", m.Version, err)
		}
		if err := rTx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	txLatest, err := freshDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, txLatest, all); err != nil {
		txLatest.Rollback()
		t.Fatalf("upgrade to latest failed: %v", err)
	}
	if err := txLatest.Commit(); err != nil {
		t.Fatal(err)
	}

	// 2. Step upgrade v129 -> latest with pre-existing manual_upload & CMDB host rows.
	upDB := openTestDB(t)
	uTx, err := upDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, uTx, pre130); err != nil {
		uTx.Rollback()
		t.Fatalf("apply pre130 failed: %v", err)
	}
	if _, err := uTx.ExecContext(ctx, `INSERT INTO projects(id, name) VALUES('main', '默认环境') ON CONFLICT DO NOTHING`); err != nil {
		uTx.Rollback()
		t.Fatal(err)
	}
	legacyManualTbl := store.BootstrapTablePrefix + "manual_upload"
	manualTbl := retention.ManualUploadTable()
	if _, err := uTx.ExecContext(ctx, `INSERT INTO `+legacyManualTbl+` (app, actor, token, version, indexed)
VALUES ('main', 'u1', 'tok-pre-130', '1.0', false)`); err != nil {
		uTx.Rollback()
		t.Fatalf("seed pre130 manual_upload: %v", err)
	}
	if _, err := uTx.ExecContext(ctx, `INSERT INTO legacy_cmdb_documents (kind, id, payload)
VALUES ('cmdb_host_t', 'h-pre-130', '{"id":"h-pre-130","appid":"main","host_name":"srv-1","host_innerip":"10.1.1.1"}'::jsonb)`); err != nil {
		uTx.Rollback()
		t.Fatalf("seed pre130 cmdb host: %v", err)
	}
	if err := uTx.Commit(); err != nil {
		t.Fatal(err)
	}

	uTx2, err := upDB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ApplyMigrations(ctx, uTx2, all); err != nil {
		uTx2.Rollback()
		t.Fatalf("upgrade v129->latest failed: %v", err)
	}
	if err := uTx2.Commit(); err != nil {
		t.Fatal(err)
	}

	var mainNS string
	if err := upDB.QueryRowContext(ctx, `SELECT namespace FROM env_storages WHERE environment_id='main'`).Scan(&mainNS); err != nil || !strings.HasPrefix(mainNS, store.EnvSchemaPrefix) {
		t.Fatalf("expected main migrated into env_<hash>, got %q err=%v", mainNS, err)
	}
	vTx, err := upDB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer vTx.Rollback()
	if err := store.WithEnvironmentScope(ctx, vTx, mainNS, func() error {
		var createdAt, updatedAt time.Time
		if err := vTx.QueryRowContext(ctx, `SELECT created_at, updated_at FROM `+manualTbl+` WHERE token='tok-pre-130'`).Scan(&createdAt, &updatedAt); err != nil || createdAt.IsZero() || updatedAt.IsZero() {
			t.Fatalf("v130 manual_upload timestamp backfill failed: created=%v updated=%v err=%v", createdAt, updatedAt, err)
		}
		for _, obj := range []string{
			"cmdb_inventory_snapshots",
			"cmdb_instances_host_lookup_idx",
			"ops_job_log_created_idx",
			"ops_task_log_created_idx",
			"observe_check_runs_finished_idx",
			"approval_webhook_deliveries_retention_idx",
			"approval_notifications_retention_idx",
		} {
			var exists bool
			if err := vTx.QueryRowContext(ctx, `SELECT to_regclass($1) IS NOT NULL`, obj).Scan(&exists); err != nil || !exists {
				t.Fatalf("schema object %s missing after upgrade to latest: exists=%v err=%v", obj, exists, err)
			}
		}
		var migratedHost string
		if err := vTx.QueryRowContext(ctx, `SELECT payload->>'host_name' FROM cmdb_instances WHERE kind='cmdb_host_t' AND id='h-pre-130'`).Scan(&migratedHost); err != nil || migratedHost != "srv-1" {
			t.Fatalf("pre-130 host did not migrate into cmdb_instances: %q (%v)", migratedHost, err)
		}
		var legacyExists bool
		if err := vTx.QueryRowContext(ctx, `SELECT to_regclass('legacy_cmdb_documents') IS NOT NULL`).Scan(&legacyExists); err != nil || legacyExists {
			t.Fatalf("legacy_cmdb_documents should be dropped after v137: exists=%v err=%v", legacyExists, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestW12S03AllRegisteredSchedulersOnFreshDBPostgres verifies S03 / W12:
// On a freshly migrated empty database, every registered scheduler task (including
// observe.incidents which cleans per-environment gateway_rate_counters) must run
// without any "relation does not exist" or SQL error.
func TestW12S03AllRegisteredSchedulersOnFreshDBPostgres(t *testing.T) {
	dsn := strings.TrimSpace(os.Getenv("HIOPS_TEST_DATABASE_URL"))
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL to run PostgreSQL integration")
	}
	ctx := context.Background()
	db := freshIntegrationDB(t, dsn)
	srv, err := New(ctx, db, Options{
		AdminPassword:  "hiops-s03-test-password-123!",
		EnvironmentDSN: dsn,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer srv.Close()

	if err := srv.ObserveService().SweepIncidents(ctx); err != nil {
		t.Fatalf("ObserveService.SweepIncidents failed on fresh DB: %v", err)
	}

	runner := srv.SchedulerRunner()
	kinds := runner.Kinds()
	if len(kinds) == 0 {
		t.Fatal("expected registered scheduler kinds")
	}
	for _, k := range kinds {
		if _, err := runner.ProcessKindOnceForTest(ctx, k.Name); err != nil {
			t.Errorf("scheduler kind %q failed on fresh DB: %v", k.Name, err)
		}
	}
}
