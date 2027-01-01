package site_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func inventoryWithHistory(t testing.TB, entries int) *site.Service {
	t.Helper()
	db := testkit.Platform(t)
	testkit.AddEnvironment(t, db, "env")
	testkit.AddEnvironment(t, db, "other")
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
	if err != nil || len(entries) != 1 || entries[0].EnvID != "env" || entries[0].TargetKey != "host-1" || entries[0].ExternalChanges != 3 {
		t.Fatalf("missing parent scope or events: %v", err)
	}
	page, err := s.ListInventoryChanges(t.Context(), "env", "db", "host-1", false, httpx.PageParams{Page: 1, PageSize: 2})
	if err != nil || page.Total != 3 || len(page.Items) != 2 {
		t.Fatal("event scope", page, err)
	}
	raw, err := json.Marshal(page.Items[0])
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
			page, err := s.ListInventoryChanges(t.Context(), "env", it.ServiceName, it.TargetKey, false, httpx.PageParams{Page: 1, PageSize: 3})
			if err != nil || page.Total != it.ExternalChanges {
				t.Fatal("event counts", page.Total, err)
			}
			recent := page.Items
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
					if err != nil || len(items) != 2 || items[0].ExternalChanges != 10001 {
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
 VALUES($1,'alpha','worker','host','{"unused":1}'),('main','outside','app','host','{}')`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(t.Context(), `INSERT INTO delivery_live_inventory(environment_id,product,service_name,target_key) VALUES($1,'','unset','host')`, h.EnvID); err == nil {
		t.Fatal("台账允许缺少产品")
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

// 验收、节点安装和人工核对分别来自不同记录，不能改写彼此。
func TestDeliveryEvidenceAndInstallationAttributionPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := h.DB.Exec(q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO delivery_product_versions(id,product,version,manifest_sha256) VALUES('v','shop','1.0','digest');
 INSERT INTO delivery_version_services(id,version_id,service_name,app) VALUES('svc','v','api','store'),('db','v','database','sql'),('sync','v','sync','store')`)
	exec(`INSERT INTO exec_runs(id,environment_id,kind,source_ref,status) VALUES('delivered',$1,'delivery_plan','project','succeeded')`, h.EnvID)
	exec(`INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,status,execution_run_id) VALUES('project',$1,'shop test','shop','deploy','accepted','delivered')`, h.EnvID)
	exec(`INSERT INTO delivery_acceptance_reports(id,project_id,environment_id,product,scenario,report_digest,snapshot_json)
 VALUES('report','project',$1,'shop','deploy','test','{}')`, h.EnvID)
	entry := site.LiveInventoryEntry{EnvID: h.EnvID, ServiceName: "api", TargetKey: "app-01", Product: "shop", Version: "1.0", VersionID: "v", LastExecutionID: "delivered"}
	h.SeedInventory(t, entry)
	entry.ServiceName, entry.LastExecutionID = "database", ""
	h.SeedInventory(t, entry)
	exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash) VALUES('n',$1,'app-01','192.0.2.1','n-hash')`, h.EnvID)
	exec(`INSERT INTO release_records(id,environment_id,name,application,artifact_id,artifact_name,artifact_version,artifact_filename,artifact_sha256,artifact_size,config_version_id,config_sha256,requested_by,status)
 VALUES('release',$1,'hotfix','store','art','billing','1.7','pkg',repeat('a',64),2,'cfg-42',repeat('b',64),'admin','failed')`, h.EnvID)
	exec(`INSERT INTO release_tasks(environment_id,id,release_id,node_id,node_name,status) VALUES ($1,'task','release','n','app-01','succeeded')`, h.EnvID)
	exec(`INSERT INTO release_installations(node_id,application,task_id,queue_seq)
 SELECT node_id,'store',id,queue_seq FROM release_tasks WHERE id='task'`)
	record := func(source site.ExternalSource) {
		t.Helper()
		tx, err := h.DB.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err = h.Server.Sites.RecordExternalChangesIfTrackedTx(t.Context(), tx, h.EnvID, source, []site.ExternalChange{{TargetKey: "app-01", Summary: "test"}}); err != nil {
			t.Fatal(err)
		}
		if err = tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	release := site.ExternalSource{Kind: "release", RunID: "release", Application: "store"}
	record(release)
	row := func(service string) site.LiveInventoryEntry {
		t.Helper()
		entries, err := h.Server.Sites.ListLiveInventory(t.Context(), h.EnvID, "shop", service)
		if err != nil || len(entries) != 1 {
			t.Fatal("missing inventory", err)
		}
		return entries[0]
	}
	api := row("api")
	if api.Version != "1.0" || api.Project == nil || api.Project.ID != "project" || api.Project.AcceptedAt == nil || api.Project.SignedAt != nil || api.Installation == nil || api.Installation.ReleaseID != "release" || api.Installation.ArtifactVersion != "1.7" || api.Installation.ConfigVersionID != "cfg-42" || api.ExternalChanges != 1 {
		t.Fatalf("wrong delivery and release evidence: %+v", api)
	}
	exec(`INSERT INTO release_records(id,environment_id,name,application,artifact_id,artifact_name,artifact_version,artifact_filename,artifact_sha256,artifact_size,config_version_id,config_sha256,requested_by,status)
 VALUES('newer',$1,'hotfix','store','art','billing','2','pkg',repeat('a',64),2,'cfg-43',repeat('b',64),'admin','failed')`, h.EnvID)
	exec(`INSERT INTO release_tasks(environment_id,id,release_id,node_id,node_name,status,result_uncertain) VALUES ($1,'newer','newer','n','app-01','failed',true)`, h.EnvID)
	if api = row("api"); api.Installation != nil || api.Project == nil {
		t.Errorf("uncertain newer task confused acceptance with installation: %+v", api)
	}
	exec(`UPDATE release_tasks SET result_uncertain=false WHERE id='newer'`)
	if api = row("api"); api.Installation == nil || api.Installation.ReleaseID != "release" {
		t.Error("confirmed failure replaced installed version")
	}
	exec(`UPDATE release_tasks SET status='succeeded' WHERE id='newer'`)
	if api = row("api"); api.Installation != nil {
		t.Errorf("stale installation: %+v", api.Installation)
	}
	exec(`UPDATE release_tasks SET status='failed' WHERE id='newer'`)
	if db := row("database"); db.Project != nil || db.Installation != nil || db.ExternalChanges != 0 {
		t.Fatalf("other service attributed to same host: %+v", db)
	}
	exec(`INSERT INTO exec_runs(id,environment_id,kind,source_ref,actor,status,inputs_json)
 VALUES('run',$1,'template','tpl','initial-admin','succeeded','{"templateId":"tpl","templateVersion":"1","templateRevision":"rev"}')`, h.EnvID)
	if _, err := h.DB.Exec(`INSERT INTO deploy_stacks(environment_id,id,name,template_id,template_version,template_revision,execution_run_id,created_by,created_at)
 VALUES($1,'stack','instance','tpl','1','rev','run','initial-admin',now())`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	record(site.ExternalSource{Kind: "deploy_stack", RunID: "run", ServiceName: "database"})
	page, err := h.Server.Sites.ListInventoryChanges(t.Context(), h.EnvID, "database", "app-01", false, httpx.PageParams{Page: 1, PageSize: 20})
	if err != nil || page.Total != 1 || page.Items[0].StackID != "stack" {
		t.Fatalf("wrong stack link: %+v %v", page, err)
	}
	exec(`UPDATE exec_runs SET actor='other' WHERE id='run'`)
	page, err = h.Server.Sites.ListInventoryChanges(t.Context(), h.EnvID, "database", "app-01", false, httpx.PageParams{Page: 1, PageSize: 20})
	if err != nil || len(page.Items) != 1 || page.Items[0].StackID != "" {
		t.Fatalf("unverified association exposed: %+v %v", page, err)
	}
	// 查询显式过滤到单一服务也不能让共用应用被误认为归属唯一。
	entry.ServiceName = "sync"
	h.SeedInventory(t, entry)
	record(release)
	if a := row("api"); a.Installation != nil || a.Project == nil || a.ExternalChanges != 2 {
		t.Fatalf("ambiguous app %+v", a)
	}
	if sync := row("sync"); sync.Installation != nil || sync.ExternalChanges != 1 {
		t.Fatalf("ambiguous app on sync %+v", sync)
	}
}
