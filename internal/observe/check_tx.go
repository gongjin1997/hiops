package observe

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/recordformat"
	"hiops/internal/store"

	"github.com/lib/pq"
)

// LockNotificationCheck serializes subscription changes with check finalization
// and deletion, and verifies the check belongs to this environment.
func LockNotificationCheck(ctx context.Context, tx *sql.Tx, project, id string) error {
	var found bool
	return tx.QueryRowContext(ctx, `SELECT true FROM observe_checks WHERE project_id=$1 AND id=$2 FOR UPDATE`, project, id).Scan(&found)
}

// UpsertServiceChecksTx replaces the service-scoped check definitions for one service catalog item.
func UpsertServiceChecksTx(ctx context.Context, tx *sql.Tx, project, actor, serviceID string, defs []CheckDefinition) ([]CheckDefinition, error) {
	normalized := make([]CheckDefinition, 0, len(defs))
	keepIDs := make([]string, 0, len(defs))
	for _, def := range defs {
		def.ProjectID = project
		def.ScopeType = ScopeService
		def.ScopeID = serviceID
		if err := NormalizeAndValidateCheck(&def, true); err != nil {
			return nil, err
		}
		if def.ID == "" {
			def.ID = "chk_" + store.UID()[:16]
		}
		normalized = append(normalized, def)
		keepIDs = append(keepIDs, def.ID)
	}
	if len(keepIDs) == 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM observe_checks WHERE project_id=$1 AND scope_type=$2 AND scope_id=$3`, project, ScopeService, serviceID); err != nil {
			return nil, err
		}
		return []CheckDefinition{}, nil
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM observe_checks WHERE project_id=$1 AND scope_type=$2 AND scope_id=$3 AND NOT (id = ANY($4))`,
		project, ScopeService, serviceID, pq.Array(keepIDs)); err != nil {
		return nil, err
	}
	saved := make([]CheckDefinition, 0, len(normalized))
	for _, def := range normalized {
		cfgRaw, err := marshalCheckConfig(def.Config)
		if err != nil {
			return nil, err
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO observe_checks(
 id,project_id,scope_type,scope_id,stage,name,check_type,executor,status,config,
 startup_delay_seconds,attempts,interval_seconds,timeout_seconds,pass_threshold_percent,
 period_seconds,alert_after_failures,created_by,updated_by)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$18)
 ON CONFLICT(id) DO UPDATE SET
  scope_type=EXCLUDED.scope_type,
  scope_id=EXCLUDED.scope_id,
  stage=EXCLUDED.stage,
  name=EXCLUDED.name,
  check_type=EXCLUDED.check_type,
  executor=EXCLUDED.executor,
  status=EXCLUDED.status,
  config=EXCLUDED.config,
  startup_delay_seconds=EXCLUDED.startup_delay_seconds,
  attempts=EXCLUDED.attempts,
  interval_seconds=EXCLUDED.interval_seconds,
  timeout_seconds=EXCLUDED.timeout_seconds,
  pass_threshold_percent=EXCLUDED.pass_threshold_percent,
  period_seconds=EXCLUDED.period_seconds,
  alert_after_failures=EXCLUDED.alert_after_failures,
  updated_by=EXCLUDED.updated_by,
  updated_at=now()
 WHERE observe_checks.project_id=$2
 RETURNING consecutive_failures,last_verdict,last_run_at,created_by,created_at,updated_at`,
			def.ID, project, def.ScopeType, def.ScopeID, def.Stage, def.Name, def.CheckType, def.Executor, def.Status, cfgRaw,
			def.StartupDelaySeconds, def.Attempts, def.IntervalSeconds, def.TimeoutSeconds, def.PassThresholdPercent,
			def.PeriodSeconds, def.AlertAfterFailures, actor).Scan(
			&def.ConsecutiveFailures, &def.LastVerdict, &def.LastRunAt, &def.CreatedBy, &def.CreatedAt, &def.UpdatedAt)
		if err != nil {
			return nil, err
		}
		def.UpdatedBy = actor
		saved = append(saved, def)
	}
	return saved, nil
}

// CreateRunningCheckRunTx creates an in-progress observe_check_runs row.
func CreateRunningCheckRunTx(ctx context.Context, tx *sql.Tx, run CheckRun) (CheckRun, error) {
	if run.ID == "" {
		run.ID = "run_" + store.UID()[:16]
	}
	if run.StartedAt.IsZero() {
		run.StartedAt = time.Now()
	}
	if run.Status == "" {
		run.Status = "running"
	}
	var checkIDArg any
	if run.CheckID != "" {
		checkIDArg = run.CheckID
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO observe_check_runs(
 id,project_id,check_id,trigger_type,trigger_ref,status,total_items,passed_items,pass_rate,summary,started_by,started_at,finished_at)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
		run.ID, run.ProjectID, checkIDArg, run.TriggerType, run.TriggerRef, run.Status,
		run.TotalItems, run.PassedItems, run.PassRate, run.Summary, run.StartedBy, run.StartedAt, run.FinishedAt)
	// Manual platform and node trials share this insert. Audit the run once,
	// not each attempt, and never include the check configuration.
	if err == nil && run.TriggerType == TriggerManual && run.StartedBy != "" {
		err = audit.Record(ctx, tx, run.ProjectID, run.StartedBy, "observe.check.run", run.ID)
	}
	return run, err
}

// AppendCheckResultsTx writes all targets for an attempt together. The
// single-result path also serves platform checks.
func AppendCheckResultsTx(ctx context.Context, tx *sql.Tx, runID string, results []CheckResult) error {
	n := len(results)
	if n == 0 {
		return nil
	}
	const insert = `INSERT INTO observe_check_results(
 run_id,check_id,check_name,check_type,executor,target_host,attempt,verdict,duration_ms,status_code,message,detail,checked_at) `
	if n == 1 {
		r := &results[0]
		detail := prepareCheckResult(r, runID)
		return tx.QueryRowContext(ctx, insert+`VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13) RETURNING id`,
			runID, r.CheckID, r.CheckName, r.CheckType, r.Executor, r.TargetHost, r.Attempt, r.Verdict, r.DurationMS, r.StatusCode, r.Message, detail, r.CheckedAt).Scan(&r.ID)
	}
	ids, names, kinds := make(pq.StringArray, n), make(pq.StringArray, n), make(pq.StringArray, n)
	executors, hosts, verdicts := make(pq.StringArray, n), make(pq.StringArray, n), make(pq.StringArray, n)
	attempts, durations, codes := make(pq.Int64Array, n), make(pq.Int64Array, n), make(pq.Int64Array, n)
	messages, details, times := make(pq.StringArray, n), make(pq.StringArray, n), make(pq.StringArray, n)
	for i := range results {
		r := &results[i]
		details[i] = string(prepareCheckResult(r, runID))
		ids[i], names[i], kinds[i] = r.CheckID, r.CheckName, r.CheckType
		executors[i], hosts[i], verdicts[i] = r.Executor, r.TargetHost, r.Verdict
		attempts[i], durations[i], codes[i] = int64(r.Attempt), r.DurationMS, int64(r.StatusCode)
		messages[i], times[i] = r.Message, string(pq.FormatTimestamp(r.CheckedAt))
	}
	// The bigserial default assigns increasing IDs to the ordered input.
	// Sort the returned IDs explicitly. Concurrent jobs can create gaps.
	rows, err := tx.QueryContext(ctx, `WITH saved AS (`+insert+`
 SELECT $1,check_id,name,kind,executor,host,attempt,verdict,duration,code,message,detail,checked_at
 FROM unnest($2::text[],$3::text[],$4::text[],$5::text[],$6::text[],$7::int[],$8::text[],$9::bigint[],
   $10::int[],$11::text[],$12::jsonb[],$13::timestamptz[])
 WITH ORDINALITY AS r(check_id,name,kind,executor,host,attempt,verdict,duration,code,message,detail,checked_at,pos)
 ORDER BY pos RETURNING id)
 SELECT id FROM saved ORDER BY id`, runID, ids, names, kinds, executors, hosts, attempts, verdicts, durations, codes, messages, details, times)
	if err != nil {
		return err
	}
	defer rows.Close()
	saved := make([]int64, 0, n)
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		saved = append(saved, id)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(saved) != n {
		return errors.New("未能保存全部服务检查结果")
	}
	for i, id := range saved {
		results[i].ID = id
	}
	return nil
}

func prepareCheckResult(r *CheckResult, runID string) []byte {
	r.RunID = runID
	if r.CheckedAt.IsZero() {
		r.CheckedAt = time.Now()
	}
	if len(r.Detail) > 0 {
		if raw, err := json.Marshal(r.Detail); err == nil {
			return raw
		}
	}
	return []byte("{}")
}

// RecordCheckRunTx persists a completed run and its results in an existing transaction,
// rolls up check metrics, atomically updates consecutive failures, and syncs check incidents.
func RecordCheckRunTx(ctx context.Context, tx *sql.Tx, run CheckRun, defs []CheckDefinition) (CheckRun, error) {
	if run.ID == "" {
		run.ID = "run_" + store.UID()[:16]
	}
	if run.StartedAt.IsZero() {
		run.StartedAt = time.Now()
	}
	if run.FinishedAt == nil {
		now := time.Now()
		run.FinishedAt = &now
	}
	if _, err := CreateRunningCheckRunTx(ctx, tx, run); err != nil {
		return CheckRun{}, err
	}
	if err := AppendCheckResultsTx(ctx, tx, run.ID, run.Results); err != nil {
		return CheckRun{}, err
	}
	if err := recordCheckRunMetricsTx(ctx, tx, run); err != nil {
		return CheckRun{}, err
	}
	if err := updateChecksAfterRunTx(ctx, tx, run, defs); err != nil {
		return CheckRun{}, err
	}
	return run, nil
}

// FinalizeCheckRunTx loads all results recorded for runID, evaluates per-check and overall status,
// updates observe_check_runs, observe_checks, and ops_incidents, and returns the finalized CheckRun.
func FinalizeCheckRunTx(ctx context.Context, tx *sql.Tx, project, runID string, defs []CheckDefinition) (CheckRun, error) {
	var run CheckRun
	var finished sql.NullTime
	err := tx.QueryRowContext(ctx, `SELECT id,project_id,coalesce(check_id,''),trigger_type,trigger_ref,status,
 total_items,passed_items,pass_rate,summary,started_by,started_at,finished_at
 FROM observe_check_runs WHERE project_id=$1 AND id=$2 FOR UPDATE`, project, runID).Scan(
		&run.ID, &run.ProjectID, &run.CheckID, &run.TriggerType, &run.TriggerRef, &run.Status,
		&run.TotalItems, &run.PassedItems, &run.PassRate, &run.Summary, &run.StartedBy, &run.StartedAt, &finished)
	if err != nil {
		return CheckRun{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,run_id,check_id,check_name,check_type,executor,target_host,attempt,verdict,duration_ms,status_code,message,detail,checked_at
 FROM observe_check_results WHERE run_id=$1 ORDER BY id ASC`, run.ID)
	if err != nil {
		return CheckRun{}, err
	}
	defer rows.Close()
	run.Results = []CheckResult{}
	for rows.Next() {
		var res CheckResult
		var detailRaw []byte
		if err = rows.Scan(&res.ID, &res.RunID, &res.CheckID, &res.CheckName, &res.CheckType, &res.Executor, &res.TargetHost,
			&res.Attempt, &res.Verdict, &res.DurationMS, &res.StatusCode, &res.Message, &detailRaw, &res.CheckedAt); err != nil {
			return CheckRun{}, err
		}
		if len(detailRaw) > 0 {
			_ = json.Unmarshal(detailRaw, &res.Detail)
		}
		run.Results = append(run.Results, res)
	}
	if err = rows.Err(); err != nil {
		return CheckRun{}, err
	}

	byCheck := make(map[string][]CheckResult)
	order := make([]string, 0, len(defs))
	seen := make(map[string]bool)
	defByID := make(map[string]CheckDefinition, len(defs))
	for _, d := range defs {
		defByID[d.ID] = d
		if !seen[d.ID] {
			seen[d.ID] = true
			order = append(order, d.ID)
		}
	}
	for _, r := range run.Results {
		key := r.CheckID
		if key == "" {
			key = r.CheckName
		}
		byCheck[key] = append(byCheck[key], r)
		if !seen[key] {
			seen[key] = true
			order = append(order, key)
		}
	}
	itemVerdicts := make([]string, 0, len(order))
	for _, id := range order {
		items := byCheck[id]
		if len(items) == 0 {
			continue
		}
		threshold := 100
		if d, ok := defByID[id]; ok && d.PassThresholdPercent > 0 {
			threshold = d.PassThresholdPercent
		}
		itemVerdicts = append(itemVerdicts, EvaluateAttempts(items, threshold).Verdict)
	}
	overall := EvaluateRun(itemVerdicts, 100)
	now := time.Now()
	run.Status = overall.Verdict
	run.TotalItems = overall.TotalItems
	run.PassedItems = overall.PassedItems
	run.PassRate = overall.PassRate
	run.Summary = overall.Summary
	run.FinishedAt = &now

	if _, err = tx.ExecContext(ctx, `UPDATE observe_check_runs SET status=$3,total_items=$4,passed_items=$5,pass_rate=$6,summary=$7,finished_at=$8
 WHERE project_id=$1 AND id=$2`, project, run.ID, run.Status, run.TotalItems, run.PassedItems, run.PassRate, run.Summary, now); err != nil {
		return CheckRun{}, err
	}
	if err = recordCheckRunMetricsTx(ctx, tx, run); err != nil {
		return CheckRun{}, err
	}
	if err = updateChecksAfterRunTx(ctx, tx, run, defs); err != nil {
		return CheckRun{}, err
	}
	return run, nil
}

