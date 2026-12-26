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
	db := testkit.Postgres(t)
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tx.Rollback() })
	_, err = tx.Exec(`
CREATE TABLE node_agents(id text PRIMARY KEY,project_id text,name text,address text,environment text,token_hash text,disabled_at timestamptz,retired_at timestamptz);
CREATE TABLE cmdb_inventory_assets(project_id text,node_id text,retired_at timestamptz);
INSERT INTO node_agents VALUES
 ('node-a','env','alpha','a','live','a-hash',null,null),
 ('foreign','other','alpha','a','live','other-hash',null,null),
 ('old','env','alpha','a','live','old-hash',null,now()),
 ('node-b','env','beta','b','test','b-hash',null,null),
 ('pending','env','pending','c','test','',null,null),
 ('off','env','disabled','d','test','off-hash',now(),null),
 ('retired','env','gone','e','test','retired-hash',null,null),
 ('left','env','shared','left','live','left-hash',null,null),
 ('right','env','shared','right','test','right-hash',null,null);
INSERT INTO cmdb_inventory_assets VALUES ('env','retired',now()),('other','node-a',now());`)
	if err != nil {
		t.Fatal(err)
	}
	return tx
}

func TestResolveHostChannelsBatchPostgres(t *testing.T) {
	tx := channelFixture(t)
	ctx := t.Context()
	in := []exec.Target{
		{HostName: "beta", HostID: "asset-id"}, {HostName: "alpha"}, {HostName: "shared", Address: "right"}, {HostName: "alpha", Address: "a"},
	}
	got, err := exec.ResolveHostChannelsTx(ctx, tx, "env", in)
	if err != nil || len(got) != len(in) {
		t.Fatalf("resolve: %v (%d)", err, len(got))
	}
	for i, want := range []struct{ node, address, zone string }{{"node-b", "b", "test"}, {"node-a", "a", "live"}, {"right", "right", "test"}, {"node-a", "a", "live"}} {
		n := got[i]
		if n.Address != want.address || n.NodeID != want.node || n.NodeEnvironment != want.zone || n.HostName != in[i].HostName || n.Environment != "env" || n.Channel != exec.ChannelAgent || n.CredentialHash == "" {
			t.Errorf("target %d got %s / %s / %s", i, n.NodeID, n.Address, n.NodeEnvironment)
		}
	}
	if got[0].HostID != "asset-id" || got[1].HostID != "node-a" || in[1].NodeID != "" || in[1].Address != "" {
		t.Error("lost host id or mutated input")
	}
	for _, bad := range []exec.Target{{HostName: "missing"}, {HostName: "pending"}, {HostName: "disabled"}, {HostName: "shared"}, {HostName: "alpha", Address: "wrong"}, {HostName: "alpha", NodeID: "old", Channel: exec.ChannelAgent}} {
		if out, err := exec.ResolveHostChannelsTx(ctx, tx, "env", []exec.Target{in[0], bad}); !errors.Is(err, exec.ErrHostUnregistered) || out != nil {
			t.Errorf("invalid %s/%s should reject the whole job: %v", bad.HostName, bad.NodeID, err)
		}
	}
	if _, err := exec.ResolveHostChannelsTx(ctx, tx, "env", []exec.Target{{HostName: "gone"}}); !errors.Is(err, exec.ErrHostRetired) {
		t.Errorf("inventory retirement: %v", err)
	}
}

func TestResolveHostChannelsReusedNamesPostgres(t *testing.T) {
	tx := channelFixture(t)
	if _, err := tx.Exec(`
CREATE TABLE cmdb_instances(kind text,payload jsonb);
INSERT INTO cmdb_instances VALUES
 ('cmdb_host_t','{"host_name":"alpha","host_innerip":"a","lifecycle_status":"retired"}'),
 ('cmdb_host_t','{"host_name":"alpha","host_innerip":"a","lifecycle_status":"active"}'),
 ('cmdb_host_t','{"host_name":"shared","host_innerip":"left","retired_at":"yesterday"}'),
 ('cmdb_host_t','{"host_name":"shared","host_innerip":"right","lifecycle_status":"active"}'),
 ('cmdb_host_t','{"host_name":"removed","lifecycle_status":"RETIRED"}')`); err != nil {
		t.Fatal(err)
	}
	input := []exec.Target{{HostName: "alpha"}, {HostName: "shared", Address: "right"}}
	if _, err := exec.ResolveHostChannelsTx(t.Context(), tx, "env", input); err != nil {
		t.Fatal(err)
	}
	for _, target := range []exec.Target{{HostName: "shared", Address: "left"}, {HostName: "removed"}} {
		if _, err := exec.ResolveHostChannelsTx(t.Context(), tx, "env", []exec.Target{target, {HostName: "missing"}}); !errors.Is(err, exec.ErrHostRetired) {
			t.Errorf("first invalid host should be retired: %v", err)
		}
	}
}

func TestHostBatchIndependentCheckResultsPostgres(t *testing.T) {
	tx := channelFixture(t)
	in := []exec.Target{
		{HostName: "missing"}, {HostName: "alpha", NodeID: "node-a", Channel: exec.ChannelAgent},
		{HostName: "gone"}, {HostName: "beta", NodeEnvironment: "old"},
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
