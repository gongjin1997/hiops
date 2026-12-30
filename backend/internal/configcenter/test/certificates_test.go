package configcenter_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"hiops/internal/configcenter"
	"hiops/internal/testkit"
	"hiops/internal/testkit/assettest"
	"hiops/internal/testkit/sampleproduct"
)

func TestCertificateWritePostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	ctx := t.Context()
	path := "/api/v1/environments/" + h.EnvID + "/config-center/certificates"
	save := func(c configcenter.UpsertCertificateRequest) (configcenter.Certificate, error) {
		var got configcenter.Certificate
		status, raw := assettest.JSON(t, h, http.MethodPost, path, c)
		if status != http.StatusCreated {
			return got, fmt.Errorf("HTTP %d", status)
		}
		err := json.Unmarshal(raw, &got)
		return got, err
	}
	input := configcenter.UpsertCertificateRequest{Name: "service-tls", Subject: "app", ExpiresAt: time.Now().UTC().Add(20 * 24 * time.Hour).Truncate(time.Second)}
	initial, err := save(input)
	if err != nil || initial.ID == "" || initial.EnvID != h.EnvID || initial.ExpiryStatus != "expiring_soon" || initial.DaysRemaining != 20 {
		t.Fatalf("create: id=%q expiry=%q err=%v", initial.ID, initial.ExpiryStatus, err)
	}
	input.ID, input.UpdatedAt = initial.ID, initial.UpdatedAt
	input.Subject = "new"
	input.ExpiresAt = input.ExpiresAt.Add(60 * 24 * time.Hour)
	for _, part := range []struct{ event, table, condition string }{
		{"UPDATE", "config_certificates", ""},
		{"INSERT", "audit_env_events", "NEW.action='config.certificate.upsert'"},
	} {
		t.Run(part.table, func(t *testing.T) {
			defer testkit.SkipWrite(t, h.DB, part.event, part.table, part.condition)()
			got, writeErr := save(input)
			var subject string
			var events int
			if err := h.DB.QueryRowContext(ctx, `SELECT subject,
 (SELECT count(*) FROM audit_env_events WHERE environment_id=$1 AND action='config.certificate.upsert' AND resource_id=$2)
 FROM config_certificates WHERE environment_id=$1 AND name=$2`, h.EnvID, input.Name).Scan(&subject, &events); err != nil {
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
