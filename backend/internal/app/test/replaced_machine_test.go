package app_test

import (
	"context"
	"errors"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/cmdb/host"
	"hiops/internal/exec"
	"hiops/internal/node"
)

// 旧机器退役后，名称和 IP 给了新机器。接入、执行、部署、发布都要认新机器，旧机器的记录不能挡路。
func TestReplacedMachinePostgres(t *testing.T) {
	s, h, admin, digest := enrollmentFixture(t)
	envDB := mainEnvDB(t, s)
	const hosts = "/api/v1/environments/main/hosts"
	const name, address = "app-01", "192.0.2.91"
	register := func() (v host.HostAssetView) {
		t.Helper()
		identityRequest(t, h, "POST", hosts, map[string]any{"hostName": name, "address": address, "lifecycleStatus": "active"}, admin, 201, &v)
		return v
	}
	lifecycle := func(id, status string, want int) {
		t.Helper()
		var current host.HostAssetView
		identityRequest(t, h, "GET", hosts+"/"+id, nil, admin, 200, &current)
		identityRequest(t, h, "POST", hosts+"/batch-lifecycle", map[string]any{"hosts": []host.HostRevision{{ID: id, Revision: current.Revision}}, "status": status}, admin, want, nil)
	}
	enroll := func(secret string) string {
		t.Helper()
		record := issueEnrollmentFixture(t, h, enrollmentTestPath, admin, nodeEnrollmentInput{Name: name, Address: address})
		expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollClaimPath, record.NodeID, record.Token, enrollmentClaim(record, digest, secret)), 200)
		expectEnrollmentCode(t, enrollmentAgentCall(t, h, agentproto.EnrollObservePath, record.NodeID, secret, enrollmentObservation(record, digest)), 200)
		return record.NodeID
	}
	resolve := func() ([]exec.Target, error) {
		t.Helper()
		tx, err := envDB.BeginTx(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		return exec.ResolveTargetsTx(t.Context(), tx, "main", []exec.Target{{HostName: name, Address: address}})
	}
	scope := func(ref string) error {
		return node.RequireHostsInEnvironment(context.Background(), s.DB, "main", []string{ref}, envDB)
	}

	old := register()
	oldNode := enroll("old-secret")
	lifecycle(old.ID, "retired", 200)
	if _, err := resolve(); !errors.Is(err, exec.ErrHostRetired) {
		t.Fatalf("a retired machine must be refused, got %v", err)
	}
	if scope(name) == nil || scope(oldNode) == nil {
		t.Fatal("a retired machine must not be a release target")
	}

	fresh := register()
	newNode := enroll("new-secret")
	if newNode == oldNode {
		t.Fatal("the new machine got the retired node")
	}
	targets, err := resolve()
	if err != nil || len(targets) != 1 || targets[0].NodeID != newNode {
		t.Fatalf("execution resolved %+v: %v", targets, err)
	}
	if err = scope(name); err != nil {
		t.Fatalf("release target check: %v", err)
	}
	var views struct{ Items []host.HostAssetView }
	identityRequest(t, h, "GET", hosts, nil, admin, 200, &views)
	for _, v := range views.Items {
		if v.ID == fresh.ID && v.NodeID != newNode || v.ID == old.ID && v.NodeID == newNode {
			t.Fatalf("host %s shows node %s", v.ID, v.NodeID)
		}
	}

	// 新机器在用时旧机器恢复不了；新机器也退役以后，旧机器连同节点原来的名称一起恢复。
	lifecycle(old.ID, "active", 409)
	lifecycle(fresh.ID, "retired", 200)
	if _, err = s.DB.Exec(`UPDATE node_agents SET name='app-01-gone' WHERE id=$1`, newNode); err != nil {
		t.Fatal(err)
	}
	lifecycle(old.ID, "active", 200)
	var restored string
	var disabled bool
	if err = s.DB.QueryRow(`SELECT name,disabled_at IS NOT NULL FROM node_agents WHERE id=$1 AND retired_at IS NULL`, oldNode).Scan(&restored, &disabled); err != nil || restored != name || !disabled {
		t.Fatalf("restored node %q disabled=%t: %v", restored, disabled, err)
	}
}
