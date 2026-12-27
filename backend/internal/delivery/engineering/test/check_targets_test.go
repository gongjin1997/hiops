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
	db := testkit.AddEnvironment(t, testkit.Platform(t), "env")
	if _, err := db.Exec("INSERT INTO env_environments(id,name) VALUES ('other','other')"); err != nil {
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
 INSERT INTO node_agents(id,environment_id,name,address,token_hash,disabled_at,retired_at) VALUES
 ('n1','env','alpha','a','hash1',NULL,NULL), ('n2','env','n1','b','hash2',NULL,NULL),
 ('n3','env','third','shared','hash3',NULL,NULL), ('n4','env','fourth','shared','hash4',NULL,NULL),
 ('old','env','old-alpha','a','old',NULL,now()), ('disabled','env','off','e','off',now(),NULL),
 ('retired','env','retired-host','f','retired',NULL,now()), ('foreign','other','foreign','g','other',NULL,NULL);
 INSERT INTO cmdb_instances(kind,id,payload) VALUES
 ('cmdb_host_t','double','{"id":"double","host_name":"third","host_innerip":"alt"}'),
 ('cmdb_host_t','asset','{"id":"asset","host_name":"bare","host_innerip":"h"}'),
 ('cmdb_host_t','linked','{"id":"linked","host_name":"alpha","host_innerip":"a","go_node_id":"n1"}'),
 ('cmdb_host_t','off-key','{"id":"off-key","host_name":"off"}'),
 ('cmdb_host_t','doc','{"id":"doc","host_name":"record","host_innerip":"i","go_node_id":"pinned"}'),
 ('cmdb_host_t','retired-doc','{"id":"retired-doc","host_name":"old-record","host_innerip":"j","lifecycle_status":"retired"}'),
 ('cmdb_host_t','current-doc','{"id":"current-doc","host_name":"old-record","host_innerip":"j"}'),
 ('cmdb_service_t','not-host','{"id":"not-host","host_name":"not-host"}')`); err != nil {
		t.Fatal(err)
	}
	svc := &engineering.Service{}
	t.Run("aliases preserve input order and binding", func(t *testing.T) {
		got, err := svc.ResolveNodeCheckTargets(ctx, tx, "env", []string{
			" asset ", "  ", "n1", "a", "alpha", "linked", "record", "doc", "i", "old-record", "bare", "h",
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != 4 || got[0].HostID != "asset" || got[0].Address != "h" || got[0].NodeID != "" ||
			got[1].HostID != "n1" || got[1].NodeID != "n1" || got[1].HostName != "alpha" ||
			got[2].HostID != "doc" || got[2].NodeID != "pinned" || got[3].HostID != "current-doc" {
			t.Fatal("lost host identity, order or address")
		}
	})
	for _, tc := range []struct {
		refs []string
		want string
	}{
		{[]string{"shared"}, "多个"},
		{[]string{"n3", "double"}, "同名"},
		{[]string{"off"}, "停用"},
		{[]string{"retired-host"}, "退役"},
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
	if _, err := tx.ExecContext(ctx, `UPDATE node_agents SET retired_at=now(),name='retired-alpha' WHERE id='n1';
 INSERT INTO node_agents(id,environment_id,name,address,token_hash) VALUES('replacement','env','alpha','a','new')`); err != nil {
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
				`INSERT INTO node_agents(id,environment_id,name,address,token_hash)
 SELECT 'n-'||i,'env','host-'||i,'addr-'||i,'hash-'||i FROM generate_series(1,$1::int) i WHERE i%2=1`,
				`INSERT INTO cmdb_instances(kind,id,payload)
 SELECT 'cmdb_host_t','c-'||i,jsonb_build_object('id','c-'||i,'host_name','host-'||i,'host_innerip','addr-'||i)
 FROM generate_series(1,$1::int) i WHERE i%2=0`,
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
