package retention_test

import (
	"database/sql"
	"errors"
	"reflect"
	"testing"
	"time"

	"hiops/examples/retention"
	"hiops/internal/testkit"
)

const emptyDigest = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"

func date(y int, m time.Month, d int) time.Time { return time.Date(y, m, d, 12, 0, 0, 0, time.UTC) }

func TestAuditDaysLowerBound(t *testing.T) {
	for days, ok := range map[int]bool{0: false, 90: false, 179: false, 180: true, 365: true} {
		if err := retention.ValidateAuditDays(days); (err == nil) != ok {
			t.Errorf("ValidateAuditDays(%d) = %v, want ok=%v", days, err, ok)
		}
	}
}

func partitions(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT c.relname FROM pg_inherits i JOIN pg_class c ON c.oid=i.inhrelid
 WHERE i.inhparent=to_regclass('audit_events') ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		out = append(out, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPartitionsAheadAndPurgeRecords(t *testing.T) {
	db := testkit.Postgres(t)
	ctx := t.Context()
	if _, err := db.Exec(retention.Schema); err != nil {
		t.Fatal(err)
	}
	now := date(2026, time.December, 10)
	for _, at := range []time.Time{now, now} { // twice: idempotent
		if err := retention.EnsurePartitions(ctx, db, "audit_events", at, 2); err != nil {
			t.Fatal(err)
		}
	}
	if got, want := partitions(t, db), []string{"audit_events_p202612", "audit_events_p202701", "audit_events_p202702"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("partitions = %v, want %v", got, want)
	}
	// Older months, as an instance that has run for a while has them.
	if err := retention.EnsurePartitions(ctx, db, "audit_events", date(2026, time.March, 1), 3); err != nil {
		t.Fatal(err)
	}
	for _, e := range []struct {
		at     time.Time
		action string
	}{
		{date(2026, time.March, 2), "login"}, {date(2026, time.March, 9), "deploy"}, {date(2026, time.March, 30), "approve"},
		{date(2026, time.May, 3), "login"}, {date(2026, time.May, 20), "logout"},
		{date(2026, time.June, 30), "deploy"}, {now, "login"},
	} {
		if _, err := db.Exec(`INSERT INTO audit_events (occurred_at, actor, action) VALUES ($1, 'alice', $2)`, e.at, e.action); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := retention.PurgePartitions(ctx, db, "audit_events", 90, now); !errors.Is(err, retention.ErrTooShort) {
		t.Fatalf("purge with 90 days = %v, want ErrTooShort", err)
	}
	// 180 days before 2026-12-10 is 2026-06-13: March, April and May go;
	// June ends after the cutoff and stays.
	records, err := retention.PurgePartitions(ctx, db, "audit_events", 180, now)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	var counts []int64
	for _, r := range records {
		names = append(names, r.Partition)
		counts = append(counts, r.Rows)
	}
	if !reflect.DeepEqual(names, []string{"audit_events_p202603", "audit_events_p202604", "audit_events_p202605"}) ||
		!reflect.DeepEqual(counts, []int64{3, 0, 2}) {
		t.Fatalf("purged %v with %v rows, want March/April/May with 3/0/2", names, counts)
	}
	if records[1].Digest != emptyDigest || records[0].Digest == records[2].Digest || len(records[0].Digest) != 64 {
		t.Fatalf("digests %q %q %q", records[0].Digest, records[1].Digest, records[2].Digest)
	}
	if got := partitions(t, db); !reflect.DeepEqual(got, []string{"audit_events_p202606", "audit_events_p202612", "audit_events_p202701", "audit_events_p202702"}) {
		t.Fatalf("partitions left = %v", got)
	}
	var stored, storedRows int64
	if err := db.QueryRow(`SELECT count(*), sum(row_count) FROM purge_records WHERE table_name='audit_events'`).Scan(&stored, &storedRows); err != nil {
		t.Fatal(err)
	}
	if stored != 3 || storedRows != 5 {
		t.Fatalf("purge records: %d with %d rows, want 3 with 5", stored, storedRows)
	}
}

func TestPurgeBatchesLeavesATracePerBatch(t *testing.T) {
	db := testkit.Postgres(t)
	ctx := t.Context()
	if _, err := db.Exec(retention.Schema + `CREATE TABLE gateway_calls (id bigserial PRIMARY KEY, called_at timestamptz NOT NULL);
INSERT INTO gateway_calls (called_at) SELECT timestamptz '2026-01-01' + n * interval '1 hour' FROM generate_series(1, 25) n;
INSERT INTO gateway_calls (called_at) SELECT timestamptz '2026-12-01' + n * interval '1 hour' FROM generate_series(1, 5) n;`); err != nil {
		t.Fatal(err)
	}
	n, err := retention.PurgeBatches(ctx, db, "gateway_calls", "called_at", date(2026, time.June, 1), 10)
	if err != nil || n != 25 {
		t.Fatalf("PurgeBatches = %d, %v; want 25", n, err)
	}
	var left, batches, recorded int64
	if err := db.QueryRow(`SELECT (SELECT count(*) FROM gateway_calls),
 (SELECT count(*) FROM purge_records WHERE table_name='gateway_calls'),
 (SELECT sum(row_count) FROM purge_records WHERE table_name='gateway_calls')`).Scan(&left, &batches, &recorded); err != nil {
		t.Fatal(err)
	}
	if left != 5 || batches != 3 || recorded != 25 {
		t.Fatalf("left=%d batches=%d recorded=%d, want 5, 3, 25", left, batches, recorded)
	}
}
