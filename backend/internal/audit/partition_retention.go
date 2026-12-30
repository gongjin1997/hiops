package audit

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"sort"
	"strconv"
	"time"

	"github.com/lib/pq"
)

const (
	// MinAuditRetentionDays is the legal compliance floor (Cybersecurity Law Art. 21: >= 6 months).
	MinAuditRetentionDays = 180
	// DefaultAuditRetentionDays is the default retention window when unset in system_settings.
	DefaultAuditRetentionDays = 180
	// MaxAuditRetentionDays caps configured retention days to a sane upper bound.
	MaxAuditRetentionDays = 36500
	// DefaultAuditPartitionLockTimeout bounds DDL lock waits during non-blocking DETACH/DROP.
	DefaultAuditPartitionLockTimeout = 2 * time.Second
)

// AuditPartitionLockTimeout controls the lock_timeout used for DETACH PARTITION CONCURRENTLY,
// DETACH PARTITION FINALIZE, and DROP TABLE on detached audit partitions.
var AuditPartitionLockTimeout = DefaultAuditPartitionLockTimeout

// ErrAuditRetentionTooShort is returned when configured audit retention is below MinAuditRetentionDays.
var ErrAuditRetentionTooShort = fmt.Errorf("审计日志保留天数不能少于 %d 天（《网络安全法》第二十一条要求网络日志留存不少于六个月）", MinAuditRetentionDays)

// ValidateAuditRetentionDays enforces the legal compliance lower bound and sanity upper bound.
func ValidateAuditRetentionDays(days int) error {
	if days < MinAuditRetentionDays {
		return ErrAuditRetentionTooShort
	}
	if days > MaxAuditRetentionDays {
		return fmt.Errorf("审计日志保留天数不能超过 %d 天", MaxAuditRetentionDays)
	}
	return nil
}

var auditPartitionNamePattern = regexp.MustCompile(`^(audit_platform_logs|audit_env_events)_y(\d{4})m(\d{2})$`)

func monthStartUTC(t time.Time) time.Time {
	year, month, _ := t.UTC().Date()
	return time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
}

func withinPrecreatedMonthWindow(occurredAt, now time.Time) bool {
	base := monthStartUTC(now)
	end := base.AddDate(0, 3, 0)
	ts := occurredAt.UTC()
	return !ts.Before(base) && ts.Before(end)
}

// EnsureAuditMonthPartition creates the monthly child partition covering occurredAt.
func EnsureAuditMonthPartition(ctx context.Context, db DBExec, parentTable string, occurredAt time.Time) error {
	if db == nil {
		return nil
	}
	if parentTable != "audit_platform_logs" && parentTable != "audit_env_events" {
		return fmt.Errorf("不支持的审计表：%s", parentTable)
	}
	var partName string
	return db.QueryRowContext(ctx, `SELECT hiops_ensure_audit_month_partition($1, $2)`, parentTable, occurredAt.UTC()).Scan(&partName)
}

// EnsureUpcomingAuditPartitions pre-creates monthly partitions for the current month
// and the next 3 months (covering >= current + next 2 months) for both unified audit tables.
// It runs at startup, before anything is recorded, and in the periodic maintenance task.
func EnsureUpcomingAuditPartitions(ctx context.Context, db DBExec, now time.Time) error {
	base := monthStartUTC(now)
	for _, parent := range []string{"audit_platform_logs", "audit_env_events"} {
		// Batch each parent separately. Compute month boundaries in UTC even
		// when the database session observes daylight saving time.
		if _, err := db.ExecContext(ctx, `SELECT hiops_ensure_audit_month_partition($1,
            (($2::timestamptz AT TIME ZONE 'UTC') + m * interval '1 month') AT TIME ZONE 'UTC')
            FROM generate_series(0, 3) AS months(m)`, parent, base); err != nil {
			return err
		}
	}
	return nil
}

// PurgedPartitionRecord records the exact scope and digest of one dropped audit partition.
type PurgedPartitionRecord struct {
	Table     string    `json:"table"`
	Partition string    `json:"partition"`
	RangeFrom time.Time `json:"rangeFrom"`
	RangeTo   time.Time `json:"rangeTo"`
	RowCount  int64     `json:"rowCount"`
	Digest    string    `json:"digest"`
}

// AuditRetentionResult summarizes monthly audit partitions dropped during retention maintenance.
type AuditRetentionResult struct {
	DroppedPartitions []string                `json:"droppedPartitions"`
	SkippedPartitions []string                `json:"skippedPartitions,omitempty"`
	Records           []PurgedPartitionRecord `json:"records"`
	Cutoff            time.Time               `json:"cutoff"`
}

