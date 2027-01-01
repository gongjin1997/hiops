package observe_test

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"hiops/internal/exec"
	"hiops/internal/observe"
	"hiops/internal/testkit"
)

func checkTargetDB(t testing.TB) *sql.DB {
	t.Helper()
	db := testkit.Platform(t)
	testkit.AddEnvironment(t, db, "env")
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
 UPDATE node_agents SET host_asset_id='linked' WHERE id='n1';
 INSERT INTO node_agents(id,environment_id,name,address,token_hash,host_asset_id)
 VALUES('pinned','env','pinned-agent','192.0.2.17','test-pinned','doc');
 INSERT INTO cmdb_hosts(environment_id,id,name,address,lifecycle,retired_at) VALUES
 ('env','double','third','alt','active',NULL),('env','asset','bare','h','active',NULL),
 ('env','linked','alpha','a','active',NULL),('env','off-key','off','e','active',NULL),
 ('env','doc','record','i','active',NULL),('env','retired-doc','old-record','j','retired',now()),
 ('env','current-doc','old-record','j','active',NULL);
 INSERT INTO cmdb_topology_nodes(environment_id,id,level,name) VALUES('env','not-host','business','not-host')`); err != nil {
		t.Fatal(err)
	}
	svc := &observe.Service{}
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
				`INSERT INTO cmdb_hosts(environment_id,id,name,address,lifecycle)
 SELECT 'env', 'c-'||i,'host-'||i,'addr-'||i,'active'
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
			svc := &observe.Service{}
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

func TestNodeCheckRequiresStackBinding(t *testing.T) {
	svc := &observe.Service{}
	for _, def := range []observe.CheckDefinition{{EnvID: "env", ScopeType: observe.ScopeStack}, {}} {
		_, err := svc.RunNodeCheck(t.Context(), def, observe.NodeCheckOptions{TriggerType: observe.TriggerStack})
		var bad *observe.CheckValidationError
		if !errors.As(err, &bad) {
			t.Fatalf("missing binding must stop before the first write: %v", err)
		}
	}
}
