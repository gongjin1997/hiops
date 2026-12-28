package host_test

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"hiops/internal/cmdb/host"
	"hiops/internal/sheet"
	"hiops/internal/testkit/assettest"
	"hiops/internal/testkit/sampleproduct"
)

func problems(r sheet.SheetImportResult) string {
	var out []string
	for _, line := range r.Rows {
		for _, p := range line.Problems {
			out = append(out, fmt.Sprintf("%d|%s|%s", line.Number, p.Column, p.Message))
		}
	}
	return strings.Join(out, "\n")
}

func TestHostSheetPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := "/api/v1/environments/" + h.EnvID
	hosts := func() map[string]host.HostAssetView {
		t.Helper()
		var list host.HostListResult
		h.API(http.MethodGet, env+"/hosts", nil, http.StatusOK, &list)
		out := map[string]host.HostAssetView{}
		for _, v := range list.Items {
			out[v.HostName] = v
		}
		return out
	}
	var shop, order struct{ ID string }
	h.API(http.MethodPost, env+"/cmdb/topology", map[string]any{"name": "电商"}, http.StatusCreated, &shop)
	h.API(http.MethodPost, env+"/cmdb/topology", map[string]any{"name": "订单", "parentId": shop.ID}, http.StatusCreated, &order)

	// 新增：先预览，数据不变；带着凭据再传一次才写入。
	const first = "主机名,IP 地址,生命周期,业务节点,标签,说明\n" +
		"web-01,192.0.2.1,,电商/订单,用途=压测；机房=A2,第一台\n" +
		"web-02,192.0.2.2,规划中,订单,,\n"
	preview := assettest.Import(t, h, env+"/hosts/import", first, "", http.StatusOK)
	if preview.Applied || preview.Created != 2 || preview.PreviewID == "" || len(hosts()) != 0 {
		t.Fatalf("preview wrote data or is wrong: %+v", preview)
	}
	assettest.Import(t, h, env+"/hosts/import", first, "stale", http.StatusConflict)
	done := assettest.Import(t, h, env+"/hosts/import", first, preview.PreviewID, http.StatusOK)
	now := hosts()
	if !done.Applied || len(now) != 2 || now["web-01"].TopologyNodeID != order.ID || now["web-01"].Labels["机房"] != "A2" ||
		now["web-01"].LifecycleStatus != "active" || now["web-02"].LifecycleStatus != "planned" {
		t.Fatalf("import %+v left %+v", done, now)
	}
	assettest.Import(t, h, env+"/hosts/import", first, preview.PreviewID, http.StatusConflict)

	assettest.CheckSelection(t, h, env+"/hosts", now["web-02"].ID, "web-02")

	// 导出的文件原样再导入，没有任何变化。
	resp := h.DoRaw(http.MethodPost, env+"/hosts/export", map[string]any{}, nil)
	book, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Disposition"), "filename*=UTF-8''%E4%B8%BB%E6%9C%BA") {
		t.Fatalf("export returned %d %v", resp.StatusCode, resp.Header)
	}
	if again := assettest.Import(t, h, env+"/hosts/import", string(book), "", http.StatusOK); again.Unchanged != 2 || again.Updated+again.Created+again.Failed != 0 {
		t.Fatalf("round trip changed something: %+v", again)
	}

	// 修改：空着不动，减号清空，靠编号改名。
	edit := "主机编号,主机名,IP 地址,说明,业务节点,生命周期\n" +
		now["web-01"].ID + ",web-01a,192.0.2.1,-,,维护中\n" +
		",web-02,192.0.2.2,,电商,\n"
	preview = assettest.Import(t, h, env+"/hosts/import", edit, "", http.StatusOK)
	if preview.Updated != 2 || len(preview.Rows[0].Changes) != 3 || len(preview.Rows[1].Changes) != 1 ||
		preview.Rows[1].Changes[0] != (sheet.SheetImportChange{Column: "业务节点", From: "电商 / 订单", To: "电商"}) {
		t.Fatalf("edit preview %+v", preview)
	}
	assettest.Import(t, h, env+"/hosts/import", edit, preview.PreviewID, http.StatusOK)
	now = hosts()
	if v := now["web-01a"]; v.Description != "" || v.LifecycleStatus != "maintenance" || v.TopologyNodeID != order.ID || v.Labels["用途"] != "压测" {
		t.Fatalf("edited host %+v", v)
	}

	// 有一行填错，整份不导入，每一处都报出来。
	const wrong = "主机名,IP 地址,业务节点,标签,生命周期\n" +
		"new-01,192.0.2.9,,,\n" +
		"new 02,999.1.1.1,,,\n" +
		"new-03,192.0.2.2,,,\n" +
		"new-04,192.0.2.4,没有这个,压测,已退役\n" +
		"new-01,192.0.2.10,,,\n"
	bad := assettest.Import(t, h, env+"/hosts/import", wrong, "", http.StatusOK)
	if bad.PreviewID != "" || bad.Created != 1 || bad.Failed != 4 || len(hosts()) != 2 {
		t.Fatalf("bad import %+v", bad)
	}
	text := problems(bad)
	for _, want := range []string{"3|主机名|主机名只能由", "3|IP 地址|请输入有效的 IP 地址", "4||主机名或 IP 地址在当前环境已存在", "5|业务节点|业务拓扑里没有这个节点",
		"5|标签|“压测”要写成“名称=值”", "5|生命周期|退役请在主机资产里操作", "6||和第 2 行是同一台主机"} {
		if !strings.Contains(text, want) {
			t.Errorf("missing problem %q in\n%s", want, text)
		}
	}
	assettest.Import(t, h, env+"/hosts/import", "名称\na\n", "", http.StatusUnprocessableEntity)

	// 一次能导入的上限也要在能等的时间里做完。
	var many strings.Builder
	many.WriteString("主机名,IP 地址,业务节点\n")
	for i := range 2000 {
		fmt.Fprintf(&many, "bulk-%d,198.51.%d.%d,电商 / 订单\n", i, i/250, i%250+1)
	}
	start := time.Now()
	preview = assettest.Import(t, h, env+"/hosts/import", many.String(), "", http.StatusOK)
	t.Logf("2000 rows previewed in %s", time.Since(start).Round(time.Millisecond))
	if preview.Created != 2000 || time.Since(start) > 40*time.Second {
		t.Fatalf("created %d in %s", preview.Created, time.Since(start))
	}
	if len(hosts()) != 2 || countEnvAudits(t, h.DB, h.EnvID, "cmdb.host.create") != 2 {
		t.Fatal("batch preview must roll back both hosts and audit events")
	}
	start = time.Now()
	applied := assettest.Import(t, h, env+"/hosts/import", many.String(), preview.PreviewID, http.StatusOK)
	t.Logf("2000 rows applied in %s", time.Since(start).Round(time.Millisecond))
	if !applied.Applied || applied.Created != 2000 || countEnvAudits(t, h.DB, h.EnvID, "cmdb.host.create") != 2002 {
		t.Fatal("each created host must have its own audit event")
	}
	var total, valid int
	if err := h.EnvDB().QueryRow(`SELECT count(*),count(*) FILTER (WHERE payload->>'topology_node'=$1 AND (payload->>'revision')::int=1)
 FROM cmdb_instances WHERE kind='cmdb_host_t' AND payload->>'host_name' LIKE 'bulk-%'`, order.ID).Scan(&total, &valid); err != nil || total != 2000 || valid != total {
		t.Fatalf("imported hosts=%d classified=%d err=%v", total, valid, err)
	}
}