type auditPartitionCandidate struct {
	rec           PurgedPartitionRecord
	attached      bool
	detachPending bool
}

// PurgeExpiredAuditPartitions drops monthly child partitions of audit_platform_logs and
// audit_env_events whose entire calendar month ended on or before (now - retentionDays).
// retentionDays must satisfy ValidateAuditRetentionDays (>= 180 days).
//
// Non-blocking, crash-recoverable 3-step lifecycle (P4-17 / Issue 23):
//  1. Outside any transaction with a bounded lock_timeout, detach the expired partition via
//     DETACH PARTITION ... CONCURRENTLY (or FINALIZE if a previous attempt left inhdetachpending).
//     If lock_timeout is hit, log a warning and skip until the next maintenance cycle without
//     blocking concurrent audit writers.
//  2. In a short standalone transaction on the now-detached table, compute exact row count and
//     SHA-256 digest and write one idempotent signed "audit.partition.purge" platform audit record
//     (skipping duplicate audit writes when resuming after a crash between audit commit and DROP).
//  3. Outside the audit transaction with a bounded lock_timeout, DROP TABLE IF EXISTS the
//     detached standalone partition table.
func PurgeExpiredAuditPartitions(ctx context.Context, db *sql.DB, retentionDays int, now time.Time) (AuditRetentionResult, error) {
	res := AuditRetentionResult{
		DroppedPartitions: []string{},
		Records:           []PurgedPartitionRecord{},
	}
	if db == nil {
		return res, nil
	}
	if err := ValidateAuditRetentionDays(retentionDays); err != nil {
		return res, err
	}
	cutoff := now.UTC().AddDate(0, 0, -retentionDays)
	res.Cutoff = cutoff

	candidates, err := discoverExpiredAuditPartitions(ctx, db, cutoff)
	if err != nil {
		return res, err
	}

	lockTimeout := AuditPartitionLockTimeout
	if lockTimeout <= 0 {
		lockTimeout = DefaultAuditPartitionLockTimeout
	}

	blockedParent := map[string]bool{}
	for i := range candidates {
		if candidates[i].attached && blockedParent[candidates[i].rec.Table] {
			// PostgreSQL allows at most one partition pending detach per partitioned table.
			res.SkippedPartitions = append(res.SkippedPartitions, candidates[i].rec.Partition)
			continue
		}
		dropped, skipped, err := purgeOneAuditPartition(ctx, db, retentionDays, lockTimeout, &candidates[i])
		if err != nil {
			return res, err
		}
		if skipped {
			if candidates[i].attached {
				blockedParent[candidates[i].rec.Table] = true
			}
			res.SkippedPartitions = append(res.SkippedPartitions, candidates[i].rec.Partition)
			continue
		}
		if dropped {
			res.DroppedPartitions = append(res.DroppedPartitions, candidates[i].rec.Partition)
			res.Records = append(res.Records, candidates[i].rec)
		}
	}
	sort.Strings(res.DroppedPartitions)
	sort.Strings(res.SkippedPartitions)
	return res, nil
}

