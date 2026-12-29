package observe

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"hiops/internal/audit"
	"hiops/internal/store"

	"github.com/lib/pq"
)

// LockNotificationCheck serializes subscription changes with check finalization
// and deletion, and verifies the check belongs to this environment.
func LockNotificationCheck(ctx context.Context, tx *sql.Tx, project, id string) error {
	var found bool
	return tx.QueryRowContext(ctx, `SELECT true FROM observe_checks WHERE environment_id=$1 AND id=$2 FOR UPDATE`, project, id).Scan(&found)
}

// CreateCheckRunTx 登记一次运行。节点回执分批写入，平台检查可直接登记终态。
func CreateCheckRunTx(ctx context.Context, tx *sql.Tx, run CheckRun) (CheckRun, error) {
	if run.ID == "" {
		run.ID = "run_" + store.UID()[:16]
	}
	if run.StartedAt.IsZero() {
		run.StartedAt = time.Now()
	}
	if run.Status == "" {
		run.Status = "running"
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO observe_check_runs(
 id,environment_id,check_id,trigger_type,trigger_ref,status,total_items,passed_items,pass_rate,summary,started_by,started_at,finished_at)
 VALUES($1,$2,NULLIF($3,''),$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
		run.ID, run.EnvID, run.CheckID, run.TriggerType, run.TriggerRef, run.Status,
		run.TotalItems, run.PassedItems, run.PassRate, run.Summary, run.StartedBy, run.StartedAt, run.FinishedAt)
	// Manual platform and node trials share this insert. Audit the run once,
	// not each attempt, and never include the check configuration.
	if err == nil && run.TriggerType == TriggerManual && run.StartedBy != "" {
		err = audit.Record(ctx, tx, run.EnvID, run.StartedBy, "observe.check.run", run.ID)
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

func recordCheckRunTx(ctx context.Context, tx *sql.Tx, run CheckRun, def CheckDefinition) (CheckRun, error) {
	if run.FinishedAt == nil {
		return CheckRun{}, errors.New("服务检查缺少结束时间")
	}
	run, err := CreateCheckRunTx(ctx, tx, run)
	if err != nil {
		return CheckRun{}, err
	}
	if err := AppendCheckResultsTx(ctx, tx, run.ID, run.Results); err != nil {
		return CheckRun{}, err
	}
	return run, settleCheckTx(ctx, tx, run, def)
}

// FinalizeCheckRunTx 只结算一项检查。目标和尝试共用平台侧的通过率阈值。
// 重复收尾返回已落库的判定，不能二次写指标、累计失败或重复触发告警。
func FinalizeCheckRunTx(ctx context.Context, tx *sql.Tx, project, runID string, def CheckDefinition) (CheckRun, error) {
	var run CheckRun
	if err := readCheckRun(ctx, tx, project, runID, true, &run); err != nil {
		return CheckRun{}, err
	}
	if run.Status != "running" {
		return run, nil
	}
	for _, res := range run.Results {
		if res.CheckID != def.ID {
			return CheckRun{}, errors.New("服务检查结果不属于当前检查项")
		}
	}
	eval := EvaluateAttempts(run.Results, def.PassThresholdPercent)
	run.Status = eval.Verdict
	run.TotalItems = eval.TotalItems
	run.PassedItems = eval.PassedItems
	run.PassRate = eval.PassRate
	run.Summary = eval.Summary
	if err := tx.QueryRowContext(ctx, `UPDATE observe_check_runs SET status=$3,total_items=$4,passed_items=$5,pass_rate=$6,summary=$7,finished_at=clock_timestamp()
 WHERE environment_id=$1 AND id=$2 RETURNING finished_at`, project, run.ID, run.Status, run.TotalItems, run.PassedItems, run.PassRate, run.Summary).Scan(&run.FinishedAt); err != nil {
		return CheckRun{}, err
	}
	return run, settleCheckTx(ctx, tx, run, def)
}

func settleCheckTx(ctx context.Context, tx *sql.Tx, run CheckRun, def CheckDefinition) error {
	// 删除检查项会将存量运行的外键置空。只保留明细，不再推进检查状态。
	if run.CheckID == "" {
		return nil
	}
	if run.CheckID != def.ID {
		return errors.New("服务检查运行不属于当前检查项")
	}
	if err := recordCheckRunMetricsTx(ctx, tx, run, def.Name); err != nil {
		return err
	}
	verdict := run.Status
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
WHERE environment_id = $1 AND id = $2
RETURNING consecutive_failures`,
		run.EnvID, def.ID, verdict, *run.FinishedAt).Scan(&failures)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return syncCheckIncident(ctx, tx, def, verdict, failures)
}
