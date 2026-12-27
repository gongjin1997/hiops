package site_test

import (
	"context"
	"database/sql"
	"errors"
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
