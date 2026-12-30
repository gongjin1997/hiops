package site_test

import (
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func TestInventoryDecisionAtomicPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc, ctx := h.Server.Sites, t.Context()
	actor := httpx.Actor{ID: "initial-admin", Name: "reviewer"}
	req := func(target string) site.AcknowledgeExternalEventsRequest {
		return site.AcknowledgeExternalEventsRequest{TargetKey: target, ServiceName: "orders", EventIDs: []string{target + "1", target + "2"}}
	}
	for _, part := range []struct {
		name, event, table, condition string
	}{
		{"ack", "INSERT", "audit_env_events", "NEW.action='site.inventory.acknowledge_external'"},
		{"one-event", "UPDATE", "delivery_live_inventory_events", "NEW.run_id='first'"},
	} {
		t.Run(part.name, func(t *testing.T) {
			entry := site.LiveInventoryEntry{EnvID: h.EnvID, Product: "app", ServiceName: "orders", TargetKey: part.name, Version: "1", VersionID: "v1"}
			h.SeedInventory(t, entry)
			if _, err := h.DB.Exec(`INSERT INTO delivery_live_inventory_events(id,environment_id,target_key,source_kind,run_id)
 VALUES($1||'1',$2,$1,'ops_job','first'),($1||'2',$2,$1,'ops_job','last')`, part.name, h.EnvID); err != nil {
				t.Fatal(err)
			}
			defer testkit.SkipWrite(t, h.DB, part.event, part.table, part.condition)()
			n, err := svc.AcknowledgeExternalEvents(ctx, h.EnvID, actor, req(part.name))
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
	for _, want := range []int{2, 0} {
		if n, err := svc.AcknowledgeExternalEvents(ctx, h.EnvID, actor, req("ack")); err != nil || n != want {
			t.Errorf("acknowledged=%d want=%d err=%v", n, want, err)
		}
	}
}

func TestInventoryReviewOnlyDisplayedChangesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	for _, name := range []string{"api", "metrics"} {
		h.SeedInventory(t, site.LiveInventoryEntry{EnvID: h.EnvID, Product: "demo", ServiceName: name, TargetKey: "host-1"})
	}
	if _, err := h.DB.Exec(`INSERT INTO delivery_live_inventory_events(id,environment_id,target_key,service_name,source_kind,at)
 VALUES('metric',$1,'host-1','metrics','stack_ops','2026-01-02'),
 ('whole',$1,'host-1','','ops_job','2026-01-03'),('api',$1,'host-1','api','release','2026-01-04'),
 ('other',$1,'host-2','api','release','2026-01-05')`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/environments/" + h.EnvID + "/site/inventory"
	page := func(svc, values string, want int) site.InventoryEventPage {
		t.Helper()
		var p site.InventoryEventPage
		h.API("GET", base+"/changes?targetKey=host-1&serviceName="+svc+values, nil, want, &p)
		return p
	}
	first := page("api", "&pageSize=1", 200)
	if first.Total != 2 || len(first.Items) != 1 || first.Items[0].ID != "api" || page("api", "&pageSize=1&page=2", 200).Items[0].ID != "whole" {
		t.Fatal("wrong instance or page", first)
	}
	if _, err := h.DB.Exec(`INSERT INTO delivery_live_inventory_events(id,environment_id,target_key,service_name,source_kind) VALUES('later',$1,'host-1','api','release')`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	review := func(status int, ids ...string) {
		t.Helper()
		h.API("POST", base+"/acknowledge", site.AcknowledgeExternalEventsRequest{TargetKey: "host-1", ServiceName: "api", EventIDs: ids}, status, nil)
	}
	review(409, "api", "metric")
	review(409, "api", "other")
	review(422, "api", "api")
	review(422)
	if page("api", "", 200).Total != 3 {
		t.Fatal("partial confirmation committed")
	}
	review(200, first.Items[0].ID)
	pending := page("api", "", 200)
	if pending.Total != 2 || pending.Items[0].ID != "later" || pending.Items[1].ID != "whole" || page("metrics", "", 200).Total != 2 {
		t.Fatal("other pages or services acknowledged", pending)
	}
	done := page("api", "&state=reviewed", 200)
	if done.Total != 1 || done.Items[0].AcknowledgedAt == nil || done.Items[0].AcknowledgedBy == "" {
		t.Fatal("acknowledgement missing", done)
	}
	review(200, "whole")
	if p := page("metrics", "", 200); p.Total != 1 || p.Items[0].ID != "metric" {
		t.Fatal("host event should be shared only once", p)
	}
	page("api", "&state=wrong", 400)
	page("api", "&serviceName=metrics", 400)
	page("api", "&pageSize=201", 400)
}
