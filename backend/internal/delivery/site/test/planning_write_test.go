package site_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

func readSavedValues(t *testing.T, h *sampleproduct.ClusterHarness, product string) (map[string]string, error) {
	t.Helper()
	tx, err := h.DB.BeginTx(t.Context(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	return h.Server.Sites.LoadPlainParamValuesTx(t.Context(), tx, h.EnvID, product, nil)
}

func sitePlanInput(product string) site.SavePlanRequest {
	return site.SavePlanRequest{
		Product:    product,
		Bindings:   []site.ServiceBinding{{ServiceName: "db", Hosts: []string{"db-1"}, Replicas: 2}},
		Parameters: []site.ParamValueInput{{Key: "PORT", Value: "8080"}},
	}
}

func TestSitePlanWriteAtomicPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	for _, part := range []struct{ name, table, condition string }{
		{"binding", "delivery_site_service_bindings", ""},
		{"param", "delivery_site_param_values", ""},
		{"resources", "delivery_param_history", "NEW.category='spec'"},
		{"values", "delivery_param_history", "NEW.category='site_plan'"},
		{"audit", "audit_env_events", "NEW.action='site.plan.save'"},
		{"view", "", ""},
	} {
		t.Run(part.name, func(t *testing.T) {
			svc := *h.Server.Sites
			req := sitePlanInput(part.name)
			if part.table != "" {
				defer testkit.SkipWrite(t, h.DB, "INSERT", part.table, part.condition)()
			} else {
				req.Bindings[0].DynamicGroupID = "group"
				svc.GroupHosts = func(context.Context, *sql.Tx, string, []string, bool) (map[string][]string, error) {
					return nil, errors.New("group lookup failed")
				}
			}
			got, saveErr := svc.SaveSitePlan(ctx, h.EnvID, req, "operator", "operator", "user")
			var remaining int
			if err := h.DB.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM delivery_site_service_bindings WHERE environment_id=$1 AND product=$2)+
 (SELECT count(*) FROM delivery_site_param_values WHERE environment_id=$1 AND product=$2)+
 (SELECT count(*) FROM delivery_param_history WHERE environment_id=$1 AND (description=$2 OR scope=$2))+
 (SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND resource_id=$2 AND action='site.plan.save')`,
				h.EnvID, req.Product).Scan(&remaining); err != nil {
				t.Fatal(err)
			}
			if saveErr == nil || got.EnvID != "" || remaining != 0 {
				t.Fatalf("incomplete save: err=%v remaining=%d", saveErr, remaining)
			}
		})
	}
}

func TestSitePlanCommandSnapshotPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx, svc := t.Context(), *h.Server.Sites
	req := sitePlanInput("app")
	req.Bindings[0].DynamicGroupID = "servers"
	saving, injectUpdate := true, true
	write := func(q string) {
		t.Helper()
		if _, err := h.DB.ExecContext(ctx, q, h.EnvID, req.Product); err != nil {
			t.Fatal(err)
		}
	}
	svc.GroupHosts = func(_ context.Context, _ *sql.Tx, env string, ids []string, protect bool) (map[string][]string, error) {
		if protect != saving {
			t.Fatalf("protect=%v saving=%v", protect, saving)
		}
		if env != h.EnvID || len(ids) != 1 || ids[0] != "servers" {
			t.Fatalf("unexpected group scope env=%q ids=%v", env, ids)
		}
		if !saving && injectUpdate {
			injectUpdate = false
			write("UPDATE delivery_site_param_values SET value_text='9090' WHERE environment_id=$1 AND product=$2")
		}
		return map[string][]string{"servers": {"db-2"}}, nil
	}
	// Model another edit immediately after commit and a different one
	// between the reader's bindings and parameters queries.
	saved, err := svc.SaveSitePlan(ctx, h.EnvID, req, "actor", "actor", "user")
	if err != nil || len(saved.Bindings) != 1 || saved.Bindings[0].Replicas != 2 || len(saved.Bindings[0].TargetHosts()) != 2 {
		t.Errorf("save returned another writer's binding: err=%v bindings=%v", err, saved.Bindings)
	}
	write("UPDATE delivery_site_service_bindings SET replicas=9 WHERE environment_id=$1 AND product=$2")
	saving = false
	view, err := svc.GetSitePlan(ctx, h.EnvID, site.PlanSelection{Product: req.Product, VersionID: ""})
	if err != nil || len(view.Bindings) != 1 || view.Bindings[0].Replicas != 9 || len(view.Parameters) != 1 || view.Parameters[0].Value != "8080" {
		t.Errorf("mixed read: err=%v bindings=%v params=%v", err, view.Bindings, view.Parameters)
	}
	latest, err := svc.GetSitePlan(ctx, h.EnvID, site.PlanSelection{Product: req.Product, VersionID: ""})
	if err != nil || len(latest.Parameters) != 1 || latest.Parameters[0].Value != "9090" {
		t.Fatalf("latest committed update missing: %v", err)
	}
}

func sitePlanVersions(t *testing.T) *sampleproduct.ClusterHarness {
	t.Helper()
	h := sampleproduct.NewClusterHarness(t, 0)
	if _, err := h.DB.ExecContext(t.Context(), `INSERT INTO delivery_product_versions(id,product,version,status,manifest_sha256) VALUES
 ('shared','app','1','ready',repeat('a',64)),
 ('next','app','2','ready',repeat('b',64)),
 ('unready','app','3','importing',repeat('c',64)),
 ('unrelated','other-product','4','ready',repeat('d',64))`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(t.Context(), `INSERT INTO delivery_version_params(id,version_id,param_key,param_type,required)
 VALUES('p1','shared','PORT','int',true),('p2','next','PORT','int',true)`); err != nil {
		t.Fatal(err)
	}
	return h
}

func TestSitePlanProductScopePostgres(t *testing.T) {
	h := sitePlanVersions(t)
	path := "/api/v1/environments/" + h.EnvID + "/site/plan"
	for i, product := range []string{"app", "other-product"} {
		in := sitePlanInput(product)
		in.Bindings[0].Hosts = []string{product}
		in.Parameters[0].Value = []string{"8080", "9090"}[i]
		h.API("PUT", path, in, 200, nil)
	}
	for _, query := range []string{"", "?product=%20", "?product=app&product=other-product", "?versionId=next&versionId=shared"} {
		resp := h.DoRaw("GET", path+query, nil, nil)
		resp.Body.Close()
		if resp.StatusCode != 400 {
			t.Errorf("unscoped or ambiguous query %q returned %d", query, resp.StatusCode)
		}
	}
	if _, err := h.Server.Sites.GetSitePlan(t.Context(), h.EnvID, site.PlanSelection{Product: "", VersionID: ""}); err == nil {
		t.Error("read mixed products")
	}
	for _, query := range []string{"?product=app", "?versionId=next", "?product=app&versionId=next"} {
		var v site.SitePlanView
		h.API("GET", path+query, nil, 200, &v)
		if v.Product != "app" || len(v.Bindings) != 1 || len(v.Parameters) != 1 || v.Parameters[0].Value != "8080" || len(v.Bindings[0].Hosts) != 1 || v.Bindings[0].Hosts[0] != "app" {
			t.Errorf("other product in plan %s", query)
		}
	}
	// 证书页和预检直接读取证书，现场规划不应拿这张表的锁。
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	lock, err := h.DB.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Rollback()
	if _, err = lock.ExecContext(ctx, "LOCK TABLE config_certificates IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	if _, err = h.Server.Sites.GetSitePlan(ctx, h.EnvID, site.PlanSelection{Product: "app", VersionID: "next"}); err != nil {
		t.Errorf("site plan read certificates: %v", err)
	}
	if err := lock.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
		t.Fatal(err)
	}
	var fields map[string]any
	h.API("GET", path+"?product=app", nil, 200, &fields)
	if _, ok := fields["certificates"]; ok {
		t.Error("site plan returned an unrelated certificate list")
	}
}

func TestSitePlanVersionSelectionPostgres(t *testing.T) {
	h := sitePlanVersions(t)
	url := "/api/v1/environments/" + h.EnvID + "/site/plan"
	for _, tc := range []struct{ id, product string }{{"unrelated", "app"}, {"unready", "app"}, {"absent", "app"}, {"shared", "different"}} {
		t.Run(tc.id, func(t *testing.T) {
			r := h.DoRaw(http.MethodGet, url+"?product="+tc.product+"&versionId="+tc.id, nil, nil)
			r.Body.Close()
			if r.StatusCode != http.StatusNotFound {
				t.Errorf("read unavailable version: status=%d", r.StatusCode)
			}
			req := sitePlanInput(tc.product)
			req.VersionID = tc.id
			r = h.DoRaw(http.MethodPut, url, req, nil)
			r.Body.Close()
			if r.StatusCode != http.StatusUnprocessableEntity {
				t.Errorf("saved unavailable version: status=%d", r.StatusCode)
			}
		})
	}
	var count int
	if err := h.DB.QueryRowContext(t.Context(), `SELECT
 (SELECT count(*) FROM delivery_site_service_bindings WHERE environment_id=$1)+
 (SELECT count(*) FROM delivery_site_param_values WHERE environment_id=$1)+
 (SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action='site.plan.save')`, h.EnvID).Scan(&count); err != nil || count != 0 {
		t.Errorf("inapplicable version made %d writes: %v", count, err)
	}
	for _, id := range []string{"shared", "next"} {
		req := sitePlanInput("")
		req.VersionID = id
		var plan site.SitePlanView
		h.API(http.MethodPut, url, req, http.StatusOK, &plan)
		if plan.Product != "app" || plan.VersionID != id || len(plan.Parameters) != 1 {
			t.Fatalf("save for %s: %+v", id, plan)
		}
		h.API(http.MethodGet, url+"?versionId="+id, nil, http.StatusOK, &plan)
		if plan.Product != "app" || plan.VersionID != id || len(plan.ValidationErrors) != 0 {
			t.Fatalf("read for %s: %+v", id, plan)
		}
	}
}

func TestSitePlanVersionInputsPostgres(t *testing.T) {
	h := sitePlanVersions(t)
	svc := h.Server.Sites
	tx, err := h.DB.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(t.Context(), `LOCK TABLE delivery_version_scripts, delivery_version_artifacts, delivery_version_files IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	view, err := svc.GetSitePlan(ctx, h.EnvID, site.PlanSelection{Product: "", VersionID: "next"})
	if err != nil || view.Product != "app" || len(view.ValidationErrors) != 1 {
		t.Fatalf("planning projection lost version requirements: product=%q validation=%d err=%v", view.Product, len(view.ValidationErrors), err)
	}
	req := site.SavePlanRequest{VersionID: "next", Parameters: []site.ParamValueInput{{Key: "PORT", Value: "8080"}}}
	view, err = svc.SaveSitePlan(ctx, h.EnvID, req, "actor", "actor", "user")
	if err != nil || view.Product != "app" || len(view.ValidationErrors) != 0 || len(view.Parameters) != 1 {
		t.Fatalf("save projection failed: product=%q err=%v", view.Product, err)
	}
}

func TestSitePlanSensitiveEditPostgres(t *testing.T) {
	h := sitePlanVersions(t)
	ctx := t.Context()
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_version_params(id,version_id,param_key,scope,service_name,param_type,sensitive)
 VALUES ('secret-kind','shared','LOGIN','environment','','secret',false),
 ('secret-flag','shared','LOGIN','service','web','string',true)`); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/environments/" + h.EnvID + "/site/plan"
	save := func(versionID, global, local, plain string) site.SitePlanView {
		t.Helper()
		var view site.SitePlanView
		req := site.SavePlanRequest{Product: "app", VersionID: versionID, Parameters: []site.ParamValueInput{
			{Key: "PORT", Value: "8080"}, {Key: "LOGIN", Value: global}, {Key: "LOGIN", Scope: "service", Service: "web", Value: local},
			{Key: "TITLE", Value: plain}, {Key: "OPTIONAL", Sensitive: true},
		}}
		h.API(http.MethodPut, path, req, http.StatusOK, &view)
		return view
	}
	check := func(view site.SitePlanView, global, local, plain string) {
		t.Helper()
		found := 0
		for _, p := range view.Parameters {
			if p.Key == "LOGIN" {
				found++
				if !p.Sensitive || !p.HasValue || p.Value != "" {
					t.Errorf("unexpected public %s parameter flags", p.Scope)
				}
			}
			if p.Key == "TITLE" && (p.Value != plain || p.Sensitive) {
				t.Error("ordinary value semantics changed")
			}
			if p.Key == "OPTIONAL" {
				t.Error("empty optional edit inserted a protected row")
			}
		}
		if found != 2 {
			t.Fatalf("protected rows=%d", found)
		}
		values, err := readSavedValues(t, h, "app")
		if err != nil || values["environment||LOGIN"] != global || values["service|web|LOGIN"] != local {
			t.Error("stored parameter differs from last non-empty edit")
		}
	}
	check(save("shared", "global-a", "local-a", "shop"), "global-a", "local-a", "shop")
	check(save("shared", "", "", ""), "global-a", "local-a", "")
	check(save("", "global-b", "", ""), "global-b", "local-a", "")
	check(save("next", "", "local-b", "sales"), "global-b", "local-b", "sales")
	var stored, history, unsafe int
	if err := h.DB.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM delivery_site_param_values WHERE environment_id=$1 AND product='app' AND param_key='LOGIN' AND sensitive AND value_text LIKE 'sealed:%'),
 count(*),count(*) FILTER (WHERE NOT sensitive OR old_value NOT IN ('','已设置') OR new_value<>'已设置')
 FROM delivery_param_history WHERE environment_id=$1 AND category='site_plan' AND param_key='LOGIN'`, h.EnvID).Scan(&stored, &history, &unsafe); err != nil || stored != 2 || history != 4 || unsafe != 0 {
		t.Errorf("protected=%d history=%d invalid=%d err=%v", stored, history, unsafe, err)
	}
}

func TestSitePlanSensitiveDefinitionPostgres(t *testing.T) {
	h := sitePlanVersions(t)
	ctx, svc := t.Context(), h.Server.Sites
	save := func(id, value string) site.SitePlanView {
		t.Helper()
		view, err := svc.SaveSitePlan(ctx, h.EnvID, site.SavePlanRequest{Product: "app", VersionID: id, Parameters: []site.ParamValueInput{
			{Key: "PORT", Value: "80"}, {Key: "LABEL", Value: value},
		}}, "actor", "operator", "user")
		if err != nil {
			t.Fatal(err)
		}
		return view
	}
	save("shared", "original")
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_version_params(id,version_id,param_key,param_type,required)
 VALUES('private','next','LABEL','secret',true)`); err != nil {
		t.Fatal(err)
	}
	assertMasked := func(v site.SitePlanView) {
		t.Helper()
		for _, item := range v.Parameters {
			if item.Key == "LABEL" {
				if !item.Sensitive || !item.HasValue || item.Value != "" {
					t.Error("current version definition did not mask prior value")
				}
				return
			}
		}
		t.Error("missing protected entry")
	}
	view, err := svc.GetSitePlan(ctx, h.EnvID, site.PlanSelection{Product: "app", VersionID: "next"})
	if err != nil {
		t.Fatal(err)
	}
	assertMasked(view)
	assertMasked(save("next", ""))
	values, err := readSavedValues(t, h, "app")
	if err != nil || values["environment||LABEL"] != "original" {
		t.Fatal("a definition change must retain the existing value")
	}
	var sealed bool
	if err := h.DB.QueryRowContext(ctx, `SELECT sensitive AND value_text LIKE 'sealed:%'
 FROM delivery_site_param_values WHERE environment_id=$1 AND product='app' AND param_key='LABEL'`, h.EnvID).Scan(&sealed); err != nil || !sealed {
		t.Errorf("retained value was not sealed: %v", err)
	}
}

func TestSitePlanSensitiveStoragePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	svc := *h.Server.Sites
	svc.CredentialKey = ""
	req := sitePlanInput("missing")
	req.Parameters = append(req.Parameters, site.ParamValueInput{Key: "LOGIN", Value: "synthetic", Sensitive: true})
	if _, err := svc.SaveSitePlan(t.Context(), h.EnvID, req, "actor", "operator", "user"); err == nil {
		t.Error("protected write accepted with no storage key")
	}
	var n int
	if err := h.DB.QueryRowContext(t.Context(), `SELECT
 (SELECT count(*) FROM delivery_site_service_bindings WHERE environment_id=$1 AND product='missing')+
 (SELECT count(*) FROM delivery_site_param_values WHERE environment_id=$1 AND product='missing')+
 (SELECT count(*) FROM delivery_param_history WHERE environment_id=$1)`, h.EnvID).Scan(&n); err != nil || n != 0 {
		t.Errorf("writes after failed save=%d err=%v", n, err)
	}
}

// 读取页面允许操作者重填无效值。下发、快照和预检只能使用有效的受保护参数。
func TestSitePlanProtectedInputPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx, svc := t.Context(), h.Server.Sites
	const product = "example"
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_site_param_values(id,environment_id,product,scope,param_key,sensitive,value_text)
 VALUES('p',$1,'example','environment','LOGIN',true,'unsealed-input')`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	view, err := svc.GetSitePlan(ctx, h.EnvID, site.PlanSelection{Product: product, VersionID: ""})
	if err != nil || len(view.Parameters) != 1 || view.Parameters[0].Value != "" || !view.Parameters[0].Sensitive || len(view.ValidationErrors) != 1 {
		t.Errorf("invalid protected value must be masked with a repair notice (err=%v)", err)
	}
	if values, err := readSavedValues(t, h, product); err == nil || values != nil {
		t.Error("unprotected value was admitted as a secret")
	}
	tx, err := h.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := svc.FreezeParametersTx(ctx, tx, h.EnvID, product, nil, nil); err == nil {
		t.Error("snapshot accepted an invalid protected value")
	}
	req := site.SavePlanRequest{Product: product, Parameters: []site.ParamValueInput{{Key: "LOGIN", Value: "fresh-input"}}}
	if _, err = svc.SaveSitePlan(ctx, h.EnvID, req, "actor", "operator", "user"); err != nil {
		t.Fatal(err)
	}
	if values, err := readSavedValues(t, h, product); err != nil || values["environment||LOGIN"] != "fresh-input" {
		t.Error("replacing an invalid value did not restore normal reads")
	}
}

func TestSitePlanWithinProjectPostgres(t *testing.T) {
	h := sitePlanVersions(t)
	ctx := t.Context()
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_version_services(id,version_id,service_name,deploy_mode,container_manifest,default_replicas,default_spec)
 VALUES('s-api','next','api','dual','/api.yaml',3,'{"cpu":"200m"}'),('s-sql','next','sql','database','',1,'{}');
 INSERT INTO delivery_version_files(id,version_id,service_name,kind,rel_path,sha256,content)
 SELECT 'api-file','next','api','container_manifest','/api.yaml',encode(sha256(convert_to(content,'UTF8')),'hex'),content
 FROM (VALUES (E'apiVersion: v1\nkind: ConfigMap\nmetadata: {name: api}\n')) f(content);
 INSERT INTO delivery_version_params(id,version_id,scope,service_name,param_key,param_type,required,default_value)
 VALUES('prod','next','service','api','PROD_USER','secret',true,'hidden-default'),
 ('excluded','next','service','sql','DB_ONLY','string',true,'')`); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_projects(id,environment_id,name,product,scenario,target_version_id,target_version,status,selected_services)
 VALUES('demo',$1,'demo','app','deploy','next','2','draft',ARRAY['api'])`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	url := "/api/v1/environments/" + h.EnvID + "/site/plan"
	var v site.SitePlanView
	h.API("GET", url+"?versionId=next&projectId=demo", nil, 200, &v)
	if len(v.Services) != 1 || v.Services[0].Name != "api" || v.Services[0].TargetKind != "host" || !v.Services[0].Selectable || v.Services[0].DefaultSpec["cpu"] != "200m" ||
		len(v.ValidationErrors) != 1 || len(v.Definitions) != 2 || !v.Definitions[1].HasDefault || v.Definitions[1].DefaultValue != "" || v.ProjectID != "demo" {
		t.Fatal("wrong services, validation or default protection in project view")
	}
	for _, query := range []string{"versionId=next&projectId=unknown", "versionId=shared&projectId=demo", "versionId=next&projectId=demo&product=other-product"} {
		h.API("GET", url+"?"+query, nil, 404, nil)
	}
	req := site.SavePlanRequest{ProjectID: "demo", Product: "app", VersionID: "next", Bindings: []site.ServiceBinding{{ServiceName: "api", TargetKind: "container", Replicas: 4}}, Parameters: []site.ParamValueInput{{Key: "PORT", Value: "8090"}}}
	v = site.SitePlanView{}
	h.API("PUT", url, req, 200, &v)
	if len(v.ValidationErrors) != 0 || len(v.Services) != 1 || v.Services[0].TargetKind != "container" || v.Services[0].ContainerManifest != "/api.yaml" || v.Bindings[0].Replicas != 4 {
		t.Fatalf("save lost project scope services=%+v issues=%v bindings=%d", v.Services, v.ValidationErrors, len(v.Bindings))
	}
	req.Parameters = []site.ParamValueInput{{Key: "DB_ONLY", Scope: "service", Service: "sql", Value: "never"}}
	h.API("PUT", url, req, 422, nil)
	req.Parameters = nil
	req.Bindings[0].ServiceName = "sql"
	h.API("PUT", url, req, 422, nil)
	if _, err := h.DB.ExecContext(ctx, "UPDATE delivery_v2_projects SET plan_frozen=true WHERE id='demo'"); err != nil {
		t.Fatal(err)
	}
	req.Bindings[0].ServiceName = "api"
	h.API("PUT", url, req, 409, nil)
	read := func() site.ParameterSnapshotView {
		t.Helper()
		var frozen site.SitePlanView
		h.API("GET", url+"?versionId=next&projectId=demo", nil, 200, &frozen)
		if frozen.ProjectID != "demo" || frozen.Product != "app" || frozen.Snapshot == nil || len(frozen.Bindings)+len(frozen.Services)+len(frozen.Definitions)+len(frozen.Parameters)+len(frozen.Suggestions) != 0 {
			t.Fatal("project snapshot mixed with current planning")
		}
		return *frozen.Snapshot
	}
	if blank := read(); blank.ID != "" || len(blank.Entries) != 0 {
		t.Fatal("no execution must not use current parameters")
	}
	if _, err := h.DB.ExecContext(ctx, `INSERT INTO delivery_v2_param_snapshots(id,project_id,digest,values_enc,redacted_json)
      VALUES ('saved','demo','digest','sealed','[{"scope":"environment","key":"PORT","value":"8030"},
      {"scope":"service","serviceName":"api","key":"PROD_USER","value":"hide-me"},
      {"scope":"service","serviceName":"sql","key":"DB_ONLY","value":"not-in-plan"}]');
      UPDATE delivery_v2_projects SET param_snapshot_id='saved' WHERE id='demo';
      UPDATE delivery_product_versions SET disabled_at=now() WHERE id='next'`); err != nil {
		t.Fatal(err)
	}
	saved := read()
	if saved.ID != "saved" || len(saved.Entries) != 2 || saved.Entries[0].Value != "8030" || saved.Entries[1].Value != "已设置" || !saved.Entries[1].Sensitive {
		t.Fatal("missing saved values or incorrect masking and scope")
	}
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_projects SET param_snapshot_id='gone' WHERE id='demo'`); err != nil {
		t.Fatal(err)
	}
	h.API("GET", url+"?versionId=next&projectId=demo", nil, 422, nil)
	if _, err := h.DB.ExecContext(ctx, `UPDATE delivery_v2_projects SET status='abandoned',plan_frozen=false,param_snapshot_id='' WHERE id='demo'`); err != nil {
		t.Fatal(err)
	}
	if blank := read(); blank.ID != "" || len(blank.Entries) != 0 {
		t.Fatal("abandoned plans must not show current values")
	}
}