func updateChecksAfterRunTx(ctx context.Context, tx *sql.Tx, run CheckRun, defs []CheckDefinition) error {
	if len(defs) == 0 || run.FinishedAt == nil {
		return nil
	}
	byCheck := make(map[string][]CheckResult, len(defs))
	for _, r := range run.Results {
		if r.CheckID != "" {
			byCheck[r.CheckID] = append(byCheck[r.CheckID], r)
		}
	}
	for _, def := range defs {
		if def.ID == "" {
			continue
		}
		verdict := run.Status
		if items := byCheck[def.ID]; len(items) > 0 {
			verdict = EvaluateAttempts(items, def.PassThresholdPercent).Verdict
		}
		// Atomic SQL update avoids lost increments under concurrent check executions (Audit 5.1 #5).
		var failures int
		err := tx.QueryRowContext(ctx, `UPDATE observe_checks
SET consecutive_failures = CASE
      WHEN $3 = 'passed' THEN 0
      WHEN $3 IN ('failed', 'timeout') THEN consecutive_failures + 1
      ELSE consecutive_failures
    END,
    last_verdict = $3,
    last_run_at = $4,
    updated_at = now()
WHERE project_id = $1 AND id = $2
RETURNING consecutive_failures`,
			run.ProjectID, def.ID, verdict, *run.FinishedAt).Scan(&failures)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if err := syncCheckIncident(ctx, tx, def, verdict, failures); err != nil {
			return err
		}
	}
	return nil
}

