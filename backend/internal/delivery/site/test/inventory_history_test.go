package site_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func inventoryWithHistory(t testing.TB, entries int) *site.Service {
	t.Helper()
	db := testkit.Platform(t)
	if _, err := db.ExecContext(t.Context(), `
 INSERT INTO delivery_live_inventory(environment_id,service_name,target_key,product)
 VALUES('env','app','host-1','sample'),('env','db','host-1','sample'),
       ('env','app','host-2','sample'),('env','other','host-3','unrelated');
 INSERT INTO delivery_live_inventory_events(id,environment_id,target_key,source_kind,at,acknowledged_at)
 VALUES('elsewhere','other','host-1','ops_job',now(),NULL),('seen','env','host-1','ops_job',now(),now()),
       ('before','env','host-1','ops_job','2025-10-01',NULL);`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO delivery_live_inventory_events(id,environment_id,target_key,source_kind,at,summary)
 SELECT host||'-'||lpad(n::text,6,'0'),'env',host,'ops_job','2025-12-01',repeat('note ',20)
 FROM generate_series(1,$1::int) n CROSS JOIN (VALUES('host-1'),('host-3')) h(host)`, entries); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "ANALYZE delivery_live_inventory_events"); err != nil {
		t.Fatal(err)
	}
	return site.NewService(site.Options{DB: db})
}

func TestInventoryEventScopePostgres(t *testing.T) {
	s := inventoryWithHistory(t, 2)
	entries, err := s.ListLiveInventory(t.Context(), "env", "sample", "db")
	if err != nil || len(entries) != 1 || entries[0].EnvID != "env" || entries[0].TargetKey != "host-1" || len(entries[0].RecentExternalEvents) == 0 {
		t.Fatalf("missing parent scope or events: %v", err)
	}
	raw, err := json.Marshal(entries[0].RecentExternalEvents[0])
	if err != nil {
		t.Fatal(err)
	}
	var event map[string]any
	if err := json.Unmarshal(raw, &event); err != nil || event["id"] == nil || event["sourceKind"] == nil || event["at"] == nil || event["envId"] != nil || event["targetKey"] != nil {
		t.Fatalf("unexpected event %s: %v", raw, err)
	}
}

func TestInventoryRecentChangesPostgres(t *testing.T) {
	s := inventoryWithHistory(t, 50)
	for _, service := range []string{"", "app", "db"} {
		items, err := s.ListLiveInventory(t.Context(), "env", "sample", service)
		want := map[string]int{"": 3, "app": 2, "db": 1}[service]
		if err != nil || len(items) != want {
			t.Fatalf("service=%s rows=%d err=%v", service, len(items), err)
		}
		for _, it := range items {
			recent := it.RecentExternalEvents
			if it.TargetKey == "host-2" {
				if it.ExternalChanges != 0 || len(recent) != 0 {
					t.Errorf("unrelated events attributed to %s", it.TargetKey)
				}
				continue
			}
			if it.ExternalChanges != 51 || len(recent) != 3 || recent[0].ID != "host-1-000050" || recent[1].ID != "host-1-000049" || recent[2].ID != "host-1-000048" {
				t.Errorf("service=%s target=%s count=%d recent=%d", it.ServiceName, it.TargetKey, it.ExternalChanges, len(recent))
			}
		}
	}
}

func BenchmarkInventoryHistoryPostgres(b *testing.B) {
	s := inventoryWithHistory(b, 10000)
	for _, name := range []string{"inventory", "specs"} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if name == "inventory" {
					items, err := s.ListLiveInventory(b.Context(), "env", "sample", "app")
					if err != nil || len(items) != 2 || items[0].ExternalChanges != 10001 || len(items[0].RecentExternalEvents) != 3 {
						b.Fatalf("inventory result=%d err=%v", len(items), err)
					}
				} else {
					specs, err := s.GetRunningSpecs(b.Context(), "env", "sample")
					if err != nil || len(specs) != 2 {
						b.Fatalf("specs=%d err=%v", len(specs), err)
					}
				}
			}
		})
	}
}

func TestRunningSpecsMixedPostgres(t *testing.T) {
	s := inventoryWithHistory(t, 0)
	ctx := t.Context()
	if _, err := s.DB.ExecContext(ctx, `UPDATE delivery_live_inventory
 SET version='1.2', running_spec='{"cpu":"500m","memory":"1Gi"}', running_replicas=7;
 UPDATE delivery_live_inventory SET version='1.3',running_spec='{"cpu":"0.5","memory":"1024Mi","image":"web-b"}'
 WHERE target_key='host-2';
 INSERT INTO delivery_live_inventory(environment_id,product,service_name,target_key,target_kind,running_replicas,running_spec)
 VALUES ('env','sample','cache','deploy-1','container',3,'{"cpu":"500m"}'),
        ('env','sample','cache','deploy-2','container',4,'{"cpu":"501m"}'),
        ('other','sample','db','db-1','container',99,'{}')`); err != nil {
		t.Fatal(err)
	}
	rows, err := s.GetRunningSpecs(ctx, "env", "sample")
	if err != nil || len(rows) != 3 {
		t.Fatalf("rows=%+v, err=%v", rows, err)
	}
	app, cache, db := rows[0], rows[1], rows[2]
	if app.ServiceName != "app" || app.Mixed || app.RunningVersion != "" || app.RunningReplicas != 2 || len(app.RunningSpec) != 2 || app.RunningSpec["image"] != "" {
		t.Fatalf("same quantities, different versions: %+v", app)
	}
	if cache.ServiceName != "cache" || !cache.Mixed || cache.RunningReplicas != 7 || cache.RunningSpec != nil {
		t.Fatalf("mixed specs: %+v", cache)
	}
	if db.ServiceName != "db" || db.RunningReplicas != 1 || db.RunningVersion != "1.2" || db.RunningSpec["cpu"] != "500m" {
		t.Fatalf("db: %+v", db)
	}
}

func TestInventoryProductScopePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	if _, err := h.DB.ExecContext(t.Context(), `INSERT INTO delivery_live_inventory(environment_id,product,service_name,target_key,target_kind,running_replicas,version)
 VALUES($1,'alpha','app','deploy-a','container',3,'1.0'),($1,'beta','app','deploy-b','container',5,'2.0')`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	base := "/api/v1/environments/" + h.EnvID + "/site/inventory"
	for _, tc := range []struct {
		product, version string
		n                int
	}{{"alpha", "1.0", 3}, {"beta", "2.0", 5}} {
		var result struct {
			Items []site.RunningSpecItem
			Total int
		}
		h.API(http.MethodGet, base+"/running-specs?product="+tc.product, nil, 200, &result)
		if result.Total != 1 || len(result.Items) != 1 || result.Items[0].RunningReplicas != tc.n || result.Items[0].RunningVersion != tc.version {
			t.Fatalf("%s: %+v", tc.product, result)
		}
	}
	var all struct {
		Items []site.LiveInventoryEntry
		Total int
	}
	h.API(http.MethodGet, base+"?serviceName=app", nil, 200, &all)
	if all.Total != 2 || len(all.Items) != 2 {
		t.Fatalf("ledger: %+v", all)
	}
	if _, err := h.DB.ExecContext(t.Context(), `INSERT INTO delivery_live_inventory(environment_id,product,service_name,target_key,running_spec)
 VALUES($1,'alpha','worker','host','{"unused":1}'),($1,'','unset','host','{}'),('other','outside','app','host','{}')`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	var products struct {
		Items []string
		Total int
	}
	h.API(http.MethodGet, base+"/products", nil, 200, &products)
	if products.Total != 2 || len(products.Items) != 2 || products.Items[0] != "alpha" || products.Items[1] != "beta" {
		t.Fatalf("live products: %+v", products)
	}
	for _, extra := range []string{"/products?product=alpha", "/products?serviceName=app", "/running-specs", "/running-specs?product=", "/running-specs?product=%20", "/running-specs?product=alpha&product=beta", "/running-specs?product=alpha&serviceName=app", "/running-specs?product=%ZZ", "?product=alpha&product=beta", "?serviceName=app&serviceName=db", "?serviceName=%ZZ", "?service=app"} {
		t.Run(extra, func(t *testing.T) {
			resp := h.DoRaw(http.MethodGet, base+extra, nil, nil)
			defer resp.Body.Close()
			if resp.StatusCode != 400 {
				t.Fatalf("GET %s got %d, want 400", extra, resp.StatusCode)
			}
		})
	}
}

func TestInventoryInvalidFieldsPostgres(t *testing.T) {
	s := inventoryWithHistory(t, 1)
	if _, err := s.DB.ExecContext(t.Context(), `UPDATE delivery_live_inventory SET running_spec='{"field":3}' WHERE service_name='db'`); err != nil {
		t.Fatal(err)
	}
	if items, err := s.ListLiveInventory(t.Context(), "env", "sample", ""); err == nil || items != nil {
		t.Fatalf("expected no partial inventory, got %d rows, err=%v", len(items), err)
	}
}
