package audit

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"sync/atomic"
	"time"
)

const (
	// MinAuditRetentionDays is the legal compliance floor (Cybersecurity Law Art. 21: >= 6 months).
	MinAuditRetentionDays = 180
	// DefaultAuditRetentionDays is the default retention window when unset in system_settings.
	DefaultAuditRetentionDays = 180
	// MaxAuditRetentionDays caps configured retention days to a sane upper bound.
	MaxAuditRetentionDays = 36500
)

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

// PartitionRetentionSchema converts audit_platform_logs and audit_env_events into
// monthly range-partitioned tables (PARTITION BY RANGE (occurred_at)) while preserving
// existing rows, sequence continuity, and row-level BEFORE UPDATE OR DELETE immutability
// triggers on every partition, enabling clean retention purging via DROP TABLE on
// fully expired monthly partitions (P4-05 audit fix, Migration v125).
const PartitionRetentionSchema = `
CREATE OR REPLACE FUNCTION hiops_ensure_audit_month_partition(parent_table text, ts timestamptz) RETURNS text AS $$
DECLARE
 m_start timestamptz;
 m_end timestamptz;
 part_name text;
BEGIN
 IF parent_table NOT IN ('audit_platform_logs', 'audit_env_events') THEN
  RAISE EXCEPTION 'unsupported audit table: %', parent_table;
 END IF;
 m_start := date_trunc('month', ts AT TIME ZONE 'UTC') AT TIME ZONE 'UTC';
 m_end := (date_trunc('month', ts AT TIME ZONE 'UTC') + interval '1 month') AT TIME ZONE 'UTC';
 part_name := parent_table || '_y' || to_char(ts AT TIME ZONE 'UTC', 'YYYY') || 'm' || to_char(ts AT TIME ZONE 'UTC', 'MM');
 IF to_regclass(format('%I', part_name)) IS NULL THEN
  PERFORM pg_advisory_xact_lock(hashtextextended('hiops:audit:part:' || part_name, 0));
  IF to_regclass(format('%I', part_name)) IS NULL THEN
   EXECUTE format(
    'CREATE TABLE %I PARTITION OF %I FOR VALUES FROM (%L) TO (%L)',
    part_name, parent_table, m_start, m_end
   );
  END IF;
 END IF;
 RETURN part_name;
END;
$$ LANGUAGE plpgsql;

DO $$
DECLARE
 kind char;
 m_ts timestamptz;
 offset_m int;
BEGIN
 SELECT c.relkind INTO kind FROM pg_class c WHERE c.oid = to_regclass('audit_platform_logs');
 IF kind = 'r' THEN
  ALTER TABLE audit_platform_logs RENAME TO audit_platform_logs_pre_part;
  ALTER TABLE audit_platform_logs_pre_part RENAME CONSTRAINT audit_platform_logs_pkey TO audit_platform_logs_pre_part_pkey;
  IF to_regclass('audit_platform_logs_id_seq') IS NOT NULL THEN
   ALTER SEQUENCE audit_platform_logs_id_seq RENAME TO audit_platform_logs_pre_part_id_seq;
  END IF;
  DROP INDEX IF EXISTS audit_platform_logs_time;
  DROP INDEX IF EXISTS audit_platform_logs_actor;
  DROP INDEX IF EXISTS audit_platform_logs_action;
  DROP INDEX IF EXISTS audit_platform_logs_resource;
  DROP INDEX IF EXISTS audit_platform_logs_legacy_ref;

  CREATE TABLE audit_platform_logs (
   id bigserial NOT NULL,
   occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
   actor_type text NOT NULL DEFAULT 'user' CHECK (actor_type IN ('user','service_account','system','node')),
   actor_id text NOT NULL DEFAULT '',
   actor_name text NOT NULL DEFAULT '',
   action text NOT NULL,
   resource_type text NOT NULL DEFAULT '',
   resource_id text NOT NULL DEFAULT '',
   outcome text NOT NULL DEFAULT 'success' CHECK (outcome IN ('success','failure','denied')),
   source_ip text NOT NULL DEFAULT '',
   request_id text NOT NULL DEFAULT '',
   detail jsonb NOT NULL DEFAULT '{}'::jsonb,
   signature text NOT NULL DEFAULT '',
   sign_algorithm text NOT NULL DEFAULT '',
   legacy_ref text NOT NULL DEFAULT '',
   PRIMARY KEY (id, occurred_at)
  ) PARTITION BY RANGE (occurred_at);

  CREATE INDEX audit_platform_logs_time ON audit_platform_logs(occurred_at DESC, id DESC);
  CREATE INDEX audit_platform_logs_actor ON audit_platform_logs(actor_id, occurred_at DESC);
  CREATE INDEX audit_platform_logs_action ON audit_platform_logs(action, occurred_at DESC);
  CREATE INDEX audit_platform_logs_resource ON audit_platform_logs(resource_type, resource_id, occurred_at DESC);
  CREATE UNIQUE INDEX audit_platform_logs_legacy_ref ON audit_platform_logs(legacy_ref, occurred_at) WHERE legacy_ref <> '';
  CREATE TRIGGER audit_platform_logs_frozen BEFORE UPDATE OR DELETE ON audit_platform_logs FOR EACH ROW EXECUTE FUNCTION deny_frozen_overwrite();

  FOR offset_m IN -12..3 LOOP
   PERFORM hiops_ensure_audit_month_partition('audit_platform_logs', (date_trunc('month', now() AT TIME ZONE 'UTC') + make_interval(months => offset_m)) AT TIME ZONE 'UTC');
  END LOOP;
  FOR m_ts IN SELECT DISTINCT (date_trunc('month', occurred_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC') FROM audit_platform_logs_pre_part LOOP
   PERFORM hiops_ensure_audit_month_partition('audit_platform_logs', m_ts);
  END LOOP;

  INSERT INTO audit_platform_logs(id, occurred_at, actor_type, actor_id, actor_name, action, resource_type, resource_id, outcome, source_ip, request_id, detail, signature, sign_algorithm, legacy_ref)
  SELECT id, occurred_at, actor_type, actor_id, actor_name, action, resource_type, resource_id, outcome, source_ip, request_id, detail, signature, sign_algorithm, legacy_ref
  FROM audit_platform_logs_pre_part;

  PERFORM setval(
   pg_get_serial_sequence('audit_platform_logs', 'id'),
   COALESCE((SELECT max(id) FROM audit_platform_logs), 1),
   EXISTS (SELECT 1 FROM audit_platform_logs)
  );
  DROP TABLE audit_platform_logs_pre_part;
 END IF;

 SELECT c.relkind INTO kind FROM pg_class c WHERE c.oid = to_regclass('audit_env_events');
 IF kind = 'r' THEN
  ALTER TABLE audit_env_events RENAME TO audit_env_events_pre_part;
  ALTER TABLE audit_env_events_pre_part RENAME CONSTRAINT audit_env_events_pkey TO audit_env_events_pre_part_pkey;
  IF to_regclass('audit_env_events_id_seq') IS NOT NULL THEN
   ALTER SEQUENCE audit_env_events_id_seq RENAME TO audit_env_events_pre_part_id_seq;
  END IF;
  DROP INDEX IF EXISTS audit_env_events_project_time;
  DROP INDEX IF EXISTS audit_env_events_project_actor;
  DROP INDEX IF EXISTS audit_env_events_project_action;
  DROP INDEX IF EXISTS audit_env_events_project_resource;
  DROP INDEX IF EXISTS audit_env_events_legacy_ref;

  CREATE TABLE audit_env_events (
   id bigserial NOT NULL,
   project_id text NOT NULL,
   occurred_at timestamptz NOT NULL DEFAULT clock_timestamp(),
   actor_type text NOT NULL DEFAULT 'user' CHECK (actor_type IN ('user','service_account','system','node')),
   actor_id text NOT NULL DEFAULT '',
   actor_name text NOT NULL DEFAULT '',
   action text NOT NULL,
   resource_type text NOT NULL DEFAULT '',
   resource_id text NOT NULL DEFAULT '',
   outcome text NOT NULL DEFAULT 'success' CHECK (outcome IN ('success','failure','denied')),
   source_ip text NOT NULL DEFAULT '',
   request_id text NOT NULL DEFAULT '',
   detail jsonb NOT NULL DEFAULT '{}'::jsonb,
   signature text NOT NULL DEFAULT '',
   sign_algorithm text NOT NULL DEFAULT '',
   legacy_ref text NOT NULL DEFAULT '',
   PRIMARY KEY (id, occurred_at)
  ) PARTITION BY RANGE (occurred_at);

  CREATE INDEX audit_env_events_project_time ON audit_env_events(project_id, occurred_at DESC, id DESC);
  CREATE INDEX audit_env_events_project_actor ON audit_env_events(project_id, actor_id, occurred_at DESC);
  CREATE INDEX audit_env_events_project_action ON audit_env_events(project_id, action, occurred_at DESC);
  CREATE INDEX audit_env_events_project_resource ON audit_env_events(project_id, resource_type, resource_id, occurred_at DESC);
  CREATE UNIQUE INDEX audit_env_events_legacy_ref ON audit_env_events(project_id, legacy_ref, occurred_at) WHERE legacy_ref <> '';
  CREATE TRIGGER audit_env_events_frozen BEFORE UPDATE OR DELETE ON audit_env_events FOR EACH ROW EXECUTE FUNCTION deny_frozen_overwrite();

  FOR offset_m IN -12..3 LOOP
   PERFORM hiops_ensure_audit_month_partition('audit_env_events', (date_trunc('month', now() AT TIME ZONE 'UTC') + make_interval(months => offset_m)) AT TIME ZONE 'UTC');
  END LOOP;
  FOR m_ts IN SELECT DISTINCT (date_trunc('month', occurred_at AT TIME ZONE 'UTC') AT TIME ZONE 'UTC') FROM audit_env_events_pre_part LOOP
   PERFORM hiops_ensure_audit_month_partition('audit_env_events', m_ts);
  END LOOP;

  INSERT INTO audit_env_events(id, project_id, occurred_at, actor_type, actor_id, actor_name, action, resource_type, resource_id, outcome, source_ip, request_id, detail, signature, sign_algorithm, legacy_ref)
  SELECT id, project_id, occurred_at, actor_type, actor_id, actor_name, action, resource_type, resource_id, outcome, source_ip, request_id, detail, signature, sign_algorithm, legacy_ref
  FROM audit_env_events_pre_part;

  PERFORM setval(
   pg_get_serial_sequence('audit_env_events', 'id'),
   COALESCE((SELECT max(id) FROM audit_env_events), 1),
   EXISTS (SELECT 1 FROM audit_env_events)
  );
  DROP TABLE audit_env_events_pre_part;
 END IF;
END $$;
`

