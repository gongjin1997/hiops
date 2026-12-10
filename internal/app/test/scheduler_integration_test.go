package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/approval"
	"hiops/internal/delivery"
	"hiops/internal/delivery/engineering"
	"hiops/internal/observe"
	"hiops/internal/scheduler"
	"hiops/internal/store"
)

func TestPeriodicServiceCheckExecutionMetricsAndIncidentAlertPostgres(t *testing.T) {
	ctx := t.Context()
	db := openTestDB(t)
	s, err := app.New(ctx, db, app.Options{
		AdminPassword: "Sched-Periodic!2026",
		Delivery:      delivery.Options{CredentialKey: strings.Repeat("51", 32)},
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
		"outboundStrict":    false,
		"outboundAllowlist": []string{},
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
	n, err := s.ProcessPeriodicChecks(ctx)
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
	n, err = s.ProcessPeriodicChecks(ctx)
	if err != nil || n != 1 {
		t.Fatalf("periodic run #2: n=%d err=%v", n, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT consecutive_failures FROM observe_checks WHERE id=$1`, created.ID).Scan(&consec); err != nil || consec != 2 {
		t.Fatalf("after run #2: consec=%d err=%v, want 2", consec, err)
	}

	// Incident must be open and MUST stay open across SyncIncidents sweep.
	if err := s.SyncIncidents(ctx, "main"); err != nil {
		t.Fatal(err)
	}
	var incState string
	if err := db.QueryRowContext(ctx, `SELECT state FROM ops_incidents WHERE project_id='main' AND kind='service_check' AND source_id=$1`, created.ID).Scan(&incState); err != nil || incState != "open" {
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
	n, err = s.ProcessPeriodicChecks(ctx)
	if err != nil || n != 1 {
		t.Fatalf("periodic run #3: n=%d err=%v", n, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT consecutive_failures, last_verdict FROM observe_checks WHERE id=$1`, created.ID).Scan(&consec, &lastVerdict); err != nil || consec != 0 || lastVerdict != observe.VerdictPassed {
		t.Fatalf("after recovery: consec=%d verdict=%q err=%v", consec, lastVerdict, err)
	}
	if err := db.QueryRowContext(ctx, `SELECT state FROM ops_incidents WHERE project_id='main' AND kind='service_check' AND source_id=$1`, created.ID).Scan(&incState); err != nil || incState != "resolved" {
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
	s, err := app.New(ctx, db, app.Options{
		AdminPassword: "Sched-Eng!2026",
		Delivery:      delivery.Options{CredentialKey: strings.Repeat("52", 32)},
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

	h := s.Handler(nil)
	admin := identityCookie(identityRequest(t, h, http.MethodPost, "/api/v1/login", map[string]string{
		"username": "admin", "password": "Sched-Eng!2026",
	}, nil, http.StatusOK, nil))
	identityRequest(t, h, http.MethodPut, "/api/v1/system/settings/security", map[string]any{
		"outboundStrict":    false,
		"outboundAllowlist": []string{},
	}, admin, http.StatusOK, nil)

	// Seed two separate engineering projects in the SAME environment ("main").
	if _, err := db.ExecContext(ctx, `
INSERT INTO legacy_deploy_project(id, name, version) VALUES
 ('eng-slow-p', '慢检查工程', '1.0.0'),
 ('eng-fast-p', '快推进工程', '1.0.0');
INSERT INTO legacy_deploy_service_log(id, project_id, app_id, service_id, service_name, deploy_type, deploy_level, batch_id, stage, status, start_result, dialing_test) VALUES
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
		_ = db.QueryRowContext(ctx, `SELECT status FROM legacy_deploy_service_log WHERE id='svc-fast'`).Scan(&fastStatus)
		_ = db.QueryRowContext(ctx, `SELECT status FROM legacy_deploy_service_log WHERE id='svc-slow'`).Scan(&slowStatus)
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
	if err := db.QueryRowContext(ctx, `SELECT status, start_result FROM legacy_deploy_service_log WHERE id='svc-slow'`).Scan(&slowStatus, &slowDoc); err != nil {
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
	s, err := app.New(ctx, db, app.Options{
		AdminPassword: "Sched-Ops!2026",
		Delivery:      delivery.Options{CredentialKey: credKey},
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

	identityRequest(t, h, http.MethodPut, "/api/v1/environments/main/approval-channels", map[string]any{
		"items": []map[string]any{
			{"id": "ch-crash", "kind": "webhook", "name": "崩溃核对通道", "target": publicURL + "/hook", "enabled": true},
		},
	}, admin, http.StatusOK, nil)

	// Enqueue one approval webhook delivery.
	identityRequest(t, h, http.MethodPost, "/api/v1/environments/main/approvals/operation-risk", map[string]any{
		"operation": "command.run", "resource": "host-crash-01", "reason": "测试进程崩溃不重发",
	}, admin, http.StatusCreated, nil)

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
	worked, err := s.ProcessPendingApprovalWebhook(ctx)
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
	if worked, err := s.ProcessMaintenanceOnce(ctx); err != nil || !worked {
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
