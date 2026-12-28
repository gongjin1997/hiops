package api_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
	env2Srv, err := h.Server.OpenEnvironment(ctx, env2)
	if err != nil {
		t.Fatal(err)
	}
	env2DB := env2Srv.DB

	var userSameName deployapi.TemplateRecord
	h.API(http.MethodPost, "/api/v1/environments/"+env1+"/deploy/templates", stepMap{
		"name":        "sample-cfg-core",
		"description": "用户自有同名模板不可覆盖",
		"steps":       []stepMap{{"key": "u-start", "name": "用户自定义起步", "type": "startStep"}},
	}, http.StatusCreated, &userSameName)

	snapshot := func(db *sql.DB, id string) string {
		t.Helper()
		var value string
		if err := db.QueryRowContext(ctx, `SELECT string_agg(id||':'||xmin::text||':'||payload::text,E'\n' ORDER BY id)
 FROM deploy_templates WHERE id=$1 OR payload->>'sourceVersionId'=$1`, id).Scan(&value); err != nil {
			t.Fatal(err)
		}
		return value
	}
	userBefore := snapshot(env1DB, userSameName.ID)
	// Fail after writing the first environment. The import must still report the partial sync.
	verSvc := h.Server.ProductVersionService()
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
		if err := env2DB.QueryRowContext(ctx, `SELECT count(*) FROM deploy_templates WHERE payload->>'sourceVersionId'=$1`, imported.ID).Scan(&n); err != nil || n != want {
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
	userOccupiedRaw, _ := json.Marshal(stepMap{
		"amId": cfgBundledID, "appId": env2Srv.LegacyAppID(), "amName": "用户占位模板", "amVersion": "9.9",
		"description": "绝不可被同步覆盖", "customUserKeep": "keep-value",
		"steps": []stepMap{{"stepType": "startStep", "stepName": "保留原步骤", "key": "k1"}},
	})
	verOccupiedRaw, _ := json.Marshal(stepMap{
		"id": authBundledID, "appId": env2Srv.LegacyAppID(), "latestVersion": "1.0",
		"versions": []stepMap{{"amId": authBundledID, "appId": env2Srv.LegacyAppID(), "amName": "版本表占位模板", "amVersion": "1.0", "steps": []stepMap{{"stepType": "startStep", "key": "k2"}}}},
	})
	if _, err := env2DB.ExecContext(ctx, `INSERT INTO deploy_templates(family, id, payload) VALUES('dp_appmodel_t', $1, $2::jsonb)`, cfgBundledID, string(userOccupiedRaw)); err != nil {
		t.Fatal(err)
	}
	if _, err := env2DB.ExecContext(ctx, `INSERT INTO deploy_template_versions(id, payload) VALUES($1, $2::jsonb)`, authBundledID, string(verOccupiedRaw)); err != nil {
		t.Fatal(err)
	}

	// Startup must leave the failed sync untouched.
	freshOpts := app.Options{EnvironmentDSN: h.DSN, AdminPassword: "Synthetic-Reopen-W03!27"}
	freshOpts.Delivery.CredentialKey = strings.Repeat("69", 32)
	reopened, err := app.New(ctx, h.DB, freshOpts)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
	checkCount(0)
	retry := func() {
		t.Helper()
		h.API(http.MethodPost, "/api/v1/environments/"+env2+"/product-versions/"+imported.ID+"/scripts/register", stepMap{}, http.StatusOK, nil)
		checkCount(2)
	}
	retry()
	var occupiedKeep string
	if err := env2DB.QueryRowContext(ctx, `SELECT payload->>'customUserKeep' FROM deploy_templates WHERE family='dp_appmodel_t' AND id=$1`, cfgBundledID).Scan(&occupiedKeep); err != nil || occupiedKeep != "keep-value" {
		t.Fatalf("existing user template at %s was overwritten: keep=%q err=%v", cfgBundledID, occupiedKeep, err)
	}
	var shadowed int
	if err := env2DB.QueryRowContext(ctx, `SELECT count(*) FROM deploy_templates WHERE family='dp_appmodel_t' AND id=$1`, authBundledID).Scan(&shadowed); err != nil || shadowed != 0 {
		t.Fatalf("deploy_template_versions entry %s was shadowed by sync: count=%d err=%v", authBundledID, shadowed, err)
	}

	bundledBefore := snapshot(env2DB, imported.ID)
	retry()
	if userBefore != snapshot(env1DB, userSameName.ID) || bundledBefore != snapshot(env2DB, imported.ID) {
		t.Fatal("import or retry rewrote an existing template")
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
	for _, fn := range h.Server.EnvironmentService().OnCreated {
		if err := fn(ctx, tx, env); err != nil {
			t.Fatal(err)
		}
	}
	var pid int
	if err = tx.QueryRowContext(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	pv := version.ProductVersion{ID: store.UID(), Product: "sample", Version: "1", Services: []version.ServiceSpec{
		{Name: "orders", DeployMode: "template", TemplateRef: "orders", TemplateDoc: json.RawMessage(`{"name":"同步模板","steps":[{"key":"start","type":"startStep","name":"开始"}]}`)},
	}}
	sync := h.Server.ProductVersionService().OnVersionImported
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
	dst, err := h.Server.OpenEnvironment(ctx, env)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err = dst.DB.QueryRowContext(ctx, `SELECT count(*) FROM deploy_templates WHERE payload->>'sourceVersionId'=$1`, pv.ID).Scan(&n); err != nil || n != 1 {
		t.Fatalf("new environment got %d templates, want one: %v", n, err)
	}
}

func TestReadyTemplatePagesPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	// One timestamp for every version exercises the id tiebreaker across pages.
	_, err := h.DB.ExecContext(t.Context(), `
  INSERT INTO delivery_product_versions(id,product,version,manifest_sha256,created_at,status)
  SELECT 'batch-'||i,'orders',i::text,repeat('a',64),now(),CASE WHEN i=66 THEN 'importing' ELSE 'ready' END
  FROM generate_series(1,67) i;
  INSERT INTO delivery_version_services(id,version_id,service_name,deploy_mode,template_ref,template_doc)
  SELECT id,id,'orders',CASE WHEN version='67' THEN 'none' ELSE 'template' END,'release',
    '{"steps":[{"type":"script","name":"启动","config":{"scriptContent":"echo $ZONE $PRIVATE"}}]}'::jsonb
  FROM delivery_product_versions WHERE product='orders';
  INSERT INTO delivery_version_params(id,version_id,param_key,scope,service_name,default_value,sensitive)
  SELECT v.id||p.name,v.id,p.key,p.scope,p.svc,p.val,p.secret
  FROM delivery_product_versions v CROSS JOIN (VALUES
   ('default','ZONE','environment','','region',false),
   ('override','ZONE','service','orders','service-region',false),
   ('hidden','PRIVATE','service','orders','hidden-value',true)
  ) p(name,key,scope,svc,val,secret) WHERE v.product='orders'`)
	if err != nil {
		t.Fatal(err)
	}
	var env struct{ ID string }
	h.API(http.MethodPost, "/api/v1/system/environments", stepMap{"name": "多页同步", "class": "staging", "stageRoot": filepath.Join(t.TempDir(), "stage")}, http.StatusCreated, &env)
	dst, err := h.Server.OpenEnvironment(t.Context(), env.ID)
	if err != nil {
		t.Fatal(err)
	}
	var total, distinct, good int
	if err = dst.DB.QueryRowContext(t.Context(), `SELECT count(*),count(DISTINCT payload->>'sourceVersionId'),
 count(*) FILTER(WHERE payload->'parameters' @> '[{"key":"ZONE","defaultValue":"service-region"}]'
 AND payload::text NOT LIKE '%hidden-value%' AND payload->>'sourceVersionId' NOT IN ('batch-66','batch-67'))
 FROM deploy_templates WHERE payload->>'sourceVersionId' LIKE 'batch-%'`).Scan(&total, &distinct, &good); err != nil {
		t.Fatal(err)
	}
	if total != 65 || distinct != total || good != total {
		t.Fatalf("ready templates total=%d distinct=%d valid=%d", total, distinct, good)
	}
}
