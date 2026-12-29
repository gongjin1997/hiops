package k8s_test

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/httpx"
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
	// Use the latest completed version of this product, ignoring unrelated and pending imports.
	exec(`INSERT INTO delivery_product_versions(id,product,version,status,manifest_sha256,created_at) VALUES
 ('shared','app','1','ready',repeat('a',64),now()-interval '3 hours'),
 ('latest','app','2','ready',repeat('b',64),now()-interval '2 hours'),
 ('other','other-product','3','ready',repeat('c',64),now()-interval '1 hour'),
 ('pending','app','4','importing',repeat('d',64),now())`)
	for _, id := range []string{"shared", "latest", "other", "pending"} {
		for _, name := range []string{"web", "api", "unbound", "corrupt"} {
			source := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: " + name + "}\ndata: {value: " + id + "}\n"
			digest := shaHex(source)
			if name == "corrupt" {
				// 元数据格式正常，只有读取正文时才能发现内容不符。
				digest = shaHex(source + "# changed\n")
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
		if _, err := h.Server.Sites.SaveSitePlan(ctx, h.EnvID, req, "admin", "admin", "user"); err != nil {
			t.Fatal(err)
		}
	}
	check := func(name, versionID string, want int) string {
		t.Helper()
		var count int
		var id, source string
		if err := h.DB.QueryRowContext(ctx, `SELECT count(*),coalesce(min(id),''),coalesce(min(source_version_id),'')
 FROM delivery_k8s_manifest_revisions WHERE environment_id=$1 AND service_name=$2`, h.EnvID, name).Scan(&count, &id, &source); err != nil {
			t.Fatal(err)
		}
		if count != want || source != versionID {
			t.Errorf("%s: source=%q count=%d want=%q/%d", name, source, count, versionID, want)
		}
		return id
	}
	save("", "web", "corrupt")
	web := check("web", "latest", 1)
	check("unbound", "", 0)
	check("corrupt", "", 0)
	save("shared", "api")
	check("api", "shared", 1)
	if _, err := k8s.DecideRevision(ctx, h.DB, h.EnvID, "web", web, k8s.RevisionStatusIgnored, httpx.Actor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	save("shared", "web")
	check("web", "latest", 1)
	latest, err := h.Server.Versions.GetReadyVersion(ctx, "latest")
	if err != nil {
		t.Fatal(err)
	}
	if err := k8s.ProposeManifestsForEnv(ctx, h.DB, h.EnvID, latest, "actor"); err == nil || !strings.Contains(err.Error(), "同步") {
		t.Fatalf("damaged planned file not reported: %v", err)
	}
	check("web", "latest", 1)
	check("corrupt", "", 0)
	// The latest API proposal coexists with the first version.
	check("api", "latest", 2)
	// 格式本身损坏时，读取版本即应拒绝。
	exec(`UPDATE delivery_version_files SET sha256='missing' WHERE version_id='latest' AND service_name='corrupt'`)
	if _, err := h.Server.Versions.GetReadyVersion(ctx, "latest"); err == nil {
		t.Error("malformed manifest digest accepted")
	}
}

func TestManifestProposalRecoveryPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	var secondary struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/system/environments", map[string]any{"name": "proposal-stage", "class": "staging", "stageRoot": filepath.Join(t.TempDir(), "stage")}, http.StatusCreated, &secondary)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := h.DB.ExecContext(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO delivery_site_service_bindings(id,environment_id,product,service_name) VALUES
 ('web-primary',$1,'proposal','web'), ('cache-primary',$1,'proposal','cache'),('web-secondary',$2,'proposal','web')`, h.EnvID, secondary.ID)
	exec(`CREATE FUNCTION suppress_web_proposal() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
 CREATE TRIGGER suppress_web_proposal BEFORE INSERT ON delivery_k8s_manifest_revisions
 FOR EACH ROW WHEN (NEW.service_name='web') EXECUTE FUNCTION suppress_web_proposal()`)
	var artifacts, services []map[string]any
	files := map[string]string{}
	for _, name := range []string{"web", "cache", "unplanned"} {
		path := "/" + name + ".yaml"
		body := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: " + name + "}\ndata: {mode: local}\n"
		files[path] = body
		artifacts = append(artifacts, map[string]any{"id": name, "type": "image", "name": name, "service_name": name, "version": "1.0.0", "path": path, "checksum_sha256": shaHex(body), "size": len(body)})
		services = append(services, map[string]any{"name": name, "app": "proposal", "tier": "M3", "deployMode": "container", "artifactRefs": []string{name}, "containerManifest": path})
	}
	rel := writeK8sManifestFixture(t, h.KitRoot, "proposal/1.0.0", map[string]any{
		"formatVersion": 2, "product": "proposal", "version": "1.0.0", "artifactory": artifacts, "services": services,
	}, files)
	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"manifestRelPath": rel}, http.StatusCreated, &pv)
	if !strings.Contains(pv.Notice, "同步失败") || strings.Contains(pv.Notice, "sql:") || strings.Contains(pv.Notice, "重启") {
		t.Errorf("missing safe partial sync notice: %q", pv.Notice)
	}
	var audits int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE resource_id=$1 AND action='product_version.post_import_sync_failed' AND outcome='failure' AND detail->>'stage'='post_import_sync'`, pv.ID).Scan(&audits); err != nil || audits != 1 {
		t.Errorf("partial sync audits=%d err=%v", audits, err)
	}
	check := func(env, name string, pending, total int) string {
		t.Helper()
		var got, n int
		var id string
		if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE status='pending'),count(*),coalesce(min(id),'')
 FROM delivery_k8s_manifest_revisions WHERE environment_id=$1 AND service_name=$2 AND source_version_id=$3`, env, name, pv.ID).Scan(&got, &n, &id); err != nil {
			t.Fatal(err)
		}
		if got != pending || n != total {
			t.Errorf("%s/%s got pending=%d total=%d want=%d/%d", env, name, got, n, pending, total)
		}
		return id
	}
	check(h.EnvID, "web", 0, 0)
	cache := check(h.EnvID, "cache", 1, 1)
	if _, err := k8s.DecideRevision(ctx, h.DB, h.EnvID, "cache", cache, k8s.RevisionStatusIgnored, httpx.Actor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	exec("DROP TRIGGER suppress_web_proposal ON delivery_k8s_manifest_revisions")
	if err := k8s.ProposeManifestsForEnv(ctx, h.DB, "", pv, "actor"); err == nil {
		t.Fatal("accepted an unscoped retry")
	}
	check(h.EnvID, "web", 0, 0)
	sync := func(env string, syncOnly bool) {
		t.Helper()
		h.API(http.MethodPost, "/api/v1/environments/"+env+"/product-versions/"+pv.ID+"/scripts/register", map[string]any{"syncOnly": syncOnly}, http.StatusOK, nil)
	}
	for i := range 2 {
		sync(h.EnvID, i == 0)
		check(h.EnvID, "web", 1, 1)
		check(h.EnvID, "cache", 0, 1)
		check(h.EnvID, "unplanned", 0, 0)
		check(secondary.ID, "web", 0, 0)
	}
	sync(secondary.ID, true)
	check(secondary.ID, "web", 1, 1)
	check(secondary.ID, "cache", 0, 0)
	check(h.EnvID, "cache", 0, 1)
}
