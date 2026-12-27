package site_test

import (
	"net/http"
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/testkit/sampleproduct"
)

func TestInventoryConfirmStatePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc, ctx := h.Server.SiteService(), t.Context()
	entry := site.LiveInventoryEntry{EnvID: h.EnvID, Product: "app", ServiceName: "orders", TargetKey: "host", Version: "1", VersionID: "v1", SourceStatus: site.LedgerSourceInferred}
	if err := svc.RecordExecutionSuccess(ctx, entry); err != nil {
		t.Fatal(err)
	}
	check := func(status, actor string) {
		t.Helper()
		rows, err := site.ListInventoryInstances(ctx, svc.DB, h.EnvID, "app", "orders")
		if err != nil || len(rows) != 1 || rows[0].SourceStatus != status || rows[0].ConfirmedBy != actor || (rows[0].ConfirmedAt == nil) != (actor == "") {
			t.Errorf("want %s confirmed by %q: rows=%+v err=%v", status, actor, rows, err)
		}
	}
	for _, actor := range []string{"original", "repeated"} {
		if err := svc.ConfirmInferredEntry(ctx, h.EnvID, "orders", "host", actor, actor, "user"); err != nil {
			t.Fatal(err)
		}
		check(site.LedgerSourceReconciled, "original")
	}
	entry.Version, entry.VersionID, entry.SourceStatus, entry.LastExecutionID = "2", "v2", site.LedgerSourceVerified, "run"
	if err := svc.RecordExecutionSuccess(ctx, entry); err != nil {
		t.Fatal(err)
	}
	check(site.LedgerSourceVerified, "")
	path := "/api/v1/environments/" + h.EnvID + "/site/inventory/confirm"
	h.API(http.MethodPost, path, map[string]any{"serviceName": "orders", "targetKey": "missing"}, http.StatusNotFound, nil)
	h.API(http.MethodPost, path, map[string]any{"serviceName": "orders", "targetKey": "host"}, http.StatusConflict, nil)
	check(site.LedgerSourceVerified, "")
	var audits int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND action='site.inventory.confirm'`, h.EnvID).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("confirmation audits=%d err=%v", audits, err)
	}
}

func TestInventoryDecisionAtomicPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc, ctx := h.Server.SiteService(), t.Context()
	for _, part := range []struct {
		name, event, table, condition string
		confirm                       bool
	}{
		{"confirm", "INSERT", "audit_env_events", "NEW.action='site.inventory.confirm'", true},
		{"ack", "INSERT", "audit_env_events", "NEW.action='site.inventory.acknowledge_external'", false},
		{"one-event", "UPDATE", "delivery_live_inventory_events", "NEW.run_id='first'", false},
	} {
		t.Run(part.name, func(t *testing.T) {
			entry := site.LiveInventoryEntry{EnvID: h.EnvID, Product: "app", ServiceName: "orders", TargetKey: part.name, Version: "1", VersionID: "v1", SourceStatus: site.LedgerSourceInferred}
			if err := svc.RecordExecutionSuccess(ctx, entry); err != nil {
				t.Fatal(err)
			}
			for _, run := range []string{"first", "last"} {
				if err := svc.RecordExternalChangeIfTracked(ctx, h.EnvID, part.name, "ops_job", run, "changed", "worker"); err != nil {
					t.Fatal(err)
				}
			}
			suppressSiteWrite(t, h.DB, part.event, part.table, part.condition)
			var n int64
			var err error
			if part.confirm {
				err = svc.ConfirmInferredEntry(ctx, h.EnvID, "orders", part.name, "actor", "actor", "user")
			} else {
				n, err = svc.AcknowledgeExternalEvents(ctx, h.EnvID, part.name, "actor", "actor", "user")
			}
			var touched int
			if readErr := h.DB.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM delivery_live_inventory WHERE env_id=$1 AND target_key=$2 AND (confirmed_at IS NOT NULL OR source_status<>'inferred'))+
 (SELECT count(*) FROM delivery_live_inventory_events WHERE env_id=$1 AND target_key=$2 AND acknowledged_at IS NOT NULL)+
 (SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND action LIKE 'site.inventory.%' AND resource_id IN ($2,'orders@'||$2))`, h.EnvID, part.name).Scan(&touched); readErr != nil {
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

// An installed stack of a historical product can supply a host. The current
// inventory and its inference audit must first appear together.
func historicStack(t *testing.T) *sampleproduct.ClusterHarness {
	t.Helper()
	h := sampleproduct.NewClusterHarness(t, 0)
	if _, err := h.DB.ExecContext(t.Context(), `INSERT INTO delivery_product_versions(id,product,version,format_version,scope,env_id,manifest_sha256)
 VALUES('v1','app','1',1,'env_local',$1,repeat('a',64))`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(t.Context(), `INSERT INTO delivery_version_services(id,version_id,service_name,app) VALUES('svc','v1','orders','demo')`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.EnvDB().ExecContext(t.Context(), `INSERT INTO delivery_projects(id,name,version) VALUES('history','旧工程','1');
 INSERT INTO deploy_stacks(family,id,payload) VALUES('dp_appmodel_job_t','stack','{"targetHosts":["node-1","node-2"]}');
 INSERT INTO delivery_service_logs(id,project_id,service_id,service_name,template_name,app_id,deploy_type,deploy_level,batch_id,status,callback_parameter)
 VALUES('source','history','tpl','orders','tpl','demo','appDeploy','M1',1,'success','{"jobId":"stack"}')`); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestInventoryBootstrapAuditPostgres(t *testing.T) {
	h := historicStack(t)
	svc, ctx := h.Server.SiteService(), t.Context()
	bootstrap := func() (site.BootstrapResult, error) {
		return svc.BootstrapInferredInventory(ctx, h.EnvID, "app", "actor", "actor", "user")
	}
	t.Run("audit", func(t *testing.T) {
		suppressSiteWrite(t, h.DB, "INSERT", "audit_env_events", "NEW.action='site.inventory.bootstrap_inferred'")
		got, err := bootstrap()
		rows, readErr := site.ListInventoryInstances(ctx, svc.DB, h.EnvID, "app", "")
		if err == nil || got.Inserted != 0 || readErr != nil || len(rows) != 0 {
			t.Errorf("partial bootstrap: result=%+v err=%v rows=%d read=%v", got, err, len(rows), readErr)
		}
	})
	for _, want := range []int{2, 0} {
		if got, err := bootstrap(); err != nil || got.Inserted != want || got.Skipped != 0 {
			t.Fatalf("result=%+v want=%d err=%v", got, want, err)
		}
	}
}
