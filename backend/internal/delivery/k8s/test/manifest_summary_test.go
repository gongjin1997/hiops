package k8s_test

import (
	"bytes"
	"encoding/json"
	"hiops/internal/delivery/k8s"
	"hiops/internal/testkit"
	"slices"
	"strings"
	"testing"
)

func TestManifestSummaryPostgres(t *testing.T) {
	db := testkit.Platform(t)
	testkit.AddEnvironment(t, db, "prod")
	testkit.AddEnvironment(t, db, "other")
	ctx := t.Context()
	if _, err := db.ExecContext(ctx, `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256)VALUES('v','erp','1','fixture')`); err != nil {
		t.Fatal(err)
	}
	var latest, active string
	for _, item := range []struct {
		id, env, svc string
		rev          int
		status       string
	}{
		{"api1", "prod", "api", 1, "superseded"}, {"api2", "prod", "api", 2, "active"},
		{"api3", "prod", "api", 3, "pending"}, {"api4", "prod", "api", 4, "pending"},
		{"api5", "prod", "api", 5, "ignored"}, {"db1", "prod", "db", 1, "ignored"},
		{"job1", "prod", "job", 1, "pending"}, {"web1", "prod", "web", 1, "active"},
		{"api6", "other", "api", 6, "active"},
	} {
		f := testkit.ManifestFile(t, db, "", item.id)
		if item.id == "api4" {
			latest = f.SHA256
		}
		if item.id == "api2" {
			active = f.SHA256
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO delivery_k8s_manifest_revisions(product,source_version_id,source_kind,id,environment_id,service_name,revision,status,file_id)
		 VALUES('erp','v','version_baseline',$1,$2,$3,$4,$5,$6)`, item.id, item.env, item.svc, item.rev, item.status, f.ID); err != nil {
			t.Fatal(err)
		}
	}
	list, err := k8s.ListEnvManifests(ctx, db, "prod")
	if err != nil || len(list) != 4 {
		t.Fatalf("summaries=%d err=%v", len(list), err)
	}
	raw, err := json.Marshal(list)
	if err != nil || bytes.Contains(raw, []byte(`"content"`)) || bytes.Contains(raw, []byte(`"contentSha256"`)) {
		t.Fatalf("服务目录重复返回清单正文或摘要，响应 %d 字节，err=%v", len(raw), err)
	}
	t.Logf("服务目录 %d 字节", len(raw))
	want := []k8s.EnvServiceManifestSummary{
		{Product: "erp", ServiceName: "api", ActiveID: "api2", ActiveNumber: 2, PendingCount: 2},
		{Product: "erp", ServiceName: "db"},
		{Product: "erp", ServiceName: "job", PendingCount: 1},
		{Product: "erp", ServiceName: "web", ActiveID: "web1", ActiveNumber: 1},
	}
	if !slices.Equal(list, want) {
		t.Fatalf("unexpected service directory: %+v", list)
	}
	history, err := k8s.ListServiceRevisions(ctx, db, "prod", "erp", "api")
	if err != nil || len(history) != 5 || history[0].ID != "api5" || history[4].ID != "api1" || history[1].ContentSHA256 != latest || history[3].ContentSHA256 != active || history[1].Content != "" {
		t.Fatalf("history=%d err=%v", len(history), err)
	}
	if empty, err := k8s.ListEnvManifests(ctx, db, "empty"); err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty=%v err=%v", empty, err)
	}
	if _, err := db.ExecContext(ctx, "ALTER TABLE artifact_blocks RENAME TO unavailable"); err != nil {
		t.Fatal(err)
	}
	if history, err := k8s.ListServiceRevisions(ctx, db, "prod", "erp", "api"); err != nil || len(history) != 5 {
		t.Fatal("history read a blob", err)
	}
	if directory, err := k8s.ListEnvManifests(ctx, db, "prod"); err != nil || !slices.Equal(directory, want) {
		t.Errorf("目录不应访问正文: %v", err)
	}
}

func BenchmarkManifestSummaryPostgres(b *testing.B) {
	db := testkit.Platform(b)
	testkit.AddEnvironment(b, db, "prod")
	if _, err := db.ExecContext(b.Context(), `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256)VALUES('v','erp','1','fixture')`); err != nil {
		b.Fatal(err)
	}
	f := testkit.ManifestFile(b, db, "", strings.Repeat("a", 8192))
	if _, err := db.ExecContext(b.Context(), `INSERT INTO delivery_k8s_manifest_revisions(product,source_version_id,source_kind,id,environment_id,service_name,revision,status,file_id)
 SELECT 'erp','v','version_baseline','id-'||i,'prod','api',i,CASE i WHEN 2 THEN 'active' WHEN 1000 THEN 'pending' ELSE 'superseded' END,$1 FROM generate_series(1,1000) i`, f.ID); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		items, err := k8s.ListEnvManifests(b.Context(), db, "prod")
		if err != nil || len(items) != 1 || items[0].PendingCount != 1 || items[0].ActiveID != "id-2" || items[0].ActiveNumber != 2 {
			b.Fatalf("count=%d err=%v", len(items), err)
		}
	}
}