func TestHostSheetIdentityAndRuleSnapshotPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	env := "/api/v1/environments/" + h.EnvID
	var manual, automatic struct{ ID string }
	h.API(http.MethodPost, env+"/cmdb/topology", map[string]string{"name": "手工分组"}, http.StatusCreated, &manual)
	h.API(http.MethodPost, env+"/cmdb/topology", map[string]string{"name": "自动分组"}, http.StatusCreated, &automatic)
	if _, err := h.DB.Exec(`INSERT INTO cmdb_region_rules(id,environment_id,name,hostname_patterns,target_topology_node)
 VALUES('sheet-rule',$1,'导入归类','["web-*"]',$2)`, h.EnvID, automatic.ID); err != nil {
		t.Fatal(err)
	}
	var old host.HostAssetView
	h.API(http.MethodPost, env+"/hosts", map[string]string{"hostName": "web-old", "address": "192.0.2.7"}, http.StatusCreated, &old)
	if old.TopologyNodeID != automatic.ID {
		t.Fatalf("single creation missed rule: %+v", old)
	}
	const header = "主机编号,主机名,IP 地址,业务节点\n"
	mixed := header + old.ID + ",web-new,192.0.2.8,手工分组\n" + ",web-old,192.0.2.7,\n"
	// The rename must free the old address and reserve the new one. A later
	// conflict must roll back both writes, the index and the audit records.
	bad := assettest.Import(t, h, env+"/hosts/import", mixed+",web-clash,192.0.2.8,\n,web-clash2,192.0.2.7,\n", "", http.StatusOK)
	if bad.Created != 1 || bad.Updated != 1 || bad.Failed != 2 || bad.PreviewID != "" || strings.Count(problems(bad), "主机名或 IP 地址在当前环境已存在") != 2 {
		t.Fatalf("missing address conflicts: %+v", bad)
	}
	preview := assettest.Import(t, h, env+"/hosts/import", mixed, "", http.StatusOK)
	if preview.Created != 1 || preview.Updated != 1 || preview.Failed != 0 || preview.PreviewID == "" {
		t.Fatalf("mixed preview: %+v", preview)
	}
	if countEnvAudits(t, h.DB, h.EnvID, "cmdb.host.create") != 1 || countEnvAudits(t, h.DB, h.EnvID, "cmdb.host.update") != 0 {
		t.Fatal("preview persisted audit events")
	}
	done := assettest.Import(t, h, env+"/hosts/import", mixed, preview.PreviewID, http.StatusOK)
	if !done.Applied || countEnvAudits(t, h.DB, h.EnvID, "cmdb.host.create") != 2 || countEnvAudits(t, h.DB, h.EnvID, "cmdb.host.update") != 1 || countEnvAudits(t, h.DB, h.EnvID, "cmdb.host.import") != 1 {
		t.Fatalf("expected one creation and one update plus the import audit: %+v", done)
	}
	var list host.HostListResult
	h.API(http.MethodGet, env+"/hosts", nil, http.StatusOK, &list)
	if len(list.Items) != 2 {
		t.Fatalf("got %d hosts", len(list.Items))
	}
	for _, v := range list.Items {
		if v.ID == old.ID {
			old = v
			if v.HostName != "web-new" || v.Address != "192.0.2.8" || v.TopologyNodeID != manual.ID {
				t.Fatalf("manual value changed: %+v", v)
			}
		} else if v.HostName != "web-old" || v.Address != "192.0.2.7" || v.TopologyNodeID != automatic.ID {
			t.Fatalf("import missed rule: %+v", v)
		}
	}
	// A previously exported name and address can be reused after retirement.
	h.API(http.MethodPut, env+"/hosts/"+old.ID+"/lifecycle", map[string]any{"revision": old.Revision, "status": "retired"}, http.StatusOK, nil)
	reuse := assettest.Import(t, h, env+"/hosts/import", header+",web-new,192.0.2.8,\n", "", http.StatusOK)
	if reuse.Created != 1 || reuse.Failed != 0 {
		t.Fatalf("retired host still reserves identity: %+v", reuse)
	}

	// Even if the audit store fails after all hosts have been inserted,
	// neither rows nor the batch summary may be committed.
	batch := header + ",web-extra,192.0.2.31,\n,web-blocked,192.0.2.32,\n"
	preview = assettest.Import(t, h, env+"/hosts/import", batch, "", http.StatusOK)
	if preview.Created != 2 || preview.PreviewID == "" {
		t.Fatal("batch preview missing")
	}
	if _, err := h.DB.Exec(`ALTER TABLE audit_env_events ADD CHECK (action<>'cmdb.host.create' OR detail->>'name'<>'web-blocked')`); err != nil {
		t.Fatal(err)
	}
	assettest.Import(t, h, env+"/hosts/import", batch, preview.PreviewID, http.StatusUnprocessableEntity)
	if countEnvAudits(t, h.DB, h.EnvID, "cmdb.host.create") != 2 || countEnvAudits(t, h.DB, h.EnvID, "cmdb.host.import") != 1 {
		t.Fatal("partial audit after batch rejection")
	}
	h.API(http.MethodGet, env+"/hosts", nil, http.StatusOK, &list)
	if len(list.Items) != 2 {
		t.Fatalf("partial host insert: %d hosts", len(list.Items))
	}
}

