package site_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"testing"
	"time"

	"hiops/internal/delivery/site"
	"hiops/internal/testkit/sampleproduct"
)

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
			svc := *h.Server.SiteService()
			calls := 0
			svc.OnSitePlanSaved = func(context.Context, string, string, string, []site.ServiceBinding, string) { calls++ }
			req := sitePlanInput(part.name)
			if part.table != "" {
				suppressSiteWrite(t, h.DB, "INSERT", part.table, part.condition)
			} else {
				req.Bindings[0].DynamicGroupID = "group"
				svc.GroupHosts = func(context.Context, *sql.Tx, string) (map[string][]string, error) {
					return nil, errors.New("group lookup failed")
				}
			}
			got, saveErr := svc.SaveSitePlan(ctx, h.EnvID, req, "operator", "operator", "user")
			var remaining int
			if err := h.DB.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM delivery_site_service_bindings WHERE env_id=$1 AND product=$2)+
 (SELECT count(*) FROM delivery_site_param_values WHERE env_id=$1 AND product=$2)+
 (SELECT count(*) FROM delivery_param_history WHERE env_id=$1 AND (description=$2 OR scope=$2))+
 (SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND resource_id=$2 AND action='site.plan.save')`,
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
	ctx, svc := t.Context(), *h.Server.SiteService()
	req := sitePlanInput("app")
	req.Bindings[0].DynamicGroupID = "servers"
	var reading bool
	write := func(q string) {
		t.Helper()
		if _, err := h.DB.ExecContext(ctx, q, h.EnvID, req.Product); err != nil {
			t.Fatal(err)
		}
	}
	svc.GroupHosts = func(context.Context, *sql.Tx, string) (map[string][]string, error) {
		if reading {
			write("UPDATE delivery_site_param_values SET value_text='9090' WHERE env_id=$1 AND product=$2")
		}
		return map[string][]string{"servers": {"db-2"}}, nil
	}
	// Model another edit immediately after commit and a different one
	// between the reader's bindings and parameters queries.
	svc.OnSitePlanSaved = func(context.Context, string, string, string, []site.ServiceBinding, string) {
		write("UPDATE delivery_site_service_bindings SET replicas=9 WHERE env_id=$1 AND product=$2")
	}
	saved, err := svc.SaveSitePlan(ctx, h.EnvID, req, "actor", "actor", "user")
	if err != nil || len(saved.Bindings) != 1 || saved.Bindings[0].Replicas != 2 || len(saved.Bindings[0].TargetHosts()) != 2 {
		t.Errorf("save returned another writer's binding: err=%v bindings=%v", err, saved.Bindings)
	}
	reading = true
	view, err := svc.GetSitePlan(ctx, h.EnvID, req.Product, "")
	if err != nil || len(view.Bindings) != 1 || view.Bindings[0].Replicas != 9 || len(view.Parameters) != 1 || view.Parameters[0].Value != "8080" {
		t.Errorf("mixed read: err=%v bindings=%v params=%v", err, view.Bindings, view.Parameters)
	}
	reading = false
	latest, err := svc.GetSitePlan(ctx, h.EnvID, req.Product, "")
	if err != nil || len(latest.Parameters) != 1 || latest.Parameters[0].Value != "9090" {
		t.Fatalf("latest committed update missing: %v", err)
	}
}

func TestSitePlanCertificateWritePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx, svc := t.Context(), h.Server.SiteService()
	save := func(c site.SiteCertificate) (site.SiteCertificate, error) {
		return svc.UpsertCertificate(ctx, h.EnvID, c, "actor", "actor", "user")
	}
	input := site.SiteCertificate{Name: "service-tls", Subject: "app", ExpiresAt: time.Now().UTC().Add(20 * 24 * time.Hour).Truncate(time.Second)}
	initial, err := save(input)
	if err != nil || initial.ID == "" || initial.EnvID != h.EnvID || initial.ExpiryStatus != "expiring_soon" || initial.DaysRemaining != 20 {
		t.Fatalf("create: id=%q expiry=%q err=%v", initial.ID, initial.ExpiryStatus, err)
	}
	input.ID = initial.ID
	input.Subject = "new"
	input.ExpiresAt = input.ExpiresAt.Add(60 * 24 * time.Hour)
	for _, part := range []struct{ event, table, condition string }{
		{"UPDATE", "delivery_site_certificates", ""},
		{"INSERT", "audit_env_events", "NEW.action='site.certificate.upsert'"},
	} {
		t.Run(part.table, func(t *testing.T) {
			suppressSiteWrite(t, h.DB, part.event, part.table, part.condition)
			got, writeErr := save(input)
			var subject string
			var events int
			if err := h.DB.QueryRowContext(ctx, `SELECT subject,
 (SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND action='site.certificate.upsert' AND resource_id=$2)
 FROM delivery_site_certificates WHERE env_id=$1 AND name=$2`, h.EnvID, input.Name).Scan(&subject, &events); err != nil {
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
	if _, err := h.DB.ExecContext(t.Context(), `INSERT INTO delivery_product_versions(id,product,version,format_version,scope,env_id,status,manifest_sha256) VALUES
 ('shared','app','1',2,'platform','','ready',repeat('a',64)),
 ('local','app','2',1,'env_local',$1,'ready',repeat('b',64)),
 ('unready','app','3',1,'env_local',$1,'importing',repeat('c',64)),
 ('unrelated','app','4',1,'env_local','another','ready',repeat('d',64))`, h.EnvID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.DB.ExecContext(t.Context(), `INSERT INTO delivery_version_params(id,version_id,param_key,param_type,required)
 VALUES('p1','shared','PORT','int',true),('p2','local','PORT','int',true)`); err != nil {
		t.Fatal(err)
	}
	return h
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
 (SELECT count(*) FROM delivery_site_service_bindings WHERE env_id=$1)+
 (SELECT count(*) FROM delivery_site_param_values WHERE env_id=$1)+
 (SELECT count(*) FROM audit_env_events WHERE project_id=$1 AND action='site.plan.save')`, h.EnvID).Scan(&count); err != nil || count != 0 {
		t.Errorf("inapplicable version made %d writes: %v", count, err)
	}
	for _, id := range []string{"shared", "local"} {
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
	svc := h.Server.SiteService()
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
	view, err := svc.GetSitePlan(ctx, h.EnvID, "", "local")
	if err != nil || view.Product != "app" || len(view.ValidationErrors) != 1 {
		t.Fatalf("planning projection lost version requirements: product=%q validation=%d err=%v", view.Product, len(view.ValidationErrors), err)
	}
	req := site.SavePlanRequest{VersionID: "local", Parameters: []site.ParamValueInput{{Key: "PORT", Value: "8080"}}}
	view, err = svc.SaveSitePlan(ctx, h.EnvID, req, "actor", "actor", "user")
	if err != nil || view.Product != "app" || len(view.ValidationErrors) != 0 || len(view.Parameters) != 1 {
		t.Fatalf("save projection failed: product=%q err=%v", view.Product, err)
	}
}
