package upgrade_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/app"
	"hiops/internal/testkit"
	"hiops/internal/upgrade"
)

func TestSystemUpgradeCandidateCancelRetryPostgres(t *testing.T) {
	const base = "/api/v1/system/upgrades"
	ctx := t.Context()
	db := testkit.Postgres(t)
	s, err := app.New(ctx, db, app.Options{AdminPassword: e06TestPassword})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	h := s.Handler(nil)
	admin := e06LoginUser(t, h, "admin", e06TestPassword)
	member := e06CreateNonAdminUser(t, h, admin, "upgrade-member")
	var schema int
	if err = db.QueryRowContext(ctx, "SELECT max(version) FROM store_schema_versions").Scan(&schema); err != nil {
		t.Fatal(err)
	}
	source, rel := e06WriteCandidateSource(t, "9.8.7.6", schema, []byte("fixture candidate"))
	svc, api := e06MountCustomService(s, db, source, func() string { return "1.0.0.1" }, func() string { return strings.Repeat("2", 64) })
	list := func() map[string]any { return e06DoJSON(t, api, "GET", base, nil, admin, 200) }
	do := func(path string, status int) map[string]any {
		return e06DoJSON(t, api, "POST", base+path, nil, admin, status)
	}
	data := list()
	if data["candidateBinaryDigest"] != rel.BinaryDigest || data["candidateBundleDigest"] != rel.BundleDigest || data["candidateSchemaVersion"] != float64(schema) {
		t.Fatal("incorrect candidate metadata")
	}
	tag, ok := data["candidateETag"].(string)
	if !ok || tag == "" {
		t.Fatal("missing candidate tag")
	}
	// Replacing a package while keeping the version must invalidate the reviewed tag.
	other, _ := e06WriteCandidateSource(t, rel.Version, schema, []byte("different candidate"))
	svc.Source = other
	stale := httptest.NewRequest("POST", base+"/actions/start", nil)
	e06AttachAuth(stale, admin)
	stale.Header.Set("If-Match", tag)
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, stale)
	if rec.Code != http.StatusPreconditionFailed {
		t.Fatalf("stale candidate accepted, status %d", rec.Code)
	}
	svc.Source = source
	canceled := do("/actions/start", 202)["id"].(string)
	cancel := "/" + canceled + "/actions/cancel"
	e06DoJSON(t, api, "POST", base+cancel, nil, member, 403)
	if row := do(cancel, 200); row["stage"] != "end" || row["id"] != canceled || row["status"] != "fail" {
		t.Fatal("unexpected cancellation receipt")
	}
	detail := e06DoJSON(t, api, "GET", base+"/"+canceled, nil, admin, 200)["info"].(map[string]any)
	history := list()["history"].([]any)[0].(map[string]any)
	if history["canceled"] != true || detail["canceled"] != true || history["canRetry"] != false {
		t.Fatal("an abandoned task must be distinguished from a failed installation")
	}
	do(cancel, 409)
	do("/"+canceled+"/actions/confirm", 409)
	do("/"+canceled+"/actions/retry", 409)
	failed := do("/actions/start", 202)["id"].(string)
	do("/"+failed+"/actions/confirm", 202)
	queued := e06DoJSON(t, api, "GET", base+"/"+failed, nil, admin, 200)
	assertHistoryDetail(t, queued, "install", "queued")
	queuedRow := list()["history"].([]any)[0].(map[string]any)
	info := queued["info"].(map[string]any)
	for _, key := range []string{"id", "recordKind", "version", "schemaVersion", "stage", "status", "message", "binaryDigest", "canConfirm", "canClear", "canCancel", "createdAt", "updatedAt", "requestedBy"} {
		if info[key] == nil || info[key] != queuedRow[key] {
			t.Errorf("inconsistent %s in queued record", key)
		}
	}
	do("/"+failed+"/actions/cancel", 409)
	ran, err := upgrade.RunQueuedPlatformUpgrade(ctx, db, func(context.Context, upgrade.Release) error {
		return fmt.Errorf("%w: private diagnostic", upgrade.ErrPreviousRestored)
	})
	if !ran || err == nil {
		t.Fatal("expected a failed install")
	}
	row := list()["history"].([]any)[0].(map[string]any)
	if row["id"] != failed || row["canRetry"] != true || row["canceled"] != false || row["message"] != upgrade.ErrPreviousRestored.Error() {
		t.Fatal("failed upgrade must report only verified recovery")
	}
	retry := "/" + failed + "/actions/retry"
	e06DoJSON(t, api, "POST", base+retry, nil, member, 403)
	svc.Source = other
	do(retry, 409)
	svc.Source = source
	again := do(retry, 202)
	if again["id"] == failed || again["status"] != "waiting" || again["stage"] != "manualConfirm" {
		t.Fatal("retry must obtain a new confirmation")
	}
	var linked string
	if err = db.QueryRowContext(ctx, `SELECT retry_of FROM upgrade_records WHERE id=$1`, again["id"]).Scan(&linked); err != nil || linked != failed {
		t.Fatal("retry not linked to original record")
	}
	var audits int
	if err = db.QueryRowContext(ctx, `SELECT count(*) FROM audit_platform_logs WHERE action IN ('system.upgrade.cancel','system.upgrade.retry')`).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("cancel/retry audits %d (%v)", audits, err)
	}
}