func discoverExpiredAuditPartitions(ctx context.Context, db *sql.DB, cutoff time.Time) ([]auditPartitionCandidate, error) {
	byName := map[string]auditPartitionCandidate{}
	addCandidate := func(parent, name string, attached, detachPending bool) {
		m := auditPartitionNamePattern.FindStringSubmatch(name)
		if len(m) != 4 || (parent != "" && m[1] != parent) {
			return
		}
		table := m[1]
		year, err1 := strconv.Atoi(m[2])
		month, err2 := strconv.Atoi(m[3])
		if err1 != nil || err2 != nil || month < 1 || month > 12 {
			return
		}
		rangeFrom := time.Date(year, time.Month(month), 1, 0, 0, 0, 0, time.UTC)
		rangeTo := rangeFrom.AddDate(0, 1, 0)
		// Drop ONLY if the entire calendar month ended on or before cutoff.
		if rangeTo.After(cutoff) {
			return
		}
		byName[name] = auditPartitionCandidate{
			rec: PurgedPartitionRecord{
				Table:     table,
				Partition: name,
				RangeFrom: rangeFrom,
				RangeTo:   rangeTo,
			},
			attached:      attached,
			detachPending: detachPending,
		}
	}

	// 1. Attached partitions (including those left in inhdetachpending state by an interrupted CONCURRENTLY detach).
	rows, err := db.QueryContext(ctx, `
SELECT p.relname, c.relname, i.inhdetachpending
FROM pg_inherits i
JOIN pg_class p ON p.oid = i.inhparent
JOIN pg_class c ON c.oid = i.inhrelid
WHERE p.oid IN (to_regclass('audit_platform_logs'), to_regclass('audit_env_events'))
  AND p.relkind = 'p'
ORDER BY c.relname`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var parent, name string
		var pending bool
		if err := rows.Scan(&parent, &name, &pending); err != nil {
			rows.Close()
			return nil, err
		}
		addCandidate(parent, name, true, pending)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	// 2. Standalone detached audit partition tables remaining after a crash between DETACH and DROP.
	orphanRows, err := db.QueryContext(ctx, `
SELECT c.relname
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE n.nspname = current_schema()
  AND c.relkind = 'r'
  AND (c.relname LIKE 'audit_platform_logs_y%' OR c.relname LIKE 'audit_env_events_y%')
  AND NOT EXISTS (SELECT 1 FROM pg_inherits i WHERE i.inhrelid = c.oid)
ORDER BY c.relname`)
	if err != nil {
		return nil, err
	}
	for orphanRows.Next() {
		var name string
		if err := orphanRows.Scan(&name); err != nil {
			orphanRows.Close()
			return nil, err
		}
		if _, exists := byName[name]; !exists {
			addCandidate("", name, false, false)
		}
	}
	if err := orphanRows.Err(); err != nil {
		orphanRows.Close()
		return nil, err
	}
	orphanRows.Close()

	due := make([]auditPartitionCandidate, 0, len(byName))
	for _, cand := range byName {
		due = append(due, cand)
	}
	sort.Slice(due, func(i, j int) bool {
		// Always process standalone detached partitions first, then inhdetachpending partitions
		// (so FINALIZE runs before any new DETACH CONCURRENTLY on the same parent table).
		rank := func(c auditPartitionCandidate) int {
			switch {
			case !c.attached:
				return 0
			case c.detachPending:
				return 1
			default:
				return 2
			}
		}
		if ri, rj := rank(due[i]), rank(due[j]); ri != rj {
			return ri < rj
		}
		if !due[i].rec.RangeFrom.Equal(due[j].rec.RangeFrom) {
			return due[i].rec.RangeFrom.Before(due[j].rec.RangeFrom)
		}
		return due[i].rec.Partition < due[j].rec.Partition
	})
	return due, nil
}

func isLockTimeoutError(err error) bool {
	var pqErr *pq.Error
	if errors.As(err, &pqErr) {
		// 55P03 = lock_not_available (lock_timeout exceeded)
		return string(pqErr.Code) == "55P03"
	}
	return false
}

func execDDLWithLockTimeout(ctx context.Context, db *sql.DB, timeout time.Duration, stmt string) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer func() {
		resetCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_, _ = conn.ExecContext(resetCtx, `SET lock_timeout = DEFAULT`)
		cancel()
		_ = conn.Close()
	}()
	ms := timeout.Milliseconds()
	if ms < 1 {
		ms = 1
	}
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("SET lock_timeout = '%dms'", ms)); err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, stmt)
	return err
}

