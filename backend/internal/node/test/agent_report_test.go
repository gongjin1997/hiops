package node_test

import (
	"net/http"
	"testing"

	"hiops/internal/agentproto"
	"hiops/internal/testkit/assettest"
	"hiops/internal/testkit/sampleproduct"
)

// 节点上报：凭据不对、停用的节点和乱填的内容都不收，也不算心跳；节点改名后仍归原来的主机。
func TestAgentReportPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	id, token := assettest.Node(t, h, "a", "192.0.2.1")
	state := func() (reports int, seen bool) {
		t.Helper()
		if err := h.DB.QueryRow(`SELECT (SELECT count(*) FROM node_reports),last_seen IS NOT NULL FROM node_agents WHERE id=$1`, id).Scan(&reports, &seen); err != nil {
			t.Fatal(err)
		}
		return reports, seen
	}
	exec := func(statement string) {
		t.Helper()
		if _, err := h.DB.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE node_agents SET last_seen=NULL`)
	good := agentproto.InventorySnapshot{OS: "linux", Arch: "arm64", CPUCount: 4, MemoryBytes: 1 << 20}
	assettest.Report(t, h, id, "wrong", good, http.StatusUnauthorized)
	assettest.Report(t, h, id, token, agentproto.InventorySnapshot{OS: "linux", Arch: "arm64"}, http.StatusBadRequest)
	bad := good
	bad.Distribution = &agentproto.LinuxRelease{ID: "../invalid", Version: "22.04"}
	assettest.Report(t, h, id, token, bad, http.StatusBadRequest)
	exec(`UPDATE node_agents SET disabled_at=now()`)
	assettest.Report(t, h, id, token, good, http.StatusUnauthorized)
	exec(`UPDATE node_agents SET disabled_at=NULL`)
	if reports, seen := state(); reports != 0 || seen {
		t.Fatalf("拒绝的上报留下了 %d 条记录，心跳 %v", reports, seen)
	}
	assettest.Report(t, h, id, token, good, http.StatusOK)
	if reports, seen := state(); reports != 1 || !seen {
		t.Fatalf("收下上报后有 %d 条记录，心跳 %v", reports, seen)
	}

	var host struct {
		ID, NodeID, Arch, OSInfo string
		Distribution             *agentproto.LinuxRelease
		CPU                      int
	}
	h.API(http.MethodPost, "/api/v1/environments/"+h.EnvID+"/hosts", map[string]any{"hostName": "a", "address": "192.0.2.1", "lifecycleStatus": "active"}, http.StatusCreated, &host)
	exec(`UPDATE node_agents SET name='b',address='192.0.2.2'`)
	good.CPUCount = 8
	good.Distribution = &agentproto.LinuxRelease{ID: "ubuntu", Version: "24.04", Variant: "server"}
	assettest.Report(t, h, id, token, good, http.StatusOK)
	h.API(http.MethodGet, "/api/v1/environments/"+h.EnvID+"/hosts/"+host.ID, nil, http.StatusOK, &host)
	if host.NodeID != id || host.CPU != 8 || host.Arch != "arm64" || host.OSInfo != "ubuntu 24.04 server" || host.Distribution == nil || *host.Distribution != *good.Distribution {
		t.Fatalf("节点改名后主机 %+v", host)
	}
}
