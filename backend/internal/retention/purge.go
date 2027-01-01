package retention

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	auditpkg "hiops/internal/audit"
	"hiops/internal/store"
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

func purgeSettings(now time.Time, batch int) (time.Time, int) {
	if now.IsZero() {
		now = time.Now()
	}
	if batch <= 0 || batch > 5000 {
		batch = DefaultPurgeBatchSize
	}
	return now.UTC(), batch
}

type purgeTarget struct {
	label, table string
	cutoff       time.Time
	query        string
}

// PurgePlatform 按月清理审计分区。检查、通知、执行和交付事件按批清理。
func PurgePlatform(ctx context.Context, db *sql.DB, policy Policy, now time.Time, batchSize int) (PurgeReport, error) {
	if err := Validate(policy); err != nil {
		return PurgeReport{}, err
	}
	if db == nil {
		return PurgeReport{}, errors.New("数据库连接为空")
	}
	now, batchSize = purgeSettings(now, batchSize)

	report := PurgeReport{ExecutedAt: now, Records: []PurgeRecord{}}
	var partitionErr error
	auditRes, err := auditpkg.PurgeExpiredAuditPartitions(ctx, db, policy.AuditRetentionDays, now)
	if err != nil {
		partitionErr = fmt.Errorf("审计分区清理: %w", err)
	}
	// 一个分区清理失败时，之前已完成的分区也要记入报告。
	for _, part := range auditRes.Records {
		report.Records = append(report.Records, PurgeRecord{
			Scope: "platform", Table: part.Table, Partition: part.Partition, Cutoff: auditRes.Cutoff,
			Rows: part.RowCount, Batches: 1, Digest: part.Digest,
		})
	}

	checkCutoff := now.AddDate(0, 0, -policy.CheckRunDays)
	webhookCutoff := now.AddDate(0, 0, -policy.WebhookDeliveryDays)
	logCutoff := now.AddDate(0, 0, -policy.ExecutionLogDays)
	records, err := purgeTables(ctx, db, "", batchSize, []purgeTarget{
		{"服务检查运行记录清理", "observe_check_runs", checkCutoff, `DELETE FROM observe_check_runs t WHERE ctid IN (
  SELECT ctid FROM observe_check_runs
  WHERE finished_at IS NOT NULL AND finished_at < $1
  ORDER BY finished_at ASC, id ASC
  LIMIT $2 FOR UPDATE SKIP LOCKED
) RETURNING row_to_json(t)::text`},
		{"服务检查指标清理", "observe_check_minute_stats", checkCutoff, `DELETE FROM observe_check_minute_stats t WHERE ctid IN (
  SELECT ctid FROM observe_check_minute_stats
  WHERE minute < $1
  ORDER BY minute ASC
  LIMIT $2 FOR UPDATE SKIP LOCKED
) RETURNING row_to_json(t)::text`},
		// 通道当前版本的最后一条测试记录留到下一次测试或重配。
		{"通知投递记录清理", "notification_deliveries", webhookCutoff, `DELETE FROM notification_deliveries t WHERE seq IN (
 SELECT d.seq FROM notification_deliveries d
 WHERE d.status<>'pending' AND d.finished_at<$1
 AND (d.purpose<>'test' OR NOT EXISTS(
 SELECT 1 FROM notification_channels c WHERE (c.id,c.revision)=(d.channel_id,d.channel_revision)
 AND d.seq=(SELECT max(latest.seq) FROM notification_deliveries latest
 WHERE latest.channel_id=c.id AND latest.channel_revision=c.revision AND latest.purpose='test')))
 ORDER BY d.finished_at,d.seq LIMIT $2 FOR UPDATE OF d SKIP LOCKED
 ) RETURNING row_to_json(t)::text`},
		// 只清已结束运行和已验收、已放弃工程的事件，保留计划及验收报告。
		{"执行事件清理", "exec_events", logCutoff, `DELETE FROM exec_events t WHERE seq IN (
  SELECT e.seq FROM exec_events e JOIN exec_runs r ON r.id=e.run_id
  WHERE r.finished_at IS NOT NULL AND r.finished_at < $1
  ORDER BY e.seq ASC
  LIMIT $2 FOR UPDATE OF e SKIP LOCKED
) RETURNING row_to_json(t)::text`},
		{"交付工程事件清理", "delivery_v2_events", logCutoff, `DELETE FROM delivery_v2_events t WHERE seq IN (
  SELECT e.seq FROM delivery_v2_events e JOIN delivery_v2_projects p ON p.id=e.project_id
  WHERE p.status IN ('accepted','abandoned') AND p.finished_at IS NOT NULL AND p.finished_at < $1
  ORDER BY e.seq ASC
  LIMIT $2 FOR UPDATE OF e SKIP LOCKED
) RETURNING row_to_json(t)::text`},
	})
	report.Records = append(report.Records, records...)
	return report, errors.Join(partitionErr, err)
}

