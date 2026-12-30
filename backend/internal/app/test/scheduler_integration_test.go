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

	"hiops/internal/app"
	"hiops/internal/audit"
	"hiops/internal/notification"
	"hiops/internal/ops"

	"hiops/internal/delivery/wire"

	"hiops/internal/observe"
	"hiops/internal/retention"
	"hiops/internal/scheduler"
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
	defer s.Envs.Close()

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
	if err := db.QueryRowContext(ctx, `SELECT state FROM observe_incidents WHERE environment_id='main' AND kind='service_check' AND source_id=$1`, created.ID).Scan(&incState); err != nil || incState != "open" {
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
	if err := db.QueryRowContext(ctx, `SELECT state FROM observe_incidents WHERE environment_id='main' AND kind='service_check' AND source_id=$1`, created.ID).Scan(&incState); err != nil || incState != "resolved" {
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
	defer s.Envs.Close()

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

	// Verify maintenance worker drops expired request keys and pre-creates upcoming monthly audit
	// partitions (current + next 2+ months).
	if _, err := db.ExecContext(ctx, `INSERT INTO api_idempotency_keys(scope_key,idem_key,method,path,request_sha256,status_code,expires_at)
VALUES('sweep','old','POST','/x','',200,now()-interval '1 minute'),('sweep','live','POST','/x','',200,now()+interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	if worked, err := s.SchedulerRunner().ProcessKindOnceForTest(ctx, "system.maintenance"); err != nil || !worked {
		t.Fatalf("ProcessMaintenanceOnce: worked=%v err=%v", worked, err)
	}
	var keys string
	if err := db.QueryRowContext(ctx, `SELECT string_agg(idem_key,',') FROM api_idempotency_keys WHERE scope_key='sweep'`).Scan(&keys); err != nil || keys != "live" {
		t.Fatalf("request keys left after maintenance: %q %v", keys, err)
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
	defer s.Envs.Close()

	// Authenticate as admin.
	h := s.Handler(nil)
	cookies := identityCookie(identityRequest(t, h, http.MethodPost, "/api/v1/login", map[string]string{
		"username": "admin", "password": "Retain-Admin!2026",
	}, nil, http.StatusOK, nil))

	// The combined settings view owns the only read used by the settings page.
	const settings = "/api/v1/system/settings"
	readSettings := func() map[string]map[string]any {
		t.Helper()
		var all map[string]map[string]any
		identityRequest(t, h, http.MethodGet, settings, nil, cookies, http.StatusOK, &all)
		return all
	}
	all := readSettings()
	records := all["retention"]
	if all["security"]["auditRetentionDays"] != 180.0 || records["executionLogDays"] != 90.0 ||
		records["gatewayCallDays"] != 30.0 || records["checkRunDays"] != 30.0 || records["webhookDeliveryDays"] != 30.0 {
		t.Fatal("unexpected default retention windows")
	}
	if _, duplicate := records["auditRetentionDays"]; duplicate {
		t.Fatal("runtime form can resubmit a stale security setting")
	}
	identityRequest(t, h, http.MethodPut, settings+"/security", map[string]any{
		"auditRetentionDays": 179,
	}, cookies, http.StatusUnprocessableEntity, nil)
	identityRequest(t, h, http.MethodPut, settings+"/security", map[string]any{
		"auditRetentionDays": 201,
	}, cookies, http.StatusOK, nil)

	// A stale runtime submission must never update the audit window.
	identityRequest(t, h, http.MethodPut, settings+"/retention", map[string]any{
		"auditRetentionDays": 180, "checkRunDays": 2,
	}, cookies, http.StatusBadRequest, nil)
	var saved retention.Policy
	identityRequest(t, h, http.MethodPut, settings+"/retention", map[string]any{
		"executionLogDays":    14,
		"gatewayCallDays":     10,
		"webhookDeliveryDays": 5,
	}, cookies, http.StatusOK, nil)
	identityRequest(t, h, http.MethodPut, settings+"/retention", map[string]any{
		"checkRunDays": 7,
	}, cookies, http.StatusOK, &saved)
	if saved.ExecutionLogDays != 14 || saved.GatewayCallDays != 10 || saved.CheckRunDays != 7 || saved.WebhookDeliveryDays != 5 {
		t.Fatalf("saved policy mismatch: %+v", saved)
	}
	if readSettings()["security"]["auditRetentionDays"] != 201.0 {
		t.Fatal("saving record retention changed audit retention")
	}
	policy, err := retention.LoadPolicy(ctx, db)
	if err != nil || policy.AuditRetentionDays != 201 {
		t.Fatalf("purge must still use the configured audit window, got %d, err=%v", policy.AuditRetentionDays, err)
	}
	now := time.Now().UTC()
	// 4. Seed every growing data category with expired + fresh rows.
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
	if _, err := db.ExecContext(ctx, `INSERT INTO audit_env_events (environment_id, occurred_at, actor_type, actor_id, actor_name, action, resource_type, resource_id, outcome)
VALUES ('main', $1, 'system', 'sys', 'sys', 'retention.test.env.old', 'test', 'old-1', 'success')`, oldMonth.Add(24*time.Hour)); err != nil {
		t.Fatalf("seed old env audit row: %v", err)
	}

	// 4b. Execution logs: 5 expired (multi-batch w/ batchSize=2) + 1 fresh.
	envDB := mainEnvDB(t, s)
	if _, err := envDB.ExecContext(ctx, `INSERT INTO ops_jobs(id,name,kind,status,parameters,requester,fingerprint,deadline)
 VALUES('job-ret-1','ret-job','runscript','success','{}','initial-admin','retention',now())`); err != nil {
		t.Fatalf("seed ops_jobs: %v", err)
	}
	for i := 1; i <= 5; i++ {
		if _, err := envDB.ExecContext(ctx, `INSERT INTO ops_job_logs (id, job, running_log, created_date, created_by)
VALUES ($1, 'job-ret-1', 'old log', now() - interval '30 days', 'tester')`, fmt.Sprintf("jlog-old-%d", i)); err != nil {
			t.Fatalf("seed old ops_job_logs: %v", err)
		}
	}
	if _, err := envDB.ExecContext(ctx, `INSERT INTO ops_job_logs (id, job, running_log, created_date, created_by)
VALUES ('jlog-fresh', 'job-ret-1', 'fresh log', now() - interval '2 days', 'tester')`); err != nil {
		t.Fatal(err)
	}

	// 4c. Gateway calls: 3 expired + 1 fresh.
	for i := 1; i <= 3; i++ {
		if _, err := envDB.ExecContext(ctx, `INSERT INTO gateway_calls (id, environment_id, rule_id, rule_name, caller_id, method, request_path, created_at)
VALUES ($1, 'main', 'r1', 'rule-1', 'u1', 'GET', '/v1/test', now() - interval '20 days')`, fmt.Sprintf("gw-old-%d", i)); err != nil {
			t.Fatalf("seed old gateway_calls: %v", err)
		}
	}
	if _, err := envDB.ExecContext(ctx, `INSERT INTO gateway_calls (id, environment_id, rule_id, rule_name, caller_id, method, request_path, created_at)
VALUES ('gw-fresh', 'main', 'r1', 'rule-1', 'u1', 'GET', '/v1/test', now() - interval '2 days')`); err != nil {
		t.Fatal(err)
	}

	// 4d. Service check runs (cascades to observe_check_results) + observe_check_minute_stats.
	if _, err := db.ExecContext(ctx, `INSERT INTO observe_check_runs (id, environment_id, trigger_type, status, total_items, passed_items, pass_rate, started_at, finished_at)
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
	if _, err := db.ExecContext(ctx, `INSERT INTO observe_check_minute_stats (environment_id, check_id, minute, runs, passed, failed, total_duration_ms)
VALUES ('main', 'c-ret', date_trunc('minute', now() - interval '20 days'), 1, 1, 0, 10),
       ('main', 'c-ret', date_trunc('minute', now() - interval '1 day'), 1, 1, 0, 12)`); err != nil {
		t.Fatalf("seed observe_check_minute_stats: %v", err)
	}

	// 4e. Notification history.
	if _, err := db.ExecContext(ctx, `INSERT INTO notification_channels(id,name,name_key,kind,enabled,purposes)
 VALUES('retention','保留策略','保留策略','webhook',false,'{}');
 INSERT INTO notification_deliveries(id,environment_id,purpose,source_id,event,event_version,channel_id,channel_revision,status,finished_at)
 VALUES ('past-ok','main','alert','rule','triggered','1','retention',1,'succeeded',now()-interval '10 days'),
 ('past-error','main','alert','rule','triggered','2','retention',1,'failed',now()-interval '10 days'),
 ('queued','main','alert','rule','triggered','3','retention',1,'pending',NULL),
 ('fresh','main','alert','rule','triggered','4','retention',1,'succeeded',now()-interval '1 day'),
 ('latest','','test','retention','test','5','retention',1,'succeeded',now()-interval '10 days')`); err != nil {
		t.Fatal(err)
	}

	// 5. Execute retention purge with small batchSize=2 to exercise non-blocking batched loops.
	report, err := s.RunRetentionPurgeOnceForTest(ctx, now, 2)
	if err != nil {
		t.Fatalf("RunRetentionPurgeOnce failed: %v", err)
	}
	if len(report.Records) < 7 {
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
	assertCountDB(envDB, `SELECT count(*) FROM gateway_calls`, 1)
	assertCountDB(db, `SELECT count(*) FROM observe_check_runs`, 1)
	assertCountDB(db, `SELECT count(*) FROM observe_check_results`, 1)
	assertCountDB(db, `SELECT count(*) FROM observe_check_minute_stats`, 1)
	assertCountDB(db, `SELECT count(*) FROM notification_deliveries`, 3)
	assertCountDB(db, `SELECT count(*) FROM notification_deliveries WHERE id IN ('queued','fresh','latest')`, 3)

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
		AdminPassword: "hiops-s03-test-password-123!",
		DSN:           dsn,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer srv.Envs.Close()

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
