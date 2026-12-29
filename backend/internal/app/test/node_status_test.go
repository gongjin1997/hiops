package app_test

import (
	"testing"

	"hiops/internal/cmdb/host"
	"hiops/internal/node/inspect"
	"hiops/internal/release"
)

// 同一批节点在主机资产、发布、巡检、概览和告警中应有一致的在线依据。
// 退役节点仍保留登记，但不再参加在线率统计。
func TestNodeStatusAcrossViewsPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	ctx := t.Context()
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO node_agents(id,environment_id,name,address,token_hash,last_seen,host_asset_id,disabled_at,retired_at)
 SELECT 'n'||i,'main','lab-'||i,'192.0.2.'||i,CASE WHEN i IN (5,10) THEN '' ELSE 'test-'||i END,
 CASE WHEN i=6 THEN now()+interval '5 minutes' WHEN i IN (7,8,10) THEN now()-interval '3 minutes' WHEN i=9 THEN NULL ELSE now() END,
 'asset-'||i,CASE WHEN i=2 THEN now() END,CASE WHEN i IN (3,4,8) THEN now() END FROM generate_series(1,10) i`); err != nil {
		t.Fatal(err)
	}
	if _, err := mainEnvDB(t, s).ExecContext(ctx, `INSERT INTO cmdb_hosts(id,name,address,lifecycle,retired_at)
 SELECT 'asset-'||i, 'lab-'||i, '192.0.2.'||i, CASE WHEN i IN (3,4,8) THEN 'retired' ELSE 'active' END,CASE WHEN i IN (3,4,8) THEN now() END
 FROM generate_series(1,10) i`); err != nil {
		t.Fatal(err)
	}
	const base = "/api/v1/environments/main"
	retired := map[string]bool{"n3": true, "n4": true, "n8": true}
	for _, path := range []string{"/nodes", "/nodes?application=example&environment=staging"} {
		var catalog release.CatalogNodeList
		identityRequest(t, h, "GET", base+path, nil, admin, 200, &catalog)
		if len(catalog.Items) != 10 {
			t.Fatalf("%s 登记数 %d", path, len(catalog.Items))
		}
		for _, n := range catalog.Items {
			if (n.Status == "online") != (n.ID == "n1") {
				t.Errorf("发布列表 %s 心跳状态 %s", n.ID, n.Status)
			}
			if n.ID == "n9" && n.Status != "registered" {
				t.Error("尚未上报的已登记节点必须保持登记状态")
			}
		}
	}
	if _, err := s.DB.ExecContext(ctx, `UPDATE node_agents SET poll_observed_at=last_seen, reported_version='1.2.3'`); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ id, status string }{
		{"n1", "reported"}, {"n2", "disabled"}, {"n3", "disabled"}, {"n4", "disabled"}, {"n5", "disabled"}, {"n6", "stale"}, {"n7", "stale"},
	} {
		var runtime release.AgentRuntimeReport
		identityRequest(t, h, "GET", base+"/nodes/"+tc.id+"/runtime", nil, admin, 200, &runtime)
		if runtime.Status != tc.status || (runtime.Version != "") != (tc.id == "n1") {
			t.Errorf("%s 版本回报状态=%s", tc.id, runtime.Status)
		}
		var permits struct{ SourceOnline bool }
		identityRequest(t, h, "GET", base+"/nodes/"+tc.id+"/peer-permits", nil, admin, 200, &permits)
		if permits.SourceOnline != (tc.id == "n1") {
			t.Errorf("%s 源节点在线=%t", tc.id, permits.SourceOnline)
		}
	}
	var assets struct{ Items []host.HostAssetView }
	identityRequest(t, h, "GET", base+"/hosts", nil, admin, 200, &assets)
	ids := make([]string, 0, len(assets.Items))
	for _, a := range assets.Items {
		ids = append(ids, a.ID)
		if a.NodeOnline != (a.NodeID == "n1") || (a.LifecycleStatus == "retired") != retired[a.NodeID] {
			t.Errorf("主机资产 %s 在线=%t 状态=%s", a.NodeID, a.NodeOnline, a.LifecycleStatus)
		}
		if a.NodeID == "" {
			continue
		}
		var selected release.CatalogNodeList
		identityRequest(t, h, "GET", base+"/nodes?nodeId="+a.NodeID, nil, admin, 200, &selected)
		if len(selected.Items) != 1 || selected.Items[0].HostID != a.ID || selected.Items[0].HostName != a.HostName {
			t.Fatalf("主机 %s 和节点 %s 的关联不一致：%v", a.ID, a.NodeID, selected.Items)
		}
	}
	var report inspect.Inspection
	identityRequest(t, h, "POST", base+"/nodes/inspect", inspect.InspectRequest{HostIDs: ids}, admin, 200, &report)
	want := map[string]string{"asset-1": "online", "asset-2": "disabled", "asset-3": "gone", "asset-4": "gone", "asset-5": "none", "asset-6": "offline", "asset-7": "offline", "asset-8": "gone", "asset-9": "offline", "asset-10": "none"}
	if len(assets.Items) != len(want) || len(report.Items) != len(want) {
		t.Fatalf("主机和巡检的数量 %d/%d", len(assets.Items), len(report.Items))
	}
	for _, n := range report.Items {
		if n.Status != want[n.HostID] {
			t.Errorf("巡检 %s 状态=%s，预期 %s", n.HostID, n.Status, want[n.HostID])
		}
		delete(want, n.HostID)
	}
	var ov struct{ Online, Nodes int }
	identityRequest(t, h, "GET", base+"/overview", nil, admin, 200, &ov)
	if ov.Online != 1 || ov.Nodes != 7 {
		t.Errorf("概览在线 %d/%d，预期 1/7", ov.Online, ov.Nodes)
	}
	if err := s.ObserveService().SweepIncidents(ctx); err != nil {
		t.Fatal(err)
	}
	var online, total int
	if err := s.DB.QueryRowContext(ctx, `SELECT online,nodes FROM observe_node_minute_stats WHERE environment_id='main' ORDER BY minute DESC LIMIT 1`).Scan(&online, &total); err != nil {
		t.Fatal(err)
	}
	if online != 1 || total != 7 {
		t.Errorf("趋势在线 %d/%d，预期 1/7", online, total)
	}
	var incidents string
	if err := s.DB.QueryRowContext(ctx, `SELECT coalesce(string_agg(source_id,',' ORDER BY source_id),'') FROM observe_incidents WHERE environment_id='main' AND kind='node' AND source_resolved_at IS NULL`).Scan(&incidents); err != nil {
		t.Fatal(err)
	}
	if incidents != "n7" {
		t.Errorf("只有接入后确实超时的节点才应告警，实际 %s", incidents)
	}
}