func TestHostSheetPreviewIdentityPostgres(t *testing.T) {
	h := sampleproduct.NewClusterHarness(t, 0)
	path := "/api/v1/environments/" + h.EnvID + "/hosts"
	body := map[string]string{"hostName": "web-01", "address": "192.0.2.17"}
	var hostView host.HostAssetView
	h.API("POST", path, body, 201, &hostView)
	nodes := "/api/v1/environments/" + h.EnvID + "/cmdb/topology"
	var target struct{ ID string }
	node := map[string]string{"name": "交易"}
	h.API("POST", nodes, node, 201, &target)
	const file = "主机名,IP 地址,说明,业务节点\nweb-02,192.0.2.18,批量新增,交易\nweb-01,192.0.2.17,仅修改说明,\n"
	send := func(preview string, status int) string {
		t.Helper()
		return assettest.Import(t, h, path+"/import", file, preview, status).PreviewID
	}
	preview := send("", 200)
	h.API("PUT", path+"/"+hostView.ID+"/lifecycle", map[string]any{"revision": hostView.Revision, "status": "retired"}, 200, nil)
	h.API("POST", path, body, 201, &hostView)
	send(preview, 409)
	preview = send("", 200)
	h.API("DELETE", nodes+"/"+target.ID, nil, 200, nil)
	h.API("POST", nodes, node, 201, &target)
	send(preview, 409)
	if countEnvAudits(t, h.DB, h.EnvID, "cmdb.host.create") != 2 || countEnvAudits(t, h.DB, h.EnvID, "cmdb.host.import") != 0 {
		t.Fatal("过期预览写入了部分数据")
	}
	send(send("", 200), 200)
}
