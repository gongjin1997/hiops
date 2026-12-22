package app_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/agentproto"
	"hiops/internal/app"
	"hiops/internal/approval"
	"hiops/internal/audit"

	"hiops/internal/cmdb/collect"

	"hiops/internal/delivery/engineering"
	"hiops/internal/delivery/wire"

	"hiops/internal/deploy/contract"
	"hiops/internal/httpx"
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
	n, err := s.SchedulerRunner().DrainKind(ctx, observe.KindPeriodicCheck, 100)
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
	n, err = s.SchedulerRunner().DrainKind(ctx, observe.KindPeriodicCheck, 100)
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
	n, err = s.SchedulerRunner().DrainKind(ctx, observe.KindPeriodicCheck, 100)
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

func TestEngineeringCheckDelayAttemptsIntervalAndNonBlockingQueuePostgres(t *testing.T) {
	ctx := t.Context()
	db := openTestDB(t)
	s, err := New(ctx, db, app.Options{
		AdminPassword: "Sched-Eng!2026",
		Delivery:      wire.Options{CredentialKey: strings.Repeat("52", 32)},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var slowMu sync.Mutex
	var slowAttemptTimes []time.Time
	var fastHits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/slow-svc":
			slowMu.Lock()
			slowAttemptTimes = append(slowAttemptTimes, time.Now())
			slowMu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("slow-ok"))
		case "/fast-svc":
			fastHits.Add(1)
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("fast-ok"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	h := historicalHandler(t, s)
	admin := identityCookie(identityRequest(t, h, http.MethodPost, "/api/v1/login", map[string]string{
		"username": "admin", "password": "Sched-Eng!2026",
	}, nil, http.StatusOK, nil))
	identityRequest(t, h, http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict":    true,
		"outboundAllowlist": []string{"127.0.0.1"},
	}, admin, http.StatusOK, nil)

	// Seed two separate engineering projects in the SAME environment ("main").
	envDB := mainEnvDB(t, s)
	if _, err := envDB.ExecContext(ctx, `
INSERT INTO delivery_projects(id, name, version) VALUES
 ('eng-slow-p', '慢检查工程', '1.0.0'),
 ('eng-fast-p', '快推进工程', '1.0.0');
INSERT INTO delivery_service_logs(id, project_id, app_id, service_id, service_name, deploy_type, deploy_level, batch_id, stage, status, start_result, dialing_test) VALUES
 ('svc-slow', 'eng-slow-p', 'main', 'tpl-slow', 'slowsvc', 'appDeploy', 'M2', 1, 'deploy', 'success', '{"delay":0,"interval":1,"timeout":2,"config":{}}', '{"config":{}}'),
 ('svc-fast', 'eng-fast-p', 'main', 'tpl-fast', 'fastsvc', 'appDeploy', 'M2', 1, 'deploy', 'success', '{"delay":0,"interval":1,"timeout":2,"config":{}}', '{"config":{}}');`); err != nil {
		t.Fatal(err)
	}

	// Slow check: startupDelay=1s, attempts=3, interval=1s (total >= 3s, exceeding legacy 2s watch timeout!).
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/checks", map[string]any{
		"scopeType":            observe.ScopeService,
		"scopeId":              "svc-slow",
		"stage":                "start",
		"name":                 "慢预热启动检查",
		"checkType":            observe.CheckTypeHTTP,
		"executor":             observe.ExecutorPlatform,
		"startupDelaySeconds":  1,
		"attempts":             3,
		"intervalSeconds":      1,
		"timeoutSeconds":       5,
		"passThresholdPercent": 100,
		"config": map[string]any{
			"method":             "GET",
			"url":                srv.URL + "/slow-svc",
			"expectStatusMin":    200,
			"expectStatusMax":    299,
			"expectBodyContains": "slow-ok",
		},
	}, admin, http.StatusCreated, nil)

	// Fast check: startupDelay=0, attempts=1, interval=0.
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/checks", map[string]any{
		"scopeType":            observe.ScopeService,
		"scopeId":              "svc-fast",
		"stage":                "start",
		"name":                 "快服务启动检查",
		"checkType":            observe.CheckTypeHTTP,
		"executor":             observe.ExecutorPlatform,
		"startupDelaySeconds":  0,
		"attempts":             1,
		"intervalSeconds":      0,
		"timeoutSeconds":       5,
		"passThresholdPercent": 100,
		"config": map[string]any{
			"method":             "GET",
			"url":                srv.URL + "/fast-svc",
			"expectStatusMin":    200,
			"expectStatusMax":    299,
			"expectBodyContains": "fast-ok",
		},
	}, admin, http.StatusCreated, nil)

	schedCtx, cancelSched := context.WithCancel(ctx)
	var schedWG sync.WaitGroup
	schedWG.Go(func() { s.RunSchedulers(schedCtx) })
	defer func() {
		cancelSched()
		schedWG.Wait()
	}()

	// Submit slow engineering check first, then immediately submit fast engineering check in the SAME environment.
	submittedAt := time.Now()
	var sub1, sub2 portalInput
	identityRequest(t, h, http.MethodPost, engineeringAPI+"/start/start/single?projectId=eng-slow-p&deployLevel=M2&id=svc-slow", nil, admin, http.StatusOK, &sub1)
	if !recSuccess(sub1) {
		t.Fatalf("submit slow check failed: %+v", sub1)
	}
	identityRequest(t, h, http.MethodPost, engineeringAPI+"/start/start/single?projectId=eng-fast-p&deployLevel=M2&id=svc-fast", nil, admin, http.StatusOK, &sub2)
	if !recSuccess(sub2) {
		t.Fatalf("submit fast check failed: %+v", sub2)
	}

	// Verify POST .../service/schedule is asynchronous (enqueues without blocking synchronously).
	var schedResp portalInput
	identityRequest(t, h, http.MethodPost, engineeringServiceAPI+"/schedule", nil, admin, http.StatusOK, &schedResp)
	if !recSuccess(schedResp) {
		t.Fatalf("manual schedule endpoint failed: %+v", schedResp)
	}

	var fastFinishedAt, slowFinishedAt time.Time
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		var fastStatus, slowStatus string
		_ = envDB.QueryRowContext(ctx, `SELECT status FROM delivery_service_logs WHERE id='svc-fast'`).Scan(&fastStatus)
		_ = envDB.QueryRowContext(ctx, `SELECT status FROM delivery_service_logs WHERE id='svc-slow'`).Scan(&slowStatus)
		if fastFinishedAt.IsZero() && fastStatus == "success" {
			fastFinishedAt = time.Now()
		}
		if slowFinishedAt.IsZero() && (slowStatus == "success" || slowStatus == "fail") {
			slowFinishedAt = time.Now()
		}
		if !fastFinishedAt.IsZero() && !slowFinishedAt.IsZero() {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	var slowStatus, slowDoc string
	if err := envDB.QueryRowContext(ctx, `SELECT status, start_result FROM delivery_service_logs WHERE id='svc-slow'`).Scan(&slowStatus, &slowDoc); err != nil {
		t.Fatal(err)
	}
	if slowStatus != "success" {
		t.Fatalf("expected slow check status=success (never reconcile/fail), got %q (%s)", slowStatus, slowDoc)
	}
	if strings.Contains(slowDoc, "待核对") || strings.Contains(slowDoc, `"unconfirmed":true`) {
		t.Fatalf("platform engineering check must never fall into reconcile/unconfirmed: %s", slowDoc)
	}
	if fastFinishedAt.IsZero() || !fastFinishedAt.Before(slowFinishedAt) {
		t.Fatalf("fast project in same env must complete while slow check is still running: fast=%v slow=%v", fastFinishedAt, slowFinishedAt)
	}

	slowMu.Lock()
	times := append([]time.Time(nil), slowAttemptTimes...)
	slowMu.Unlock()
	if len(times) != 3 {
		t.Fatalf("expected 3 attempts for slow check, got %d", len(times))
	}
	if times[0].Sub(submittedAt) < 900*time.Millisecond {
		t.Fatalf("expected >=1s startupDelaySeconds before attempt 1, got %v", times[0].Sub(submittedAt))
	}
	for idx := 1; idx < len(times); idx++ {
		if gap := times[idx].Sub(times[idx-1]); gap < 900*time.Millisecond {
			t.Fatalf("expected >=1s intervalSeconds between attempt %d and %d, got %v", idx, idx+1, gap)
		}
	}
}

