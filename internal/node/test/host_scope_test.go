package node_test

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"

	"hiops/internal/httpx"
	"hiops/internal/node"
	"hiops/internal/testkit"
)

func TestZ4RequireHostsInEnvironmentPostgres(t *testing.T) {
	dsn := os.Getenv("HIOPS_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set HIOPS_TEST_DATABASE_URL to run PostgreSQL test")
	}
	db := testkit.FreshDB(t, dsn)
	_, err := db.Exec(`
CREATE TABLE node_agents (
  id text PRIMARY KEY,
  project_id text NOT NULL,
  name text NOT NULL,
  address text NOT NULL DEFAULT '',
  disabled_at timestamptz,
  retired_at timestamptz
);
CREATE TABLE cmdb_inventory_assets (
  project_id text NOT NULL,
  id text NOT NULL,
  name text NOT NULL,
  external_key text NOT NULL DEFAULT '',
  node_id text,
  attrs jsonb NOT NULL DEFAULT '{}'::jsonb,
  retired_at timestamptz,
  PRIMARY KEY (project_id, id)
);
INSERT INTO node_agents(id, project_id, name, address, disabled_at, retired_at) VALUES
  ('n-ok', 'env-a', 'host-ok', '10.0.0.1', NULL, NULL),
  ('n-dis', 'env-a', 'host-disabled', '10.0.0.2', now(), NULL),
  ('n-ret', 'env-a', 'host-retired', '10.0.0.3', NULL, now()),
  ('n-other', 'env-b', 'host-foreign', '10.0.0.9', NULL, NULL);
INSERT INTO cmdb_inventory_assets(project_id, id, name, external_key, node_id, attrs, retired_at) VALUES
  ('env-a', 'asset-ok', 'asset-host-ok', 'asset-host-ok', NULL, '{"ip":"10.0.0.10"}'::jsonb, NULL),
  ('env-a', 'asset-ret', 'asset-host-ret', 'asset-host-ret', NULL, '{"ip":"10.0.0.11"}'::jsonb, now());
CREATE TABLE cmdb_instances (kind text NOT NULL, id text NOT NULL, payload jsonb NOT NULL, PRIMARY KEY (kind, id));
INSERT INTO cmdb_instances(kind, id, payload) VALUES
  ('cmdb_host_t', 'env-asset', '{"host_name":"env-asset-host","host_innerip":"10.0.0.20","lifecycle_status":"active"}'),
  ('cmdb_host_t', 'env-asset-gone', '{"host_name":"env-asset-retired","host_innerip":"10.0.0.21","lifecycle_status":"retired"}'),
  ('cmdb_host_t', 'replaced-old', '{"host_name":"replaced","host_innerip":"10.0.0.22","lifecycle_status":"retired"}'),
  ('cmdb_host_t', 'replaced-new', '{"host_name":"replaced","host_innerip":"10.0.0.22","lifecycle_status":"active"}');
INSERT INTO node_agents(id, project_id, name, address, retired_at) VALUES
  ('n-1-old', 'env-a', 'reinstalled', '10.0.0.30', now()), ('n-2-new', 'env-a', 'reinstalled', '10.0.0.30', NULL);
`)
	if err != nil {
		t.Fatalf("seed host scope tables: %v", err)
	}

	ctx := context.Background()
	// 1. Active hosts in env-a (by ID, name, IP, inventory asset or host asset) pass.
	if err := node.RequireHostsInEnvironment(ctx, db, "env-a", []string{"n-ok", "host-ok", "10.0.0.1", "asset-host-ok", "10.0.0.10", "env-asset-host", "replaced", "reinstalled"}, db); err != nil {
		t.Fatalf("expected active hosts in env-a to pass, got %v", err)
	}

	// A retired host asset without a node is refused.
	if err := node.RequireHostsInEnvironment(ctx, db, "env-a", []string{"env-asset-retired"}, db); err == nil || !strings.Contains(err.Error(), "已退服") {
		t.Fatalf("retired host accepted: %v", err)
	}

	// A name can be reused, but an exact ID must never follow it.
	if _, err := db.Exec(`INSERT INTO cmdb_instances(kind,id,payload) VALUES
 ('cmdb_host_t','alias-host','{"host_name":"replaced-old","lifecycle_status":"active"}')`); err != nil {
		t.Fatal(err)
	}
	if err := node.RequireHostsInEnvironment(ctx, db, "env-a", []string{"replaced", "replaced-old"}, db); err == nil || !strings.Contains(err.Error(), "replaced-old（已退服）") {
		t.Fatalf("retired ID overridden by alias: %v", err)
	}

	// 2. Empty host list passes.
	if err := node.RequireHostsInEnvironment(ctx, db, "env-a", nil); err != nil {
		t.Fatalf("expected empty host list to pass, got %v", err)
	}

	// 3. Disabled, retired, foreign-env, and unknown hosts all rejected with 422 listing every offending host.
	err = node.RequireHostsInEnvironment(ctx, db, "env-a", []string{"host-ok", "host-disabled", "host-retired", "host-foreign", "ghost-host", "asset-host-ret"})
	if err == nil {
		t.Fatal("expected 422 error for invalid hosts")
	}
	var relErr *httpx.ReleaseError
	if !errors.As(err, &relErr) || relErr.Status != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 ReleaseError, got %T %v", err, err)
	}
	for _, want := range []string{"host-disabled", "host-retired", "host-foreign", "ghost-host", "asset-host-ret", "已停用", "已退服", "不属于当前环境"} {
		if !strings.Contains(relErr.Message, want) {
			t.Fatalf("expected error message to mention %q, got %q", want, relErr.Message)
		}
	}
	if strings.Contains(relErr.Message, "host-ok") {
		t.Fatalf("valid host-ok must not appear in error message: %q", relErr.Message)
	}
}

