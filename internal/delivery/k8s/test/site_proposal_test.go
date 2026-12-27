package k8s_test

import (
	"testing"

	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/testkit/sampleproduct"
)

func TestSitePlanManifestBaselinePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := h.DB.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	// A later local import for another environment and an import in progress
	// must not become defaults for this product.
	exec(`INSERT INTO delivery_product_versions(id,product,version,format_version,scope,env_id,status,manifest_sha256,created_at) VALUES
 ('shared','app','1',2,'platform','','ready',repeat('a',64),now()-interval '3 hours'),
 ('own','app','2',1,'env_local',$1,'ready',repeat('b',64),now()-interval '2 hours'),
 ('other','app','3',1,'env_local','unrelated','ready',repeat('c',64),now()-interval '1 hour'),
 ('pending','app','4',1,'env_local',$1,'importing',repeat('d',64),now())`, h.EnvID)
	for _, id := range []string{"shared", "own", "other", "pending"} {
		for _, name := range []string{"web", "api", "unbound", "corrupt"} {
			source := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: " + name + "}\ndata: {value: " + id + "}\n"
			digest := shaHex(source)
			if name == "corrupt" {
				digest = "missing"
			}
			exec(`INSERT INTO delivery_version_services(id,version_id,service_name,deploy_mode,container_manifest)
 VALUES($1,$2,$3,'container','manifest.yaml')`, id+"-"+name, id, name)
			exec(`INSERT INTO delivery_version_files(id,version_id,service_name,kind,rel_path,sha256,content)
 VALUES($1,$2,$3,'container_manifest','manifest.yaml',$4,$5)`, id+"-"+name, id, name, digest, source)
		}
	}
	save := func(id string, names ...string) {
		t.Helper()
		req := site.SavePlanRequest{Product: "app", VersionID: id}
		for _, name := range names {
			req.Bindings = append(req.Bindings, site.ServiceBinding{ServiceName: name, Replicas: 1})
		}
		if _, err := h.Server.SiteService().SaveSitePlan(ctx, h.EnvID, req, "admin", "admin", "user"); err != nil {
			t.Fatal(err)
		}
	}
	check := func(name, versionID string, want int) string {
		t.Helper()
		var count int
		var id, source string
		if err := h.DB.QueryRowContext(ctx, `SELECT count(*),coalesce(min(id),''),coalesce(min(source_version_id),'')
 FROM delivery_k8s_manifest_revisions WHERE env_id=$1 AND service_name=$2`, h.EnvID, name).Scan(&count, &id, &source); err != nil {
			t.Fatal(err)
		}
		if count != want || source != versionID {
			t.Errorf("%s: source=%q count=%d want=%q/%d", name, source, count, versionID, want)
		}
		return id
	}
	save("", "web", "corrupt")
	web := check("web", "own", 1)
	check("unbound", "", 0)
	check("corrupt", "", 0)
	save("shared", "api")
	check("api", "shared", 1)
	if _, err := k8s.IgnoreProposal(ctx, h.DB, h.EnvID, "web", web, "admin"); err != nil {
		t.Fatal(err)
	}
	save("shared", "web")
	check("web", "own", 1)
	foreign, err := h.Server.ProductVersionService().GetVersionForEnv(ctx, "unrelated", "other")
	if err != nil || foreign.Scope != version.ScopeEnvLocal {
		t.Fatalf("foreign fixture: %v", err)
	}
	if err := k8s.ProposeManifestsOnVersionImport(ctx, h.DB, foreign, "actor"); err != nil {
		t.Fatal(err)
	}
	check("web", "own", 1)
	check("api", "shared", 1)
}
