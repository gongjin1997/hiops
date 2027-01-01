package site_test

import (
	"encoding/json"
	"strings"
	"testing"

	"hiops/internal/delivery/site"
	"hiops/internal/testkit"
	"hiops/internal/testkit/sampleproduct"
)

// Use the harness's isolated database. A SQL service must explicitly name its connection.
func TestPrecheckDatabaseDeclarationPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	h.AllowLocalOutbound()
	ctx := t.Context()
	target, _, _ := h.RegisterProductConnection(h.EnvID, "orders")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := h.DB.ExecContext(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO delivery_product_versions(id,product,version,manifest_sha256,connections)
 VALUES('defaults','checkout','1.0','sample','[{"name":"orders","type":"postgres"}]');
 INSERT INTO delivery_version_services(id,version_id,service_name,connection_name,sql_file,sql_version,position) VALUES
 ('a','defaults','writer','orders','init.sql','1.0',0),
 ('b','defaults','reader','','read.sql','1.0',1)`)
	testkit.SaveVersionFile(t, h.DB, "defaults", "writer", "sql", "init.sql", "SELECT 1")
	testkit.SaveVersionFile(t, h.DB, "defaults", "reader", "sql", "read.sql", "SELECT 1")
	run := func(wantService string) {
		t.Helper()
		svc := h.Server.Sites
		r, err := svc.RunProjectPrecheck(ctx, h.EnvID, "defaults", "", "operator", "operator", "user")
		if err != nil {
			t.Fatal(err)
		}
		digest, err := svc.PrecheckInputDigestForTest(ctx, h.EnvID, "defaults")
		if err != nil || digest == "" || digest != r.InputDigest {
			t.Fatal("gate and precheck used different inputs")
		}
		raw, err := json.Marshal(r)
		if err != nil || strings.Contains(string(raw), target.Host) || len(target.Password) > 8 && strings.Contains(string(raw), target.Password) {
			t.Fatal("a connection value was exposed in the report")
		}
		passed, failed := 0, 0
		for _, it := range r.Items {
			if it.Category != "connectivity_db" {
				continue
			}
			switch it.Status {
			case site.PrecheckPassed:
				passed++
			case site.PrecheckFailed:
				failed++
				if it.ServiceName != wantService {
					t.Errorf("database failure assigned to %q, want %q", it.ServiceName, wantService)
				}
			}
		}
		if passed != 1 || (wantService == "" && failed != 0) || (wantService != "" && failed != 1) {
			t.Errorf("expected only %q to be blocked, passed=%d failed=%d", wantService, passed, failed)
		}
	}
	// Even a single declaration cannot substitute for a missing service binding.
	run("reader")
	exec(`UPDATE delivery_version_services SET connection_name='orders' WHERE id='b'`)
	run("")
}
