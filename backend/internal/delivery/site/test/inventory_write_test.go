package site_test

import (
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/testkit/sampleproduct"
)

func TestInventoryVersionPairPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc := h.Server.Sites
	ctx := t.Context()
	record := func(target, name, id, previous, previousID string) {
		t.Helper()
		entry := site.LiveInventoryEntry{EnvID: h.EnvID, Product: "sample", ServiceName: "api", TargetKey: target, Version: name, VersionID: id}
		h.SeedInventory(t, entry)
		var got, gotID string
		if err := h.DB.QueryRowContext(ctx, `SELECT previous_version,previous_version_id FROM delivery_live_inventory
    WHERE environment_id=$1 AND service_name='api' AND target_key=$2`, h.EnvID, target).Scan(&got, &gotID); err != nil {
			t.Fatal(err)
		}
		if got != previous || gotID != previousID {
			t.Errorf("%s %s/%s: previous=%s/%s want %s/%s", target, name, id, got, gotID, previous, previousID)
		}
	}
	record("host-1", "v1", "a", "", "")
	record("host-1", "v2", "b", "v1", "a")
	record("host-1", "v2", "c", "v2", "b")
	record("host-1", "v2", "c", "v2", "b")
	record("host-1", "v2-renamed", "c", "v2", "b")
	record("host-1", "v3", "d", "v2-renamed", "c")
	for _, e := range []site.LiveInventoryEntry{{Version: "v4"}, {VersionID: "e"}} {
		e.EnvID, e.ServiceName, e.TargetKey, e.Product = h.EnvID, "api", "host-1", "sample"
		tx, err := svc.DB.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		err = svc.RecordExecutionSuccessTx(ctx, tx, e)
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			t.Fatal(rollbackErr)
		}
		if err == nil || err.Error() != "现网台账的版本与版本编号必须同时填写" {
			t.Fatalf("partial version identity: %v", err)
		}
	}
	record("host-1", "v3", "d", "v2-renamed", "c")
	// Standalone manifests have no version. They must not create a fictitious
	// rollback target, nor carry an old product's version into a new one.
	for _, tc := range []struct{ product, version, id, previous, previousID string }{
		{"sample", "v1", "a", "", ""}, {"sample", "", "", "v1", "a"}, {"sample", "", "", "v1", "a"},
		{"sample", "v2", "b", "v1", "a"},
	} {
		entry := site.LiveInventoryEntry{EnvID: h.EnvID, ServiceName: "api", TargetKind: "container", TargetKey: "container:sample/api",
			Product: tc.product, Version: tc.version, VersionID: tc.id, PreviousVersion: "forged", PreviousVersionID: "bogus",
		}
		h.SeedInventory(t, entry)
		var previous, id string
		if err := h.DB.QueryRowContext(ctx, `SELECT previous_version,previous_version_id FROM delivery_live_inventory WHERE environment_id=$1 AND service_name='api' AND target_key='container:sample/api'`, h.EnvID).Scan(&previous, &id); err != nil || previous != tc.previous || id != tc.previousID {
			t.Fatalf("%+v got %q/%q err=%v", tc, previous, id, err)
		}
	}
}

func TestInventoryWriteAtomicPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc := h.Server.Sites
	ctx := t.Context()
	entry := site.LiveInventoryEntry{EnvID: h.EnvID, Product: "sample", ServiceName: "api", TargetKey: "host-1", Version: "v1", VersionID: "a"}
	h.SeedInventory(t, entry)
	// A suppressed operation is a zero-row success in database/sql. It
	// must roll back with the receipt or removal that required this write.
	for _, tc := range []struct{ name, operation string }{
		{"install", "INSERT ON delivery_live_inventory"},
		{"upgrade", "UPDATE ON delivery_live_inventory"},
		{"external", "INSERT ON delivery_live_inventory_events"},
		{"archive", "INSERT ON delivery_live_inventory_events"},
		{"remove", "DELETE ON delivery_live_inventory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			if _, err := tx.ExecContext(ctx, `CREATE FUNCTION omit_inventory() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
            CREATE TRIGGER omit_inventory BEFORE `+tc.operation+` FOR EACH ROW EXECUTE FUNCTION omit_inventory()`); err != nil {
				t.Fatal(err)
			}
			switch tc.name {
			case "install", "upgrade":
				next := entry
				if tc.name == "install" {
					next.TargetKey = "host-2"
				}
				next.Version, next.VersionID = "v2", "b"
				err = svc.RecordExecutionSuccessTx(ctx, tx, next)
			case "external":
				source := site.ExternalSource{Kind: "ops_job", RunID: "job", Actor: "user"}
				if err := svc.RecordExternalChangesIfTrackedTx(ctx, tx, h.EnvID, source, []site.ExternalChange{{TargetKey: "unknown", Summary: "noop"}}); err != nil {
					t.Fatal(err)
				}
				err = svc.RecordExternalChangesIfTrackedTx(ctx, tx, h.EnvID, source, []site.ExternalChange{{TargetKey: "host-1", Summary: "update"}})
			default:
				if err := svc.DeleteLiveInventoryWithAuditTx(ctx, tx, h.EnvID, "api", "unknown", "run", "", "user"); err != nil {
					t.Fatal(err)
				}
				err = svc.DeleteLiveInventoryWithAuditTx(ctx, tx, h.EnvID, "api", "host-1", "run", "", "user")
			}
			if err == nil {
				t.Fatalf("missing %s write accepted", tc.name)
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}
			var tracked, events int
			if err := h.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM delivery_live_inventory WHERE environment_id=$1 AND version_id='a'),
                (SELECT count(*) FROM delivery_live_inventory_events WHERE environment_id=$1)`, h.EnvID).Scan(&tracked, &events); err != nil || tracked != 1 || events != 0 {
				t.Errorf("tracked=%d events=%d err=%v", tracked, events, err)
			}
		})
	}
}

func TestInventorySingleBatchParityPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc := h.Server.Sites
	ctx := t.Context()
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	execute := func(query string) {
		t.Helper()
		if _, err := tx.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	checked := time.Date(2026, 12, 21, 10, 14, 20, 456000, time.UTC)
	first := []site.LiveInventoryEntry{
		{
			EnvID: h.EnvID, ServiceName: "ledger", TargetKey: "order,1", Product: "checkout", Version: "v1", VersionID: "first",
			PreviousVersion: "v0", PreviousVersionID: "base", TemplateRef: "order", TemplateVersion: "2.0",
			ArtifactDigest: "digest", ParamSnapshotDigest: "frozen", RunningReplicas: -1,
			RunningSpec: map[string]string{"a,b": "one"}, LastExecutionID: "r1",
			LastCheckStatus: "passed", LastCheckAt: &checked,
		},
		{EnvID: h.EnvID, ServiceName: "ledger", TargetKey: "container:two", TargetKind: "container",
			Product: "checkout", Version: "v3", VersionID: "third", RunningReplicas: 3, RunningSpec: map[string]string{"code": "值,一"}},
	}
	next := []site.LiveInventoryEntry{
		{EnvID: h.EnvID, ServiceName: "ledger", TargetKey: "order,1", Product: "checkout", Version: "v2", VersionID: "second", LastExecutionID: "r2"},
		{EnvID: h.EnvID, ServiceName: "ledger", TargetKey: "container:two", TargetKind: "container", Product: "checkout", Version: "v3", VersionID: "third", LastExecutionID: "r3", RunningReplicas: 4},
	}
	read := func() string {
		t.Helper()
		var raw string
		if err := tx.QueryRowContext(ctx, `SELECT jsonb_agg(to_jsonb(i) ORDER BY target_key)::text
    FROM delivery_live_inventory i WHERE environment_id=$1 AND service_name='ledger'`, h.EnvID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	// In the same transaction now() stays fixed, so compare every stored column.
	for _, entries := range [][]site.LiveInventoryEntry{first, next, next} {
		execute("SAVEPOINT before_inventory")
		for _, entry := range entries {
			if err := svc.RecordExecutionSuccessTx(ctx, tx, entry); err != nil {
				t.Fatal(err)
			}
		}
		single := read()
		execute("ROLLBACK TO SAVEPOINT before_inventory")
		if err := svc.RecordExecutionSuccessBatchTx(ctx, tx, entries); err != nil {
			t.Fatal(err)
		}
		if read() != single {
			t.Fatalf("different inventory for %s", entries[0].LastExecutionID)
		}
		execute("RELEASE SAVEPOINT before_inventory")
	}
	if first[0].RunningReplicas != -1 || first[0].TargetKind != "" {
		t.Fatal("write changed caller's input")
	}
}

func TestInventoryCheckGenerationPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc, ctx := h.Server.Sites, t.Context()
	checked := time.Date(2026, 12, 22, 1, 2, 3, 0, time.UTC)
	first := site.LiveInventoryEntry{EnvID: h.EnvID, ServiceName: "api", TargetKey: "node", Product: "sample",
		Version: "v1", VersionID: "one", LastExecutionID: "r1", LastCheckStatus: "passed", LastCheckAt: &checked}
	h.SeedInventory(t, first)
	var absent bool
	if err := h.DB.QueryRowContext(ctx, `SELECT last_check_status='' AND last_check_at IS NULL FROM delivery_live_inventory WHERE environment_id=$1 AND target_key='node'`, h.EnvID).Scan(&absent); err != nil || !absent {
		t.Fatal("receipt supplied its own check", err)
	}
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_live_inventory SET last_check_status='passed',last_check_at=$2 WHERE environment_id=$1 AND target_key='node'`, h.EnvID, checked); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"replay", "new release", "same label", "reinstall", "different product", "different kind", "empty product", "batch conflict", "stale result", "batch"} {
		t.Run(name, func(t *testing.T) {
			tx, err := h.DB.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback()
			next := first
			next.LastCheckStatus, next.LastCheckAt = "", nil
			wantStatus := ""
			var wantAt *time.Time
			switch name {
			case "replay":
				wantStatus, wantAt = first.LastCheckStatus, first.LastCheckAt
			case "new release":
				next.Version, next.VersionID = "v2", "two"
			case "same label":
				next.VersionID = "two"
			case "reinstall", "batch":
				next.LastExecutionID = "r2"
			case "different product", "batch conflict":
				next.Product = "other"
			case "different kind":
				next.TargetKind = "container"
			case "empty product":
				next.Product = ""
			case "stale result":
				next.LastCheckStatus = "failed"
				wantStatus, wantAt = first.LastCheckStatus, first.LastCheckAt
			}
			if name == "batch" || name == "batch conflict" {
				other := first
				other.TargetKey = "other"
				err = svc.RecordExecutionSuccessBatchTx(ctx, tx, []site.LiveInventoryEntry{next, other})
			} else {
				err = svc.RecordExecutionSuccessTx(ctx, tx, next)
			}
			wantReject := next.Product != first.Product || name == "different kind"
			if (err != nil) != wantReject {
				t.Fatalf("receipt rejected=%v want=%v err=%v", err != nil, wantReject, err)
			}
			if wantReject {
				wantStatus, wantAt = first.LastCheckStatus, first.LastCheckAt
			}
			var status string
			var at *time.Time
			if err := tx.QueryRowContext(ctx, `SELECT last_check_status,last_check_at FROM delivery_live_inventory WHERE environment_id=$1 AND service_name='api' AND target_key='node'`, h.EnvID).Scan(&status, &at); err != nil {
				t.Fatal(err)
			}
			if status != wantStatus || (at == nil) != (wantAt == nil) || at != nil && !at.Equal(*wantAt) {
				t.Fatalf("last check=(%q,%v), want (%q,%v)", status, at, wantStatus, wantAt)
			}
		})
	}
}