var (
	auditPartitionNamePattern = regexp.MustCompile(`^(audit_platform_logs|audit_env_events)_y(\d{4})m(\d{2})$`)

	// Startup-cached table structure flags so live audit writes do not query pg_class per event.
	// Defaults assume current (post-v125) schema; InitAuditStorage / RefreshPartitionState refreshes them.
	platformTablePartitioned    atomic.Bool
	envTablePartitioned         atomic.Bool
	legacyAuditEventsPresent    atomic.Bool
	legacyAccountEventsExists   atomic.Bool
	auditSignKeyIDColumnPresent atomic.Bool
)

func init() {
	platformTablePartitioned.Store(true)
	envTablePartitioned.Store(true)
	legacyAuditEventsPresent.Store(true)
	legacyAccountEventsExists.Store(true)
	auditSignKeyIDColumnPresent.Store(true)
}

// RefreshPartitionState queries PostgreSQL catalog metadata once to record whether the
// unified audit tables are partitioned and whether legacy dual-write tables still exist.
func RefreshPartitionState(ctx context.Context, db DBExec) error {
	if db == nil {
		return nil
	}
	var platPart, envPart, legacyAudit, legacyAcct, hasKeyID bool
	if err := db.QueryRowContext(ctx, `SELECT
 COALESCE((SELECT relkind = 'p' FROM pg_class WHERE oid = to_regclass('audit_platform_logs')), false),
 COALESCE((SELECT relkind = 'p' FROM pg_class WHERE oid = to_regclass('audit_env_events')), false),
 to_regclass('audit_events') IS NOT NULL,
 to_regclass('account_events') IS NOT NULL,
 EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='audit_platform_logs' AND column_name='sign_key_id')`).Scan(&platPart, &envPart, &legacyAudit, &legacyAcct, &hasKeyID); err != nil {
		return err
	}
	platformTablePartitioned.Store(platPart)
	envTablePartitioned.Store(envPart)
	legacyAuditEventsPresent.Store(legacyAudit)
	legacyAccountEventsExists.Store(legacyAcct)
	auditSignKeyIDColumnPresent.Store(hasKeyID)
	return nil
}