func TestWebhookCrashReconcileMaintenancePartitionsAndStatusAPIPostgres(t *testing.T) {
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

	var received atomic.Int32
	targetSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer targetSrv.Close()

	publicURL, whCfg := simulatedPublicWebhookTarget(t, targetSrv, 2*time.Second)
	s.SetApprovalWebhookHTTP(whCfg)

	h := s.Handler(nil)
	admin := identityCookie(identityRequest(t, h, http.MethodPost, "/api/v1/login", map[string]string{
		"username": "admin", "password": "Sched-Ops!2026",
	}, nil, http.StatusOK, nil))

	// Z7: approval-channels and approvals/operation-risk HTTP routes are retired (404).
	identityRequest(t, h, http.MethodPut, "/api/v1/environments/main/approval-channels", map[string]any{
		"items": []map[string]any{
			{"id": "ch-crash", "kind": "webhook", "name": "崩溃核对通道", "target": publicURL + "/hook", "enabled": true},
		},
	}, admin, http.StatusNotFound, nil)
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/approvals/operation-risk", map[string]any{
		"operation": "command.run", "resource": "host-crash-01", "reason": "测试进程崩溃不重发",
	}, admin, http.StatusNotFound, nil)

	// Seed one pending approval webhook delivery row directly and synchronize it into scheduler_tasks
	// to exercise crash-reconcile behavior in ProcessPendingWebhookDelivery.
	if _, err := db.ExecContext(ctx, `
INSERT INTO approval_webhook_deliveries
 (id, project_id, channel_id, approval_type, approval_id, event, target_url, payload, status, attempts, max_attempts, next_attempt_at)
VALUES ('awhd-crash-test-01', 'main', 'ch-crash', 'operation_risk', 'ord-crash-01', 'approval.submitted', $1, '{"project":"main"}'::jsonb, 'pending', 0, 5, clock_timestamp())`,
		publicURL+"/hook"); err != nil {
		t.Fatal(err)
	}
	if err := approval.ProducePendingWebhookDeliveries(ctx, db); err != nil {
		t.Fatal(err)
	}

	// Worker #1 claims with short lease, records StartExternal, sends HTTP request, then crashes BEFORE committing!
	shortKind := scheduler.Kind{Name: approval.KindApprovalWebhook, PollInterval: time.Second, Lease: 250 * time.Millisecond, PerEnv: 4}
	crashedTask, err := scheduler.Claim(ctx, db, shortKind, "crashed-worker")
	if err != nil || crashedTask == nil {
		t.Fatalf("claim webhook task for crash simulation: %+v %v", crashedTask, err)
	}
	var payload struct {
		DeliveryID string `json:"deliveryId"`
	}
	if err := json.Unmarshal(crashedTask.Payload, &payload); err != nil || payload.DeliveryID == "" {
		t.Fatalf("unexpected webhook task payload: %s", string(crashedTask.Payload))
	}
	extRef := "webhook:" + payload.DeliveryID + ":try-1"
	if err := crashedTask.StartExternal(ctx, db, extRef); err != nil {
		t.Fatal(err)
	}
	// Simulate the single external call already sent before process crash.
	resp, err := http.Post(targetSrv.URL+"/hook", "application/json", strings.NewReader(`{"simulated":true}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()

	// Wait for lease to expire; Worker #2 takes over via DeliverWebhookTask.
	time.Sleep(350 * time.Millisecond)
	worked, err := s.ApprovalService().ProcessPendingWebhookDelivery(ctx)
	if err != nil || !worked {
		t.Fatalf("takeover webhook processing: worked=%v err=%v", worked, err)
	}
	if received.Load() != 1 {
		t.Fatalf("webhook must NOT be sent twice after crash: received=%d, want 1", received.Load())
	}

	var taskState, taskRef, delivStatus string
	if err := db.QueryRowContext(ctx, `SELECT state, COALESCE(external_ref,'') FROM scheduler_tasks WHERE id=$1`, crashedTask.ID).Scan(&taskState, &taskRef); err != nil {
		t.Fatal(err)
	}
	if taskState != scheduler.StateReconcile || taskRef != extRef {
		t.Fatalf("expected task parked in reconcile with ref=%q, got state=%q ref=%q", extRef, taskState, taskRef)
	}
	if err := db.QueryRowContext(ctx, `SELECT status FROM approval_webhook_deliveries WHERE id=$1`, payload.DeliveryID).Scan(&delivStatus); err != nil || delivStatus != approval.WebhookDeliveryReconcile {
		t.Fatalf("expected approval_webhook_deliveries status=reconcile, got %q err=%v", delivStatus, err)
	}

	// Verify scheduler observability API exposes queue depth, lag, reconcile count, and recent failures.
	var statusResp scheduler.StatusReport
	identityRequest(t, h, http.MethodGet, "/api/v1/system/scheduler/status", nil, admin, http.StatusOK, &statusResp)
	foundWebhook := false
	foundPeriodic := false
	foundEngCheck := false
	foundMaint := false
	for _, k := range statusResp.Kinds {
		switch k.Name {
		case approval.KindApprovalWebhook:
			foundWebhook = true
			if k.ReconcileCount < 1 || k.FailedCount24h < 1 || len(k.RecentFailures) == 0 || k.RecentFailures[0].ExternalRef != extRef {
				t.Fatalf("unexpected webhook kind status: %+v", k)
			}
		case observe.KindPeriodicCheck:
			foundPeriodic = true
		case engineering.KindEngineeringCheck:
			foundEngCheck = true
		case "system.maintenance":
			foundMaint = true
		}
	}
	if !foundWebhook || !foundPeriodic || !foundEngCheck || !foundMaint {
		t.Fatalf("missing expected scheduler kinds in status API: webhook=%v periodic=%v engCheck=%v maint=%v",
			foundWebhook, foundPeriodic, foundEngCheck, foundMaint)
	}

	// Verify maintenance worker pre-creates upcoming monthly audit partitions (current + next 2+ months).
	if worked, err := s.SchedulerRunner().ProcessKindOnce(ctx, "system.maintenance"); err != nil || !worked {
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
	if err := envDB.QueryRowContext(ctx, `SELECT payload->>'observedAt' FROM cmdb_instances WHERE kind=$1 AND id='node-a'`, collect.NodeAssetInventory).Scan(&obs1); err != nil {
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
	if err := envDB.QueryRowContext(ctx, `SELECT payload->>'observedAt' FROM cmdb_instances WHERE kind=$1 AND id='node-a'`, collect.NodeAssetInventory).Scan(&obs2); err != nil || obs2 == obs1 {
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
	report, err := s.RunRetentionPurgeOnce(ctx, now, 2)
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
	if _, err := s.SchedulerRunner().DrainKind(ctx, "system.maintenance", 1); err != nil {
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

// TestBadJobIsolatedAndMarkedManualInterventionPostgres verifies Issue 27a/b/c:
//   - One unreadable/corrupted deployment job does NOT fail the env-wide deploy.reconcile
//     scheduler task and does NOT delay healthy jobs in the same environment.
//   - After hitting the per-job error cap (5), the bad job transitions to failed +
//     manualIntervention=true with its job ID in the reason, appears in /executions
//     under status=manual_intervention, and is excluded from future polling.
func TestBadJobIsolatedAndMarkedManualInterventionPostgres(t *testing.T) {
	ctx := t.Context()
	s, h := previousProjection(t, Options{
		Delivery: wire.Options{CredentialKey: strings.Repeat("61", 32)},
	})
	envDB := mainEnvDB(t, s)
	admin := loginProjectionUser(t, h, "admin")
	post := func(path string, body any) portalInput {
		t.Helper()
		var out portalInput
		identityRequest(t, h, http.MethodPost, path, body, admin, 200, &out)
		return out
	}

	saveModel := func(name, grp string) string {
		res := post(contract.Prefix+"/save", portalInput{
			"amName": name, "amVersion": "1", "amType": "app", "share": "N",
			"steps": []portalInput{
				{
					"stepType": "createStack", "stepName": "Catalog", "hostInfos": "$" + "{targetHosts}",
					"groupId": "orig-" + grp, "groupName": grp, "port": 8089,
					"processRule": "proc-" + grp, "runUser": "ops", "workPath": "/opt/hiops/" + grp, "logPath": "/opt/hiops/log",
					"command": []portalInput{{"name": "Check", "script": "ok"}},
				},
				{"stepType": "startStep", "stepName": "Start"},
			},
		})
		id := portalText(res, "data")
		if !recSuccess(res) || id == "" {
			t.Fatalf("save model %s failed: %+v", name, res)
		}
		return id
	}

	modelA := saveModel("BadJobModelA", "grp-bad-a")
	modelB := saveModel("GoodJobModelB", "grp-good-b")

	deployOne := func(modelID, jobName, host, ip string) string {
		res := post(httpx.LegacyPrefix+"/opsAppDeploy/api/deploy/deployApp", portalInput{
			"amId": modelID, "jobName": jobName, "regions": "global", "timeOut": "600",
			"inputParams": []portalInput{{"key": "targetHosts", "type": "hosts", "value": []portalInput{{"hostName": host, "ip": ip}}}},
		})
		jid := portalText(res, "jobId")
		if !recSuccess(res) || jid == "" {
			t.Fatalf("deploy %s failed: %+v", jobName, res)
		}
		return jid
	}

	// Z4: register target hosts in node_agents for environment main so RequireHostsInEnvironment admits them.
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO node_agents(id,project_id,name,environment,address,token_hash)
 VALUES ('node-h27-a','main','h27-a','staging','10.27.0.1',$1),
        ('node-h27-b','main','h27-b','staging','10.27.0.2',$2)`,
		store.TokenDigest("h27-a-token"), store.TokenDigest("h27-b-token")); err != nil {
		t.Fatal(err)
	}
	jobA := deployOne(modelA, "bad-job-a", "h27-a", "10.27.0.1")
	jobB := deployOne(modelB, "good-job-b", "h27-b", "10.27.0.2")

	// Corrupt jobA's sealed runtime work inputs so ReadRuntimeWork fails every time.
	if _, err := envDB.ExecContext(ctx, `UPDATE deploy_runtime_works SET sealed_inputs=$2 WHERE job_id=$1`, jobA, []byte("corrupted-ciphertext")); err != nil {
		t.Fatal(err)
	}

	runner := s.SchedulerRunner()
	// Round 1: deploy.reconcile scheduler task MUST succeed (state='done', no backoff)
	// while jobB advances cleanly to 'success' and jobA records errorCount=1 with jobA ID!
	if worked, err := runner.ProcessKindOnce(ctx, "deploy.reconcile"); err != nil || !worked {
		t.Fatalf("deploy.reconcile round 1 should succeed with isolated jobA error: worked=%t err=%v", worked, err)
	}
	var taskState, taskErr string
	if err := s.DB.QueryRowContext(ctx, `SELECT state, last_error FROM scheduler_tasks WHERE kind='deploy.reconcile' ORDER BY id DESC LIMIT 1`).Scan(&taskState, &taskErr); err != nil || taskState != "done" || taskErr != "" {
		t.Fatalf("expected deploy.reconcile task done with empty error (no env backoff), got state=%q err=%q dbErr=%v", taskState, taskErr, err)
	}
	var statusB string
	if err := envDB.QueryRowContext(ctx, `SELECT payload->>'status' FROM deploy_stacks WHERE family='dp_appmodel_job_t' AND id=$1`, jobB).Scan(&statusB); err != nil || statusB != "success" {
		t.Fatalf("expected healthy jobB to advance to success despite jobA corruption, got %q err=%v", statusB, err)
	}
	var errCountA int
	var lastErrA string
	if err := envDB.QueryRowContext(ctx, `SELECT COALESCE((payload->>'reconcileErrorCount')::int, 0), COALESCE(payload->>'reconcileLastError', '') FROM deploy_stacks WHERE family='dp_appmodel_job_t' AND id=$1`, jobA).Scan(&errCountA, &lastErrA); err != nil || errCountA != 1 || !strings.Contains(lastErrA, jobA) {
		t.Fatalf("expected jobA errorCount=1 with jobA ID in lastError, got count=%d err=%q dbErr=%v", errCountA, lastErrA, err)
	}

	// Simulate 4 more poll rounds for jobA until it hits maxJobReconcileErrors (5).
	for round := 2; round <= 5; round++ {
		if _, err := envDB.ExecContext(ctx, `UPDATE deploy_stacks SET payload = payload - 'controlCheckedAt' - 'reconcileNextRetryAt' WHERE family='dp_appmodel_job_t' AND id=$1`, jobA); err != nil {
			t.Fatal(err)
		}
		if worked, err := runner.ProcessKindOnce(ctx, "deploy.reconcile"); err != nil || !worked {
			t.Fatalf("deploy.reconcile round %d failed: worked=%t err=%v", round, worked, err)
		}
	}

	var statusA, reasonA string
	var manualA bool
	if err := envDB.QueryRowContext(ctx, `SELECT payload->>'status', COALESCE((payload->>'manualIntervention')::bool, false), COALESCE(payload->>'manualInterventionReason', '')
 FROM deploy_stacks WHERE family='dp_appmodel_job_t' AND id=$1`, jobA).Scan(&statusA, &manualA, &reasonA); err != nil {
		t.Fatalf("query jobA after cap: %v", err)
	}
	if statusA != "fail" || !manualA || !strings.Contains(reasonA, jobA) || !strings.Contains(reasonA, "需人工处理") {
		t.Fatalf("expected jobA marked fail + manualIntervention with jobA ID, got status=%q manual=%t reason=%q", statusA, manualA, reasonA)
	}

	// Unified executions endpoint must expose jobA under status=manual_intervention!
	var execOut map[string]any
	identityRequest(t, h, http.MethodGet, "/api/v1/environments/main/executions?type=deploy_stack&status=manual_intervention", nil, admin, 200, &execOut)
	items, _ := execOut["items"].([]any)
	foundA := false
	for _, it := range items {
		row, _ := it.(map[string]any)
		if row["id"] == jobA {
			foundA = true
		}
	}
	if !foundA {
		t.Fatalf("expected jobA in /executions?status=manual_intervention, got %+v", execOut)
	}

	// Next poll must NOT wake up or pick up jobA again.
	if worked, err := runner.ProcessKindOnce(ctx, "deploy.reconcile"); err != nil || worked {
		t.Fatalf("expected no further deploy.reconcile work after jobA parked for manual intervention, got worked=%t err=%v", worked, err)
	}
}

