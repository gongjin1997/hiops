package site_test

import (
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/testkit"
)

func inventoryWithHistory(t testing.TB, entries int) *site.Service {
	t.Helper()
	db := testkit.Postgres(t)
	if _, err := db.ExecContext(t.Context(), site.Schema+site.ExternalEventsSchema+`
 INSERT INTO delivery_live_inventory(env_id,service_name,target_key,product)
 VALUES('env','app','host-1','sample'),('env','db','host-1','sample'),
       ('env','app','host-2','sample'),('env','other','host-3','unrelated');
 INSERT INTO delivery_live_inventory_events(id,env_id,target_key,source_kind,at,acknowledged_at)
 VALUES('elsewhere','other','host-1','ops_job',now(),NULL),('seen','env','host-1','ops_job',now(),now()),
       ('before','env','host-1','ops_job','2025-10-01',NULL);`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), `INSERT INTO delivery_live_inventory_events(id,env_id,target_key,source_kind,at,summary)
 SELECT host||'-'||lpad(n::text,6,'0'),'env',host,'ops_job','2025-12-01',repeat('note ',20)
 FROM generate_series(1,$1::int) n CROSS JOIN (VALUES('host-1'),('host-3')) h(host)`, entries); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(t.Context(), "ANALYZE delivery_live_inventory_events"); err != nil {
		t.Fatal(err)
	}
	return site.NewService(site.Options{DB: db})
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