// InitAuditStorage initializes cached partition metadata once at startup and pre-creates
// monthly partitions for the current month and upcoming months independently of purging.
func InitAuditStorage(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return nil
	}
	if err := RefreshPartitionState(ctx, db); err != nil {
		return err
	}
	return EnsureUpcomingAuditPartitions(ctx, db, time.Now().UTC())
}

func isAuditTablePartitioned(table string) bool {
	switch table {
	case "audit_platform_logs":
		return platformTablePartitioned.Load()
	case "audit_env_events":
		return envTablePartitioned.Load()
	default:
		return false
	}
}

func withinPrecreatedMonthWindow(occurredAt, now time.Time) bool {
	base := time.Date(now.UTC().Year(), now.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	end := base.AddDate(0, 3, 0)
	ts := occurredAt.UTC()
	return !ts.Before(base) && ts.Before(end)
}

// EnsureAuditMonthPartition creates the monthly child partition covering occurredAt when
// the target unified audit table is partitioned.
func EnsureAuditMonthPartition(ctx context.Context, db DBExec, parentTable string, occurredAt time.Time) error {
	if db == nil {
		return nil
	}
	if parentTable != "audit_platform_logs" && parentTable != "audit_env_events" {
		return fmt.Errorf("不支持的审计表：%s", parentTable)
	}
	if !isAuditTablePartitioned(parentTable) {
		return nil
	}
	var partName string
	return db.QueryRowContext(ctx, `SELECT hiops_ensure_audit_month_partition($1, $2)`, parentTable, occurredAt.UTC()).Scan(&partName)
}

// EnsureUpcomingAuditPartitions pre-creates monthly partitions for the current month
// and the next 3 months (covering >= current + next 2 months) for both unified audit tables.
// This runs independently on startup and in a dedicated periodic maintenance task.
func EnsureUpcomingAuditPartitions(ctx context.Context, db *sql.DB, now time.Time) error {
	if db == nil {
		return nil
	}
	if err := RefreshPartitionState(ctx, db); err != nil {
		return err
	}
	base := time.Date(now.UTC().Year(), now.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	for _, parent := range []string{"audit_platform_logs", "audit_env_events"} {
		if !isAuditTablePartitioned(parent) {
			continue
		}
		for offset := 0; offset <= 3; offset++ {
			var partName string
			if err := db.QueryRowContext(ctx, `SELECT hiops_ensure_audit_month_partition($1, $2)`, parent, base.AddDate(0, offset, 0)).Scan(&partName); err != nil {
				return err
			}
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
	Records           []PurgedPartitionRecord `json:"records"`
	Cutoff            time.Time               `json:"cutoff"`
}

// PurgeExpiredAuditPartitions drops monthly child partitions of audit_platform_logs and
// audit_env_events whose entire calendar month ended on or before (now - retentionDays).
// retentionDays must satisfy ValidateAuditRetentionDays (>= 180 days).
// Each expired partition is dropped in its own transaction that locks the partition in
// SHARE MODE, computes exact row count and SHA-256 digest of all rows, writes a signed
// platform audit record ("audit.partition.purge"), and drops the partition.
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

	rows, err := db.QueryContext(ctx, `
SELECT p.relname, c.relname
FROM pg_inherits i
JOIN pg_class p ON p.oid = i.inhparent
JOIN pg_class c ON c.oid = i.inhrelid
WHERE p.oid IN (to_regclass('audit_platform_logs'), to_regclass('audit_env_events'))
  AND p.relkind = 'p'
ORDER BY c.relname`)
	if err != nil {
		return res, err
	}
	var due []PurgedPartitionRecord
	for rows.Next() {
		var parent, name string
		if err := rows.Scan(&parent, &name); err != nil {
			rows.Close()
			return res, err
		}
		m := auditPartitionNamePattern.FindStringSubmatch(name)
		if len(m) != 4 || m[1] != parent {
			continue
		}
		year, err1 := strconv.Atoi(m[2])
		month, err2 := strconv.Atoi(m[3])
		if err1 != nil || err2 != nil || month < 1 || month > 12 {
			continue
		}
		rangeFrom := time.Date(year, time.Month(month), 1, 0, 0, 0, 0, time.UTC)
		rangeTo := rangeFrom.AddDate(0, 1, 0)
		// Drop ONLY if the entire calendar month ended on or before cutoff.
		if !rangeTo.After(cutoff) {
			due = append(due, PurgedPartitionRecord{
				Table:     parent,
				Partition: name,
				RangeFrom: rangeFrom,
				RangeTo:   rangeTo,
			})
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return res, err
	}
	rows.Close()

	sort.Slice(due, func(i, j int) bool {
		if !due[i].RangeFrom.Equal(due[j].RangeFrom) {
			return due[i].RangeFrom.Before(due[j].RangeFrom)
		}
		return due[i].Partition < due[j].Partition
	})

	for i := range due {
		if err := purgeOneAuditPartition(ctx, db, retentionDays, &due[i]); err != nil {
			return res, err
		}
		res.DroppedPartitions = append(res.DroppedPartitions, due[i].Partition)
		res.Records = append(res.Records, due[i])
	}
	sort.Strings(res.DroppedPartitions)
	return res, nil
}

func purgeOneAuditPartition(ctx context.Context, db *sql.DB, retentionDays int, rec *PurgedPartitionRecord) error {
	if !auditPartitionNamePattern.MatchString(rec.Partition) {
		return fmt.Errorf("非法审计分区名：%q", rec.Partition)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	// Lock only the expired child partition in SHARE MODE while counting & digesting rows.
	if _, err := tx.ExecContext(ctx, `LOCK TABLE `+rec.Partition+` IN SHARE MODE`); err != nil {
		return err
	}
	rowCount, digest, err := digestAuditPartitionRows(ctx, tx, rec.Partition)
	if err != nil {
		return err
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
		return err
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE `+rec.Partition); err != nil {
		return err
	}
	return tx.Commit()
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
