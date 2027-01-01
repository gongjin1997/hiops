package k8s_test

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"hiops/internal/delivery/k8s"
	"hiops/internal/delivery/site"
	"hiops/internal/delivery/version"
	"hiops/internal/delivery/workflow"
	"hiops/internal/httpx"
	"hiops/internal/testkit"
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
	// Only the explicitly selected version can create a proposal.
	exec(`INSERT INTO delivery_product_versions(id,product,version,status,manifest_sha256,created_at) VALUES
 ('shared','app','1','ready',repeat('a',64),now()-interval '3 hours'),
 ('latest','app','2','ready',repeat('b',64),now()-interval '2 hours'),
 ('other','other-product','3','ready',repeat('c',64),now()-interval '1 hour'),
 ('pending','app','4','importing',repeat('d',64),now())`)
	for _, id := range []string{"shared", "latest", "other", "pending"} {
		for _, name := range []string{"web", "api", "same", "unbound", "corrupt"} {
			source := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: " + name + "}\ndata: {value: " + id + "}\n"
			if name == "same" {
				source = strings.Replace(source, "value: "+id, "value: fixed", 1)
			}
			digest := sampleproduct.Checksum(source)
			if name == "corrupt" {
				// 元数据格式正常，只有读取正文时才能发现内容不符。
				digest = sampleproduct.Checksum(source + "# changed\n")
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
	save("", "web")
	check("web", "", 0)
	save("latest", "web")
	web := check("web", "latest", 1)
	check("unbound", "", 0)
	if _, err := k8s.DecideRevision(ctx, h.DB, h.EnvID, "app", "web", web, k8s.RevisionStatusIgnored, httpx.Actor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	save("latest", "web")
	check("web", "latest", 1)
	save("shared", "api")
	check("api", "shared", 1)
	// 同一个环境的同一个服务，在两个版本间共用相同内容的待确认提议。
	save("shared", "same")
	save("latest", "same")
	check("same", "shared", 1)
	// 新版本有不同内容才产生新的提议。
	save("latest", "api")
	check("api", "latest", 2)
	req := site.SavePlanRequest{Product: "app", VersionID: "latest", Bindings: []site.ServiceBinding{{ServiceName: "corrupt"}, {ServiceName: "unbound"}}}
	if _, err := h.Server.Sites.SaveSitePlan(ctx, h.EnvID, req, "actor", "actor", "user"); err == nil || !strings.Contains(err.Error(), "校验失败") {
		t.Fatalf("damaged file accepted: %v", err)
	}
	check("corrupt", "", 0)
	check("unbound", "", 0)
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
	restore := testkit.SkipWrite(t, h.DB, "INSERT", "delivery_k8s_manifest_revisions", "NEW.service_name='web'")
	var artifacts, services []map[string]any
	files := map[string]string{}
	for _, name := range []string{"web", "cache", "unplanned"} {
		path := name + ".yaml"
		body := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: " + name + "}\ndata: {mode: local}\n"
		files[path] = body
		artifacts = append(artifacts, map[string]any{"id": name, "type": "image", "name": name, "service_name": name, "version": "1.0.0", "path": path, "checksum_sha256": sampleproduct.Checksum(body), "size": len(body)})
		services = append(services, map[string]any{"name": name, "app": "proposal", "tier": "M3", "deployMode": "container", "artifactRefs": []string{name}, "containerManifest": path})
	}
	rel := sampleproduct.WriteManifest(t, h.KitRoot, "proposal/1.0.0", map[string]any{
		"formatVersion": 2, "product": "proposal", "version": "1.0.0", "artifactory": artifacts, "services": services,
	}, files)
	var pv version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", map[string]any{"sourcePath": rel}, http.StatusCreated, &pv)
	if pv.Notice != "" {
		t.Fatalf("unexpected import notice %q", pv.Notice)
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
	// Import and script registration are independent of container planning.
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/product-versions/"+pv.ID+"/scripts/register", map[string]any{}, http.StatusOK, nil)
	check(h.EnvID, "web", 0, 0)
	check(h.EnvID, "cache", 0, 0)
	check(secondary.ID, "web", 0, 0)
	save := func(env string, names ...string) error {
		t.Helper()
		req := site.SavePlanRequest{Product: "proposal", VersionID: pv.ID}
		for _, name := range names {
			req.Bindings = append(req.Bindings, site.ServiceBinding{ServiceName: name, Replicas: 3})
		}
		_, err := h.Server.Sites.SaveSitePlan(ctx, env, req, "actor", "actor", "user")
		return err
	}
	if err := save(h.EnvID, "cache", "web"); err == nil {
		t.Fatal("suppressed proposal reported a successful plan")
	}
	check(h.EnvID, "web", 0, 0)
	check(h.EnvID, "cache", 0, 0)
	var changes int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM delivery_site_service_bindings WHERE environment_id=$1 AND product='proposal' AND replicas=3`, h.EnvID).Scan(&changes); err != nil || changes != 0 {
		t.Fatalf("bindings escaped rollback count=%d err=%v", changes, err)
	}
	restore()
	if err := save(h.EnvID, " cache ", "web"); err != nil {
		t.Fatal(err)
	}
	cache := check(h.EnvID, "cache", 1, 1)
	if _, err := k8s.DecideRevision(ctx, h.DB, h.EnvID, "proposal", "cache", cache, k8s.RevisionStatusIgnored, httpx.Actor{ID: "admin"}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := save(h.EnvID, "web", "cache"); err != nil {
			t.Fatal(err)
		}
		check(h.EnvID, "web", 1, 1)
		check(h.EnvID, "cache", 0, 1)
		check(h.EnvID, "unplanned", 0, 0)
		check(secondary.ID, "web", 0, 0)
	}
	if err := save(secondary.ID, "web"); err != nil {
		t.Fatal(err)
	}
	check(secondary.ID, "web", 1, 1)
	check(secondary.ID, "cache", 0, 0)
	check(h.EnvID, "cache", 0, 1)
}

// 纯容器服务无需先编辑一次默认目标。双模式服务以当前环境的现场选择为准。
func TestProjectContainerScopePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	const source = "orders/1.0.0"
	const manifest = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: orders}\ndata: {mode: sample}\n"
	sampleproduct.WriteKitFiles(t, h.KitRoot, source, map[string]string{
		"api/orders.jar": "demo", "api/install.sh": "#!/bin/sh\nexit 0\n", "api/deployment.yaml": manifest,
		"worker/deployment.yaml": manifest, "queue/deployment.yaml": manifest, "db/init.sql": "SELECT 1;",
	})
	var v version.ProductVersion
	h.API("POST", "/api/v1/system/product-versions/import", version.ImportRequest{SourcePath: source}, 201, &v)
	path := "/api/v1/environments/" + h.EnvID + "/delivery/projects"
	create := func(name string, services ...string) workflow.Project {
		t.Helper()
		var p workflow.Project
		h.API("POST", path, workflow.CreateProjectRequest{Name: name, Scenario: workflow.ScenarioDeploy, TargetVersionID: v.ID, SelectedServices: services}, 201, &p)
		return p
	}
	check := func(want string) {
		t.Helper()
		var got string
		if err := h.DB.QueryRow(`SELECT coalesce(string_agg(CASE WHEN environment_id=$1 AND status='pending'
 THEN service_name ELSE 'unexpected' END,',' ORDER BY service_name),'')
 FROM delivery_k8s_manifest_revisions WHERE source_version_id=$2`, h.EnvID, v.ID).Scan(&got); err != nil || got != want {
			t.Fatalf("project proposals %q, want %q, err=%v", got, want, err)
		}
	}
	check("")
	p := create("仅主机和数据库", "api", "db")
	check("")
	// 准备清单出错时不能写入新的范围，也不能留下部分提议。
	restore := testkit.SkipWrite(t, h.DB, "INSERT", "delivery_k8s_manifest_revisions", "NEW.service_name='worker'")
	h.API("POST", path, workflow.CreateProjectRequest{Name: "混合部署", Scenario: workflow.ScenarioDeploy, TargetVersionID: v.ID}, 500, nil)
	var created bool
	if err := h.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM delivery_v2_projects WHERE environment_id=$1 AND name='混合部署')`, h.EnvID).Scan(&created); err != nil || created {
		t.Fatalf("project escaped rollback: created=%t err=%v", created, err)
	}
	h.API("PATCH", path+"/"+p.ID, map[string]any{"selectedServices": []string{"worker", "queue"}}, 500, nil)
	restore()
	var original workflow.Project
	h.API("GET", path+"/"+p.ID, nil, 200, &original)
	if strings.Join(original.SelectedServices, ",") != "api,db" {
		t.Fatalf("range escaped rollback: %v", original.SelectedServices)
	}
	check("")
	h.API("PATCH", path+"/"+p.ID, map[string]any{"selectedServices": []string{"worker", "api", "db"}}, 200, nil)
	check("worker")
	create("混合部署", "worker", "api", "db")
	check("worker")
	// 同名服务在另一个环境选择了容器，不能影响本环境的主机默认值。
	if _, err := h.DB.Exec(`INSERT INTO delivery_site_service_bindings(id,environment_id,product,service_name,target_kind)
 VALUES('orders-plan','main','orders','api','container')`); err != nil {
		t.Fatal(err)
	}
	create("整个版本")
	check("queue,worker")
	if _, err := h.DB.Exec(`INSERT INTO delivery_site_service_bindings(id,environment_id,product,service_name,target_kind) VALUES('api-target',$1,'orders','api','container')`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	create("复用容器选择", "api")
	check("api,queue,worker")
}
