package exec_test

import (
	"database/sql"
	"errors"
	"testing"

	"hiops/internal/exec"
	"hiops/internal/testkit"
)

func channelFixture(t *testing.T) *sql.Tx {
	t.Helper()
	db := testkit.AddEnvironment(t, testkit.Platform(t), "env")
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tx.Rollback() })
	_, err = tx.Exec(`
INSERT INTO env_environments(id,name) VALUES ('other','other');
INSERT INTO node_agents(id,environment_id,name,address,token_hash,disabled_at,retired_at) VALUES
 ('node-a','env','alpha','a','a-hash',null,null),
 ('foreign','other','alpha','a','other-hash',null,null),
 ('node-b','env','beta','b','b-hash',null,null),
 ('pending','env','pending','c','',null,null),
 ('off','env','disabled','d','off-hash',now(),null),
 ('retired','env','gone','e','retired-hash',null,now()),
 ('left','other','shared','left','left-hash',null,null),
 ('right','env','shared','right','right-hash',null,null);`)
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

func TestResolveTargetsBatchPostgres(t *testing.T) {
	tx := channelFixture(t)
	ctx := t.Context()
	in := []exec.Target{
		{HostName: "beta", HostID: "asset-id"}, {HostName: "alpha"}, {HostName: "shared", Address: "right"}, {HostName: "alpha", Address: "a"},
	}
	got, err := exec.ResolveTargetsTx(ctx, tx, "env", in)
	if err != nil || len(got) != len(in) {
		t.Fatalf("resolve: %v (%d)", err, len(got))
	}
	for i, want := range []struct{ node, address string }{{"node-b", "b"}, {"node-a", "a"}, {"right", "right"}, {"node-a", "a"}} {
		n := got[i]
		if n.Address != want.address || n.NodeID != want.node || n.HostName != in[i].HostName || n.CredentialHash == "" {
			t.Errorf("target %d got %s / %s", i, n.NodeID, n.Address)
		}
	}
	if got[0].HostID != "asset-id" || got[1].HostID != "node-a" || in[1].NodeID != "" || in[1].Address != "" {
		t.Error("lost host id or mutated input")
	}
	for _, bad := range []exec.Target{{HostName: "missing"}, {HostName: "pending"}, {HostName: "disabled"}, {HostName: "shared", Address: "left"}, {HostName: "alpha", Address: "wrong"}, {HostName: "alpha", NodeID: "old"}} {
		if out, err := exec.ResolveTargetsTx(ctx, tx, "env", []exec.Target{in[0], bad}); !errors.Is(err, exec.ErrHostUnregistered) || out != nil {
			t.Errorf("invalid %s/%s should reject the whole job: %v", bad.HostName, bad.NodeID, err)
		}
	}
	if _, err := exec.ResolveTargetsTx(ctx, tx, "env", []exec.Target{{HostName: "gone"}}); !errors.Is(err, exec.ErrHostRetired) {
		t.Errorf("node retirement: %v", err)
	}
}

func TestResolveTargetsReusedNamesPostgres(t *testing.T) {
	tx := channelFixture(t)
	if _, err := tx.Exec(`
INSERT INTO cmdb_instances(kind,id,payload) VALUES
 ('cmdb_host_t','h1','{"id":"h1","host_name":"alpha","host_innerip":"a","lifecycle_status":"retired"}'),
 ('cmdb_host_t','h2','{"id":"h2","host_name":"alpha","host_innerip":"a","lifecycle_status":"active"}'),
 ('cmdb_host_t','h3','{"id":"h3","host_name":"shared","host_innerip":"left","retired_at":"yesterday"}'),
 ('cmdb_host_t','h4','{"id":"h4","host_name":"shared","host_innerip":"right","lifecycle_status":"active"}'),
 ('cmdb_host_t','h5','{"id":"h5","host_name":"removed","lifecycle_status":"RETIRED"}')`); err != nil {
		t.Fatal(err)
	}
	input := []exec.Target{{HostName: "alpha"}, {HostName: "shared", Address: "right"}}
	if _, err := exec.ResolveTargetsTx(t.Context(), tx, "env", input); err != nil {
		t.Fatal(err)
	}
	for _, target := range []exec.Target{{HostName: "shared", Address: "left"}, {HostName: "removed"}} {
		if _, err := exec.ResolveTargetsTx(t.Context(), tx, "env", []exec.Target{target, {HostName: "missing"}}); !errors.Is(err, exec.ErrHostRetired) {
			t.Errorf("first invalid host should be retired: %v", err)
		}
	}
}

func TestHostBatchIndependentCheckResultsPostgres(t *testing.T) {
	tx := channelFixture(t)
	in := []exec.Target{
		{HostName: "missing"}, {HostName: "alpha", NodeID: "node-a"},
		{HostName: "gone"}, {HostName: "beta", NodeID: "foreign"},
		{HostName: "beta", CredentialHash: "expired"}, {HostName: "pending"},
	}
	results, err := exec.ResolveHostBatchTx(t.Context(), tx, "env", in)
	if err != nil || len(results) != len(in) {
		t.Fatalf("service checks: %v (%d)", err, len(results))
	}
	for i, want := range []error{exec.ErrHostUnregistered, nil, exec.ErrHostRetired, exec.ErrHostUnregistered, exec.ErrHostUnregistered, exec.ErrHostUnregistered} {
		if !errors.Is(results[i].Err, want) {
			t.Fatalf("check %d returned %v want %v", i, results[i].Err, want)
		}
		if want != nil && results[i].Target != (exec.Target{}) {
			t.Fatalf("invalid host %d also returned a dispatch target", i)
		}
	}
	if results[1].Target.NodeID != "node-a" || results[1].Target.Address != "a" {
		t.Fatal("valid check lost its binding")
	}
}
