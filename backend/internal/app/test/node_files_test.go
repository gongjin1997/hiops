package app_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/httpx"
	"hiops/internal/iam"
	"hiops/internal/iam/perm"
	"hiops/internal/node"
	"hiops/internal/store"
)

// The page shows what the node itself reported, for its own environment and
// for five minutes.
func TestNodeManagedFilesPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	if _, err := s.DB.Exec(`INSERT INTO node_agents(id,environment_id,name,address,token_hash) VALUES
 ('files-node','main','files-host','192.0.2.61',$1),('silent-node','main','silent-host','192.0.2.62',$2)`,
		store.TokenDigest("files"), store.TokenDigest("silent")); err != nil {
		t.Fatal(err)
	}
	report, _ := json.Marshal(agentproto.InventorySnapshot{OS: "linux", Arch: "amd64", CPUCount: 2, ManagedFiles: []agentproto.ManagedFiles{
		{Application: "orders", Status: "present", ArtifactBytes: 19, ConfigurationBytes: 7},
		{Application: "other", Status: "absent"},
	}})
	r := httptest.NewRequest("POST", "https://hiops.invalid"+agentproto.InventoryPath, bytes.NewReader(report))
	r.Header.Set("X-Node-ID", "files-node")
	r.Header.Set("Authorization", "Bearer files")
	w := httptest.NewRecorder()
	if h.ServeHTTP(w, r); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	const url = "/api/v1/environments/main/nodes/"
	var got node.NodeManagedFileList
	identityRequest(t, h, "GET", url+"files-node/managed-files", nil, admin, 200, &got)
	if want := (node.NodeManagedFileView{Application: "orders", Status: "present", ArtifactBytes: 19, ConfigurationBytes: 7}); got.NodeID != "files-node" || len(got.Files) != 2 || !slices.Contains(got.Files, want) {
		t.Fatalf("%+v", got)
	}
	identityRequest(t, h, "GET", url+"silent-node/managed-files", nil, admin, 404, nil)
	if _, err := s.DB.Exec(`UPDATE node_reports SET observed_at=now()-interval '6 minutes'`); err != nil {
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
		user, id, env string
		level         perm.Level
		status        int
	}{
		{"admin", "initial-admin", "main", perm.LevelManage, 0},
		{"admin", "initial-admin", "absent", perm.LevelManage, 404},
		{"admin", operator.ID, "main", perm.LevelRead, 401},
		{operator.Username, operator.ID, "main", perm.LevelRead, 0},
		{operator.Username, operator.ID, "main", perm.LevelOperate, 0},
		{operator.Username, operator.ID, "main", perm.LevelManage, 403},
		{operator.Username, operator.ID, "main", perm.LevelNone, 403},
		{outsider.Username, outsider.ID, "main", perm.LevelRead, 404},
	} {
		tx, err := s.DB.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("POST", "https://hiops.invalid/", nil)
		r.Header.Set("Cookie", sessions[c.user])
		err = iam.LockProjectSession(r, tx, c.id, c.env, c.level)
		_ = tx.Rollback()
		status := 0
		var refused *httpx.ReleaseError
		if errors.As(err, &refused) {
			status = refused.Status
		} else if err != nil {
			t.Fatal(err)
		}
		if status != c.status {
			t.Errorf("%s in %s as %s: %d, want %d", c.user, c.env, c.level, status, c.status)
		}
	}
}
