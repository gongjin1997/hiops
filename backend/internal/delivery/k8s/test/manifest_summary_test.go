package k8s_test

import (
	"hiops/internal/delivery/k8s"
	"hiops/internal/testkit"
	"testing"
)

func TestManifestSummaryPostgres(t *testing.T) {
	db := testkit.Platform(t)
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, `INSERT INTO delivery_k8s_manifest_revisions(id,environment_id,service_name,revision,status,content,content_sha256)
 VALUES ('api1','prod','api',1,'superseded','first','old'),
 ('api2','prod','api',2,'active','active','chosen'),
 ('api3','prod','api',3,'pending','older','other'),
 ('api4','prod','api',4,'pending','latest','latest'),
 ('api5','prod','api',5,'ignored','ignored','ignored'),
 ('db1','prod','db',1,'ignored','db','db'),
 ('job1','prod','job',1,'pending','pending','pending'),
 ('web1','prod','web',1,'active','only','only'),
 ('api6','other','api',6,'active','unrelated','wrong');
 INSERT INTO delivery_k8s_applied_snapshots(environment_id,service_name,render_digest)
 VALUES('prod','api','current'),('other','api','wrong'),('prod','unused','ignored')`); err != nil {
		t.Fatal(err)
	}
	list, err := k8s.ListEnvManifests(ctx, db, "prod")
	if err != nil || len(list) != 4 {
		t.Fatalf("summaries=%d err=%v", len(list), err)
	}
	api, dbOnly, job, web := list[0], list[1], list[2], list[3]
	if api.ServiceName != "api" || api.TotalRevisions != 5 || api.PendingCount != 2 || api.LastRenderDigest != "current" || api.ActiveRevision == nil || api.ActiveRevision.ID != "api2" || api.ActiveRevision.Content != "active" || api.LatestPending == nil || api.LatestPending.ID != "api4" || api.LatestPending.Content != "latest" {
		t.Fatalf("wrong api revisions: %+v", api)
	}
	if dbOnly.ServiceName != "db" || dbOnly.TotalRevisions != 1 || dbOnly.PendingCount != 0 || dbOnly.LastRenderDigest != "" || dbOnly.ActiveRevision != nil || dbOnly.LatestPending != nil {
		t.Fatal("lost ignored history")
	}
	if job.ServiceName != "job" || job.PendingCount != 1 || job.ActiveRevision != nil || job.LatestPending == nil || job.LatestPending.ID != "job1" || web.ServiceName != "web" || web.ActiveRevision == nil || web.ActiveRevision.ID != "web1" || web.LatestPending != nil {
		t.Fatal("pending-only or active-only summary lost")
	}
	history, err := k8s.ListServiceRevisions(ctx, db, "prod", "api")
	if err != nil || len(history) != 5 || history[0].ID != "api5" || history[4].ID != "api1" {
		t.Fatalf("history=%d err=%v", len(history), err)
	}
	if empty, err := k8s.ListEnvManifests(ctx, db, "empty"); err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty=%v err=%v", empty, err)
	}
	if _, err := db.ExecContext(ctx, "ALTER TABLE delivery_k8s_applied_snapshots RENAME COLUMN render_digest TO unavailable"); err != nil {
		t.Fatal(err)
	}
	if partial, err := k8s.ListEnvManifests(ctx, db, "prod"); err == nil || partial != nil {
		t.Errorf("missing snapshot read reported success: %d summaries, err=%v", len(partial), err)
	}
}

func BenchmarkManifestSummaryPostgres(b *testing.B) {
	db := testkit.Platform(b)
	if _, err := db.ExecContext(b.Context(), `INSERT INTO delivery_k8s_manifest_revisions(id,environment_id,service_name,revision,status,content,content_sha256)
 SELECT 'id-'||i,'prod','api',i,CASE i WHEN 2 THEN 'active' WHEN 1000 THEN 'pending' ELSE 'superseded' END,repeat('a',8192),'digest' FROM generate_series(1,1000) i`); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		items, err := k8s.ListEnvManifests(b.Context(), db, "prod")
		if err != nil || len(items) != 1 || items[0].TotalRevisions != 1000 || items[0].PendingCount != 1 || items[0].LatestPending == nil || items[0].ActiveRevision == nil {
			b.Fatalf("count=%d err=%v", len(items), err)
		}
	}
}
