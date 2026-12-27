package site_test

import (
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/testkit/sampleproduct"
)

func TestInventoryDecisionAtomicPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc, ctx := h.Server.SiteService(), t.Context()
	for _, part := range []struct {
		name, event, table, condition string
	}{
		{"ack", "INSERT", "audit_env_events", "NEW.action='site.inventory.acknowledge_external'"},
		{"one-event", "UPDATE", "delivery_live_inventory_events", "NEW.run_id='first'"},
	} {
		t.Run(part.name, func(t *testing.T) {
			entry := site.LiveInventoryEntry{EnvID: h.EnvID, Product: "app", ServiceName: "orders", TargetKey: part.name, Version: "1", VersionID: "v1"}
			if err := svc.RecordExecutionSuccess(ctx, entry); err != nil {
				t.Fatal(err)
			}
			for _, run := range []string{"first", "last"} {
				if err := svc.RecordExternalChangeIfTracked(ctx, h.EnvID, part.name, "ops_job", run, "changed", "worker"); err != nil {
					t.Fatal(err)
				}
			}
			suppressSiteWrite(t, h.DB, part.event, part.table, part.condition)
			n, err := svc.AcknowledgeExternalEvents(ctx, h.EnvID, part.name, "actor", "actor", "user")
			var touched int
			if readErr := h.DB.QueryRowContext(ctx, `SELECT

 (SELECT count(*) FROM delivery_live_inventory_events WHERE environment_id=$1 AND target_key=$2 AND acknowledged_at IS NOT NULL)+
 (SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action LIKE 'site.inventory.%' AND resource_id=$2)`, h.EnvID, part.name).Scan(&touched); readErr != nil {
				t.Fatal(readErr)
			}
			if err == nil || n != 0 || touched != 0 {
				t.Errorf("partial decision n=%d err=%v touched=%d", n, err, touched)
			}
		})
	}
	for _, want := range []int64{2, 0} {
		if n, err := svc.AcknowledgeExternalEvents(ctx, h.EnvID, "ack", "reviewer", "reviewer", "user"); err != nil || n != want {
			t.Errorf("acknowledged=%d want=%d err=%v", n, want, err)
		}
	}
}
