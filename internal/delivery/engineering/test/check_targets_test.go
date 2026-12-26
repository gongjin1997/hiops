package engineering_test

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"hiops/internal/delivery/engineering"
	"hiops/internal/exec"
	"hiops/internal/testkit"
)

func checkTargetDB(t testing.TB) *sql.DB {
	t.Helper()
	db := testkit.Postgres(t)
	if _, err := db.ExecContext(t.Context(), `
 CREATE TABLE node_agents (
   id text PRIMARY KEY,project_id text,name text,address text,environment text DEFAULT 'staging',
   token_hash text DEFAULT 'enrolled',disabled_at timestamptz,retired_at timestamptz);
 CREATE TABLE cmdb_inventory_assets (
   project_id text,id text,name text,external_key text,node_id text,attrs jsonb,retired_at timestamptz,
   PRIMARY KEY(project_id,id));
 CREATE TABLE cmdb_instances (kind text,id text,payload jsonb,PRIMARY KEY(kind,id))`); err != nil {
		t.Fatal(err)
	}
	return db
}

func checkTargetTx(t testing.TB) *sql.Tx {
	t.Helper()
	tx, err := checkTargetDB(t).BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

func TestNodeCheckTargetsPostgres(t *testing.T) {
	ctx := t.Context()
	tx := checkTargetTx(t)
	if _, err := tx.ExecContext(ctx, `
 INSERT INTO node_agents(id,project_id,name,address,disabled_at,retired_at) VALUES
 ('n1','env','alpha','a',NULL,NULL), ('n2','env','n1','b',NULL,NULL),
 ('n3','env','shared','c',NULL,NULL), ('n4','env','shared','d',NULL,NULL),
 ('old','env','alpha','a',NULL,now()), ('disabled','env','off','e',now(),NULL),
 ('retired','env','legacy','f',NULL,NULL), ('foreign','other','foreign','g',NULL,NULL);
 INSERT INTO cmdb_inventory_assets VALUES
 ('env','asset','bare','asset-key',NULL,'{"ip":"","address":"h"}',NULL),
 ('env','linked','alpha','linked-key','n1','{"ip":"a"}',NULL),
 ('env','alias','off','off-key',NULL,'{}',NULL),
 ('env','previous','legacy','old-key','retired','{}',now()),
 ('other','outside','outside','outside-key',NULL,'{}',NULL);
 INSERT INTO cmdb_instances VALUES
 ('cmdb_host_t','doc','{"host_name":"record","host_innerip":"i","go_node_id":"pinned"}'),
 ('cmdb_host_t','retired-doc','{"host_name":"old-record","host_innerip":"j","lifecycle_status":"retired"}'),
 ('cmdb_host_t','current-doc','{"host_name":"old-record","host_innerip":"j"}'),
 ('cmdb_service_t','not-host','{"host_name":"not-host"}')`); err != nil {
		t.Fatal(err)
	}
	svc := &engineering.Service{}
	t.Run("aliases preserve input order and binding", func(t *testing.T) {
		got, err := svc.ResolveNodeCheckTargets(ctx, tx, "env", []string{
			" asset-key ", "  ", "n1", "a", "alpha", "linked-key", "record", "doc", "i", "old-record", "bare", "h",
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 4 || got[0].HostID != "asset" || got[0].Address != "h" || got[0].NodeID != "" ||
			got[1].HostID != "n1" || got[1].NodeID != "n1" || got[1].HostName != "alpha" ||
			got[2].HostID != "doc" || got[2].NodeID != "pinned" || got[3].HostID != "current-doc" {
			t.Fatal("lost host identity, order or address")
		}
		for _, tgt := range got {
			if tgt.Environment != "env" {
				t.Fatal("incorrect environment")
			}
		}
	})
	for _, tc := range []struct {
		refs []string
		want string
	}{
		{[]string{"shared"}, "多个"},
		{[]string{"n3", "n4"}, "同名"},
		{[]string{"off"}, "停用"},
		{[]string{"legacy"}, "退役"},
		{[]string{"old"}, "退役"},
		{[]string{"retired-doc"}, "退役"},
		{[]string{"not-host"}, "未找到"},
		{[]string{"foreign", "shared"}, "foreign"},
		{[]string{"outside"}, "未找到"},
		{[]string{" ", ""}, "没有选择主机"},
	} {
		t.Run(strings.Join(tc.refs, ","), func(t *testing.T) {
			got, err := svc.ResolveNodeCheckTargets(ctx, tx, "env", tc.refs)
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(got) > 0 {
				t.Fatalf("want error containing %q, got %v with %d results", tc.want, err, len(got))
			}
		})
	}

	// Simulate replacement between the initial check and a later attempt.
	// A matching name and address cannot transfer the check to a different agent.
	got, err := svc.ResolveNodeCheckTargets(ctx, tx, "env", []string{"alpha", "bare"})
	if err != nil || len(got) != 2 {
		t.Fatalf("resolve before replacement: %v", err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE node_agents SET retired_at=now() WHERE id='n1';
 INSERT INTO node_agents(id,project_id,name,address) VALUES('replacement','env','alpha','a')`); err != nil {
		t.Fatal(err)
	}
	matches, err := exec.ResolveHostBatchTx(ctx, tx, "env", got)
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 2 || !errors.Is(matches[0].Err, exec.ErrHostUnregistered) || !errors.Is(matches[1].Err, exec.ErrHostUnregistered) {
		t.Fatal("check could reach a replacement agent or an unenrolled host")
	}
}

func BenchmarkNodeCheckTargetsPostgres(b *testing.B) {
	for _, size := range []int{1, 100, 1000} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			tx := checkTargetTx(b)
			ctx := b.Context()
			for _, query := range []string{
				`INSERT INTO node_agents(id,project_id,name,address)
 SELECT 'n-'||i,'env','host-'||i,'addr-'||i FROM generate_series(1,$1::int) i WHERE i%3=1`,
				`INSERT INTO cmdb_inventory_assets(project_id,id,name,attrs)
 SELECT 'env','a-'||i,'host-'||i,jsonb_build_object('ip','addr-'||i) FROM generate_series(1,$1::int) i WHERE i%3=2`,
				`INSERT INTO cmdb_instances
 SELECT 'cmdb_host_t','c-'||i,jsonb_build_object('host_name','host-'||i,'host_innerip','addr-'||i)
 FROM generate_series(1,$1::int) i WHERE i%3=0`,
			} {
				if _, err := tx.ExecContext(ctx, query, size); err != nil {
					b.Fatal(err)
				}
			}
			refs := make([]string, size)
			for i := range refs {
				refs[i] = fmt.Sprintf("host-%d", i+1)
			}
			svc := &engineering.Service{}
			b.ReportAllocs()
			for b.Loop() {
				got, err := svc.ResolveNodeCheckTargets(ctx, tx, "env", refs)
				if err != nil || len(got) != len(refs) {
					b.Fatalf("resolve %d hosts: %v", len(got), err)
				}
			}
		})
	}
}