// PurgeEnvironment 按环境编号筛选记录，清理记录和平台审计在同一事务提交。
func PurgeEnvironment(ctx context.Context, db *sql.DB, envID string, policy Policy, now time.Time, batchSize int) ([]PurgeRecord, error) {
	if err := Validate(policy); err != nil {
		return nil, err
	}
	if db == nil || envID == "" {
		return nil, errors.New("缺少环境或数据库连接")
	}
	now, batchSize = purgeSettings(now, batchSize)
	if err := db.QueryRowContext(ctx, "SELECT id FROM env_environments WHERE id=$1", envID).Scan(&envID); err != nil {
		return nil, err
	}
	return purgeTables(ctx, db, envID, batchSize, []purgeTarget{
		{"作业执行日志清理", "ops_job_logs", now.AddDate(0, 0, -policy.ExecutionLogDays), `DELETE FROM ops_job_logs t WHERE t.environment_id=$3 AND ctid IN (
  SELECT ctid FROM ops_job_logs
  WHERE environment_id=$3 AND created_date IS NOT NULL AND created_date < ($1::timestamptz AT TIME ZONE current_setting('TIMEZONE'))
  ORDER BY created_date ASC, id ASC
  LIMIT $2 FOR UPDATE SKIP LOCKED
) RETURNING row_to_json(t)::text`},
		{"接口调用记录清理", "gateway_calls", now.AddDate(0, 0, -policy.GatewayCallDays), `DELETE FROM gateway_calls t WHERE t.environment_id=$3 AND ctid IN (
  SELECT ctid FROM gateway_calls
  WHERE environment_id=$3 AND created_at < $1
  ORDER BY created_at ASC, id ASC
  LIMIT $2 FOR UPDATE SKIP LOCKED
) RETURNING row_to_json(t)::text`},
	})
}

func purgeTables(ctx context.Context, db *sql.DB, env string, batch int, targets []purgeTarget) ([]PurgeRecord, error) {
	scope := "platform"
	if env != "" {
		scope = "environment"
	}
	var records []PurgeRecord
	var errs []error
	for _, t := range targets {
		if err := ctx.Err(); err != nil {
			return records, errors.Join(append(errs, err)...)
		}
		rec := PurgeRecord{Scope: scope, Env: env, Table: t.table, Cutoff: t.cutoff}
		overall := sha256.New()
		for {
			n, digest, err := rec.purgeBatch(ctx, db, t.query, batch)
			if err != nil {
				errs = append(errs, fmt.Errorf("%s(%s): %w", t.label, rec.resourceID(), err))
				break
			}
			if n == 0 {
				break
			}
			// 后续批次失败也要报告已经提交的行数和摘要。
			rec.Batches++
			rec.Rows += n
			overall.Write([]byte(digest))
			overall.Write([]byte{'\n'})
			if n < int64(batch) {
				break
			}
		}
		if rec.Rows > 0 {
			rec.Digest = hex.EncodeToString(overall.Sum(nil))
			records = append(records, rec)
		}
	}
	return records, errors.Join(errs...)
}

func (r PurgeRecord) resourceID() string {
	if r.Env != "" {
		return r.Env + ":" + r.Table
	}
	return r.Table
}

func (r PurgeRecord) purgeBatch(ctx context.Context, db *sql.DB, query string, batch int) (int64, string, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, "", err
	}
	defer tx.Rollback()
	args := []any{r.Cutoff, batch}
	if r.Env != "" {
		args = append(args, r.Env)
	}
	n, digest, err := streamDeleteDigest(ctx, tx, query, args...)
	if err != nil || n == 0 {
		return 0, "", err
	}
	detail := map[string]any{"scope": r.Scope, "table": r.Table, "cutoff": r.Cutoff.Format(time.RFC3339), "rows": n, "batchNo": r.Batches + 1, "digest": digest}
	if r.Env != "" {
		detail["environment"] = r.Env
	}
	if err := auditpkg.RecordPlatform(ctx, tx, auditpkg.Event{
		ActorType: "system", ActorID: "system", ActorName: "retention-worker",
		Action: "retention.purge", ResourceType: "retention", ResourceID: r.resourceID(),
		Outcome: "success", Detail: detail,
	}); err != nil {
		return 0, "", err
	}
	return n, digest, tx.Commit()
}

func streamDeleteDigest(ctx context.Context, tx *sql.Tx, query string, args ...any) (int64, string, error) {
	h := sha256.New()
	var n int64
	err := store.EachRow(ctx, tx, func(rows *sql.Rows) error {
		var line sql.RawBytes
		if err := rows.Scan(&line); err != nil {
			return err
		}
		h.Write(line)
		h.Write([]byte{'\n'})
		n++
		return nil
	}, query, args...)
	if err != nil || n == 0 {
		return 0, "", err
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}
