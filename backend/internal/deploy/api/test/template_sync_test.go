package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"hiops/internal/schema"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"hiops/internal/app"
	"hiops/internal/delivery/version"
	deployapi "hiops/internal/deploy/api"
	"hiops/internal/store"
	"hiops/internal/testkit/sampleproduct"
)

func TestW03VersionTemplateSyncFailureFeedbackRecoveryAndUserProtectionPostgres(t *testing.T) {
	ctx := t.Context()
	h := sampleproduct.NewClusterHarness(t, 0)
	env1 := h.EnvID

	var env2Resp struct {
		ID string `json:"id"`
	}
	h.API(http.MethodPost, "/api/v1/system/environments", stepMap{
		"name": "e4504-sync-env2", "class": "staging", "stageRoot": filepath.Join(t.TempDir(), "stage2"),
	}, http.StatusCreated, &env2Resp)
	env2 := env2Resp.ID

	env1DB := h.EnvDB()
	env2DB, err := h.Server.Envs.Open(ctx, env2)
	if err != nil {
		t.Fatal(err)
	}

	var userSameName deployapi.TemplateRecord
	h.API(http.MethodPost, "/api/v1/environments/"+env1+"/deploy/templates", stepMap{
		"name":        "sample-cfg-core",
		"description": "用户自有同名模板不可覆盖",
		"steps":       []stepMap{{"key": "u-start", "name": "用户自定义起步", "type": "startStep"}},
	}, http.StatusCreated, &userSameName)

	snapshot := func(db *sql.DB, id string) string {
		t.Helper()
		var value string
		if err := db.QueryRowContext(ctx, `SELECT string_agg(t.id||':'||t.xmin::text||':'||v.xmin::text||':'||to_jsonb(v)::text,E'\n' ORDER BY t.id,v.revision)
 FROM deploy_templates t JOIN deploy_template_versions v ON v.template_id=t.id WHERE t.id=$1 OR v.source_version_id=$1`, id).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	userBefore := snapshot(env1DB, userSameName.ID)
	// Fail after writing the first environment. The import must still report the partial sync.
	verSvc := h.Server.Versions
	origHook := verSvc.OnVersionImported
	verSvc.OnVersionImported = func(c context.Context, pv version.ProductVersion, actorID string) error {
		if err := h.Server.SyncVersionTemplatesForEnv(c, env1, pv, actorID); err != nil {
			return err
		}
		return errors.New("simulated-driver-internal-error-for-env2")
	}

	if _, err := sampleproduct.BuildVersion(h.KitRoot, "1.0.0", sampleproduct.BuildOptions{LargeArtifactBytes: 4096}); err != nil {
		t.Fatalf("BuildVersion 1.0.0: %v", err)
	}
	var imported version.ProductVersion
	h.API(http.MethodPost, "/api/v1/system/product-versions/import", stepMap{
		"manifestRelPath": "1.0.0/" + sampleproduct.ProductCode + "/manifest-v2.json",
	}, http.StatusCreated, &imported)
	verSvc.OnVersionImported = origHook

	if !strings.Contains(imported.Notice, "同步失败") {
		t.Fatalf("expected explicit sync failure notice on ImportManifestV2, got Notice=%q", imported.Notice)
	}
	if strings.Contains(imported.Notice, "simulated-driver-internal-error") {
		t.Fatalf("Notice must not leak raw internal error text: %q", imported.Notice)
	}
	var auditCount int
	if err := h.DB.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE action='product_version.post_import_sync_failed' AND resource_id=$1`, imported.ID).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("expected platform audit event for post_import_sync_failed, got count=%d err=%v", auditCount, err)
	}

	checkCount := func(want int) {
		t.Helper()
		var n int
		if err := env2DB.QueryRowContext(ctx, `SELECT count(*) FROM deploy_template_versions WHERE source_version_id=$1`, imported.ID).Scan(&n); err != nil || n != want {
			t.Fatalf("synchronized templates %d, want %d: %v", n, want, err)
		}
	}
	checkCount(0)
	// Two local records occupy identifiers that this version would use.
	ids := map[string]string{}
	for _, svc := range imported.Services {
		ids[svc.Name] = "pv-" + store.TokenDigest(imported.ID + "\x00" + strings.TrimSpace(svc.TemplateRef))[:24]
	}
	cfgBundledID, authBundledID := ids["cfg-core"], ids["auth-svc"]
	if cfgBundledID == "" || authBundledID == "" {
		t.Fatal("missing sample service")
	}
	occupied := map[string]string{}
	for _, id := range []string{cfgBundledID, authBundledID} {
		sampleproduct.SaveTemplate(t, env2DB, deployapi.TemplateRecord{ID: id, Version: "9.9", Name: "本地占位模板", Description: "绝不可被同步覆盖", Steps: []deployapi.TemplateStep{{Type: "startStep", Name: "保留原步骤", Key: "k1"}}})
		occupied[id] = snapshot(env2DB, id)
	}

	// Startup must leave the failed sync untouched.
	freshOpts := app.Options{DSN: h.DSN, AdminPassword: "Synthetic-Reopen-W03!27"}
	freshOpts.Delivery.CredentialKey = strings.Repeat("69", 32)
	reopened, err := app.New(ctx, h.DB, freshOpts)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.Envs.Close(); err != nil {
		t.Fatal(err)
	}
	checkCount(0)
	retry := func() {
		t.Helper()
		h.API(http.MethodPost, "/api/v1/environments/"+env2+"/product-versions/"+imported.ID+"/scripts/register", stepMap{}, http.StatusOK, nil)
		checkCount(2)
	}
	retry()
	for id, before := range occupied {
		if snapshot(env2DB, id) != before {
			t.Fatalf("本地模板 %s 在同步时被改写", id)
		}
	}

	bundledBefore := snapshot(env2DB, imported.ID)
	retry()
	if userBefore != snapshot(env1DB, userSameName.ID) || bundledBefore != snapshot(env2DB, imported.ID) {
		t.Fatal("import or retry rewrote an existing template")
	}
}

// The real completion hook runs only after the version and its services commit.
func storeTemplateSource(t *testing.T, h *sampleproduct.ClusterHarness, pv version.ProductVersion) {
	t.Helper()
	if _, err := h.DB.ExecContext(t.Context(), `INSERT INTO delivery_product_versions(id,product,version,manifest_sha256)
 VALUES($1,$2,$3,repeat('a',64))`, pv.ID, pv.Product, pv.Version); err != nil {
		t.Fatal(err)
	}
	for _, svc := range pv.Services {
		if _, err := h.DB.ExecContext(t.Context(), `INSERT INTO delivery_version_services(id,version_id,service_name,deploy_mode,template_ref,template_doc)
 VALUES($1,$2,$3,$4,$5,$6)`, store.UID(), pv.ID, svc.Name, svc.DeployMode, svc.TemplateRef, string(svc.TemplateDoc)); err != nil {
			t.Fatal(err)
		}
	}
}

// An environment has already read its initial template set. Finish a product
// import before the new environment commits and check both become visible.
func TestBundledTemplateConcurrentEnvironmentPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	tx, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	env := store.UID()
	if _, err = tx.ExecContext(ctx, `INSERT INTO env_environments(id,name) VALUES($1,'同步中的环境')`, env); err != nil {
		t.Fatal(err)
	}
	if err := schema.CreateEnvironment(ctx, tx, env); err != nil {
		t.Fatal(err)
	}
	if err := h.Server.EnvironmentService().OnCreated(ctx, tx, env); err != nil {
		t.Fatal(err)
	}
	var pid int
	if err = tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	pv := version.ProductVersion{ID: store.UID(), Product: "sample", Version: "1", Services: []version.ServiceSpec{
		{Name: "orders", DeployMode: "template", TemplateRef: "orders", TemplateDoc: json.RawMessage(`{"name":"同步模板","steps":[{"key":"start","type":"startStep","name":"开始"}]}`)},
	}}
	storeTemplateSource(t, h, pv)
	sync := h.Server.Versions.OnVersionImported
	done := make(chan error, 1)
	go func() { done <- sync(ctx, pv, "system") }()
	// Wait for an actual blocked importer, not a scheduling delay. The guard
	// also makes a missing wait observable without hanging the test.
	finished := false
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			finished = true
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-time.After(10 * time.Millisecond):
		}
		if finished {
			break
		}
		var waiting bool
		if err = h.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT FROM pg_stat_activity WHERE datname=current_database() AND $1=ANY(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
	}
	if err = tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if !finished {
		if err = <-done; err != nil {
			t.Fatal(err)
		}
	}
	dst, err := h.Server.Envs.Open(ctx, env)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err = dst.QueryRowContext(ctx, `SELECT count(*) FROM deploy_template_versions WHERE source_version_id=$1`, pv.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("new environment got %d templates, want one: %v", n, err)
	}
}

func TestReadyTemplatePagesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	for _, resource := range []string{"templates", "run-groups"} {
		for _, q := range []string{"limit=10", "q=x&q=y", "pageSize=20&pageSize=30", "q=%zz"} {
			h.API("GET", "/api/v1/environments/"+h.EnvID+"/deploy/"+resource+"?"+q, nil, 400, nil)
		}
	}
	// One timestamp for every version exercises the id tiebreaker across pages.
	_, err := h.DB.ExecContext(t.Context(), `
  INSERT INTO delivery_product_versions(id,product,version,manifest_sha256,created_at,status)
  SELECT 'batch-'||i,'orders',i::text,repeat('a',64),now(),CASE WHEN i=66 THEN 'importing' ELSE 'ready' END
  FROM generate_series(1,67) i;
  INSERT INTO delivery_version_services(id,version_id,service_name,deploy_mode,template_ref,template_doc)
  SELECT id,id,'orders',CASE WHEN version='67' THEN 'none' ELSE 'template' END,'release',
    '{"name":"启动","steps":[{"type":"script","name":"启动","config":{"scriptContent":"echo $ZONE"}}],
     "parameters":[{"key":"ZONE","type":"string","defaultValue":"service-region"}]}'::jsonb
  FROM delivery_product_versions WHERE product='orders'`)
	if err != nil {
		t.Fatal(err)
	}
	// A delayed retry must use committed rows, even if the caller's copy is stale.
	for _, id := range []string{"batch-1", "batch-66", "batch-67"} {
		pv := version.ProductVersion{ID: id, Version: "stale", Services: []version.ServiceSpec{{DeployMode: "template", TemplateRef: "release", TemplateDoc: json.RawMessage(`{"name":"过期副本","steps":[]}`)}}}
		if err := h.Server.SyncVersionTemplatesForEnv(t.Context(), h.EnvID, pv, "operator"); err != nil {
			t.Fatal(err)
		}
	}
	var names string
	if err := h.EnvDB().QueryRowContext(t.Context(), `SELECT coalesce(string_agg(name||':'||version||':'||created_by,','),'') FROM deploy_template_versions WHERE source_version_id LIKE 'batch-%'`).Scan(&names); err != nil || names != "启动:1:operator" {
		t.Fatalf("targeted sync used unexpected source: %q %v", names, err)
	}
	var env struct{ ID string }
	h.API(http.MethodPost, "/api/v1/system/environments", stepMap{"name": "多页同步", "class": "staging", "stageRoot": filepath.Join(t.TempDir(), "stage")}, http.StatusCreated, &env)
	dst, err := h.Server.Envs.Open(t.Context(), env.ID)
	if err != nil {
		t.Fatal(err)
	}
	var total, distinct, good int
	if err = dst.QueryRowContext(t.Context(), `SELECT count(*),count(DISTINCT v.source_version_id),
 count(*) FILTER (WHERE v.parameters @> '[{"key":"ZONE","defaultValue":"service-region"}]'
 AND to_jsonb(v)::text NOT LIKE '%hidden-value%' AND v.source_version_id NOT IN ('batch-66','batch-67'))
 FROM deploy_templates t JOIN deploy_template_versions v ON v.template_id=t.id
 WHERE v.live AND v.source_version_id LIKE 'batch-%'`).Scan(&total, &distinct, &good); err != nil {
		t.Fatal(err)
	}
	if total != 65 || distinct != total || good != total {
		t.Fatalf("ready templates total=%d distinct=%d valid=%d", total, distinct, good)
	}
}

func syncProductTemplate(t *testing.T, h *sampleproduct.ClusterHarness, name string, steps []deployapi.TemplateStep) deployapi.TemplateRecord {
	t.Helper()
	doc, err := json.Marshal(deployapi.DeployTemplateCreateRequest{Name: name, Steps: steps})
	if err != nil {
		t.Fatal(err)
	}
	pv := version.ProductVersion{ID: store.UID(), Product: "sample", Version: "1.0.0", Services: []version.ServiceSpec{
		{Name: "sample", DeployMode: "template", TemplateRef: "sample", TemplateDoc: doc},
	}}
	storeTemplateSource(t, h, pv)
	if err := h.Server.SyncVersionTemplatesForEnv(t.Context(), h.EnvID, pv, "system"); err != nil {
		t.Fatal(err)
	}
	var list deployapi.DeployTemplateList
	h.API(http.MethodGet, configURL(h)+"/templates", nil, 200, &list)
	for _, item := range list.Items {
		if item.SourceVersionID == pv.ID && item.ReadOnly && item.Name == name {
			var detail deployapi.TemplateRecord
			h.API(http.MethodGet, configURL(h)+"/templates/"+item.ID, nil, 200, &detail)
			if detail.Revision != item.Revision || !detail.ReadOnly || detail.SourceVersionID != pv.ID {
				t.Fatal("产品模板明细与列表不一致")
			}
			return detail
		}
	}
	t.Fatal("产品模板未出现在只读列表中")
	return deployapi.TemplateRecord{}
}

func TestLocalTemplateOwnershipPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	base := configURL(h) + "/templates"
	steps := []deployapi.TemplateStep{{Type: "startStep", Key: "a", Name: "准备"}}
	local := configSave(t, h, stepMap{"name": "target", "steps": steps})
	before := versionState(t, h)
	for field, value := range (stepMap{"readOnly": true, "sourceVersionId": "product"}) {
		body := stepMap{"name": "local", "steps": steps, field: value}
		h.API(http.MethodPost, base, body, http.StatusBadRequest, nil)
		h.API(http.MethodPut, base+"/"+local, body, http.StatusBadRequest, nil)
	}
	unchangedVersions(t, h, before)
	origin := syncProductTemplate(t, h, "product", steps)
	var copy deployapi.TemplateRecord
	h.API(http.MethodPost, base+"/import", stepMap{"formatVersion": 1, "template": origin}, 201, &copy)
	if copy.ReadOnly || copy.SourceVersionID != "" || copy.ID == origin.ID || len(copy.Steps) != 1 {
		t.Fatal("导入产品模板必须创建可编辑的本地副本")
	}
}
