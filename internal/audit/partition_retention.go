package audit

import (
	"context"
	"database/sql"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"time"
)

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

var auditPartitionNamePattern = regexp.MustCompile(`^(audit_platform_logs|audit_env_events)_y(\d{4})m(\d{2})$`)

func ensureAuditMonthPartition(ctx context.Context, db DBExec, parentTable string, occurredAt time.Time) error {
	if db == nil {
		return nil
	}
	var isPartitioned bool
	if err := db.QueryRowContext(ctx, `SELECT COALESCE((SELECT relkind = 'p' FROM pg_class WHERE oid = to_regclass($1)), false)`, parentTable).Scan(&isPartitioned); err != nil || !isPartitioned {
		return nil
	}
	var partName string
	return db.QueryRowContext(ctx, `SELECT hiops_ensure_audit_month_partition($1, $2)`, parentTable, occurredAt.UTC()).Scan(&partName)
}

// EnsureUpcomingAuditPartitions pre-creates monthly partitions for the current month
// and the next 3 months for both unified audit tables.
func EnsureUpcomingAuditPartitions(ctx context.Context, db *sql.DB, now time.Time) error {
	if db == nil {
		return nil
	}
	base := time.Date(now.UTC().Year(), now.UTC().Month(), 1, 0, 0, 0, 0, time.UTC)
	for _, parent := range []string{"audit_platform_logs", "audit_env_events"} {
		for offset := 0; offset <= 3; offset++ {
			if err := ensureAuditMonthPartition(ctx, db, parent, base.AddDate(0, offset, 0)); err != nil {
				return err
			}
		}
	}
	return nil
}

// AuditRetentionResult summarizes monthly audit partitions dropped during retention maintenance.
type AuditRetentionResult struct {
	DroppedPartitions []string
	Cutoff            time.Time
}

// PurgeExpiredAuditPartitions drops monthly child partitions of audit_platform_logs and
// audit_env_events whose entire calendar month ended on or before (now - retentionDays).
// Non-expired partitions are never touched, and row-level UPDATE/DELETE triggers remain
// enforced on all retained partitions. When retentionDays <= 0, no partitions are dropped.
func PurgeExpiredAuditPartitions(ctx context.Context, db *sql.DB, retentionDays int, now time.Time) (AuditRetentionResult, error) {
	res := AuditRetentionResult{DroppedPartitions: []string{}}
	if db == nil || retentionDays <= 0 {
		return res, nil
	}
	if err := EnsureUpcomingAuditPartitions(ctx, db, now); err != nil {
		return res, err
	}
	cutoff := now.UTC().AddDate(0, 0, -retentionDays)
	res.Cutoff = cutoff

	rows, err := db.QueryContext(ctx, `
SELECT c.relname
FROM pg_inherits i
JOIN pg_class p ON p.oid = i.inhparent
JOIN pg_class c ON c.oid = i.inhrelid
WHERE p.relname IN ('audit_platform_logs', 'audit_env_events')
  AND p.relkind = 'p'
ORDER BY c.relname`)
	if err != nil {
		return res, err
	}
	var candidates []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return res, err
		}
		candidates = append(candidates, name)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return res, err
	}
	rows.Close()

	for _, name := range candidates {
		m := auditPartitionNamePattern.FindStringSubmatch(name)
		if len(m) != 4 {
			continue
		}
		year, err1 := strconv.Atoi(m[2])
		month, err2 := strconv.Atoi(m[3])
		if err1 != nil || err2 != nil || month < 1 || month > 12 {
			continue
		}
		// Partition covers [year-month-01 00:00Z, nextMonthStart). Drop ONLY if entire month <= cutoff.
		nextMonthStart := time.Date(year, time.Month(month), 1, 0, 0, 0, 0, time.UTC).AddDate(0, 1, 0)
		if !nextMonthStart.After(cutoff) {
			if _, err := db.ExecContext(ctx, fmt.Sprintf(`DROP TABLE IF EXISTS %s`, name)); err != nil {
				return res, err
			}
			res.DroppedPartitions = append(res.DroppedPartitions, name)
		}
	}
	sort.Strings(res.DroppedPartitions)
	return res, nil
}
