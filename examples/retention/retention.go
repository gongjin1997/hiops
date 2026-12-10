// Package retention shows data retention as P4-17 and audit 2026-12-09
// problem 14 require.
//
//   - The audit retention cannot be set below 180 days.
//   - Partitions are created ahead (this month and the next two) by their
//     own maintenance task, not as a side effect of purging.
//   - Purging a month drops its partition and, in the same transaction,
//     records what went: the partition, its time range, how many rows, and
//     a digest of the rows.
//   - Tables that are not partitioned are purged in small batches, each in
//     its own short transaction with its own record, so no long lock is
//     held and every deletion leaves a trace.
package retention

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"time"
)

// MinAuditDays is the lowest audit retention the settings accept.
const MinAuditDays = 180

// ErrTooShort is returned when a retention is below MinAuditDays.
var ErrTooShort = fmt.Errorf("审计日志保留天数不能少于 %d 天（《网络安全法》第二十一条要求网络日志留存不少于六个月）", MinAuditDays)

// ValidateAuditDays is the check of the settings page.
func ValidateAuditDays(days int) error {
	if days < MinAuditDays {
		return ErrTooShort
	}
	return nil
}

// Schema creates an example partitioned audit table and the table of purge
// records; in the platform the records go to the platform audit.
const Schema = `
CREATE TABLE audit_events (
 id bigserial,
 occurred_at timestamptz NOT NULL,
 actor text NOT NULL,
 action text NOT NULL,
 PRIMARY KEY (id, occurred_at)
) PARTITION BY RANGE (occurred_at);

CREATE TABLE purge_records (
 id bigserial PRIMARY KEY,
 table_name text NOT NULL,
 partition_name text NOT NULL DEFAULT '',
 range_from timestamptz,
 range_to timestamptz,
 row_count bigint NOT NULL,
 digest text NOT NULL,
 purged_at timestamptz NOT NULL DEFAULT now()
);`

// Record describes one purge.
type Record struct {
	Partition string
	From, To  time.Time
	Rows      int64
	Digest    string
}

var identifier = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,50}$`)

func monthStart(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func partitionName(parent string, from time.Time) string {
	return fmt.Sprintf("%s_p%04d%02d", parent, from.Year(), int(from.Month()))
}

// EnsurePartitions creates the partitions of the month of now and of the
// ahead months after it. Partition bounds are in UTC.
func EnsurePartitions(ctx context.Context, db *sql.DB, parent string, now time.Time, ahead int) error {
	if !identifier.MatchString(parent) {
		return fmt.Errorf("表名不合法：%q", parent)
	}
	for i := 0; i <= ahead; i++ {
		from := monthStart(now).AddDate(0, i, 0)
		to := from.AddDate(0, 1, 0)
		_, err := db.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s PARTITION OF %s FOR VALUES FROM ('%s') TO ('%s')`,
			partitionName(parent, from), parent, from.Format(time.RFC3339), to.Format(time.RFC3339)))
		if err != nil {
			return err
		}
	}
	return nil
}

// PurgePartitions drops every partition of parent that ends on or before
// now minus days, oldest first, one transaction per partition.
func PurgePartitions(ctx context.Context, db *sql.DB, parent string, days int, now time.Time) ([]Record, error) {
	if err := ValidateAuditDays(days); err != nil {
		return nil, err
	}
	if !identifier.MatchString(parent) {
		return nil, fmt.Errorf("表名不合法：%q", parent)
	}
	cutoff := now.UTC().AddDate(0, 0, -days)
	rows, err := db.QueryContext(ctx, `SELECT c.relname FROM pg_inherits i
 JOIN pg_class c ON c.oid = i.inhrelid
 WHERE i.inhparent = to_regclass($1)`, parent)
	if err != nil {
		return nil, err
	}
	pattern := regexp.MustCompile(`^` + parent + `_p(\d{4})(\d{2})$`)
	var due []Record
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return nil, err
		}
		m := pattern.FindStringSubmatch(name)
		if m == nil {
			continue // not created by EnsurePartitions; left for a person to decide
		}
		from, err := time.Parse("200601", m[1]+m[2])
		if err != nil {
			continue
		}
		if to := from.AddDate(0, 1, 0); !to.After(cutoff) {
			due = append(due, Record{Partition: name, From: from, To: to})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	sort.Slice(due, func(i, j int) bool { return due[i].From.Before(due[j].From) })
	for i := range due {
		if err := purgePartition(ctx, db, parent, &due[i]); err != nil {
			return due[:i], err
		}
	}
	return due, nil
}

func purgePartition(ctx context.Context, db *sql.DB, parent string, r *Record) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Block writes to the partition while it is counted and digested; the
	// parent is locked only by the DROP at the end, briefly.
	if _, err := tx.ExecContext(ctx, `LOCK TABLE `+r.Partition+` IN SHARE MODE`); err != nil {
		return err
	}
	if r.Rows, r.Digest, err = digestRows(ctx, tx, `SELECT row_to_json(p)::text FROM `+r.Partition+` p ORDER BY id`); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO purge_records (table_name, partition_name, range_from, range_to, row_count, digest)
 VALUES ($1, $2, $3, $4, $5, $6)`, parent, r.Partition, r.From, r.To, r.Rows, r.Digest); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE `+r.Partition); err != nil {
		return err
	}
	return tx.Commit()
}

// PurgeBatches deletes rows of a table that is not partitioned whose
// column is before the cutoff, batch rows per transaction, and records each
// batch. It returns the number of rows deleted.
func PurgeBatches(ctx context.Context, db *sql.DB, table, column string, before time.Time, batch int) (int64, error) {
	if !identifier.MatchString(table) || !identifier.MatchString(column) {
		return 0, fmt.Errorf("表名或列名不合法：%q.%q", table, column)
	}
	var total int64
	for {
		n, err := purgeBatch(ctx, db, table, column, before, batch)
		total += n
		if err != nil || n < int64(batch) {
			return total, err
		}
	}
}

func purgeBatch(ctx context.Context, db *sql.DB, table, column string, before time.Time, batch int) (int64, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	n, digest, err := digestRows(ctx, tx, `DELETE FROM `+table+` t WHERE ctid IN (
 SELECT ctid FROM `+table+` WHERE `+column+` < $1 ORDER BY `+column+` LIMIT $2 FOR UPDATE SKIP LOCKED)
 RETURNING row_to_json(t)::text`, before, batch)
	if err != nil || n == 0 {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO purge_records (table_name, range_to, row_count, digest) VALUES ($1, $2, $3, $4)`,
		table, before, n, digest); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// digestRows streams the rows of a query into SHA-256, one line per row.
func digestRows(ctx context.Context, tx *sql.Tx, query string, args ...any) (int64, string, error) {
	rows, err := tx.QueryContext(ctx, query, args...)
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