// Check resolution precedence in a mixed batch. An active asset or an active
// node whose name resembles an old ID cannot revive that retired ID.
func TestHostScopeBatchPrecedencePostgres(t *testing.T) {
	db := testkit.Postgres(t)
	if _, err := db.Exec(`
CREATE TABLE node_agents(id text PRIMARY KEY, project_id text, name text, address text, disabled_at timestamptz, retired_at timestamptz);
CREATE TABLE cmdb_inventory_assets(project_id text, id text, name text, external_key text, node_id text, attrs jsonb, retired_at timestamptz);
INSERT INTO node_agents VALUES
 ('n-old','env','reused','a',NULL,now()), ('n-new','env','reused','a',NULL,NULL),
 ('other','env','n-old','b',NULL,NULL), ('off','env','disabled','c',now(),NULL),
 ('wrong','foreign','foreign-host','d',NULL,NULL), ('legacy','env','inventoried','e',NULL,NULL);
INSERT INTO cmdb_inventory_assets VALUES
 ('env','asset-1','disabled','inventory',NULL,'{"ip":"i","address":"j"}',NULL),
 ('env','asset-2','inventoried','old','legacy','{}',now()),
 ('foreign','asset-3','foreign-host','other',NULL,'{}',NULL);
`); err != nil {
		t.Fatal(err)
	}
	err := node.RequireHostsInEnvironment(t.Context(), db, "env", []string{
		" reused ", "n-old", "n-new", "a", "b", "disabled", "  disabled ", "", "inventory", "i", "j", "inventoried", "foreign-host", "asset-3",
	}, db)
	var re *httpx.ReleaseError
	want := "n-old（已退服）、disabled（已停用）、inventoried（已退服）、foreign-host（不存在或不属于当前环境）、asset-3（不存在或不属于当前环境）"
	if !errors.As(err, &re) || re.Status != 422 || !strings.HasSuffix(re.Message, want) {
		t.Fatalf("wrong batch errors: %v", err)
	}
}
