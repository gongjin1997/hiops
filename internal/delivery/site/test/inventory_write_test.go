package site_test

import (
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/testkit/sampleproduct"
)

func TestInventoryVersionPairPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc := h.Server.SiteService()
	ctx := t.Context()
	record := func(target, name, id, previous, previousID string) {
		t.Helper()
		entry := site.LiveInventoryEntry{EnvID: h.EnvID, Product: "sample", ServiceName: "api", TargetKey: target, Version: name, VersionID: id}
		if err := svc.RecordExecutionSuccess(ctx, entry); err != nil {
			t.Fatal(err)
		}
		var got, gotID string
		if err := h.DB.QueryRowContext(ctx, `SELECT previous_version,previous_version_id FROM delivery_live_inventory
    WHERE env_id=$1 AND service_name='api' AND target_key=$2`, h.EnvID, target).Scan(&got, &gotID); err != nil {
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
	// A historical row may have a label but no version ID. Do not pair
	// its label with the earlier version's ID when the next receipt arrives.
	record("legacy", "v1", "a", "", "")
	record("legacy", "v2", "", "v1", "a")
	record("legacy", "v3", "c", "v2", "")
}

func TestInventoryWriteAtomicPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc := h.Server.SiteService()
	ctx := t.Context()
	entry := site.LiveInventoryEntry{EnvID: h.EnvID, Product: "sample", ServiceName: "api", TargetKey: "host-1", Version: "v1", VersionID: "a"}
	if err := svc.RecordExecutionSuccess(ctx, entry); err != nil {
		t.Fatal(err)
	}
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
				if err := svc.RecordExternalChangeIfTrackedTx(ctx, tx, h.EnvID, "unknown", "ops_job", "job", "noop", "user"); err != nil {
					t.Fatal(err)
				}
				err = svc.RecordExternalChangeIfTrackedTx(ctx, tx, h.EnvID, "host-1", "ops_job", "job", "update", "user")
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
			if err := h.DB.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM delivery_live_inventory WHERE env_id=$1 AND version_id='a'),
                (SELECT count(*) FROM delivery_live_inventory_events WHERE env_id=$1)`, h.EnvID).Scan(&tracked, &events); err != nil || tracked != 1 || events != 0 {
				t.Errorf("tracked=%d events=%d err=%v", tracked, events, err)
			}
		})
	}
}