func purgeOneAuditPartition(ctx context.Context, db *sql.DB, retentionDays int, lockTimeout time.Duration, cand *auditPartitionCandidate) (dropped bool, skipped bool, err error) {
	rec := &cand.rec
	if !auditPartitionNamePattern.MatchString(rec.Partition) {
		return false, false, fmt.Errorf("非法审计分区名：%q", rec.Partition)
	}
	if rec.Table != "audit_platform_logs" && rec.Table != "audit_env_events" {
		return false, false, fmt.Errorf("不支持的审计父表：%q", rec.Table)
	}

	// Step 1: Non-blocking DETACH outside any transaction block.
	if cand.attached {
		mode := "CONCURRENTLY"
		if cand.detachPending {
			mode = "FINALIZE"
		}
		detachSQL := fmt.Sprintf("ALTER TABLE %s DETACH PARTITION %s %s", rec.Table, rec.Partition, mode)
		if err := execDDLWithLockTimeout(ctx, db, lockTimeout, detachSQL); err != nil {
			if isLockTimeoutError(err) {
				slog.Warn("audit partition detach skipped on lock timeout; will retry next cycle",
					"table", rec.Table, "partition", rec.Partition, "mode", mode, "lock_timeout", lockTimeout.String(), "err", err)
				return false, true, nil
			}
			var pqErr *pq.Error
			if errors.As(err, &pqErr) && (string(pqErr.Code) == "42P01" || string(pqErr.Code) == "42809" || string(pqErr.Code) == "42704") {
				// Another worker may already have detached or dropped the partition; proceed to idempotent check.
				slog.Warn("audit partition detach observed already-detached or missing partition",
					"table", rec.Table, "partition", rec.Partition, "mode", mode, "code", string(pqErr.Code), "err", err)
			} else {
				return false, false, err
			}
		}
	}

	// Step 2: Digest detached table and record exactly one signed purge audit in a short transaction.
	existsAfterAudit, err := recordDetachedPartitionPurgeAudit(ctx, db, retentionDays, rec)
	if err != nil {
		return false, false, err
	}
	if !existsAfterAudit {
		// Already dropped by another worker.
		return false, false, nil
	}

	// Step 3: DROP the detached standalone table outside the audit transaction with bounded lock_timeout.
	if err := execDDLWithLockTimeout(ctx, db, lockTimeout, "DROP TABLE IF EXISTS "+rec.Partition); err != nil {
		if isLockTimeoutError(err) {
			slog.Warn("detached audit partition drop skipped on lock timeout; will retry next cycle",
				"table", rec.Table, "partition", rec.Partition, "lock_timeout", lockTimeout.String(), "err", err)
			return false, true, nil
		}
		return false, false, err
	}
	return true, false, nil
}

func recordDetachedPartitionPurgeAudit(ctx context.Context, db *sql.DB, retentionDays int, rec *PurgedPartitionRecord) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()

	var locked bool
	if err := tx.QueryRowContext(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended('hiops:audit:purge:' || $1, 0))`, rec.Partition).Scan(&locked); err != nil {
		return false, err
	}
	if !locked {
		return false, nil
	}

	var reg sql.NullString
	if err := tx.QueryRowContext(ctx, `SELECT to_regclass(format('%I', $1::text))::text`, rec.Partition).Scan(&reg); err != nil {
		return false, err
	}
	if !reg.Valid || reg.String == "" {
		return false, nil
	}

	// Idempotency: if a previous run committed the purge audit and crashed before DROP TABLE,
	// reuse the existing audit record instead of inserting a duplicate.
	var existingRows int64
	var existingDigest string
	err = tx.QueryRowContext(ctx, `
SELECT COALESCE((detail->>'rowCount')::bigint, 0), COALESCE(detail->>'digest', '')
FROM audit_platform_logs
WHERE action = 'audit.partition.purge' AND resource_id = $1
ORDER BY id DESC LIMIT 1`, rec.Partition).Scan(&existingRows, &existingDigest)
	if err == nil {
		rec.RowCount = existingRows
		rec.Digest = existingDigest
		if err := tx.Commit(); err != nil {
			return false, err
		}
		return true, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}

	rowCount, digest, err := digestAuditPartitionRows(ctx, tx, rec.Partition)
	if err != nil {
		return false, err
	}
	rec.RowCount = rowCount
	rec.Digest = digest

	if err := RecordPlatform(ctx, tx, Event{
		ActorType:    "system",
		ActorID:      "system",
		ActorName:    "system",
		Action:       "audit.partition.purge",
		ResourceType: "audit",
		ResourceID:   rec.Partition,
		Outcome:      "success",
		Detail: map[string]any{
			"table":         rec.Table,
			"partition":     rec.Partition,
			"rangeFrom":     rec.RangeFrom.UTC().Format(time.RFC3339),
			"rangeTo":       rec.RangeTo.UTC().Format(time.RFC3339),
			"rowCount":      rec.RowCount,
			"digest":        rec.Digest,
			"retentionDays": retentionDays,
		},
	}); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

func digestAuditPartitionRows(ctx context.Context, tx *sql.Tx, partition string) (int64, string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT row_to_json(p)::text FROM `+partition+` p ORDER BY id`)
	if err != nil {
		return 0, "", err
	}
	defer rows.Close()
	h := sha256.New()
	var count int64
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return 0, "", err
		}
		h.Write([]byte(line))
		h.Write([]byte{'\n'})
		count++
	}
	if err := rows.Err(); err != nil {
		return 0, "", err
	}
	return count, hex.EncodeToString(h.Sum(nil)), nil
}
