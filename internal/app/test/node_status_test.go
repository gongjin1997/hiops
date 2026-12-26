package app_test

import (
	"testing"

	"hiops/internal/cmdb/host"
	"hiops/internal/release"
	"hiops/internal/testkit"
)

// 同一批节点在主机资产、发布、巡检、概览和告警中应有一致的在线依据。
// 旧台账退役的节点仍保留登记，但不再参加在线率统计。
func TestNodeStatusAcrossViewsPostgres(t *testing.T) {
	s, h := projectionServer(t, Options{})
	admin := loginProjectionUser(t, h, "admin")
	ctx := t.Context()
	if _, err := s.DB.ExecContext(ctx, `INSERT INTO node_agents(id,project_id,name,environment,address,token_hash,last_seen,host_asset_id,disabled_at,retired_at)
 SELECT 'n'||i,'main','lab-'||i,'staging','192.0.2.'||i,CASE WHEN i IN (5,10) THEN '' ELSE 'test-'||i END,
 CASE WHEN i=6 THEN now()+interval '5 minutes' WHEN i IN (7,8,10) THEN now()-interval '3 minutes' WHEN i=9 THEN NULL ELSE now() END,
 'asset-'||i,CASE WHEN i=2 THEN now() END,CASE WHEN i=4 THEN now() END FROM generate_series(1,10) i`); err != nil {
		t.Fatal(err)
	}
	if err := testkit.SeedLegacyRetirements(ctx, s.DB, "main", "n3", "n8"); err != nil {
		t.Fatal(err)
	}
	if _, err := mainEnvDB(t, s).ExecContext(ctx, `INSERT INTO cmdb_instances(kind,id,payload)
 SELECT 'cmdb_host_t','asset-'||i,jsonb_build_object('id','asset-'||i,'appid','main','host_name','lab-'||i,'host_innerip','192.0.2.'||i,'go_node_id','n'||i)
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
	for _, a := range assets.Items {
		if a.GoNodeOnline != (a.GoNodeID == "n1") || (a.LifecycleStatus == "retired") != retired[a.GoNodeID] {
			t.Errorf("主机资产 %s 在线=%t 状态=%s", a.GoNodeID, a.GoNodeOnline, a.LifecycleStatus)
		}
	}
	var report struct {
		NodeTotal, OnlineTotal, OnlineNodes int
		NodeFindings                        []struct{ NodeID, Status string }
	}
	identityRequest(t, h, "POST", base+"/nodes/inspect", map[string]any{}, admin, 200, &report)
	if len(assets.Items) != 10 || report.NodeTotal != 10 || len(report.NodeFindings) != 10 {
		t.Fatalf("登记数不符 %d/%d", len(assets.Items), report.NodeTotal)
	}
	if report.OnlineTotal != 1 || report.OnlineNodes != 1 {
		t.Errorf("巡检在线数 %d/%d", report.OnlineTotal, report.OnlineNodes)
	}
	for _, n := range report.NodeFindings {
		if (n.Status == "online") != (n.NodeID == "n1") || (n.Status == "retired") != retired[n.NodeID] {
			t.Errorf("巡检 %s 状态=%s", n.NodeID, n.Status)
		}
	}
	var ov struct{ Online, Nodes int }
	identityRequest(t, h, "GET", base+"/overview", nil, admin, 200, &ov)
	if ov.Online != 1 || ov.Nodes != 7 {
		t.Errorf("概览在线 %d/%d，预期 1/7", ov.Online, ov.Nodes)
	}
	var anomalies struct {
		Items []struct{ Kind, ID, State string }
	}
	identityRequest(t, h, "GET", base+"/operations", nil, admin, 200, &anomalies)
	if len(anomalies.Items) != 1 || anomalies.Items[0].Kind != "node" || anomalies.Items[0].ID != "n7" || anomalies.Items[0].State != "stale" {
		t.Errorf("异常汇总 %v", anomalies.Items)
	}
	if err := s.ObserveService().SweepIncidents(ctx); err != nil {
		t.Fatal(err)
	}
	var online, total int
	if err := s.DB.QueryRowContext(ctx, `SELECT online,nodes FROM observe_node_minute_stats WHERE project_id='main' ORDER BY minute DESC LIMIT 1`).Scan(&online, &total); err != nil {
		t.Fatal(err)
	}
	if online != 1 || total != 7 {
		t.Errorf("趋势在线 %d/%d，预期 1/7", online, total)
	}
	var incidents string
	if err := s.DB.QueryRowContext(ctx, `SELECT coalesce(string_agg(source_id,',' ORDER BY source_id),'') FROM observe_incidents WHERE project_id='main' AND kind='node' AND source_resolved_at IS NULL`).Scan(&incidents); err != nil {
		t.Fatal(err)
	}
	if incidents != "n7" {
		t.Errorf("只有接入后确实超时的节点才应告警，实际 %s", incidents)
	}
}
