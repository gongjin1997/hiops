package retention

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/software"
)

// PurgeRecord summarizes one completed retention purge operation.
type PurgeRecord struct {
	Scope     string    `json:"scope"`
	Env       string    `json:"env,omitempty"`
	Table     string    `json:"table"`
	Partition string    `json:"partition,omitempty"`
	Cutoff    time.Time `json:"cutoff"`
	Rows      int64     `json:"rows"`
	Batches   int       `json:"batches"`
	Digest    string    `json:"digest,omitempty"`
}

// PurgeReport collects all retention purge records produced during one run.
type PurgeReport struct {
	ExecutedAt time.Time     `json:"executedAt"`
	Records    []PurgeRecord `json:"records"`
}

// PurgePlatform enforces retention across control-plane tables:
//   - unified audit partitions (audit_platform_logs, audit_env_events, >=180 days)
//   - service check runs & results (observe_check_runs cascades to observe_check_results) + observe_check_minute_stats
//   - terminal notification deliveries, preserving each current channel test
//   - control-plane in-app notifications (approval_notifications)
//
// Every non-empty purge runs in short non-blocking batches (FOR UPDATE SKIP LOCKED)
// or per-partition drop transactions and leaves a signed platform audit record.
func PurgePlatform(ctx context.Context, db *sql.DB, policy Policy, now time.Time, batchSize int) (PurgeReport, error) {
	if err := Validate(policy); err != nil {
		return PurgeReport{}, err
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if batchSize <= 0 || batchSize > 5000 {
		batchSize = DefaultPurgeBatchSize
	}

	report := PurgeReport{ExecutedAt: now, Records: []PurgeRecord{}}
	var errs []error

	// 1. Monthly partitioned unified audit logs (each dropped partition audits itself atomically).
	auditRes, err := auditpkg.PurgeExpiredAuditPartitions(ctx, db, policy.AuditRetentionDays, now)
	if err != nil {
		errs = append(errs, fmt.Errorf("审计分区清理: %w", err))
	} else {
		cutoff := now.AddDate(0, 0, -policy.AuditRetentionDays)
		for _, part := range auditRes.Records {
			report.Records = append(report.Records, PurgeRecord{
				Scope:     "platform",
				Table:     part.Table,
				Partition: part.Partition,
				Cutoff:    cutoff,
				Rows:      part.RowCount,
				Batches:   1,
				Digest:    part.Digest,
			})
		}
	}

	// 2. Service check runs (cascades to observe_check_results) & minute metrics.
	checkCutoff := now.AddDate(0, 0, -policy.CheckRunDays)
	if rec, err := purgeBatchedControl(ctx, db, "observe_check_runs", checkCutoff, batchSize,
		`DELETE FROM observe_check_runs t WHERE ctid IN (
  SELECT ctid FROM observe_check_runs
  WHERE finished_at IS NOT NULL AND finished_at < $1
  ORDER BY finished_at ASC, id ASC
  LIMIT $2 FOR UPDATE SKIP LOCKED
) RETURNING row_to_json(t)::text`); err != nil {
		errs = append(errs, fmt.Errorf("服务检查运行记录清理: %w", err))
	} else if rec.Rows > 0 {
		report.Records = append(report.Records, rec)
	}
	if rec, err := purgeBatchedControl(ctx, db, "observe_check_minute_stats", checkCutoff, batchSize,
		`DELETE FROM observe_check_minute_stats t WHERE ctid IN (
  SELECT ctid FROM observe_check_minute_stats
  WHERE minute < $1
  ORDER BY minute ASC
  LIMIT $2 FOR UPDATE SKIP LOCKED
) RETURNING row_to_json(t)::text`); err != nil {
		errs = append(errs, fmt.Errorf("服务检查指标清理: %w", err))
	} else if rec.Rows > 0 {
		report.Records = append(report.Records, rec)
	}

	// 3. Retain the current channel test until it is superseded or reconfigured.
	webhookCutoff := now.AddDate(0, 0, -policy.WebhookDeliveryDays)
	if rec, err := purgeBatchedControl(ctx, db, "notification_deliveries", webhookCutoff, batchSize,
		`DELETE FROM notification_deliveries t WHERE seq IN (
 SELECT d.seq FROM notification_deliveries d
 WHERE d.status<>'pending' AND d.finished_at<$1
 AND (d.purpose<>'test' OR NOT EXISTS(
 SELECT 1 FROM notification_channels c WHERE (c.id,c.revision)=(d.channel_id,d.channel_revision)
 AND d.seq=(SELECT max(latest.seq) FROM notification_deliveries latest
 WHERE latest.channel_id=c.id AND latest.channel_revision=c.revision AND latest.purpose='test')))
 ORDER BY d.finished_at,d.seq LIMIT $2 FOR UPDATE OF d SKIP LOCKED
 ) RETURNING row_to_json(t)::text`); err != nil {
		errs = append(errs, fmt.Errorf("通知投递记录清理: %w", err))
	} else if rec.Rows > 0 {
		report.Records = append(report.Records, rec)
	}

	// 3b. F-12/P-15: execution and delivery event logs. Events of a kernel run
	// finished before the execution-log window, and of a delivery project that
	// was accepted or abandoned before it, go; the runs, plan items and
	// acceptance reports themselves stay.
	logCutoff := now.AddDate(0, 0, -policy.ExecutionLogDays)
	if rec, err := purgeBatchedControl(ctx, db, "exec_events", logCutoff, batchSize,
		`DELETE FROM exec_events t WHERE seq IN (
  SELECT e.seq FROM exec_events e JOIN exec_runs r ON r.id=e.run_id
  WHERE r.finished_at IS NOT NULL AND r.finished_at < $1
  ORDER BY e.seq ASC
  LIMIT $2 FOR UPDATE OF e SKIP LOCKED
) RETURNING row_to_json(t)::text`); err != nil {
		errs = append(errs, fmt.Errorf("执行事件清理: %w", err))
	} else if rec.Rows > 0 {
		report.Records = append(report.Records, rec)
	}
	if rec, err := purgeBatchedControl(ctx, db, "delivery_v2_events", logCutoff, batchSize,
		`DELETE FROM delivery_v2_events t WHERE seq IN (
  SELECT e.seq FROM delivery_v2_events e JOIN delivery_v2_projects p ON p.id=e.project_id
  WHERE p.status IN ('accepted','abandoned') AND p.finished_at IS NOT NULL AND p.finished_at < $1
  ORDER BY e.seq ASC
  LIMIT $2 FOR UPDATE OF e SKIP LOCKED
) RETURNING row_to_json(t)::text`); err != nil {
		errs = append(errs, fmt.Errorf("交付工程事件清理: %w", err))
	} else if rec.Rows > 0 {
		report.Records = append(report.Records, rec)
	}

	// 4. Control-plane in-app notifications.
	notifCutoff := now.AddDate(0, 0, -policy.NotificationDays)
	if rec, err := purgeBatchedControl(ctx, db, "approval_notifications", notifCutoff, batchSize,
		`DELETE FROM approval_notifications t WHERE ctid IN (
  SELECT ctid FROM approval_notifications
  WHERE created_at < $1
  ORDER BY created_at ASC, id ASC
  LIMIT $2 FOR UPDATE SKIP LOCKED
) RETURNING row_to_json(t)::text`); err != nil {
		errs = append(errs, fmt.Errorf("审批站内通知清理: %w", err))
	} else if rec.Rows > 0 {
		report.Records = append(report.Records, rec)
	}

	return report, errors.Join(errs...)
}

// PurgeEnvironment enforces retention across one business environment's schema:
//   - execution logs (ops_job_log_t, ops_task_log_t)
//   - API gateway call logs (gateway_calls)
//   - asset collection snapshots (cmdb_inventory_snapshots, preserving each node's latest snapshot)
//   - abandoned incomplete manual upload sessions (manual upload table, cascades to parts)
//   - environment notifications (foundation_notify_message)
//
// Each non-empty batch runs in a short transaction and writes a signed platform
// audit record to controlDB recording the scope, environment, table, row count, and digest.
func PurgeEnvironment(ctx context.Context, controlDB, envDB *sql.DB, envID string, policy Policy, now time.Time, batchSize int) ([]PurgeRecord, error) {
	if err := Validate(policy); err != nil {
		return nil, err
	}
	if controlDB == nil || envDB == nil {
		return nil, errors.New("数据库连接为空")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	} else {
		now = now.UTC()
	}
	if batchSize <= 0 || batchSize > 5000 {
		batchSize = DefaultPurgeBatchSize
	}

	var records []PurgeRecord
	var errs []error
	manualTable := ManualUploadTable()

	targets := []struct {
		label  string
		table  string
		cutoff time.Time
		query  string
	}{
		{
			label:  "作业执行日志清理",
			table:  "ops_job_logs",
			cutoff: now.AddDate(0, 0, -policy.ExecutionLogDays),
			query: `DELETE FROM ops_job_logs t WHERE ctid IN (
  SELECT ctid FROM ops_job_logs
  WHERE created_date IS NOT NULL AND created_date < ($1::timestamptz AT TIME ZONE current_setting('TIMEZONE'))
  ORDER BY created_date ASC, id ASC
  LIMIT $2 FOR UPDATE SKIP LOCKED
) RETURNING row_to_json(t)::text`,
		},
		{
			label:  "任务执行日志清理",
			table:  "ops_task_logs",
			cutoff: now.AddDate(0, 0, -policy.ExecutionLogDays),
			query: `DELETE FROM ops_task_logs t WHERE ctid IN (
  SELECT ctid FROM ops_task_logs
  WHERE created_date IS NOT NULL AND created_date < ($1::timestamptz AT TIME ZONE current_setting('TIMEZONE'))
  ORDER BY created_date ASC, id ASC
  LIMIT $2 FOR UPDATE SKIP LOCKED
) RETURNING row_to_json(t)::text`,
		},
		{
			label:  "接口调用记录清理",
			table:  "gateway_calls",
			cutoff: now.AddDate(0, 0, -policy.GatewayCallDays),
			query: `DELETE FROM gateway_calls t WHERE ctid IN (
  SELECT ctid FROM gateway_calls
  WHERE created_at < $1
  ORDER BY created_at ASC, id ASC
  LIMIT $2 FOR UPDATE SKIP LOCKED
) RETURNING row_to_json(t)::text`,
		},
		{
			label:  "资产采集快照清理",
			table:  "cmdb_inventory_snapshots",
			cutoff: now.AddDate(0, 0, -policy.InventorySnapshotDays),
			query: `DELETE FROM cmdb_inventory_snapshots t WHERE ctid IN (
  SELECT s.ctid FROM cmdb_inventory_snapshots s
  WHERE s.observed_at < $1
    AND EXISTS (
      SELECT 1 FROM cmdb_inventory_snapshots newer
      WHERE newer.node_id = s.node_id
        AND (newer.observed_at > s.observed_at OR (newer.observed_at = s.observed_at AND newer.id > s.id))
    )
  ORDER BY s.observed_at ASC, s.id ASC
  LIMIT $2 FOR UPDATE SKIP LOCKED
) RETURNING row_to_json(t)::text`,
		},
		{
			label:  "未完成手工上传分片清理",
			table:  manualTable,
			cutoff: now.Add(-time.Duration(policy.ManualUploadTimeoutHours) * time.Hour),
			query: `DELETE FROM ` + manualTable + ` t WHERE ctid IN (
  SELECT ctid FROM ` + manualTable + `
  WHERE record_id IS NULL AND updated_at < $1
  ORDER BY updated_at ASC
  LIMIT $2 FOR UPDATE SKIP LOCKED
) RETURNING row_to_json(t)::text`,
		},
	}

	for _, tgt := range targets {
		if ctx.Err() != nil {
			errs = append(errs, ctx.Err())
			break
		}
		var rec PurgeRecord
		var err error
		if tgt.table == manualTable {
			rec, err = purgeBatchedManualUploads(ctx, controlDB, envDB, envID, tgt.table, tgt.cutoff, batchSize)
		} else {
			rec, err = purgeBatchedEnv(ctx, controlDB, envDB, envID, tgt.table, tgt.cutoff, batchSize, tgt.query)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s(%s): %w", tgt.label, envID, err))
			continue
		}
		if rec.Rows > 0 {
			records = append(records, rec)
		}
	}
	return records, errors.Join(errs...)
}

func purgeBatchedControl(ctx context.Context, db *sql.DB, table string, cutoff time.Time, batch int, query string) (PurgeRecord, error) {
	rec := PurgeRecord{Scope: "platform", Table: table, Cutoff: cutoff}
	overall := sha256.New()
	for {
		if ctx.Err() != nil {
			return rec, ctx.Err()
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return rec, err
		}
		n, digest, err := streamDeleteDigest(ctx, tx, query, cutoff, batch)
		if err != nil {
			_ = tx.Rollback()
			return rec, err
		}
		if n == 0 {
			_ = tx.Rollback()
			break
		}
		rec.Batches++
		rec.Rows += n
		overall.Write([]byte(digest))
		overall.Write([]byte{'\n'})
		if err := recordPurgeAuditTx(ctx, tx, "platform", "", table, cutoff, n, rec.Batches, digest); err != nil {
			_ = tx.Rollback()
			return rec, err
		}
		if err := tx.Commit(); err != nil {
			return rec, err
		}
		if n < int64(batch) {
			break
		}
	}
	if rec.Rows > 0 {
		rec.Digest = hex.EncodeToString(overall.Sum(nil))
	}
	return rec, nil
}

func purgeBatchedEnv(ctx context.Context, controlDB, envDB *sql.DB, envID, table string, cutoff time.Time, batch int, query string) (PurgeRecord, error) {
	rec := PurgeRecord{Scope: "environment", Env: envID, Table: table, Cutoff: cutoff}
	overall := sha256.New()
	sameDB := controlDB == envDB
	for {
		if ctx.Err() != nil {
			return rec, ctx.Err()
		}
		tx, err := envDB.BeginTx(ctx, nil)
		if err != nil {
			return rec, err
		}
		n, digest, err := streamDeleteDigest(ctx, tx, query, cutoff, batch)
		if err != nil {
			_ = tx.Rollback()
			return rec, err
		}
		if n == 0 {
			_ = tx.Rollback()
			break
		}
		rec.Batches++
		rec.Rows += n
		overall.Write([]byte(digest))
		overall.Write([]byte{'\n'})
		if sameDB {
			if err := recordPurgeAuditTx(ctx, tx, "environment", envID, table, cutoff, n, rec.Batches, digest); err != nil {
				_ = tx.Rollback()
				return rec, err
			}
			if err := tx.Commit(); err != nil {
				return rec, err
			}
		} else {
			if err := recordSplitDBPurgeAudit(ctx, controlDB, "retention.purge.start", "environment", envID, table, cutoff, n, rec.Batches, digest); err != nil {
				_ = tx.Rollback()
				return rec, err
			}
			if err := tx.Commit(); err != nil {
				return rec, err
			}
			if err := recordSplitDBPurgeAudit(ctx, controlDB, "retention.purge", "environment", envID, table, cutoff, n, rec.Batches, digest); err != nil {
				return rec, err
			}
		}
		if n < int64(batch) {
			break
		}
	}
	if rec.Rows > 0 {
		rec.Digest = hex.EncodeToString(overall.Sum(nil))
	}
	return rec, nil
}

func purgeBatchedManualUploads(ctx context.Context, controlDB, envDB *sql.DB, envID, table string, cutoff time.Time, batch int) (PurgeRecord, error) {
	rec := PurgeRecord{Scope: "environment", Env: envID, Table: table, Cutoff: cutoff}
	overall := sha256.New()
	sameDB := controlDB == envDB
	partTable := "delivery_manual_parts"

	var hasStagePath bool
	_ = envDB.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM information_schema.columns
 WHERE table_schema = current_schema() AND table_name = $1 AND column_name = 'stage_path'
)`, partTable).Scan(&hasStagePath)

	for {
		if ctx.Err() != nil {
			return rec, ctx.Err()
		}
		tx, err := envDB.BeginTx(ctx, nil)
		if err != nil {
			return rec, err
		}
		type expiredSession struct {
			app, actor, token string
		}
		var stagePaths []string
		if hasStagePath {
			pRows, pErr := tx.QueryContext(ctx, `SELECT p.stage_path
FROM `+partTable+` p
JOIN (
  SELECT app, actor, token FROM `+table+`
  WHERE record_id IS NULL AND updated_at < $1
  ORDER BY updated_at ASC
  LIMIT $2 FOR UPDATE SKIP LOCKED
) expired USING (app, actor, token)
WHERE p.stage_path <> ''`, cutoff, batch)
			if pErr != nil {
				_ = tx.Rollback()
				return rec, pErr
			}
			for pRows.Next() {
				var sp string
				if err := pRows.Scan(&sp); err != nil {
					pRows.Close()
					_ = tx.Rollback()
					return rec, err
				}
				stagePaths = append(stagePaths, sp)
			}
			if err := pRows.Err(); err != nil {
				pRows.Close()
				_ = tx.Rollback()
				return rec, err
			}
			pRows.Close()
		}
		rows, err := tx.QueryContext(ctx, `DELETE FROM `+table+` t WHERE ctid IN (
  SELECT ctid FROM `+table+`
  WHERE record_id IS NULL AND updated_at < $1
  ORDER BY updated_at ASC
  LIMIT $2 FOR UPDATE SKIP LOCKED
) RETURNING app, actor, token, row_to_json(t)::text`, cutoff, batch)
		if err != nil {
			_ = tx.Rollback()
			return rec, err
		}
		h := sha256.New()
		var n int64
		var sessions []expiredSession
		for rows.Next() {
			var sess expiredSession
			var line string
			if err := rows.Scan(&sess.app, &sess.actor, &sess.token, &line); err != nil {
				rows.Close()
				_ = tx.Rollback()
				return rec, err
			}
			h.Write([]byte(line))
			h.Write([]byte{'\n'})
			sessions = append(sessions, sess)
			n++
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			_ = tx.Rollback()
			return rec, err
		}
		rows.Close()
		if n == 0 {
			_ = tx.Rollback()
			break
		}
		digest := hex.EncodeToString(h.Sum(nil))
		rec.Batches++
		rec.Rows += n
		overall.Write([]byte(digest))
		overall.Write([]byte{'\n'})
		if sameDB {
			if err := recordPurgeAuditTx(ctx, tx, "environment", envID, table, cutoff, n, rec.Batches, digest); err != nil {
				_ = tx.Rollback()
				return rec, err
			}
			if err := tx.Commit(); err != nil {
				return rec, err
			}
		} else {
			if err := recordSplitDBPurgeAudit(ctx, controlDB, "retention.purge.start", "environment", envID, table, cutoff, n, rec.Batches, digest); err != nil {
				_ = tx.Rollback()
				return rec, err
			}
			if err := tx.Commit(); err != nil {
				return rec, err
			}
			if err := recordSplitDBPurgeAudit(ctx, controlDB, "retention.purge", "environment", envID, table, cutoff, n, rec.Batches, digest); err != nil {
				return rec, err
			}
		}
		if hasStagePath {
			stageRoot := filepath.Join(software.StagingDirectory(), "manual-uploads")
			for _, rel := range stagePaths {
				clean := filepath.Clean(filepath.FromSlash(strings.TrimSpace(rel)))
				if filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") {
					continue
				}
				full := filepath.Join(stageRoot, clean)
				if strings.HasPrefix(full, stageRoot+string(filepath.Separator)) {
					_ = os.Remove(full)
					dir := filepath.Dir(full)
					if dir != stageRoot && strings.HasPrefix(dir, stageRoot+string(filepath.Separator)) {
						_ = os.Remove(dir)
					}
				}
			}
			for _, sess := range sessions {
				sum := sha256.Sum256([]byte(sess.app + "\x00" + sess.actor + "\x00" + sess.token))
				sessDir := filepath.Join(stageRoot, hex.EncodeToString(sum[:16]))
				if strings.HasPrefix(sessDir, stageRoot+string(filepath.Separator)) {
					_ = os.Remove(sessDir)
				}
			}
		}
		if n < int64(batch) {
			break
		}
	}
	if rec.Rows > 0 {
		rec.Digest = hex.EncodeToString(overall.Sum(nil))
	}
	return rec, nil
}

func streamDeleteDigest(ctx context.Context, tx *sql.Tx, query string, cutoff time.Time, batch int) (int64, string, error) {
	rows, err := tx.QueryContext(ctx, query, cutoff, batch)
	if err != nil {
		return 0, "", err
	}
	defer rows.Close()
	h := sha256.New()
	var n int64
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return 0, "", err
		}
		h.Write([]byte(line))
		h.Write([]byte{'\n'})
		n++
	}
	if err := rows.Err(); err != nil {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

func recordSplitDBPurgeAudit(ctx context.Context, controlDB *sql.DB, action, scope, envID, table string, cutoff time.Time, rows int64, batchNum int, digest string) error {
	aTx, err := controlDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := recordPurgeAuditActionTx(ctx, aTx, action, scope, envID, table, cutoff, rows, batchNum, digest); err != nil {
		_ = aTx.Rollback()
		return err
	}
	return aTx.Commit()
}

func recordPurgeAuditTx(ctx context.Context, tx *sql.Tx, scope, envID, table string, cutoff time.Time, rows int64, batchNum int, digest string) error {
	return recordPurgeAuditActionTx(ctx, tx, "retention.purge", scope, envID, table, cutoff, rows, batchNum, digest)
}

func recordPurgeAuditActionTx(ctx context.Context, tx *sql.Tx, action, scope, envID, table string, cutoff time.Time, rows int64, batchNum int, digest string) error {
	resID := table
	if envID != "" {
		resID = envID + ":" + table
	}
	detail := map[string]any{
		"scope":   scope,
		"table":   table,
		"cutoff":  cutoff.UTC().Format(time.RFC3339),
		"rows":    rows,
		"batchNo": batchNum,
		"digest":  digest,
	}
	if envID != "" {
		detail["environment"] = envID
	}
	return auditpkg.RecordPlatform(ctx, tx, auditpkg.Event{
		ActorType:    "system",
		ActorID:      "system",
		ActorName:    "retention-worker",
		Action:       action,
		ResourceType: "retention",
		ResourceID:   resID,
		Outcome:      "success",
		Detail:       detail,
	})
}