// TestBadEngineeringItemDoesNotBlockSiblingItemPostgres verifies Issue 27d:
// A failing engineering queue item records its error & backs off individually so
// a sibling engineering item advances immediately in the same poll round, and
// after hitting the retry cap the bad item transitions to "unconfirmed".
func TestBadEngineeringItemDoesNotBlockSiblingItemPostgres(t *testing.T) {
	ctx := t.Context()
	s, h := previousProjection(t, Options{
		Delivery: wire.Options{CredentialKey: strings.Repeat("62", 32)},
	})
	envDB := mainEnvDB(t, s)
	admin := loginProjectionUser(t, h, "admin")

	if _, err := envDB.ExecContext(ctx, `INSERT INTO delivery_projects(id,name,version) VALUES('proj-27-iso','Proj 27 Isolation','1');
INSERT INTO deploy_templates(family,id,payload) VALUES('dp_appmodel_t','m27-ok','{"amId":"m27-ok","amName":"QuickStart","appId":"main","steps":[{"stepType":"startStep","stepName":"Start"}]}');
INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,deploy_parameter)
VALUES('svc-27-bad','proj-27-iso','m27-ok','svc-bad','Bad','main','appDeploy','M3',1,'run','{}'),
      ('svc-27-ok','proj-27-iso','m27-ok','svc-ok','Good','main','appDeploy','M3',1,'create','{"id":"m27-ok","appid":"main","serviceConfig":[]}');
INSERT INTO delivery_engineering_runs(id,project,task_key,stage,level,actor,state)
VALUES('run-27-bad','proj-27-iso','singleTaskId_svc-27-bad','deploy','M3','initial-admin','running'),
      ('run-27-ok','proj-27-iso','singleTaskId_svc-27-ok','deploy','M3','initial-admin','running');
INSERT INTO delivery_engineering_items(run_id,service,position,state,inputs,receipt,due)
VALUES('run-27-bad','svc-27-bad',0,'waiting','"not-an-object"'::jsonb,'{}'::jsonb,clock_timestamp()-interval '10 seconds'),
      ('run-27-ok','svc-27-ok',0,'waiting','{"kind":"appDeploy","model":"m27-ok","app":"main","serviceName":"svc-ok","name":"Good","params":{"id":"m27-ok","appid":"main","serviceConfig":[]}}'::jsonb,'{}'::jsonb,clock_timestamp()-interval '1 second')`); err != nil {
		t.Fatal(err)
	}
	_ = admin

	// One engineering.run scheduler poll must complete 'done', isolate svc-27-bad
	// (error_count=1, due pushed into future), AND advance svc-27-ok to 'success' in the same burst!
	runner := s.SchedulerRunner()
	if worked, err := runner.ProcessKindOnce(ctx, engineering.KindEngineeringRun); err != nil || !worked {
		t.Fatalf("engineering.run poll failed: worked=%t err=%v", worked, err)
	}
	var schedState, schedErr string
	if err := s.DB.QueryRowContext(ctx, `SELECT state, last_error FROM scheduler_tasks WHERE kind=$1 ORDER BY id DESC LIMIT 1`, engineering.KindEngineeringRun).Scan(&schedState, &schedErr); err != nil || schedState != "done" || schedErr != "" {
		t.Fatalf("expected engineering.run scheduler task done cleanly, got state=%q err=%q dbErr=%v", schedState, schedErr, err)
	}
	var okState string
	if err := envDB.QueryRowContext(ctx, `SELECT state FROM delivery_engineering_items WHERE run_id='run-27-ok' AND service='svc-27-ok'`).Scan(&okState); err != nil || okState != "success" {
		t.Fatalf("expected healthy sibling svc-27-ok to succeed immediately despite bad item ahead of it, got %q err=%v", okState, err)
	}
	var badState, badLastErr string
	var badCount int
	if err := envDB.QueryRowContext(ctx, `SELECT state, error_count, last_error FROM delivery_engineering_items WHERE run_id='run-27-bad' AND service='svc-27-bad'`).Scan(&badState, &badCount, &badLastErr); err != nil || badCount != 1 || !strings.Contains(badLastErr, "svc-27-bad") {
		t.Fatalf("expected svc-27-bad error_count=1 with service ID, got state=%q count=%d err=%q dbErr=%v", badState, badCount, badLastErr, err)
	}

	// Hit the per-item error cap (5) -> transitions to 'unconfirmed' with IDs in detail!
	for i := 2; i <= 5; i++ {
		if _, err := envDB.ExecContext(ctx, `UPDATE delivery_engineering_items SET due=clock_timestamp()-interval '1 second' WHERE run_id='run-27-bad' AND service='svc-27-bad'`); err != nil {
			t.Fatal(err)
		}
		if _, err := s.ProcessEngineering(ctx); err != nil {
			t.Fatalf("ProcessEngineering iteration %d: %v", i, err)
		}
	}
	var badDetail, badSvcStatus string
	if err := envDB.QueryRowContext(ctx, `SELECT i.state, i.error_count, i.detail, l.status
 FROM delivery_engineering_items i JOIN delivery_service_logs l ON l.id=i.service
 WHERE i.run_id='run-27-bad' AND i.service='svc-27-bad'`).Scan(&badState, &badCount, &badDetail, &badSvcStatus); err != nil {
		t.Fatal(err)
	}
	if badState != "unconfirmed" || badSvcStatus != "unconfirmed" || badCount != 5 || !strings.Contains(badDetail, "svc-27-bad") {
		t.Fatalf("expected svc-27-bad parked in unconfirmed after 5 errors, got state=%q svc=%q count=%d detail=%q", badState, badSvcStatus, badCount, badDetail)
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
		if _, err := runner.ProcessKindOnce(ctx, k.Name); err != nil {
			t.Errorf("scheduler kind %q failed on fresh DB: %v", k.Name, err)
		}
	}
}
