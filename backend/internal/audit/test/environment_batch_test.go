package audit_test

import (
	"encoding/json"
	"errors"
	"hiops/internal/iam/perm"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"hiops/internal/audit"
	"hiops/internal/httpx"
	"hiops/internal/store"
	"hiops/internal/testkit"
)

func TestAuditEnvironmentBatchPostgres(t *testing.T) {
	ctx := t.Context()
	db := testkit.Platform(t)
	signer, err := audit.ParseAuditSigner("test-only-audit-batch-0123456789abcdef", false, "")
	if err != nil {
		t.Fatal(err)
	}
	audit.SetActiveAuditSigner(signer)
	t.Cleanup(func() { audit.SetActiveAuditSigner(nil) })
	write := func(events []audit.Event, commit bool) error {
		t.Helper()
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if err = audit.RecordEnvBatch(ctx, tx, events); err != nil {
			return err
		}
		if commit {
			return tx.Commit()
		}
		return nil
	}
	events := []audit.Event{
		{ProjectID: "main", ActorID: "operator", Action: "cmdb.host.create", ResourceID: "h1", RequestID: "sheet-1", Detail: map[string]any{"name": "华东\tA\nB\\C", "password": "not-for-storage"}},
		{ProjectID: "main", ActorID: "operator", Action: "cmdb.host.create", ResourceID: "h2", ActorType: store.SubjectTypePersonalToken, RequestID: "sheet-1", Detail: map[string]any{"name": "华北", "items": []string{"a", "b"}}},
	}
	bad := events[1]
	bad.Detail = map[string]any{"invalid": make(chan int)}
	for _, batch := range [][]audit.Event{{bad}, {events[0], bad}} {
		if err := write(batch, true); err == nil || !strings.Contains(err.Error(), "审计详情") {
			t.Errorf("invalid detail in %d events: %v", len(batch), err)
		}
	}
	if err := write(events, false); err != nil {
		t.Fatal(err)
	}
	if err := write(events, true); err != nil {
		t.Fatal(err)
	}
	svc := audit.SearchService{DB: db, ProjectAuth: func(http.ResponseWriter, *http.Request, perm.Level) (httpx.Actor, bool) {
		return httpx.Actor{ID: "reader", IsAdmin: true}, true
	}}
	req := httptest.NewRequest(http.MethodGet, "/audit-logs?limit=20", nil)
	req.SetPathValue("environment", "main")
	rec := httptest.NewRecorder()
	svc.ListEnvAuditLogs(rec, req)
	var page struct{ Items []audit.UnifiedAuditEntry }
	if rec.Code != 200 || strings.Contains(rec.Body.String(), "not-for-storage") || json.Unmarshal(rec.Body.Bytes(), &page) != nil || len(page.Items) != 2 {
		t.Fatalf("unexpected environment audit page, status=%d count=%d", rec.Code, len(page.Items))
	}
	seen := map[string]bool{}
	for _, entry := range page.Items {
		if !entry.Verified || entry.RequestID != "sheet-1" || entry.SignKeyID != signer.ActiveKeyID() || entry.ActorID != "operator" || entry.Action != "cmdb.host.create" {
			t.Errorf("unexpected audit metadata: %s verified=%t", entry.ResourceID, entry.Verified)
		}
		if entry.ResourceID == "h2" && (entry.ActorType != "user" || entry.Detail["authSubjectType"] != store.SubjectTypePersonalToken) {
			t.Error("personal token attribution lost")
		}
		if entry.ResourceID == "h1" && entry.Detail["name"] != "华东\tA\nB\\C" {
			t.Error("escaped text changed")
		}
		seen[entry.ResourceID] = true
	}
	if !seen["h1"] || !seen["h2"] {
		t.Fatalf("unexpected resources: %v", seen)
	}
	if _, err := db.Exec(`ALTER TABLE audit_env_events ADD CHECK (resource_id <> 'blocked')`); err != nil {
		t.Fatal(err)
	}
	events[1].ResourceID = "blocked"
	if err := write(events, true); err == nil {
		t.Fatal("missing batch write error")
	}
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM audit_env_events`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("failed batch left a partial result: %d, %v", n, err)
	}
}

// PostgreSQL can accept a statement but drop a row via a BEFORE trigger.
// Current writes must acknowledge every event, including COPY flushes.
func TestAuditInsertCountPostgres(t *testing.T) {
	ctx := t.Context()
	db := testkit.Platform(t)
	if _, err := db.ExecContext(ctx, `
 CREATE FUNCTION skip_audit_test() RETURNS trigger LANGUAGE plpgsql AS $$
 BEGIN IF NEW.resource_id='skip' THEN RETURN NULL; END IF; RETURN NEW; END $$;
 CREATE TRIGGER test_skip BEFORE INSERT ON audit_platform_logs FOR EACH ROW EXECUTE FUNCTION skip_audit_test();
 CREATE TRIGGER test_skip BEFORE INSERT ON audit_env_events FOR EACH ROW EXECUTE FUNCTION skip_audit_test()`); err != nil {
		t.Fatal(err)
	}
	event := audit.Event{ProjectID: "main", Action: "cmdb.host.create", ResourceID: "skip", ActorID: "operator"}
	if err := audit.RecordEnv(ctx, db, event); !errors.Is(err, store.ErrWriteCount) {
		t.Error("missed skipped environment event")
	}
	if err := audit.RecordPlatform(ctx, db, event); !errors.Is(err, store.ErrWriteCount) {
		t.Error("missed skipped platform event")
	}
	good := event
	good.ResourceID = "present"
	for _, events := range [][]audit.Event{{event}, {good, event, good}} {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		err = audit.RecordEnvBatch(ctx, tx, events)
		if rollbackErr := tx.Rollback(); rollbackErr != nil {
			t.Fatal(rollbackErr)
		}
		if !errors.Is(err, store.ErrWriteCount) {
			t.Errorf("partial write of %d events: %v", len(events), err)
		}
	}
	for range 2 {
		if err := audit.RecordPlatform(ctx, db, good); err != nil {
			t.Fatal(err)
		}
		if err := audit.RecordEnv(ctx, db, good); err != nil {
			t.Fatal(err)
		}
	}
	var env, platform int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM audit_env_events),(SELECT count(*) FROM audit_platform_logs)`).Scan(&env, &platform); err != nil || env != 2 || platform != 2 {
		t.Fatalf("environment=%d platform=%d err=%v", env, platform, err)
	}
}

func TestAuditDetailOwnershipPostgres(t *testing.T) {
	ctx := t.Context()
	db := testkit.Platform(t)
	type change struct {
		Name    string `json:"name"`
		Private string `json:"api_key"`
	}
	changes := []change{{"sync", "sample-redact"}}
	nested := map[string]any{"access-key": "sample-redact", "enabled": true}
	detail := map[string]any{"changes": changes, "nested": nested}
	event := audit.Event{ProjectID: "main", ActorID: "editor", Action: "environment.update", ResourceID: "site", Detail: detail}
	if err := audit.RecordEnv(ctx, db, event); err != nil {
		t.Fatal(err)
	}
	if len(detail) != 2 || changes[0].Private != "sample-redact" || nested["access-key"] != "sample-redact" {
		t.Error("audit mutated caller detail")
	}
	var ok bool
	err := db.QueryRowContext(ctx, `SELECT detail='{"projectId":"main","changes":[{"name":"sync","api_key":"******"}],"nested":{"access-key":"******","enabled":true}}'::jsonb
    FROM audit_platform_logs WHERE action='environment.update' AND resource_id='site'`).Scan(&ok)
	if err != nil || !ok {
		t.Errorf("unexpected project attribution or nested audit detail: %v", err)
	}
}
