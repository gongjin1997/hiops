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
	return h.Server.Sites.LoadPlainParamValuesTx(t.Context(), tx, h.EnvID, product)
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
			calls := 0
			svc.OnSitePlanSaved = func(context.Context, string, string, string, []site.ServiceBinding, string) { calls++ }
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
			if saveErr == nil || got.EnvID != "" || remaining != 0 || calls != 0 {
				t.Fatalf("incomplete save: err=%v remaining=%d callbacks=%d", saveErr, remaining, calls)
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
	svc.OnSitePlanSaved = func(context.Context, string, string, string, []site.ServiceBinding, string) {
		write("UPDATE delivery_site_service_bindings SET replicas=9 WHERE environment_id=$1 AND product=$2")
	}
	saved, err := svc.SaveSitePlan(ctx, h.EnvID, req, "actor", "actor", "user")
	if err != nil || len(saved.Bindings) != 1 || saved.Bindings[0].Replicas != 2 || len(saved.Bindings[0].TargetHosts()) != 2 {
		t.Errorf("save returned another writer's binding: err=%v bindings=%v", err, saved.Bindings)
	}
	saving = false
	view, err := svc.GetSitePlan(ctx, h.EnvID, req.Product, "")
	if err != nil || len(view.Bindings) != 1 || view.Bindings[0].Replicas != 9 || len(view.Parameters) != 1 || view.Parameters[0].Value != "8080" {
		t.Errorf("mixed read: err=%v bindings=%v params=%v", err, view.Bindings, view.Parameters)
	}
	latest, err := svc.GetSitePlan(ctx, h.EnvID, req.Product, "")
	if err != nil || len(latest.Parameters) != 1 || latest.Parameters[0].Value != "9090" {
		t.Fatalf("latest committed update missing: %v", err)
	}
}

func TestSitePlanCertificateWritePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx, svc := t.Context(), h.Server.Sites
	save := func(c site.UpsertCertificateRequest) (site.SiteCertificate, error) {
		return svc.UpsertCertificate(ctx, h.EnvID, c, "actor", "actor", "user")
	}
	input := site.UpsertCertificateRequest{Name: "service-tls", Subject: "app", ExpiresAt: time.Now().UTC().Add(20 * 24 * time.Hour).Truncate(time.Second)}
	initial, err := save(input)
	if err != nil || initial.ID == "" || initial.EnvID != h.EnvID || initial.ExpiryStatus != "expiring_soon" || initial.DaysRemaining != 20 {
		t.Fatalf("create: id=%q expiry=%q err=%v", initial.ID, initial.ExpiryStatus, err)
	}
	input.ID, input.UpdatedAt = initial.ID, initial.UpdatedAt
	input.Subject = "new"
	input.ExpiresAt = input.ExpiresAt.Add(60 * 24 * time.Hour)
	for _, part := range []struct{ event, table, condition string }{
		{"UPDATE", "delivery_site_certificates", ""},
		{"INSERT", "audit_env_events", "NEW.action='site.certificate.upsert'"},
	} {
		t.Run(part.table, func(t *testing.T) {
			defer testkit.SkipWrite(t, h.DB, part.event, part.table, part.condition)()
			got, writeErr := save(input)
			var subject string
			var events int
			if err := h.DB.QueryRowContext(ctx, `SELECT subject,
 (SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action='site.certificate.upsert' AND resource_id=$2)
 FROM delivery_site_certificates WHERE environment_id=$1 AND name=$2`, h.EnvID, input.Name).Scan(&subject, &events); err != nil {
				t.Fatal(err)
			}
			if writeErr == nil || got.ID != "" || subject != initial.Subject || events != 1 {
				t.Errorf("incomplete certificate update: err=%v subject=%s events=%d", writeErr, subject, events)
			}
		})
	}
	updated, err := save(input)
	if err != nil || updated.ID != initial.ID || updated.Subject != input.Subject || updated.ExpiryStatus != "ok" || !updated.ExpiresAt.Equal(input.ExpiresAt) {
		t.Errorf("update: id=%q expiry=%q err=%v", updated.ID, updated.ExpiryStatus, err)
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
	if _, err := h.Server.Sites.GetSitePlan(t.Context(), h.EnvID, "", ""); err == nil {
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
	if _, err = lock.ExecContext(ctx, "LOCK TABLE delivery_site_certificates IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	if _, err = h.Server.Sites.GetSitePlan(ctx, h.EnvID, "app", "next"); err != nil {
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
	view, err := svc.GetSitePlan(ctx, h.EnvID, "", "next")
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
	view, err := svc.GetSitePlan(ctx, h.EnvID, "app", "next")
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
	view, err := svc.GetSitePlan(ctx, h.EnvID, product, "")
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
	if _, err := svc.FreezeParametersTx(ctx, tx, h.EnvID, product, nil); err == nil {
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