// MigrateLegacyServiceChecksTx migrates legacy external probe and script test configurations
// on legacy_deploy_service_list into observe_checks rows idempotently (方案 5.1).
// External probe rows become platform HTTP checks with empty URL and status='pending_config';
// SCRIPT rows become node script checks referencing test_script_id.
func MigrateLegacyServiceChecksTx(ctx context.Context, tx *sql.Tx, project, actor string) (int, error) {
	var hasCatalog, hasChecks bool
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass('delivery_services') IS NOT NULL, to_regclass('observe_checks') IS NOT NULL`).Scan(&hasCatalog, &hasChecks); err != nil {
		return 0, err
	}
	if !hasCatalog || !hasChecks {
		return 0, nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT id, service_name, coalesce(test_type,''), coalesce(test_script_id,''),
 coalesce(start_delay,0), coalesce(start_interval,5), coalesce(start_timeout,10),
 coalesce(test_delay,0), coalesce(test_interval,5), coalesce(test_maxtime,1)
 FROM delivery_services WHERE coalesce(test_type,'') <> '' ORDER BY id ASC`)
	if err != nil {
		return 0, err
	}
	type legacyRow struct {
		id, name, testType, scriptID     string
		startDelay, startInt, startTO    int
		testDelay, testInt, testAttempts int
	}
	var pending []legacyRow
	for rows.Next() {
		var r legacyRow
		if err = rows.Scan(&r.id, &r.name, &r.testType, &r.scriptID, &r.startDelay, &r.startInt, &r.startTO, &r.testDelay, &r.testInt, &r.testAttempts); err != nil {
			rows.Close()
			return 0, err
		}
		pending = append(pending, r)
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	clamp := func(v, lo, hi int) int {
		if v < lo {
			return lo
		}
		if v > hi {
			return hi
		}
		return v
	}

	created := 0
	for _, r := range pending {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM observe_checks WHERE project_id=$1 AND scope_type=$2 AND scope_id=$3)`,
			project, ScopeService, r.id).Scan(&exists); err != nil {
			return created, err
		}
		if exists {
			continue
		}
		var defs []CheckDefinition
		upper := strings.ToUpper(r.testType)
		if strings.Contains(upper, httpx.LegacyProbeType) || strings.Contains(upper, recordformat.V1().Execution.Probe) {
			defs = append(defs, CheckDefinition{
				ProjectID:            project,
				ScopeType:            ScopeService,
				ScopeID:              r.id,
				Stage:                "start",
				Name:                 r.name + "启动检查",
				CheckType:            CheckTypeHTTP,
				Executor:             ExecutorPlatform,
				Status:               CheckStatusPendingConfig,
				Config:               CheckConfig{Method: "GET", URL: ""},
				StartupDelaySeconds:  clamp(r.startDelay, 0, 3600),
				Attempts:             1,
				IntervalSeconds:      clamp(r.startInt, 0, 300),
				TimeoutSeconds:       clamp(r.startTO, 1, 120),
				PassThresholdPercent: 100,
			}, CheckDefinition{
				ProjectID:            project,
				ScopeType:            ScopeService,
				ScopeID:              r.id,
				Stage:                "test",
				Name:                 r.name + "调测检查",
				CheckType:            CheckTypeHTTP,
				Executor:             ExecutorPlatform,
				Status:               CheckStatusPendingConfig,
				Config:               CheckConfig{Method: "GET", URL: ""},
				StartupDelaySeconds:  clamp(r.testDelay, 0, 3600),
				Attempts:             clamp(r.testAttempts, 1, 20),
				IntervalSeconds:      clamp(r.testInt, 0, 300),
				TimeoutSeconds:       10,
				PassThresholdPercent: 100,
			})
		}
		if strings.Contains(upper, "SCRIPT") {
			status := CheckStatusActive
			if strings.TrimSpace(r.scriptID) == "" {
				status = CheckStatusPendingConfig
			}
			defs = append(defs, CheckDefinition{
				ProjectID:            project,
				ScopeType:            ScopeService,
				ScopeID:              r.id,
				Stage:                "test",
				Name:                 r.name + "脚本检查",
				CheckType:            CheckTypeScript,
				Executor:             ExecutorNode,
				Status:               status,
				Config:               CheckConfig{ScriptID: strings.TrimSpace(r.scriptID)},
				StartupDelaySeconds:  clamp(r.testDelay, 0, 3600),
				Attempts:             clamp(r.testAttempts, 1, 20),
				IntervalSeconds:      clamp(r.testInt, 0, 300),
				TimeoutSeconds:       30,
				PassThresholdPercent: 100,
			})
		}
		if len(defs) > 0 {
			saved, err := UpsertServiceChecksTx(ctx, tx, project, actor, r.id, defs)
			if err != nil {
				return created, err
			}
			created += len(saved)
		}
	}
	return created, nil
}
