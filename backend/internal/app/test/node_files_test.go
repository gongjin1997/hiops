package app_test

import (
	"errors"
	"net/http/httptest"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/collect"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/node"
	"hiops/internal/store"
)

// The page shows what the node itself reported, for its own environment and
// for five minutes.
func TestNodeManagedFilesPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	env := mainEnvDB(t, s)
	admin := loginProjectionUser(t, h, "admin")
	if _, err := env.Exec(`INSERT INTO node_agents(id,project_id,name,environment,address,token_hash) VALUES
 ('files-node','main','files-host','staging','192.0.2.61',$1),('silent-node','main','silent-host','staging','192.0.2.62',$2)`,
		store.TokenDigest("files"), store.TokenDigest("silent")); err != nil {
		t.Fatal(err)
	}
	tx, err := env.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if err := collect.RecordNodeInventory(t.Context(), tx, "main", "files-node", "files-host", "192.0.2.61", agentproto.InventorySnapshot{
		Hostname: "files-host", OS: "linux", Arch: "amd64", CPUCount: 2, ManagedFiles: []agentproto.ManagedFiles{
			{Application: "main", Environment: "staging", Status: "present", ArtifactBytes: 19, ConfigurationBytes: 7},
			{Application: "main", Environment: "production", Status: "present", ArtifactBytes: 23},
			{Application: "other", Environment: "staging", Status: "absent"},
		}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	const url = "/api/v1/environments/main/nodes/"
	var got node.NodeManagedFileList
	identityRequest(t, h, "GET", url+"files-node/managed-files", nil, admin, 200, &got)
	if want := (node.NodeManagedFileView{Application: "main", Environment: "staging", Status: "present", ArtifactBytes: 19, ConfigurationBytes: 7}); got.NodeID != "files-node" || len(got.Files) != 1 || got.Files[0] != want {
		t.Fatalf("%+v", got)
	}
	identityRequest(t, h, "GET", url+"silent-node/managed-files", nil, admin, 404, nil)
	if _, err := env.Exec(`UPDATE cmdb_instances SET payload=payload||jsonb_build_object('observedAt',now()-interval '6 minutes') WHERE id='files-node'`); err != nil {
		t.Fatal(err)
	}
	identityRequest(t, h, "GET", url+"files-node/managed-files", nil, admin, 404, nil)
}

// Long node work checks the caller again inside its own transaction.
func TestSessionLockChecksTheLevelAgainPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	operator := grantProjectionUser(t, h, admin, "main", "lock-operator", "operator")
	outsider := grantProjectionUser(t, h, admin, "main", "lock-outsider", "viewer")
	sessions := map[string]string{}
	for _, name := range []string{"admin", operator.Username, outsider.Username} {
		sessions[name] = loginProjectionUser(t, h, name).String()
	}
	if _, err := s.DB.Exec(`DELETE FROM iam_memberships WHERE user_id=$1`, outsider.ID); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		user, id, env, role string
		status              int
	}{
		{"admin", "initial-admin", "main", "admin", 0},
		{"admin", "initial-admin", "absent", "admin", 404},
		{"admin", operator.ID, "main", "viewer", 401},
		{operator.Username, operator.ID, "main", "operator", 0},
		{operator.Username, operator.ID, "main", "admin", 403},
		{outsider.Username, outsider.ID, "main", "viewer", 404},
	} {
		tx, err := s.DB.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "https://hiops.invalid/", nil)
		r.Header.Set("Cookie", sessions[c.user])
		err = iam.LockProjectSession(r, tx, c.id, c.env, c.role)
		_ = tx.Rollback()
		status := 0
		var refused *httpx.ReleaseError
		if errors.As(err, &refused) {
			status = refused.Status
		} else if err != nil {
			t.Fatal(err)
		}
		if status != c.status {
			t.Errorf("%s in %s as %s: %d, want %d", c.user, c.env, c.role, status, c.status)
		}
	}
}
